package gitstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// LocalFSProvider is a local development Provider that reads and writes files directly
// on the local filesystem (e.g. ./content, ./static) while keeping an in-memory baseline
// snapshot of the Live branch so Review Diff and Publish work during development.
type LocalFSProvider struct {
	mu           sync.RWMutex
	rootDir      string
	liveBranch   string
	trackedDirs  []string
	liveSnapshot map[string][]byte
}

// NewLocalFSProvider creates a filesystem-backed Provider rooted at rootDir.
// Changes on non-Live branches (such as Draft) are written directly to disk under rootDir.
// trackedDirs (e.g. "content", "schemas", "static", "components") are snapshotted at startup
// as the initial Live baseline for CompareBranches.
func NewLocalFSProvider(rootDir, liveBranch string, trackedDirs ...string) (*LocalFSProvider, error) {
	if rootDir == "" {
		rootDir = "."
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("gitstore/local: resolve root dir: %w", err)
	}
	if liveBranch == "" {
		liveBranch = "live"
	}

	p := &LocalFSProvider{
		rootDir:     absRoot,
		liveBranch:  liveBranch,
		trackedDirs: append([]string(nil), trackedDirs...),
	}
	snap, err := p.snapshotDiskLocked()
	if err != nil {
		return nil, err
	}
	p.liveSnapshot = snap
	return p, nil
}

func (p *LocalFSProvider) resolvePath(repoPath string) (string, string, error) {
	trimmed := strings.TrimLeft(filepath.ToSlash(strings.TrimSpace(repoPath)), "/")
	if trimmed == "" {
		return "", "", fmt.Errorf("gitstore/local: empty path")
	}
	cleaned := filepath.ToSlash(filepath.Clean(trimmed))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || filepath.IsAbs(cleaned) {
		return "", "", fmt.Errorf("gitstore/local: invalid path %q", repoPath)
	}
	fullPath := filepath.Join(p.rootDir, filepath.FromSlash(cleaned))
	rel, err := filepath.Rel(p.rootDir, fullPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", fmt.Errorf("gitstore/local: path escapes root %q", repoPath)
	}
	return cleaned, fullPath, nil
}

