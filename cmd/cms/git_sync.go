package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

var gitHydratedAssetDirs = []string{"site/templates", "site/styles", "site/components", "site/widgets", "site/static"}

// isRemoteGitStore reports whether p talks to a remote Git API (GitLab, GitHub, Forgejo)
// rather than reading/writing the local filesystem directly.
func isRemoteGitStore(p gitstore.Provider) bool {
	for p != nil {
		if unwrapper, ok := p.(interface{ Unwrap() gitstore.Provider }); ok {
			p = unwrapper.Unwrap()
			continue
		}
		break
	}
	if p == nil {
		return false
	}
	switch p.(type) {
	case *gitstore.LocalFSProvider, *gitstore.MemoryProvider:
		return false
	default:
		return true
	}
}

func hasSiteTypeScriptComponents(siteRoot string) bool {
	for _, sub := range []string{"components", "widgets"} {
		matches, err := filepath.Glob(filepath.Join(siteRoot, sub, "*", "*.ts"))
		if err == nil && len(matches) > 0 {
			return true
		}
	}
	return false
}

// siteRootFromTemplatesDir returns the site root (e.g. ./site) from templatesDir (e.g. ./site/templates).
func siteRootFromTemplatesDir(tmplDir string) string {
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	return filepath.Dir(filepath.Clean(tmplDir))
}

// repoRootFromTemplatesDir returns the repository root containing site/ and templates_admin/.
func repoRootFromTemplatesDir(tmplDir string) string {
	siteRoot := siteRootFromTemplatesDir(tmplDir)
	if filepath.Base(siteRoot) == "site" {
		return filepath.Dir(siteRoot)
	}
	return siteRoot
}

// resolveFrontendDir locates the built-in engine frontend root (containing templates_admin/
// and src/components/), supporting external SITE_DIR deployments and tests.
func resolveFrontendDir(repoRoot string) string {
	hasFrontendFiles := func(dir string) bool {
		if dir == "" {
			return false
		}
		if _, err := os.Stat(filepath.Join(dir, "src", "components")); err == nil {
			return true
		}
		if _, err := os.Stat(filepath.Join(dir, "templates_admin")); err == nil {
			return true
		}
		return false
	}
	if envDir := strings.TrimSpace(os.Getenv("FRONTEND_DIR")); envDir != "" && hasFrontendFiles(envDir) {
		return envDir
	}
	if cand := filepath.Join(repoRoot, "frontend"); hasFrontendFiles(cand) {
		return cand
	}
	if cwd, err := os.Getwd(); err == nil {
		dir := cwd
		for i := 0; i < 5; i++ {
			if cand := filepath.Join(dir, "frontend"); hasFrontendFiles(cand) {
				return cand
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	if exe, err := os.Executable(); err == nil {
		if cand := filepath.Join(filepath.Dir(exe), "frontend"); hasFrontendFiles(cand) {
			return cand
		}
	}
	return filepath.Join(repoRoot, "frontend")
}

// assetRootDir returns the repository root directory into which gitHydratedAssetDirs are hydrated.
func (s *cmsServer) assetRootDir() string {
	return repoRootFromTemplatesDir(s.templatesDir)
}

// hydrateAssetDirsFromGit syncs templates/, styles/, and static/ from the Draft Git branch
// into rootDir on disk, writing only new or modified files and removing files deleted in Git.
func hydrateAssetDirsFromGit(ctx context.Context, store gitstore.Provider, branch, rootDir string, dirs []string) (int, error) {
	if store == nil {
		return 0, nil
	}
	changed := 0
	for _, dir := range dirs {
		cleanDir := strings.Trim(path.Clean("/"+dir), "/")
		if cleanDir == "" || cleanDir == "." || strings.Contains(cleanDir, "..") {
			continue
		}
		files, err := store.ListFiles(ctx, branch, cleanDir)
		if err != nil {
			// A directory like static/ may not exist in every repo; skip if missing.
			if strings.Contains(strings.ToLower(err.Error()), "404") || strings.Contains(strings.ToLower(err.Error()), "not found") {
				continue
			}
			return changed, fmt.Errorf("list %s from %s: %w", cleanDir, branch, err)
		}

		expected := make(map[string]struct{}, len(files))
		toFetch := make([]string, 0, len(files))
		for _, repoPath := range files {
			cleanRepo := strings.TrimPrefix(path.Clean("/"+repoPath), "/")
			if cleanRepo == "" || strings.Contains(cleanRepo, "..") || !strings.HasPrefix(cleanRepo, cleanDir+"/") {
				continue
			}
			expected[cleanRepo] = struct{}{}
			toFetch = append(toFetch, cleanRepo)
		}

		fetched, err := fetchFilesParallel(ctx, store, branch, toFetch, nil)
		if err != nil {
			return changed, fmt.Errorf("fetch %s from %s: %w", cleanDir, branch, err)
		}
		for _, cleanRepo := range toFetch {
			data := fetched[cleanRepo]
			localPath := filepath.Join(rootDir, filepath.FromSlash(cleanRepo))
			if existing, err := os.ReadFile(localPath); err == nil && bytes.Equal(existing, data) {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
				return changed, fmt.Errorf("mkdir %s: %w", filepath.Dir(localPath), err)
			}
			if err := writeFileAtomic(localPath, data); err != nil {
				return changed, fmt.Errorf("write %s: %w", localPath, err)
			}
			changed++
		}

		// Remove local files that were deleted from Git on the Draft branch.
		localDir := filepath.Join(rootDir, filepath.FromSlash(cleanDir))
		if _, err := os.Stat(localDir); err == nil {
			_ = filepath.WalkDir(localDir, func(full string, d os.DirEntry, walkErr error) error {
				if walkErr != nil || d.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(rootDir, full)
				if err != nil {
					return nil
				}
				repoRel := filepath.ToSlash(rel)
				if _, ok := expected[repoRel]; !ok {
					if rmErr := os.Remove(full); rmErr == nil {
						changed++
					}
				}
				return nil
			})
		}
	}
	return changed, nil
}

func writeFileAtomic(dest string, data []byte) error {
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(dest, data, 0o644)
	}
	return nil
}

func isHydratedAssetPath(repoPath string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+repoPath), "/")
	for _, dir := range gitHydratedAssetDirs {
		if strings.HasPrefix(clean, dir+"/") {
			return true
		}
	}
	for _, legacy := range []string{"templates/", "styles/", "static/"} {
		if strings.HasPrefix(clean, legacy) {
			return true
		}
	}
	return false
}

