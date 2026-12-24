package main

import (
	"context"
	"errors"
	"log"
	"path"
	"slices"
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
	idx := s.draftIndex
	s.draftCacheMu.Unlock()
	if idx != nil {
		_ = idx.SetLastSyncedSHA(context.Background(), sha)
	}
}

func stripNonComponentMarkdown(site *content.SiteData) {
	if site == nil {
		return
	}
	for _, list := range site.EntityLists {
		for _, e := range list {
			if e == nil || e.Markdown == "" {
				continue
			}
			if e.Type == "page" && strings.Contains(e.Markdown, ":::component:") {
				continue
			}
			e.Markdown = ""
		}
	}
}

func cloneEntityWithStrippedMarkdown(ent *content.Entity, sc *content.Schema) *content.Entity {
	if ent == nil || ent.Markdown == "" {
		return ent
	}
	if sc != nil && sc.Name == "page" && strings.Contains(ent.Markdown, ":::component:") {
		return ent
	}
	cp := *ent
	cp.Markdown = ""
	return &cp
}

// refreshDraftCache unconditionally reloads Draft schemas and content from Git in parallel
// and swaps the in-memory cache atomically.
func (s *cmsServer) refreshDraftCache(ctx context.Context) (*content.SiteData, map[string][]byte, []*content.Schema, error) {
	s.draftLoadMu.Lock()
	defer s.draftLoadMu.Unlock()
	return s.refreshDraftCacheLocked(ctx)
}