func (p *LocalFSProvider) snapshotDiskLocked() (map[string][]byte, error) {
	files := make(map[string][]byte)
	for _, dir := range p.trackedDirs {
		cleanDir, fullDir, err := p.resolvePath(dir)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(fullDir)
		if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
			continue
		}
		if err != nil {
			return nil, err
		}
		err = filepath.WalkDir(fullDir, func(walkPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() {
				return walkErr
			}
			raw, err := os.ReadFile(walkPath)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(fullDir, walkPath)
			if err != nil {
				return err
			}
			repoPath := cleanDir + "/" + filepath.ToSlash(rel)
			files[repoPath] = raw
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func (p *LocalFSProvider) GetFile(_ context.Context, branch, path string) (*FileContent, error) {
	clean, fullPath, err := p.resolvePath(path)
	if err != nil {
		return nil, err
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	if branch == p.liveBranch {
		raw, ok := p.liveSnapshot[clean]
		if !ok {
			return nil, ErrNotFound
		}
		return &FileContent{
			Path:    clean,
			Content: append([]byte(nil), raw...),
			SHA:     ContentSHA(raw),
		}, nil
	}

	raw, err := os.ReadFile(fullPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &FileContent{
		Path:    clean,
		Content: raw,
		SHA:     ContentSHA(raw),
	}, nil
}

func (p *LocalFSProvider) ListFiles(_ context.Context, branch, dir string) ([]string, error) {
	cleanDir, fullDir, err := p.resolvePath(dir)
	if err != nil {
		return nil, err
	}

	p.mu.RLock()
	defer p.mu.RUnlock()

	if branch == p.liveBranch {
		prefix := cleanDir + "/"
		var files []string
		for k := range p.liveSnapshot {
			if strings.HasPrefix(k, prefix) {
				files = append(files, k)
			}
		}
		sort.Strings(files)
		return files, nil
	}

	info, err := os.Stat(fullDir)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var files []string
	err = filepath.WalkDir(fullDir, func(walkPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		rel, err := filepath.Rel(fullDir, walkPath)
		if err != nil {
			return err
		}
		files = append(files, cleanDir+"/"+filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func (p *LocalFSProvider) SaveFile(ctx context.Context, branch, path string, content []byte, _ string) error {
	clean, fullPath, err := p.resolvePath(path)
	if err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	expected, hasExpected := ExpectedSHAFromContext(ctx)
	createOnly := !hasExpected && CreateOnlyFromContext(ctx)

	if branch == p.liveBranch {
		cur, exists := p.liveSnapshot[clean]
		if hasExpected && (!exists || ContentSHA(cur) != expected) {
			return ErrConflict
		}
		if createOnly && exists {
			return ErrConflict
		}
		p.liveSnapshot[clean] = append([]byte(nil), content...)
		return nil
	}

	if hasExpected || createOnly {
		cur, readErr := os.ReadFile(fullPath)
		exists := readErr == nil
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
		if hasExpected && (!exists || ContentSHA(cur) != expected) {
			return ErrConflict
		}
		if createOnly && exists {
			return ErrConflict
		}
	}

	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(fullPath, content, 0o644)
}

func (p *LocalFSProvider) CommitBatch(_ context.Context, branch string, files []BatchFile, _ string) error {
	type resolvedOp struct {
		clean    string
		fullPath string
		content  []byte
		del      bool
	}
	ops := make([]resolvedOp, 0, len(files))
	for _, f := range files {
		clean, fullPath, err := p.resolvePath(f.Path)
		if err != nil {
			return err
		}
		ops = append(ops, resolvedOp{
			clean:    clean,
			fullPath: fullPath,
			content:  f.Content,
			del:      f.Delete,
		})
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	for _, op := range ops {
		if branch == p.liveBranch {
			if op.del {
				delete(p.liveSnapshot, op.clean)
			} else {
				p.liveSnapshot[op.clean] = append([]byte(nil), op.content...)
			}
			continue
		}

		if op.del {
			if err := os.Remove(op.fullPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(op.fullPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(op.fullPath, op.content, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (p *LocalFSProvider) CompareBranches(_ context.Context, base, head string) (*BranchDiff, error) {
	p.mu.RLock()
	defer p.mu.RUnlock()

	diskSnap, err := p.snapshotDiskLocked()
	if err != nil {
		return nil, err
	}

	baseMap := diskSnap
	if base == p.liveBranch {
		baseMap = p.liveSnapshot
	}
	headMap := diskSnap
	if head == p.liveBranch {
		headMap = p.liveSnapshot
	}

	seen := make(map[string]bool)
	var diffs []DiffFile

	for pathKey, hContent := range headMap {
		seen[pathKey] = true
		bContent, ok := baseMap[pathKey]
		if !ok {
			diffs = append(diffs, DiffFile{
				Path:   pathKey,
				Status: "added",
				Patch:  fmt.Sprintf("+++ %s (%d bytes)", pathKey, len(hContent)),
			})
		} else if string(bContent) != string(hContent) {
			diffs = append(diffs, DiffFile{
				Path:   pathKey,
				Status: "modified",
				Patch:  fmt.Sprintf("--- %s\n+++ %s (modified)", pathKey, pathKey),
			})
		}
	}
	for pathKey := range baseMap {
		if !seen[pathKey] {
			diffs = append(diffs, DiffFile{
				Path:   pathKey,
				Status: "removed",
				Patch:  fmt.Sprintf("--- %s (deleted)", pathKey),
			})
		}
	}

	sort.Slice(diffs, func(i, j int) bool { return diffs[i].Path < diffs[j].Path })
	ahead := 0
	if len(diffs) > 0 {
		ahead = 1
	}
	return &BranchDiff{
		BaseBranch: base,
		HeadBranch: head,
		AheadBy:    ahead,
		Files:      diffs,
	}, nil
}

func (p *LocalFSProvider) CreateAndMergePR(_ context.Context, _, _, title, _ string) (*PullRequest, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	snap, err := p.snapshotDiskLocked()
	if err != nil {
		return nil, err
	}
	p.liveSnapshot = snap

	return &PullRequest{
		Number: 1,
		URL:    "#merged-local-fs",
		Title:  title,
		State:  "closed",
		Merged: true,
	}, nil
}

func (p *LocalFSProvider) ListFileHistory(_ context.Context, _, _ string, _ int) ([]FileCommit, error) {
	return nil, ErrHistoryUnsupported
}

func (p *LocalFSProvider) GetFileAtRef(_ context.Context, _, _ string) (*FileContent, error) {
	return nil, ErrHistoryUnsupported
}
