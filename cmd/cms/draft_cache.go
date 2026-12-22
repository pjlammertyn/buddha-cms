package main

import (
	"context"
	"errors"
	"log"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
)

const draftFetchConcurrency = 10

// fetchFilesParallel downloads multiple files from a gitstore.Provider using a
// bounded worker pool. Paths present in optional are silently skipped when the
// provider returns gitstore.ErrNotFound.
func fetchFilesParallel(ctx context.Context, store gitstore.Provider, branch string, paths []string, optional map[string]bool) (map[string][]byte, error) {
	result := make(map[string][]byte, len(paths))
	if len(paths) == 0 {
		return result, nil
	}

	workers := draftFetchConcurrency
	if len(paths) < workers {
		workers = len(paths)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan string, len(paths))
	for _, p := range paths {
		jobs <- p
	}
	close(jobs)

	var (
		mu       sync.Mutex
		firstErr error
		wg       sync.WaitGroup
	)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range jobs {
				if ctx.Err() != nil {
					return
				}
				fc, err := store.GetFile(ctx, branch, p)
				if err != nil {
					if optional[p] && errors.Is(err, gitstore.ErrNotFound) {
						continue
					}
					mu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					mu.Unlock()
					return
				}
				mu.Lock()
				result[p] = fc.Content
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return result, nil
}

func cloneFilesMap(src map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func cleanSiteFileKey(repoPath string) string {
	clean := strings.TrimPrefix(path.Clean("/"+strings.ReplaceAll(strings.TrimSpace(repoPath), "\\", "/")), "/")
	if clean == "." {
		return ""
	}
	return clean
}

func siteFileKeyAlias(clean string) string {
	if clean == "" {
		return ""
	}
	if strings.HasPrefix(clean, "site/") {
		return strings.TrimPrefix(clean, "site/")
	}
	return "site/" + clean
}

// putSiteFile stores data under repoPath and removes any site/-prefixed or unprefixed
// alias key so SitePrefixProvider paths ("site/content/...") and schema paths ("content/...")
// never coexist as duplicate entries in the same file map.
func putSiteFile(files map[string][]byte, repoPath string, data []byte) {
	if files == nil {
		return
	}
	clean := cleanSiteFileKey(repoPath)
	if clean == "" {
		return
	}
	if alias := siteFileKeyAlias(clean); alias != "" {
		delete(files, alias)
	}
	files[clean] = data
}

// removeSiteFile removes repoPath and its site/-prefixed or unprefixed alias from files.
func removeSiteFile(files map[string][]byte, repoPath string) {
	if files == nil {
		return
	}
	clean := cleanSiteFileKey(repoPath)
	if clean == "" {
		return
	}
	delete(files, clean)
	if alias := siteFileKeyAlias(clean); alias != "" {
		delete(files, alias)
	}
}

func parseSchemasFromMap(schemaFiles map[string][]byte) ([]*content.Schema, error) {
	paths := make([]string, 0, len(schemaFiles))
	for p := range schemaFiles {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	schemas := make([]*content.Schema, 0, len(paths))
	for _, p := range paths {
		sc, err := content.ParseSchema(schemaFiles[p])
		if err != nil {
			return nil, err
		}
		schemas = append(schemas, sc)
	}
	schemas = content.EnsureBuiltInSchemas(schemas)
	return schemas, nil
}

func (s *cmsServer) fetchDraftSchemasUncached(ctx context.Context) ([]*content.Schema, map[string][]byte, error) {
	schemaDir := "site/schemas"
	paths, err := s.store.ListFiles(ctx, s.draftBranch, schemaDir)
	if (err != nil && errors.Is(err, gitstore.ErrNotFound)) || len(paths) == 0 {
		if legacyPaths, legacyErr := s.store.ListFiles(ctx, s.draftBranch, "schemas"); legacyErr == nil && len(legacyPaths) > 0 {
			schemaDir = "schemas"
			paths = legacyPaths
			err = nil
		}
	}
	if err != nil {
		return nil, nil, err
	}
	var yamlPaths []string
	for _, p := range paths {
		if path.Dir(p) != schemaDir {
			continue
		}
		if !strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".yml") {
			continue
		}
		yamlPaths = append(yamlPaths, p)
	}
	sort.Strings(yamlPaths)

	rawFiles, err := fetchFilesParallel(ctx, s.store, s.draftBranch, yamlPaths, nil)
	if err != nil {
		return nil, nil, err
	}
	schemas, err := parseSchemasFromMap(rawFiles)
	if err != nil {
		return nil, nil, err
	}
	return schemas, rawFiles, nil
}

func (s *cmsServer) fetchDraftSiteUncached(ctx context.Context) (*content.SiteData, map[string][]byte, []*content.Schema, map[string][]byte, error) {
	schemas, schemaFiles, err := s.fetchDraftSchemasUncached(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	// Collect unique content folders from schemas and list them in parallel.
	dirSet := make(map[string]struct{}, len(schemas))
	var dirs []string
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		dir := sc.CleanFolder()
		if dir == "" {
			continue
		}
		if _, seen := dirSet[dir]; !seen {
			dirSet[dir] = struct{}{}
			dirs = append(dirs, dir)
		}
	}

	var (
		listMu   sync.Mutex
		listErr  error
		listWg   sync.WaitGroup
		mdPaths  []string
		seenPath = make(map[string]struct{})
	)
	listCtx, listCancel := context.WithCancel(ctx)
	defer listCancel()

	sem := make(chan struct{}, draftFetchConcurrency)
	for _, dir := range dirs {
		dir := dir
		listWg.Add(1)
		go func() {
			defer listWg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if listCtx.Err() != nil {
				return
			}
			paths, err := s.store.ListFiles(listCtx, s.draftBranch, dir)
			if err != nil && !errors.Is(err, gitstore.ErrNotFound) {
				listMu.Lock()
				if listErr == nil {
					listErr = err
					listCancel()
				}
				listMu.Unlock()
				return
			}
			listMu.Lock()
			for _, p := range paths {
				if !strings.HasSuffix(p, ".md") {
					continue
				}
				if _, ok := seenPath[p]; !ok {
					seenPath[p] = struct{}{}
					mdPaths = append(mdPaths, p)
				}
			}
			listMu.Unlock()
		}()
	}
	listWg.Wait()
	if listErr != nil {
		return nil, nil, nil, nil, listErr
	}

	settingsPath := "site/content/settings.yaml"
	for _, sc := range schemas {
		if sc != nil && strings.HasPrefix(sc.CleanFolder(), "content") {
			settingsPath = "content/settings.yaml"
			break
		}
	}
	fetchPaths := append(mdPaths, settingsPath)
	optional := map[string]bool{settingsPath: true}
	files, err := fetchFilesParallel(ctx, s.store, s.draftBranch, fetchPaths, optional)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return site, files, schemas, schemaFiles, nil
}

// latestBranchSHA returns the HEAD commit SHA of branch via a single lightweight
// commit-list call, or "" if unavailable.
func latestBranchSHA(ctx context.Context, store gitstore.Provider, branch string) string {
	if store == nil {
		return ""
	}
	commits, err := store.ListFileHistory(ctx, branch, "", 1)
	if err != nil || len(commits) == 0 {
		return ""
	}
	return strings.TrimSpace(commits[0].SHA)
}

func (s *cmsServer) getLastSyncedSHA() string {
	s.draftCacheMu.RLock()
	defer s.draftCacheMu.RUnlock()
	return s.lastSyncedSHA
}

func (s *cmsServer) setLastSyncedSHA(sha string) {
	if sha == "" {
		return
	}
	s.draftCacheMu.Lock()
	s.lastSyncedSHA = sha
	s.draftCacheMu.Unlock()
}

// refreshDraftCache unconditionally reloads Draft schemas and content from Git in parallel
// and swaps the in-memory cache atomically.
func (s *cmsServer) refreshDraftCache(ctx context.Context) (*content.SiteData, map[string][]byte, []*content.Schema, error) {
	s.draftLoadMu.Lock()
	defer s.draftLoadMu.Unlock()
	return s.refreshDraftCacheLocked(ctx)
}

func (s *cmsServer) refreshDraftCacheLocked(ctx context.Context) (*content.SiteData, map[string][]byte, []*content.Schema, error) {
	start := time.Now()
	site, files, schemas, schemaFiles, err := s.fetchDraftSiteUncached(ctx)
	if err != nil {
		return nil, nil, nil, err
	}

	s.draftCacheMu.Lock()
	s.draftCacheSite = site
	s.draftCacheFiles = files
	s.draftCacheSchemas = schemas
	s.draftCacheSchemaFiles = schemaFiles
	s.draftCacheLoaded = true
	s.draftCacheMu.Unlock()

	if r := s.getRenderer(); r != nil {
		r.SetSchemas(schemas)
	}
	log.Printf("draft-cache: loaded %d schema(s) and %d content file(s) from %s in %s", len(schemas), len(files), s.draftBranch, time.Since(start).Round(time.Millisecond))
	return site, cloneFilesMap(files), schemas, nil
}

// warmDraftCache preloads the Draft site cache at container startup and records the initial HEAD SHA.
func (s *cmsServer) warmDraftCache(ctx context.Context) error {
	if !isRemoteGitStore(s.store) {
		return nil
	}
	headSHA := latestBranchSHA(ctx, s.store, s.draftBranch)
	if _, _, _, err := s.refreshDraftCache(ctx); err != nil {
		return err
	}
	if headSHA != "" {
		s.setLastSyncedSHA(headSHA)
	}
	return nil
}

// patchDraftCacheFile updates a single content/ or schemas/ file in the in-memory Draft cache
// and rebuilds SiteData locally without making any extra Git read requests.
func (s *cmsServer) patchDraftCacheFile(repoPath string, data []byte) {
	if !isRemoteGitStore(s.store) {
		return
	}
	clean := cleanSiteFileKey(repoPath)

	s.draftCacheMu.Lock()
	defer s.draftCacheMu.Unlock()
	if !s.draftCacheLoaded {
		return
	}

	dataCopy := append([]byte(nil), data...)
	switch {
	case (path.Dir(clean) == "site/schemas" || path.Dir(clean) == "schemas") && (strings.HasSuffix(clean, ".yaml") || strings.HasSuffix(clean, ".yml")):
		if s.draftCacheSchemaFiles == nil {
			s.draftCacheLoaded = false
			return
		}
		putSiteFile(s.draftCacheSchemaFiles, clean, dataCopy)
		schemas, err := parseSchemasFromMap(s.draftCacheSchemaFiles)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		site, err := content.LoadFromFilesWithSchemas(s.draftCacheFiles, schemas)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		s.draftCacheSchemas = schemas
		s.draftCacheSite = site
		if r := s.getRenderer(); r != nil {
			r.SetSchemas(schemas)
		}
	case clean == "site/content/settings.yaml" || clean == "content/settings.yaml" ||
		((strings.HasPrefix(clean, "site/content/") || strings.HasPrefix(clean, "content/")) && strings.HasSuffix(clean, ".md")):
		if s.draftCacheFiles == nil {
			s.draftCacheLoaded = false
			return
		}
		putSiteFile(s.draftCacheFiles, clean, dataCopy)
		site, err := content.LoadFromFilesWithSchemas(s.draftCacheFiles, s.draftCacheSchemas)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		s.draftCacheSite = site
	}
}

// deleteDraftCacheFile removes a deleted content/ or schemas/ file from the in-memory Draft cache
// and rebuilds SiteData locally without extra Git read requests.
func (s *cmsServer) deleteDraftCacheFile(repoPath string) {
	if !isRemoteGitStore(s.store) {
		return
	}
	clean := cleanSiteFileKey(repoPath)

	s.draftCacheMu.Lock()
	defer s.draftCacheMu.Unlock()
	if !s.draftCacheLoaded {
		return
	}

	switch {
	case (path.Dir(clean) == "site/schemas" || path.Dir(clean) == "schemas") && (strings.HasSuffix(clean, ".yaml") || strings.HasSuffix(clean, ".yml")):
		removeSiteFile(s.draftCacheSchemaFiles, clean)
		schemas, err := parseSchemasFromMap(s.draftCacheSchemaFiles)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		site, err := content.LoadFromFilesWithSchemas(s.draftCacheFiles, schemas)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		s.draftCacheSchemas = schemas
		s.draftCacheSite = site
		if r := s.getRenderer(); r != nil {
			r.SetSchemas(schemas)
		}
	case clean == "site/content/settings.yaml" || clean == "content/settings.yaml" ||
		((strings.HasPrefix(clean, "site/content/") || strings.HasPrefix(clean, "content/")) && strings.HasSuffix(clean, ".md")):
		removeSiteFile(s.draftCacheFiles, clean)
		site, err := content.LoadFromFilesWithSchemas(s.draftCacheFiles, s.draftCacheSchemas)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		s.draftCacheSite = site
	}
}

func (s *cmsServer) invalidateDraftCache() {
	s.draftCacheMu.Lock()
	s.draftCacheLoaded = false
	s.draftCacheMu.Unlock()
}
