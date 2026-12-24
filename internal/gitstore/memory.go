package gitstore

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type memCommit struct {
	meta    FileCommit
	content []byte
}

// MemoryProvider is an in-memory Provider implementation for local Draft preview and testing.
// All mutations stay in memory without writing CMS state to local disk.
type MemoryProvider struct {
	mu       sync.RWMutex
	branches map[string]map[string][]byte
	history  map[string][]memCommit // key: branch + ":" + cleanPath (oldest -> newest)
	seq      int
}

// NewMemoryProvider creates an in-memory Provider seeded from seedDirs (e.g. "content", "schemas", "static")
// into both live and draft branches.
func NewMemoryProvider(seedDirs ...string) (*MemoryProvider, error) {
	live := make(map[string][]byte)
	draft := make(map[string][]byte)

	for _, dir := range seedDirs {
		info, err := os.Stat(dir)
		if os.IsNotExist(err) || (err == nil && !info.IsDir()) {
			continue
		}
		if err != nil {
			return nil, err
		}
		err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			repoPath := strings.TrimLeft(filepath.ToSlash(p), "./")
			live[repoPath] = append([]byte(nil), raw...)
			draft[repoPath] = append([]byte(nil), raw...)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	return &MemoryProvider{
		branches: map[string]map[string][]byte{
			"live":  live,
			"draft": draft,
		},
		history: make(map[string][]memCommit),
	}, nil
}

func (m *MemoryProvider) recordHistoryLocked(ctx context.Context, branch, cleanPath string, content []byte, message string) {
	if m.history == nil {
		m.history = make(map[string][]memCommit)
	}
	m.seq++
	sha := fmt.Sprintf("mem%04x%04x", m.seq, len(content)&0xffff)
	author := AuthorFromContext(ctx, "CMS Bot", "cms@example.com")
	if strings.TrimSpace(message) == "" {
		message = "update " + cleanPath
	}
	key := branch + ":" + cleanPath
	m.history[key] = append(m.history[key], memCommit{
		meta: FileCommit{
			SHA:     sha,
			Short:   shortSHA(sha),
			Message: firstLine(message),
			Author:  author.Name,
			Email:   author.Email,
			Date:    time.Now().UTC().Format(time.RFC3339),
		},
		content: append([]byte(nil), content...),
	})
}

func (m *MemoryProvider) branchMap(branch string) (map[string][]byte, error) {
	b, ok := m.branches[branch]
	if !ok {
		return nil, fmt.Errorf("gitstore/memory: unknown branch %q", branch)
	}
	return b, nil
}

func (m *MemoryProvider) GetFile(_ context.Context, branch, path string) (*FileContent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	b, err := m.branchMap(branch)
	if err != nil {
		return nil, err
	}
	clean := strings.TrimLeft(filepath.ToSlash(path), "/")
	raw, ok := b[clean]
	if !ok {
		return nil, ErrNotFound
	}
	return &FileContent{
		Path:    clean,
		Content: append([]byte(nil), raw...),
		SHA:     ContentSHA(raw),
	}, nil
}

func (m *MemoryProvider) ListFiles(_ context.Context, branch, dir string) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	b, err := m.branchMap(branch)
	if err != nil {
		return nil, err
	}
	prefix := strings.Trim(filepath.ToSlash(dir), "/") + "/"
	var files []string
	for p := range b {
		if strings.HasPrefix(p, prefix) {
			files = append(files, p)
		}
	}
	sort.Strings(files)
	return files, nil
}

func (m *MemoryProvider) SaveFile(ctx context.Context, branch, path string, content []byte, message string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	b, err := m.branchMap(branch)
	if err != nil {
		return err
	}
	clean := strings.TrimLeft(filepath.ToSlash(path), "/")
	cur, exists := b[clean]
	if expected, hasExpected := ExpectedSHAFromContext(ctx); hasExpected {
		if !exists || ContentSHA(cur) != expected {
			return ErrConflict
		}
	} else if CreateOnlyFromContext(ctx) {
		if exists {
			return ErrConflict
		}
	}
	b[clean] = append([]byte(nil), content...)
	m.recordHistoryLocked(ctx, branch, clean, content, message)
	return nil
}

func (m *MemoryProvider) CommitBatch(ctx context.Context, branch string, files []BatchFile, message string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	b, err := m.branchMap(branch)
	if err != nil {
		return err
	}
	for _, f := range files {
		clean := strings.TrimLeft(filepath.ToSlash(f.Path), "/")
		if f.Delete {
			delete(b, clean)
		} else {
			b[clean] = append([]byte(nil), f.Content...)
			m.recordHistoryLocked(ctx, branch, clean, f.Content, message)
		}
	}
	return nil
}

func (m *MemoryProvider) CompareBranches(_ context.Context, base, head string) (*BranchDiff, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	baseMap, err := m.branchMap(base)
	if err != nil {
		return nil, err
	}
	headMap, err := m.branchMap(head)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	var diffs []DiffFile

	for p, hContent := range headMap {
		seen[p] = true
		bContent, ok := baseMap[p]
		if !ok {
			diffs = append(diffs, DiffFile{Path: p, Status: "added", Patch: fmt.Sprintf("+++ %s (%d bytes)", p, len(hContent))})
		} else if string(bContent) != string(hContent) {
			diffs = append(diffs, DiffFile{Path: p, Status: "modified", Patch: fmt.Sprintf("--- %s\n+++ %s (modified)", p, p)})
		}
	}
	for p := range baseMap {
		if !seen[p] {
			diffs = append(diffs, DiffFile{Path: p, Status: "removed", Patch: fmt.Sprintf("--- %s (deleted)", p)})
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

func (m *MemoryProvider) CreateAndMergePR(_ context.Context, sourceBranch, targetBranch, title, _ string) (*PullRequest, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	src, err := m.branchMap(sourceBranch)
	if err != nil {
		return nil, err
	}
	dst := make(map[string][]byte, len(src))
	for k, v := range src {
		dst[k] = append([]byte(nil), v...)
	}
	m.branches[targetBranch] = dst

	return &PullRequest{
		Number: 1,
		URL:    "#merged-in-memory",
		Title:  title,
		State:  "closed",
		Merged: true,
	}, nil
}

func (m *MemoryProvider) ListFileHistory(_ context.Context, branch, path string, limit int) ([]FileCommit, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if _, err := m.branchMap(branch); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	clean := strings.TrimLeft(filepath.ToSlash(path), "/")
	entries := m.history[branch+":"+clean]
	out := make([]FileCommit, 0, len(entries))
	for i := len(entries) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, entries[i].meta)
	}
	return out, nil
}

func (m *MemoryProvider) GetFileAtRef(_ context.Context, ref, path string) (*FileContent, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	clean := strings.TrimLeft(filepath.ToSlash(path), "/")
	// First check if ref matches a recorded commit SHA across branches
	for key, entries := range m.history {
		if !strings.HasSuffix(key, ":"+clean) {
			continue
		}
		for _, e := range entries {
			if e.meta.SHA == ref || e.meta.Short == ref {
				return &FileContent{
					Path:    clean,
					Content: append([]byte(nil), e.content...),
					SHA:     e.meta.SHA,
				}, nil
			}
		}
	}
	// Fallback: ref may be a branch name (e.g. "draft" or "live")
	if b, ok := m.branches[ref]; ok {
		if raw, exists := b[clean]; exists {
			return &FileContent{
				Path:    clean,
				Content: append([]byte(nil), raw...),
				SHA:     ref,
			}, nil
		}
	}
	return nil, ErrNotFound
}