// reloadRenderer rebuilds the Go template renderer from templatesDir and re-attaches
// the Vite asset manifest and active Draft schemas.
func (s *cmsServer) reloadRenderer(ctx context.Context) error {
	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	fresh, err := renderer.New(tmplDir)
	if err != nil {
		return err
	}
	if s.frontendDir != "" {
		_ = fresh.SetAssetManifest(s.frontendDir)
	}
	fresh.SetAIBotEnabled(s.aiBotEnabled)
	fresh.SetClientRouterEnabled(s.clientRouterEnabled)
	if s.store != nil {
		if schemas, scErr := s.loadDraftSchemas(ctx); scErr == nil {
			fresh.SetSchemas(schemas)
		}
	}
	s.syncRendererForms(ctx, fresh)
	siteRoot := siteRootFromTemplatesDir(tmplDir)
	frontendRoot := resolveFrontendDir(repoRootFromTemplatesDir(tmplDir))
	s.rendMu.Lock()
	s.rend = fresh
	s.rendModTime = maxMtimeInPaths(
		tmplDir,
		filepath.Join(frontendRoot, "templates_admin"),
		filepath.Join(siteRoot, "components"),
		filepath.Join(siteRoot, "widgets"),
		filepath.Join(siteRoot, "forms"),
		filepath.Join(siteRoot, "styles", "components"),
		filepath.Join(frontendRoot, "src", "components"),
		filepath.Join(s.frontendDir, ".vite", "manifest.json"),
	)
	s.rendMu.Unlock()
	return nil
}

// syncLocalAssetAndReload mirrors a just-saved site/templates/, site/styles/, site/components/,
// or static/ file into the local container working tree (for remote Git providers) and reloads
// the live renderer immediately so changes appear on the next Draft preview request.
func (s *cmsServer) syncLocalAssetAndReload(ctx context.Context, repoPath string, data []byte) {
	clean := strings.TrimPrefix(path.Clean("/"+repoPath), "/")
	if !isHydratedAssetPath(clean) || strings.Contains(clean, "..") {
		return
	}
	if isRemoteGitStore(s.store) {
		localPath := filepath.Join(s.assetRootDir(), filepath.FromSlash(clean))
		if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
			log.Printf("git-sync: mkdir %s failed: %v", filepath.Dir(localPath), err)
		} else if err := writeFileAtomic(localPath, data); err != nil {
			log.Printf("git-sync: write %s failed: %v", localPath, err)
		}
	}
	if strings.HasPrefix(clean, "site/templates/") ||
		strings.HasPrefix(clean, "site/components/") ||
		strings.HasPrefix(clean, "site/widgets/") ||
		strings.HasPrefix(clean, "site/forms/") ||
		strings.HasPrefix(clean, "templates/") ||
		strings.HasPrefix(clean, "styles/components/") {
		if err := s.reloadRenderer(ctx); err != nil {
			log.Printf("git-sync: reload renderer after %s failed: %v", clean, err)
		}
	}
}

