package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"buddha-cms/internal/content"
	"buddha-cms/internal/media"
	"buddha-cms/internal/searchindex"
)

// searchRebuilder coalesces rapid CMS edits into a single debounced background
// Pagefind index rebuild for only the affected search scopes.
type searchRebuilder struct {
	outDir    string
	debounce  time.Duration
	rebuildFn func(ctx context.Context, scopeKeys []string) error

	mu      sync.Mutex
	pending map[string]bool
	timer   *time.Timer
	stopped bool

	// runMu serializes Pagefind Node.js runs so concurrent rebuilds never race on dist/pagefind/.
	runMu sync.Mutex
	wg    sync.WaitGroup
}

func newSearchRebuilder(outDir string, debounce time.Duration, rebuildFn func(ctx context.Context, scopeKeys []string) error) *searchRebuilder {
	if debounce <= 0 {
		debounce = 500 * time.Millisecond
	}
	return &searchRebuilder{
		outDir:    outDir,
		debounce:  debounce,
		rebuildFn: rebuildFn,
		pending:   make(map[string]bool),
	}
}

// Schedule marks one or more scope keys dirty and resets the debounce timer.
func (r *searchRebuilder) Schedule(keys ...string) {
	if r == nil || r.outDir == "" || r.rebuildFn == nil || len(keys) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	added := false
	for _, k := range keys {
		if clean := strings.TrimSpace(k); clean != "" {
			r.pending[clean] = true
			added = true
		}
	}
	if !added {
		return
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	r.timer = time.AfterFunc(r.debounce, r.flush)
}

func (r *searchRebuilder) flush() {
	r.mu.Lock()
	if r.stopped || len(r.pending) == 0 {
		r.mu.Unlock()
		return
	}
	keys := make([]string, 0, len(r.pending))
	for k := range r.pending {
		keys = append(keys, k)
	}
	r.pending = make(map[string]bool)
	r.timer = nil
	// Register with wg while holding r.mu so Shutdown sees this flush before wg.Wait().
	r.wg.Add(1)
	r.mu.Unlock()
	defer r.wg.Done()

	sort.Strings(keys)

	r.runMu.Lock()
	defer r.runMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := r.rebuildFn(ctx, keys); err != nil {
		log.Printf("draft pagefind sync warning (scopes=%v): %v", keys, err)
	}
}

// FlushNow runs an immediate serialized rebuild for the given keys.
func (r *searchRebuilder) FlushNow(ctx context.Context, keys ...string) error {
	if r == nil || r.outDir == "" || r.rebuildFn == nil {
		return nil
	}
	sort.Strings(keys)
	r.runMu.Lock()
	defer r.runMu.Unlock()
	return r.rebuildFn(ctx, keys)
}

// Stop cancels any pending debounced timer.
func (r *searchRebuilder) Stop() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.stopped = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.mu.Unlock()
}

// Shutdown stops scheduling new debounced rebuilds, waits for any in-flight flush
// to finish, and immediately flushes any pending scopes that were still waiting on
// the debounce timer before returning (bounded by ctx).
func (r *searchRebuilder) Shutdown(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	r.stopped = true
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	var pendingKeys []string
	if len(r.pending) > 0 {
		pendingKeys = make([]string, 0, len(r.pending))
		for k := range r.pending {
			pendingKeys = append(pendingKeys, k)
		}
		r.pending = make(map[string]bool)
	}
	r.mu.Unlock()

	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}

	if len(pendingKeys) > 0 {
		return r.FlushNow(ctx, pendingKeys...)
	}
	return nil
}

func langFromFrontmatter(fm map[string]any) string {
	if fm == nil {
		return ""
	}
	if raw, ok := fm["lang"]; ok {
		if s, ok := raw.(string); ok {
			return strings.ToLower(strings.TrimSpace(s))
		}
	}
	return ""
}

func inferLangFromSlug(slug string) string {
	idx := strings.LastIndex(slug, "-")
	if idx < 0 || idx >= len(slug)-1 {
		return ""
	}
	suffix := strings.ToLower(strings.TrimSpace(slug[idx+1:]))
	if len(suffix) == 2 && suffix[0] >= 'a' && suffix[0] <= 'z' && suffix[1] >= 'a' && suffix[1] <= 'z' {
		return suffix
	}
	return ""
}

// entitySearchScopes returns the minimal Pagefind scope keys affected by saving or deleting an entity,
// derived dynamically from the entity's schema configuration.
func entitySearchScopes(sc *content.Schema, slug, lang string) []string {
	if sc == nil {
		return nil
	}
	if sc.IsSingleton() {
		return []string{"global-*"}
	}
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == "" {
		lang = inferLangFromSlug(slug)
	}
	var scopes []string
	if sc.Search.ScopedIndex {
		if lang != "" {
			scopes = append(scopes, sc.Name+"-"+lang)
		} else {
			scopes = append(scopes, sc.Name+"-*")
		}
	}
	if !sc.Search.ExcludeFromGlobal {
		if lang != "" {
			scopes = append(scopes, "global-"+lang)
		} else {
			scopes = append(scopes, "global-*")
		}
	}
	return scopes
}