func (s *cmsServer) refreshDraftCacheSiteLocked(ctx context.Context) (*content.SiteData, []*content.Schema, error) {
	start := time.Now()
	site, files, schemas, schemaFiles, err := s.fetchDraftSiteUncached(ctx)
	if err != nil {
		return nil, nil, err
	}
	fileCount := len(files)

	if s.draftIndex != nil {
		if idxErr := s.draftIndex.Rebuild(ctx, site, files, schemaFiles, ""); idxErr != nil {
			log.Printf("draft-index: rebuild warning (falling back to in-memory cache): %v", idxErr)
		} else {
			stripNonComponentMarkdown(site)
			files = nil
		}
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
	log.Printf("draft-cache: loaded %d schema(s) and %d content file(s) from %s in %s (indexed=%v)", len(schemas), fileCount, s.draftBranch, time.Since(start).Round(time.Millisecond), s.draftIndex != nil && files == nil)
	return site, schemas, nil
}

func (s *cmsServer) refreshDraftCacheLocked(ctx context.Context) (*content.SiteData, map[string][]byte, []*content.Schema, error) {
	site, schemas, err := s.refreshDraftCacheSiteLocked(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	s.draftCacheMu.RLock()
	cachedFiles := s.draftCacheFiles
	idx := s.draftIndex
	s.draftCacheMu.RUnlock()
	if cachedFiles != nil {
		return site, cloneFilesMap(cachedFiles), schemas, nil
	}
	if idx != nil {
		files, err := idx.LoadAllRawFiles(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		return site, files, schemas, nil
	}
	return site, map[string][]byte{}, schemas, nil
}

// warmDraftCache preloads the Draft site cache at container startup and records the initial HEAD SHA.
// When a populated SQLite draft index exists, it resumes from disk without a full Git crawl and
// runs diff-based sync if the remote HEAD SHA has moved.
func (s *cmsServer) warmDraftCache(ctx context.Context) error {
	if !isRemoteGitStore(s.store) {
		return nil
	}
	headSHA := latestBranchSHA(ctx, s.store, s.draftBranch)

	if s.draftIndex != nil {
		storedSHA := s.draftIndex.GetLastSyncedSHA(ctx)
		if storedSHA != "" && s.draftIndex.HasData(ctx) {
			site, schemas, schemaFiles, err := s.draftIndex.LoadSiteDataMetadata(ctx)
			if err == nil && site != nil {
				s.draftCacheMu.Lock()
				s.draftCacheSite = site
				s.draftCacheFiles = nil
				s.draftCacheSchemas = schemas
				s.draftCacheSchemaFiles = schemaFiles
				s.draftCacheLoaded = true
				s.lastSyncedSHA = storedSHA
				s.draftCacheMu.Unlock()
				if r := s.getRenderer(); r != nil {
					r.SetSchemas(schemas)
				}
				if headSHA != "" && headSHA != storedSHA {
					if _, err := s.syncFromGitIfChanged(ctx); err != nil {
						log.Printf("draft-index: resume diff-sync warning: %v", err)
					}
				}
				return nil
			}
			log.Printf("draft-index: resume from SQLite failed (falling back to full load): %v", err)
		}
	}

	if _, _, _, err := s.refreshDraftCache(ctx); err != nil {
		return err
	}
	if headSHA != "" {
		s.setLastSyncedSHA(headSHA)
	}
	return nil
}

func (s *cmsServer) isDraftCacheLoaded() bool {
	s.draftCacheMu.RLock()
	loaded := s.draftCacheLoaded
	s.draftCacheMu.RUnlock()
	return loaded
}

func isSchemaCachePath(clean string) bool {
	dir := path.Dir(clean)
	return (dir == "site/schemas" || dir == "schemas") && (strings.HasSuffix(clean, ".yaml") || strings.HasSuffix(clean, ".yml"))
}

func isSettingsCachePath(clean string) bool {
	return clean == "site/content/settings.yaml" || clean == "content/settings.yaml"
}

func isMarkdownContentCachePath(clean string) bool {
	return (strings.HasPrefix(clean, "site/content/") || strings.HasPrefix(clean, "content/")) && strings.HasSuffix(clean, ".md")
}

// patchDraftCacheFile updates a single content/ or schemas/ file in the in-memory Draft cache.
// Markdown entities and non-language settings updates patch SiteData incrementally in O(deg)
// without re-parsing the entire site or making extra Git read requests.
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

	useIndex := s.draftIndex != nil && s.draftCacheFiles == nil
	rawFilesForRebuild := func() (map[string][]byte, bool) {
		if s.draftCacheFiles != nil {
			return s.draftCacheFiles, true
		}
		if s.draftIndex == nil {
			return nil, false
		}
		files, err := s.draftIndex.LoadAllRawFiles(context.Background())
		if err != nil {
			return nil, false
		}
		return files, true
	}

	dataCopy := append([]byte(nil), data...)
	switch {
	case isSchemaCachePath(clean):
		if s.draftCacheSchemaFiles == nil {
			s.draftCacheLoaded = false
			return
		}
		rawFiles, ok := rawFilesForRebuild()
		if !ok {
			s.draftCacheLoaded = false
			return
		}
		putSiteFile(s.draftCacheSchemaFiles, clean, dataCopy)
		schemas, err := parseSchemasFromMap(s.draftCacheSchemaFiles)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		site, err := content.LoadFromFilesWithSchemas(rawFiles, schemas)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		if useIndex {
			if err := s.draftIndex.Rebuild(context.Background(), site, rawFiles, s.draftCacheSchemaFiles, s.lastSyncedSHA); err != nil {
				s.draftCacheLoaded = false
				return
			}
			stripNonComponentMarkdown(site)
		}
		s.draftCacheSchemas = schemas
		s.draftCacheSite = site
		if r := s.getRenderer(); r != nil {
			r.SetSchemas(schemas)
		}
	case isSettingsCachePath(clean):
		parsed, err := content.ParseSiteSettings(clean, dataCopy)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		if !useIndex {
			if s.draftCacheFiles == nil {
				s.draftCacheLoaded = false
				return
			}
			putSiteFile(s.draftCacheFiles, clean, dataCopy)
		}
		if s.draftCacheSite != nil &&
			s.draftCacheSite.Settings.DefaultLanguage == parsed.DefaultLanguage &&
			slices.Equal(s.draftCacheSite.Settings.Languages, parsed.Languages) {
			if useIndex {
				if err := s.draftIndex.UpsertSettings(context.Background(), clean, dataCopy, parsed); err != nil {
					s.draftCacheLoaded = false
					return
				}
			}
			s.draftCacheSite = s.draftCacheSite.WithUpdatedSettings(parsed)
			return
		}
		rawFiles, ok := rawFilesForRebuild()
		if !ok {
			s.draftCacheLoaded = false
			return
		}
		putSiteFile(rawFiles, clean, dataCopy)
		site, err := content.LoadFromFilesWithSchemas(rawFiles, s.draftCacheSchemas)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		if useIndex {
			if err := s.draftIndex.Rebuild(context.Background(), site, rawFiles, s.draftCacheSchemaFiles, s.lastSyncedSHA); err != nil {
				s.draftCacheLoaded = false
				return
			}
			stripNonComponentMarkdown(site)
		}
		s.draftCacheSite = site
	case isMarkdownContentCachePath(clean):
		if !useIndex {
			if s.draftCacheFiles == nil {
				s.draftCacheLoaded = false
				return
			}
			putSiteFile(s.draftCacheFiles, clean, dataCopy)
		}
		if s.draftCacheSite == nil {
			s.draftCacheLoaded = false
			return
		}
		sc := s.draftCacheSite.SchemasByFolder[path.Dir(clean)]
		if sc == nil || sc.IsSingleton() {
			return
		}
		ent, err := s.draftCacheSite.ValidateEntityUpsert(clean, dataCopy, sc)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		if useIndex {
			if err := s.draftIndex.UpsertEntity(context.Background(), ent, dataCopy, sc, s.draftCacheSchemas); err != nil {
				s.draftCacheLoaded = false
				return
			}
			ent = cloneEntityWithStrippedMarkdown(ent, sc)
		}
		nextSite, err := s.draftCacheSite.WithUpsertedEntity(ent, sc)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		s.draftCacheSite = nextSite
	}
}

// deleteDraftCacheFile removes a deleted content/ or schemas/ file from the in-memory Draft cache
// incrementally for Markdown entities (zero extra Git read requests).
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

	useIndex := s.draftIndex != nil && s.draftCacheFiles == nil
	rawFilesForRebuild := func() (map[string][]byte, bool) {
		if s.draftCacheFiles != nil {
			return s.draftCacheFiles, true
		}
		if s.draftIndex == nil {
			return nil, false
		}
		files, err := s.draftIndex.LoadAllRawFiles(context.Background())
		if err != nil {
			return nil, false
		}
		return files, true
	}

	switch {
	case isSchemaCachePath(clean):
		rawFiles, ok := rawFilesForRebuild()
		if !ok {
			s.draftCacheLoaded = false
			return
		}
		removeSiteFile(s.draftCacheSchemaFiles, clean)
		schemas, err := parseSchemasFromMap(s.draftCacheSchemaFiles)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		site, err := content.LoadFromFilesWithSchemas(rawFiles, schemas)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		if useIndex {
			if err := s.draftIndex.Rebuild(context.Background(), site, rawFiles, s.draftCacheSchemaFiles, s.lastSyncedSHA); err != nil {
				s.draftCacheLoaded = false
				return
			}
			stripNonComponentMarkdown(site)
		}
		s.draftCacheSchemas = schemas
		s.draftCacheSite = site
		if r := s.getRenderer(); r != nil {
			r.SetSchemas(schemas)
		}
	case isSettingsCachePath(clean):
		rawFiles, ok := rawFilesForRebuild()
		if !ok {
			s.draftCacheLoaded = false
			return
		}
		removeSiteFile(rawFiles, clean)
		site, err := content.LoadFromFilesWithSchemas(rawFiles, s.draftCacheSchemas)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		if useIndex {
			if err := s.draftIndex.Rebuild(context.Background(), site, rawFiles, s.draftCacheSchemaFiles, s.lastSyncedSHA); err != nil {
				s.draftCacheLoaded = false
				return
			}
			stripNonComponentMarkdown(site)
		}
		s.draftCacheSite = site
	case isMarkdownContentCachePath(clean):
		if !useIndex {
			removeSiteFile(s.draftCacheFiles, clean)
		}
		if s.draftCacheSite == nil {
			s.draftCacheLoaded = false
			return
		}
		nextSite, deleted, err := s.draftCacheSite.WithDeletedEntity(clean)
		if err != nil {
			s.draftCacheLoaded = false
			return
		}
		if useIndex {
			if _, idxErr := s.draftIndex.DeleteEntity(context.Background(), clean, s.draftCacheSchemas); idxErr != nil {
				s.draftCacheLoaded = false
				return
			}
		}
		if deleted {
			s.draftCacheSite = nextSite
		}
	}
}

// applyDraftCacheBatch applies a multi-file content diff atomically under draftCacheMu
// with zero extra Git reads. It tries incremental CoW updates first and falls back to
// a local LoadFromFilesWithSchemas rebuild if ordering/language changes require it.
func (s *cmsServer) applyDraftCacheBatch(updated map[string][]byte, deleted []string) bool {
	if !isRemoteGitStore(s.store) {
		return false
	}
	s.draftCacheMu.Lock()
	defer s.draftCacheMu.Unlock()
	if !s.draftCacheLoaded {
		return false
	}
	useIndex := s.draftIndex != nil && s.draftCacheFiles == nil
	if !useIndex && s.draftCacheFiles == nil {
		return false
	}

	if !useIndex {
		for p, data := range updated {
			clean := cleanSiteFileKey(p)
			if isSettingsCachePath(clean) || isMarkdownContentCachePath(clean) {
				putSiteFile(s.draftCacheFiles, clean, append([]byte(nil), data...))
			}
		}
		for _, p := range deleted {
			clean := cleanSiteFileKey(p)
			if isSettingsCachePath(clean) || isMarkdownContentCachePath(clean) {
				removeSiteFile(s.draftCacheFiles, clean)
			}
		}
	}

	site := s.draftCacheSite
	incrementalOK := site != nil
	type pendingIndexOp struct {
		isSettings bool
		isDelete   bool
		cleanPath  string
		data       []byte
		ent        *content.Entity
		sc         *content.Schema
		settings   content.SiteSettings
	}
	var idxOps []pendingIndexOp

	if incrementalOK {
		updatedPaths := make([]string, 0, len(updated))
		for p := range updated {
			updatedPaths = append(updatedPaths, p)
		}
		sort.Strings(updatedPaths)
		for _, p := range updatedPaths {
			clean := cleanSiteFileKey(p)
			data := updated[p]
			switch {
			case isSettingsCachePath(clean):
				parsed, err := content.ParseSiteSettings(clean, data)
				if err != nil || site.Settings.DefaultLanguage != parsed.DefaultLanguage || !slices.Equal(site.Settings.Languages, parsed.Languages) {
					incrementalOK = false
					break
				}
				site = site.WithUpdatedSettings(parsed)
				if useIndex {
					idxOps = append(idxOps, pendingIndexOp{isSettings: true, cleanPath: clean, data: append([]byte(nil), data...), settings: parsed})
				}
			case isMarkdownContentCachePath(clean):
				sc := site.SchemasByFolder[path.Dir(clean)]
				if sc == nil || sc.IsSingleton() {
					continue
				}
				ent, err := site.ValidateEntityUpsert(clean, data, sc)
				if err != nil {
					incrementalOK = false
					break
				}
				memEnt := ent
				if useIndex {
					idxOps = append(idxOps, pendingIndexOp{cleanPath: clean, data: append([]byte(nil), data...), ent: ent, sc: sc})
					memEnt = cloneEntityWithStrippedMarkdown(ent, sc)
				}
				nextSite, err := site.WithUpsertedEntity(memEnt, sc)
				if err != nil {
					incrementalOK = false
					break
				}
				site = nextSite
			}
			if !incrementalOK {
				break
			}
		}
	}
	if incrementalOK {
		for _, p := range deleted {
			clean := cleanSiteFileKey(p)
			if isSettingsCachePath(clean) {
				incrementalOK = false
				break
			}
			if isMarkdownContentCachePath(clean) {
				nextSite, isDeleted, err := site.WithDeletedEntity(clean)
				if err != nil {
					incrementalOK = false
					break
				}
				if useIndex {
					idxOps = append(idxOps, pendingIndexOp{isDelete: true, cleanPath: clean})
				}
				if isDeleted {
					site = nextSite
				}
			}
		}
	}

	if incrementalOK {
		if useIndex {
			ctx := context.Background()
			for _, op := range idxOps {
				var opErr error
				switch {
				case op.isSettings:
					opErr = s.draftIndex.UpsertSettings(ctx, op.cleanPath, op.data, op.settings)
				case op.isDelete:
					_, opErr = s.draftIndex.DeleteEntity(ctx, op.cleanPath, s.draftCacheSchemas)
				default:
					opErr = s.draftIndex.UpsertEntity(ctx, op.ent, op.data, op.sc, s.draftCacheSchemas)
				}
				if opErr != nil {
					incrementalOK = false
					break
				}
			}
		}
		if incrementalOK {
			s.draftCacheSite = site
			return true
		}
	}

	var rawFiles map[string][]byte
	if useIndex {
		loaded, err := s.draftIndex.LoadAllRawFiles(context.Background())
		if err != nil {
			s.draftCacheLoaded = false
			return false
		}
		rawFiles = loaded
		for p, data := range updated {
			clean := cleanSiteFileKey(p)
			if isSettingsCachePath(clean) || isMarkdownContentCachePath(clean) {
				putSiteFile(rawFiles, clean, append([]byte(nil), data...))
			}
		}
		for _, p := range deleted {
			clean := cleanSiteFileKey(p)
			if isSettingsCachePath(clean) || isMarkdownContentCachePath(clean) {
				removeSiteFile(rawFiles, clean)
			}
		}
	} else {
		rawFiles = s.draftCacheFiles
	}

	rebuilt, err := content.LoadFromFilesWithSchemas(rawFiles, s.draftCacheSchemas)
	if err != nil {
		s.draftCacheLoaded = false
		return false
	}
	if useIndex {
		if err := s.draftIndex.Rebuild(context.Background(), rebuilt, rawFiles, s.draftCacheSchemaFiles, s.lastSyncedSHA); err != nil {
			s.draftCacheLoaded = false
			return false
		}
		stripNonComponentMarkdown(rebuilt)
	}
	s.draftCacheSite = rebuilt
	return true
}

func (s *cmsServer) invalidateDraftCache() {
	s.draftCacheMu.Lock()
	s.draftCacheLoaded = false
	idx := s.draftIndex
	s.draftCacheMu.Unlock()
	if idx != nil {
		_ = idx.ClearLastSyncedSHA(context.Background())
	}
}