// syncFromGit unconditionally re-hydrates templates/, styles/, and static/ from the Draft Git branch,
// refreshes the in-memory Draft site/schema cache, and reloads the live renderer if any assets changed.
func (s *cmsServer) syncFromGit(ctx context.Context) (int, error) {
	return s.syncFromGitInternal(ctx, true)
}

// syncFromGitIfChanged checks the Draft branch HEAD commit SHA first (1 lightweight API call)
// and skips downloading files if nothing has changed since the last sync.
func (s *cmsServer) syncFromGitIfChanged(ctx context.Context) (int, error) {
	return s.syncFromGitInternal(ctx, false)
}

func (s *cmsServer) syncFromGitInternal(ctx context.Context, force bool) (int, error) {
	if !isRemoteGitStore(s.store) {
		return 0, nil
	}
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	if force {
		if batcher := gitstore.FindBatchingProvider(s.store); batcher != nil {
			if err := batcher.FlushBranch(ctx, s.draftBranch); err != nil {
				return 0, fmt.Errorf("flush pending commits before sync: %w", err)
			}
		}
	}

	prevSHA := s.getLastSyncedSHA()
	headSHA := latestBranchSHA(ctx, s.store, s.draftBranch)
	if !force && headSHA != "" && headSHA == prevSHA {
		return 0, nil
	}
	s.invalidatePublishScheduleCache()

	if !force && prevSHA != "" && headSHA != "" && prevSHA != headSHA && s.isDraftCacheLoaded() {
		changed, ok, err := s.tryDiffSyncFromGit(ctx, prevSHA, headSHA)
		if ok && err == nil {
			if changed > 0 {
				if hasSiteTypeScriptComponents(siteRootFromTemplatesDir(s.templatesDir)) {
					s.triggerFrontendRebuild()
				}
				if err := s.reloadRenderer(ctx); err != nil {
					return changed, fmt.Errorf("reload renderer: %w", err)
				}
				log.Printf("git-sync: diff-synced %d updated asset file(s) from %s and reloaded renderer", changed, s.draftBranch)
			} else {
				s.syncRendererForms(ctx, s.getRenderer())
			}
			s.setLastSyncedSHA(headSHA)
			return changed, nil
		}
	}

	changed, err := hydrateAssetDirsFromGit(ctx, s.store, s.draftBranch, s.assetRootDir(), gitHydratedAssetDirs)
	if err != nil {
		return changed, err
	}
	if _, _, _, err := s.refreshDraftCache(ctx); err != nil {
		return changed, fmt.Errorf("refresh draft cache: %w", err)
	}
	if changed > 0 {
		if hasSiteTypeScriptComponents(siteRootFromTemplatesDir(s.templatesDir)) {
			s.triggerFrontendRebuild()
		}
		if err := s.reloadRenderer(ctx); err != nil {
			return changed, fmt.Errorf("reload renderer: %w", err)
		}
		log.Printf("git-sync: synced %d updated asset file(s) from %s and reloaded renderer", changed, s.draftBranch)
	} else {
		s.syncRendererForms(ctx, s.getRenderer())
	}
	if headSHA != "" {
		s.setLastSyncedSHA(headSHA)
	}
	return changed, nil
}

const maxDiffSyncFiles = 250