func (s *cmsServer) scheduleSearchRebuild(keys ...string) {
	if s.searchSync != nil {
		s.searchSync.Schedule(keys...)
	}
}

func (s *cmsServer) rebuildSearchScopes(ctx context.Context, keys []string) error {
	outDir := s.pagefindOutDir
	if outDir == "" {
		outDir = "./dist"
	}

	site, err := s.loadDraftSiteOnly(ctx)
	if err != nil {
		return err
	}
	schemas, err := s.loadDraftSchemas(ctx)
	if err != nil {
		return err
	}

	scopes := searchindex.ScopesForKeys(keys, schemas, site, outDir)
	if len(scopes) == 0 {
		return nil
	}

	searchBySchema := make(map[string]content.SchemaSearchConfig, len(schemas))
	for _, sc := range schemas {
		searchBySchema[sc.Name] = sc.Search
	}

	var mediaItems []media.MediaItem
	for _, sc := range scopes {
		if sc.Type == "media" {
			items, err := s.loadMediaManifest(ctx)
			if err != nil {
				log.Printf("draft pagefind sync: load media manifest warning: %v", err)
			} else {
				mediaItems = items
			}
			break
		}
	}

	if s.draftIndex != nil && isRemoteGitStore(s.store) {
		site = s.hydrateSiteBodiesForScopes(ctx, site, scopes)
	}

	rend := s.getRenderer()
	rend.SetSchemas(schemas)
	return searchindex.RunPagefind(scopes, site, mediaItems, searchBySchema, rend, outDir)
}

func (s *cmsServer) hydrateSiteBodiesForScopes(ctx context.Context, site *content.SiteData, scopes []searchindex.Scope) *content.SiteData {
	if site == nil || s.draftIndex == nil {
		return site
	}
	needKeys := make([][2]string, 0)
	seen := make(map[[2]string]struct{})
	for _, sc := range scopes {
		if sc.Type == "media" {
			continue
		}
		if sc.Type == "global" {
			for typ, list := range site.EntityLists {
				for _, e := range list {
					if e == nil || e.Lang != sc.Lang || e.Markdown != "" {
						continue
					}
					k := [2]string{typ, e.ID}
					if _, ok := seen[k]; !ok {
						seen[k] = struct{}{}
						needKeys = append(needKeys, k)
					}
				}
			}
			continue
		}
		for _, e := range site.EntityLists[sc.Type] {
			if e == nil || e.Lang != sc.Lang || e.Markdown != "" {
				continue
			}
			k := [2]string{sc.Type, e.ID}
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				needKeys = append(needKeys, k)
			}
		}
	}
	if len(needKeys) == 0 {
		return site
	}
	bodies, err := s.draftIndex.GetMarkdownBodies(ctx, needKeys)
	if err != nil || len(bodies) == 0 {
		return site
	}
	cp := *site
	cp.EntityLists = make(map[string][]*content.Entity, len(site.EntityLists))
	for typ, list := range site.EntityLists {
		var cloned []*content.Entity
		for i, e := range list {
			if e == nil {
				continue
			}
			if md, ok := bodies[[2]string{typ, e.ID}]; ok && md != "" {
				if cloned == nil {
					cloned = make([]*content.Entity, len(list))
					copy(cloned, list)
				}
				ec := *e
				ec.Markdown = md
				cloned[i] = &ec
			}
		}
		if cloned != nil {
			cp.EntityLists[typ] = cloned
		} else {
			cp.EntityLists[typ] = list
		}
	}
	return &cp
}

func (s *cmsServer) seedMissingPagefindIndexes() {
	if s.searchSync == nil {
		return
	}
	outDir := s.pagefindOutDir
	if outDir == "" {
		outDir = "./dist"
	}
	defaultIdx := filepath.Join(outDir, "pagefind", "pagefind.js")
	mediaIdx := filepath.Join(outDir, "pagefind", "media", "pagefind.js")
	_, errDefault := os.Stat(defaultIdx)
	_, errMedia := os.Stat(mediaIdx)
	if os.IsNotExist(errDefault) || os.IsNotExist(errMedia) {
		log.Printf("draft pagefind: initial index missing in %s; scheduling background build", filepath.Join(outDir, "pagefind"))
		s.scheduleSearchRebuild("*")
	}
}

func (s *cmsServer) handleAdminSearchRebuild(w http.ResponseWriter, r *http.Request) {
	rawScopes := strings.TrimSpace(r.URL.Query().Get("scopes"))
	var keys []string
	if rawScopes == "" {
		keys = []string{"*"}
	} else {
		for _, part := range strings.Split(rawScopes, ",") {
			if clean := strings.TrimSpace(part); clean != "" {
				keys = append(keys, clean)
			}
		}
	}
	if len(keys) == 0 {
		keys = []string{"*"}
	}

	if s.searchSync != nil {
		if err := s.searchSync.FlushNow(r.Context(), keys...); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	} else {
		if err := s.rebuildSearchScopes(r.Context(), keys); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"scopes": keys,
	})
}