func (s *cmsServer) tryDiffSyncFromGit(ctx context.Context, prevSHA, headSHA string) (int, bool, error) {
	diff, err := s.store.CompareBranches(ctx, prevSHA, headSHA)
	if err != nil || diff == nil || len(diff.Files) == 0 || len(diff.Files) >= maxDiffSyncFiles {
		return 0, false, nil
	}

	var (
		contentToFetch  []string
		contentToDelete []string
		assetsToFetch   []string
		assetsToDelete  []string
		mediaChanged    bool
	)

	isMediaManifest := func(p string) bool {
		return strings.EqualFold(p, "site/content/media.yaml") || strings.EqualFold(p, "content/media.yaml")
	}
	classifyAddOrMod := func(p string) {
		if p == "" || strings.Contains(p, "..") {
			return
		}
		if isMediaManifest(p) {
			mediaChanged = true
		} else if isSettingsCachePath(p) || isMarkdownContentCachePath(p) {
			contentToFetch = append(contentToFetch, p)
		}
		if isHydratedAssetPath(p) {
			assetsToFetch = append(assetsToFetch, p)
		}
	}
	classifyDelete := func(p string) {
		if p == "" || strings.Contains(p, "..") {
			return
		}
		if isMediaManifest(p) {
			mediaChanged = true
		} else if isSettingsCachePath(p) || isMarkdownContentCachePath(p) {
			contentToDelete = append(contentToDelete, p)
		}
		if isHydratedAssetPath(p) {
			assetsToDelete = append(assetsToDelete, p)
		}
	}

	for _, f := range diff.Files {
		p := cleanSiteFileKey(f.Path)
		prevP := cleanSiteFileKey(f.PreviousPath)
		if isSchemaCachePath(p) || isSchemaCachePath(prevP) {
			return 0, false, nil
		}
		switch strings.ToLower(strings.TrimSpace(f.Status)) {
		case "added", "modified", "changed":
			classifyAddOrMod(p)
		case "removed", "deleted":
			classifyDelete(p)
		case "renamed":
			if prevP == "" {
				return 0, false, nil
			}
			classifyDelete(prevP)
			classifyAddOrMod(p)
		default:
			return 0, false, nil
		}
	}

	toFetch := make([]string, 0, len(contentToFetch)+len(assetsToFetch))
	seenFetch := make(map[string]struct{}, len(contentToFetch)+len(assetsToFetch))
	for _, p := range contentToFetch {
		if _, ok := seenFetch[p]; !ok {
			seenFetch[p] = struct{}{}
			toFetch = append(toFetch, p)
		}
	}
	for _, p := range assetsToFetch {
		if _, ok := seenFetch[p]; !ok {
			seenFetch[p] = struct{}{}
			toFetch = append(toFetch, p)
		}
	}

	fetched, err := fetchFilesParallel(ctx, s.store, s.draftBranch, toFetch, nil)
	if err != nil {
		return 0, false, nil
	}

	rootDir := s.assetRootDir()
	changed := 0
	for _, p := range assetsToDelete {
		localPath := filepath.Join(rootDir, filepath.FromSlash(p))
		if rmErr := os.Remove(localPath); rmErr == nil {
			changed++
		}
	}
	for _, p := range assetsToFetch {
		data := fetched[p]
		localPath := filepath.Join(rootDir, filepath.FromSlash(p))
		if existing, err := os.ReadFile(localPath); err == nil && bytes.Equal(existing, data) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
			return changed, false, err
		}
		if err := writeFileAtomic(localPath, data); err != nil {
			return changed, false, err
		}
		changed++
	}

	if mediaChanged {
		s.invalidateMediaCache()
	}

	if len(contentToFetch) > 0 || len(contentToDelete) > 0 {
		updatedContent := make(map[string][]byte, len(contentToFetch))
		for _, p := range contentToFetch {
			updatedContent[p] = fetched[p]
		}
		if !s.applyDraftCacheBatch(updatedContent, contentToDelete) {
			return changed, false, nil
		}
	}

	if s.collab != nil {
		schemas, _ := s.loadDraftSchemas(ctx)
		for _, p := range toFetch {
			if resKey := resourceKeyForRepoPath(schemas, p); resKey != "" {
				s.emitResourceUpdate(nil, resKey, s.resolveSavedSHA(ctx, p, fetched[p]), "git_sync", false)
			}
		}
		for _, p := range contentToDelete {
			if resKey := resourceKeyForRepoPath(schemas, p); resKey != "" {
				s.emitResourceUpdate(nil, resKey, "", "git_sync", true)
			}
		}
		for _, p := range assetsToDelete {
			if resKey := resourceKeyForRepoPath(schemas, p); resKey != "" {
				s.emitResourceUpdate(nil, resKey, "", "git_sync", true)
			}
		}
	}

	return changed, true, nil
}

// handleAdminSync handles POST /api/admin/sync to immediately pull external git push
// changes to templates/, styles/, and static/ from the Draft branch.
func (s *cmsServer) handleAdminSync(w http.ResponseWriter, r *http.Request) {
	changed, err := s.syncFromGit(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "updated": changed})
}

func gitSyncIntervalFromEnv() time.Duration {
	raw := strings.TrimSpace(os.Getenv("GIT_SYNC_INTERVAL_SEC"))
	if raw == "" {
		return 30 * time.Second
	}
	sec, err := strconv.Atoi(raw)
	if err != nil || sec <= 0 {
		return 0
	}
	return time.Duration(sec) * time.Second
}

func (s *cmsServer) startGitSyncLoop(ctx context.Context, interval time.Duration) {
	if !isRemoteGitStore(s.store) || interval <= 0 {
		return
	}
	s.startBackgroundTask(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				syncCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
				if _, err := s.syncFromGitIfChanged(syncCtx); err != nil {
					log.Printf("git-sync: background sync error: %v", err)
				}
				cancel()
			}
		}
	})
}
