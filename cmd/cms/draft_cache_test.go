package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"buddha-cms/internal/content"
	"buddha-cms/internal/draftindex"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

// countingRemoteProvider wraps a MemoryProvider as a distinct type so
// isRemoteGitStore treats it like a remote Git provider (GitLab/GitHub/Forgejo)
// while counting API calls and simulating a branch HEAD SHA.
type countingRemoteProvider struct {
	inner     *gitstore.MemoryProvider
	getCalls  atomic.Int64
	listCalls atomic.Int64

	shaMu   sync.RWMutex
	headSHA string
}

func (c *countingRemoteProvider) GetFile(ctx context.Context, branch, path string) (*gitstore.FileContent, error) {
	c.getCalls.Add(1)
	return c.inner.GetFile(ctx, branch, path)
}

func (c *countingRemoteProvider) ListFiles(ctx context.Context, branch, dir string) ([]string, error) {
	c.listCalls.Add(1)
	return c.inner.ListFiles(ctx, branch, dir)
}

func (c *countingRemoteProvider) SaveFile(ctx context.Context, branch, path string, content []byte, message string) error {
	return c.inner.SaveFile(ctx, branch, path, content, message)
}

func (c *countingRemoteProvider) CommitBatch(ctx context.Context, branch string, files []gitstore.BatchFile, message string) error {
	return c.inner.CommitBatch(ctx, branch, files, message)
}

func (c *countingRemoteProvider) CompareBranches(ctx context.Context, base, head string) (*gitstore.BranchDiff, error) {
	return c.inner.CompareBranches(ctx, base, head)
}

func (c *countingRemoteProvider) CreateAndMergePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (*gitstore.PullRequest, error) {
	return c.inner.CreateAndMergePR(ctx, sourceBranch, targetBranch, title, body)
}

func (c *countingRemoteProvider) ListFileHistory(ctx context.Context, branch, path string, limit int) ([]gitstore.FileCommit, error) {
	c.shaMu.RLock()
	sha := c.headSHA
	c.shaMu.RUnlock()
	if sha == "" {
		return nil, nil
	}
	return []gitstore.FileCommit{{SHA: sha, Short: sha}}, nil
}

func (c *countingRemoteProvider) GetFileAtRef(ctx context.Context, ref, path string) (*gitstore.FileContent, error) {
	return c.inner.GetFileAtRef(ctx, ref, path)
}

func (c *countingRemoteProvider) setHeadSHA(sha string) {
	c.shaMu.Lock()
	c.headSHA = sha
	c.shaMu.Unlock()
}

func newSeededRemoteProvider(t *testing.T) *countingRemoteProvider {
	t.Helper()
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(ctx, "draft", "site/schemas/page.yaml", []byte("name: page\nlabel: Page\nfolder: site/content/pages\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "site/content/pages/home.md", []byte("---\ntitle: Home v1\n---\n\nHello.\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "site/content/pages/about.md", []byte("---\ntitle: About v1\n---\n\nAbout.\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "site/templates/layout.html", []byte("<html>{{.Body}}</html>"), "seed")
	return &countingRemoteProvider{inner: mem, headSHA: "sha-1"}
}

func TestDraftCacheHitsAndCoalescing(t *testing.T) {
	ctx := context.Background()
	remote := newSeededRemoteProvider(t)
	srv := &cmsServer{
		store:       remote,
		draftBranch: "draft",
	}

	// Concurrent cold loads should coalesce into a single Git crawl.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			site, _, err := srv.loadDraftSite(ctx)
			if err != nil {
				errs <- err
				return
			}
			if len(site.Entities["page"]) != 2 {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent loadDraftSite failed: %v", err)
		}
	}

	getsAfterCold := remote.getCalls.Load()
	listsAfterCold := remote.listCalls.Load()
	if getsAfterCold == 0 || listsAfterCold == 0 {
		t.Fatalf("expected initial cold load to hit store, got gets=%d lists=%d", getsAfterCold, listsAfterCold)
	}
	// 1 schema + 2 md + 1 optional settings.yaml = 4 GetFile calls; 1 schemas + 1 content/pages = 2 ListFiles calls.
	if getsAfterCold != 4 || listsAfterCold != 2 {
		t.Fatalf("expected coalesced single crawl (gets=4, lists=2), got gets=%d lists=%d", getsAfterCold, listsAfterCold)
	}

	// Subsequent reads must be served entirely from memory (0 extra Git calls).
	for i := 0; i < 5; i++ {
		if _, _, err := srv.loadDraftSite(ctx); err != nil {
			t.Fatalf("cached loadDraftSite: %v", err)
		}
		if _, err := srv.loadDraftSchemas(ctx); err != nil {
			t.Fatalf("cached loadDraftSchemas: %v", err)
		}
	}
	if remote.getCalls.Load() != getsAfterCold || remote.listCalls.Load() != listsAfterCold {
		t.Fatalf("expected 0 extra Git calls on cache hits, got gets=%d (was %d), lists=%d (was %d)",
			remote.getCalls.Load(), getsAfterCold, remote.listCalls.Load(), listsAfterCold)
	}
}

func TestDraftCachePatchAndDeleteZeroExtraReads(t *testing.T) {
	ctx := context.Background()
	remote := newSeededRemoteProvider(t)
	srv := &cmsServer{
		store:       remote,
		draftBranch: "draft",
	}

	if err := srv.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache: %v", err)
	}
	getsBefore := remote.getCalls.Load()

	// Patch an existing file in memory without hitting Git.
	srv.patchDraftCacheFile("site/content/pages/home.md", []byte("---\ntitle: Home v2\n---\n\nUpdated.\n"))
	site, _, err := srv.loadDraftSite(ctx)
	if err != nil {
		t.Fatalf("loadDraftSite after patch: %v", err)
	}
	foundUpdated := false
	for _, e := range site.Entities["page"] {
		if e.Title == "Home v2" {
			foundUpdated = true
		}
	}
	if !foundUpdated {
		t.Fatalf("expected patched title 'Home v2' in cached SiteData")
	}

	// Delete a file in memory without hitting Git.
	srv.deleteDraftCacheFile("site/content/pages/about.md")
	site, _, err = srv.loadDraftSite(ctx)
	if err != nil {
		t.Fatalf("loadDraftSite after delete: %v", err)
	}
	if len(site.Entities["page"]) != 1 {
		t.Fatalf("expected 1 entity after delete, got %d", len(site.Entities["page"]))
	}

	if remote.getCalls.Load() != getsBefore {
		t.Fatalf("expected 0 extra GetFile calls after patch/delete, got %d extra", remote.getCalls.Load()-getsBefore)
	}
}

func TestSyncFromGitIfChangedRespectsHeadSHA(t *testing.T) {
	ctx := context.Background()
	remote := newSeededRemoteProvider(t)
	root := t.TempDir()
	srv := &cmsServer{
		store:        remote,
		draftBranch:  "draft",
		templatesDir: root + "/site/templates",
	}

	if err := srv.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache: %v", err)
	}
	getsAfterWarm := remote.getCalls.Load()
	listsAfterWarm := remote.listCalls.Load()

	// Same HEAD SHA ("sha-1") -> syncFromGitIfChanged should skip all file fetches.
	if _, err := srv.syncFromGitIfChanged(ctx); err != nil {
		t.Fatalf("syncFromGitIfChanged (unchanged): %v", err)
	}
	if remote.getCalls.Load() != getsAfterWarm || remote.listCalls.Load() != listsAfterWarm {
		t.Fatalf("expected 0 file fetches when HEAD SHA unchanged, got gets=%d (was %d), lists=%d (was %d)",
			remote.getCalls.Load(), getsAfterWarm, remote.listCalls.Load(), listsAfterWarm)
	}

	// Simulate an external git push updating content and advancing HEAD SHA.
	_ = remote.inner.SaveFile(ctx, "draft", "site/content/pages/home.md", []byte("---\ntitle: External Push\n---\n\nFrom git.\n"), "external push")
	remote.setHeadSHA("sha-2")

	if _, err := srv.syncFromGitIfChanged(ctx); err != nil {
		t.Fatalf("syncFromGitIfChanged (changed): %v", err)
	}
	site, _, err := srv.loadDraftSite(ctx)
	if err != nil {
		t.Fatalf("loadDraftSite after external sync: %v", err)
	}
	found := false
	for _, e := range site.Entities["page"] {
		if e.Title == "External Push" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected external push content 'External Push' after syncFromGitIfChanged")
	}
}

func TestSitePrefixProviderSavePreviewDeleteNoDuplicateRoute(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(ctx, "draft", "schemas/page.yaml", []byte("name: page\nlabel: Page\nfolder: content/pages\nfields:\n  - name: title\n    label: Title\n    type: text\n  - name: route\n    label: Route\n    type: text\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "content/pages/home-nl.md", []byte("---\ntitle: Home\nroute: \"/\"\n---\n\nHello.\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "content/pages/about-nl.md", []byte("---\ntitle: About\nroute: \"/about/\"\n---\n\nAbout.\n"), "seed")
	remote := &countingRemoteProvider{inner: mem, headSHA: "sha-1"}
	prefixed := gitstore.NewSitePrefixProvider(remote, "")

	srv := &cmsServer{
		store:       prefixed,
		draftBranch: "draft",
	}

	if err := srv.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache: %v", err)
	}
	schemas, err := srv.loadDraftSchemas(ctx)
	if err != nil {
		t.Fatalf("loadDraftSchemas: %v", err)
	}
	_, files, err := srv.loadDraftSite(ctx)
	if err != nil {
		t.Fatalf("loadDraftSite: %v", err)
	}
	if _, ok := files["site/content/pages/home-nl.md"]; !ok {
		t.Fatalf("expected SitePrefixProvider key site/content/pages/home-nl.md in draft cache files")
	}

	// Simulate handleSaveEntity / handlePreviewEntity writing schema-folder path ("content/pages/home-nl.md").
	updated := []byte("---\ntitle: Home Updated\nroute: \"/\"\n---\n\nUpdated.\n")
	putSiteFile(files, "content/pages/home-nl.md", updated)
	if _, ok := files["site/content/pages/home-nl.md"]; ok {
		t.Fatalf("expected alias key site/content/pages/home-nl.md to be removed by putSiteFile")
	}
	if _, err := content.LoadFromFilesWithSchemas(files, schemas); err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed after putSiteFile: %v", err)
	}

	getsBefore := remote.getCalls.Load()
	srv.patchDraftCacheFile("content/pages/home-nl.md", updated)
	site, _, err := srv.loadDraftSite(ctx)
	if err != nil {
		t.Fatalf("loadDraftSite after patch: %v", err)
	}
	ent := site.Entities["page"]["home-nl"]
	if ent == nil || ent.Title != "Home Updated" {
		t.Fatalf("expected patched home-nl title 'Home Updated', got %+v", ent)
	}

	srv.deleteDraftCacheFile("content/pages/about-nl.md")
	site, _, err = srv.loadDraftSite(ctx)
	if err != nil {
		t.Fatalf("loadDraftSite after delete: %v", err)
	}
	if site.Entities["page"]["about-nl"] != nil {
		t.Fatalf("expected about-nl to be deleted from cached SiteData")
	}
	if remote.getCalls.Load() != getsBefore {
		t.Fatalf("expected 0 extra GetFile calls after patch/delete, got %d extra", remote.getCalls.Load()-getsBefore)
	}
}

type diffRemoteProvider struct {
	countingRemoteProvider
	compareCalls atomic.Int64
	diffMu       sync.RWMutex
	diffFn       func(base, head string) (*gitstore.BranchDiff, error)
}

func (d *diffRemoteProvider) CompareBranches(ctx context.Context, base, head string) (*gitstore.BranchDiff, error) {
	d.compareCalls.Add(1)
	d.diffMu.RLock()
	fn := d.diffFn
	d.diffMu.RUnlock()
	if fn != nil {
		return fn(base, head)
	}
	return d.inner.CompareBranches(ctx, base, head)
}

func TestSyncFromGitIfChangedUsesDiffSync(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(ctx, "draft", "site/schemas/page.yaml", []byte("name: page\nlabel: Page\nfolder: site/content/pages\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed")
	for i := 0; i < 20; i++ {
		p := fmt.Sprintf("site/content/pages/p%02d.md", i)
		_ = mem.SaveFile(ctx, "draft", p, []byte(fmt.Sprintf("---\ntitle: Page %02d\nurl: /p%02d/\n---\nBody %02d\n", i, i, i)), "seed")
	}
	_ = mem.SaveFile(ctx, "draft", "site/templates/layout.html", []byte("<html>{{.Body}}</html>"), "seed")

	remote := &diffRemoteProvider{
		countingRemoteProvider: countingRemoteProvider{inner: mem, headSHA: "sha-1"},
	}
	root := t.TempDir()
	srv := &cmsServer{
		store:        remote,
		draftBranch:  "draft",
		templatesDir: filepath.Join(root, "site", "templates"),
	}

	if err := srv.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache: %v", err)
	}

	// 1. Modify a single page and advance SHA -> should fetch ONLY that 1 file (0 ListFiles).
	getsBefore := remote.getCalls.Load()
	listsBefore := remote.listCalls.Load()
	_ = mem.SaveFile(ctx, "draft", "site/content/pages/p05.md", []byte("---\ntitle: Page 05 Diff\nurl: /p05/\n---\nUpdated via diff\n"), "ext")
	remote.diffFn = func(base, head string) (*gitstore.BranchDiff, error) {
		if base == "sha-1" && head == "sha-2" {
			return &gitstore.BranchDiff{
				BaseBranch: base,
				HeadBranch: head,
				AheadBy:    1,
				Files: []gitstore.DiffFile{
					{Path: "site/content/pages/p05.md", Status: "modified"},
				},
			}, nil
		}
		return nil, errors.New("unexpected compare")
	}
	remote.setHeadSHA("sha-2")

	if _, err := srv.syncFromGitIfChanged(ctx); err != nil {
		t.Fatalf("syncFromGitIfChanged (diff): %v", err)
	}
	if remote.compareCalls.Load() != 1 {
		t.Fatalf("expected 1 CompareBranches call, got %d", remote.compareCalls.Load())
	}
	if deltaList := remote.listCalls.Load() - listsBefore; deltaList != 0 {
		t.Fatalf("expected 0 ListFiles calls during diff sync, got %d", deltaList)
	}
	if deltaGet := remote.getCalls.Load() - getsBefore; deltaGet != 1 {
		t.Fatalf("expected 1 GetFile call during diff sync, got %d", deltaGet)
	}
	site, err := srv.loadDraftSiteOnly(ctx)
	if err != nil {
		t.Fatalf("loadDraftSiteOnly: %v", err)
	}
	if got := site.Entities["page"]["p05"]; got == nil || got.Title != "Page 05 Diff" {
		t.Fatalf("expected p05 title 'Page 05 Diff', got %+v", got)
	}

	// 2. Add 1 page, delete 1 page, modify 1 template.
	getsBefore = remote.getCalls.Load()
	listsBefore = remote.listCalls.Load()
	_ = mem.SaveFile(ctx, "draft", "site/content/pages/p99.md", []byte("---\ntitle: Page 99 New\nurl: /p99/\n---\nNew\n"), "add")
	_ = mem.CommitBatch(ctx, "draft", []gitstore.BatchFile{{Path: "site/content/pages/p01.md", Delete: true}}, "del")
	_ = mem.SaveFile(ctx, "draft", "site/templates/layout.html", []byte("<html><main>{{.Body}}</main></html>"), "tmpl")
	remote.diffFn = func(base, head string) (*gitstore.BranchDiff, error) {
		return &gitstore.BranchDiff{
			BaseBranch: base,
			HeadBranch: head,
			AheadBy:    1,
			Files: []gitstore.DiffFile{
				{Path: "site/content/pages/p99.md", Status: "added"},
				{Path: "site/content/pages/p01.md", Status: "removed"},
				{Path: "site/templates/layout.html", Status: "modified"},
			},
		}, nil
	}
	remote.setHeadSHA("sha-3")

	changed, err := srv.syncFromGitIfChanged(ctx)
	if err != nil {
		t.Fatalf("syncFromGitIfChanged (mixed diff): %v", err)
	}
	if changed != 1 {
		t.Fatalf("expected 1 changed asset file, got %d", changed)
	}
	// reloadRenderer -> syncRendererForms performs at most 1 ListFiles("site/forms") call;
	// schemas and content folders must NOT be listed.
	if deltaList := remote.listCalls.Load() - listsBefore; deltaList > 1 {
		t.Fatalf("expected at most 1 ListFiles call (syncRendererForms) during mixed diff sync, got %d", deltaList)
	}
	if deltaGet := remote.getCalls.Load() - getsBefore; deltaGet != 2 {
		t.Fatalf("expected 2 GetFile calls (p99 + layout.html), got %d", deltaGet)
	}
	site, err = srv.loadDraftSiteOnly(ctx)
	if err != nil {
		t.Fatalf("loadDraftSiteOnly after mixed diff: %v", err)
	}
	if site.Entities["page"]["p99"] == nil || site.Entities["page"]["p01"] != nil {
		t.Fatalf("expected p99 added and p01 removed after mixed diff")
	}
	if rawTmpl, err := os.ReadFile(filepath.Join(root, "site", "templates", "layout.html")); err != nil || string(rawTmpl) != "<html><main>{{.Body}}</main></html>" {
		t.Fatalf("expected updated layout.html hydrated on disk, got %q (err=%v)", string(rawTmpl), err)
	}

	// 3. Fallback to full sync when CompareBranches fails.
	listsBefore = remote.listCalls.Load()
	_ = mem.SaveFile(ctx, "draft", "site/content/pages/p02.md", []byte("---\ntitle: Page 02 Fallback\nurl: /p02/\n---\nFallback\n"), "ext")
	remote.diffFn = func(base, head string) (*gitstore.BranchDiff, error) {
		return nil, errors.New("compare unavailable")
	}
	remote.setHeadSHA("sha-4")

	if _, err := srv.syncFromGitIfChanged(ctx); err != nil {
		t.Fatalf("syncFromGitIfChanged (fallback): %v", err)
	}
	if deltaList := remote.listCalls.Load() - listsBefore; deltaList == 0 {
		t.Fatalf("expected full sync fallback to call ListFiles when CompareBranches fails")
	}
	site, err = srv.loadDraftSiteOnly(ctx)
	if err != nil {
		t.Fatalf("loadDraftSiteOnly after fallback: %v", err)
	}
	if got := site.Entities["page"]["p02"]; got == nil || got.Title != "Page 02 Fallback" {
		t.Fatalf("expected p02 updated after fallback full sync, got %+v", got)
	}
}

func TestConcurrentReadAndIncrementalPatchRace(t *testing.T) {
	ctx := context.Background()
	remote := newSeededRemoteProvider(t)
	srv := &cmsServer{
		store:       remote,
		draftBranch: "draft",
	}
	if err := srv.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache: %v", err)
	}

	var wg sync.WaitGroup
	// Writers patch and delete concurrently.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			srv.patchDraftCacheFile("site/content/pages/home.md", []byte(fmt.Sprintf("---\ntitle: Home v%d\nurl: /\n---\nBody %d\n", i, i)))
			if i%2 == 0 {
				srv.patchDraftCacheFile("site/content/pages/temp.md", []byte("---\ntitle: Temp\nurl: /temp/\n---\nTemp\n"))
			} else {
				srv.deleteDraftCacheFile("site/content/pages/temp.md")
			}
		}
	}()

	// Readers traverse SiteData snapshots without holding locks.
	for r := 0; r < 6; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				site, err := srv.loadDraftSiteOnly(ctx)
				if err != nil {
					t.Errorf("loadDraftSiteOnly: %v", err)
					return
				}
				for _, e := range site.EntityLists["page"] {
					_ = e.Title
					_ = e.Route
					for k, v := range e.Translations {
						_ = k
						_ = v
					}
					for _, list := range e.Relations {
						for _, rel := range list {
							_ = rel.ID
						}
					}
					for _, list := range e.Backlinks {
						for _, bl := range list {
							_ = bl.ID
						}
					}
				}
				for k, v := range site.Routes {
					_ = k
					_ = v.Title
				}
			}
		}()
	}
	wg.Wait()
}

func TestDraftIndexEndToEndWarmResumeLazyBodyAdminListAndMediaUsages(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(ctx, "draft", "site/schemas/specialism.yaml", []byte("name: specialism\nlabel: Specialism\nfolder: site/content/specialisms\nfields:\n  - name: title\n    type: text\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "site/schemas/doctor.yaml", []byte("name: doctor\nlabel: Doctor\nfolder: site/content/doctors\nfields:\n  - name: title\n    type: text\n  - name: specialisms\n    type: multiselect\n    relation: specialisms\n  - name: photo\n    type: image\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "site/content/specialisms/cardio-nl.md", []byte("---\nlang: nl\ntitle: Cardiologie\nurl: /specialismen/cardio/\n---\nHeart care.\n"), "seed")
	for i := 1; i <= 5; i++ {
		photoBlock := ""
		if i == 2 {
			photoBlock = "photo:\n  base: /static/media_lib/hero-doc-aabbccdd\n  widths: [400]\n  alt: Hero Doc\n"
		}
		_ = mem.SaveFile(ctx, "draft", fmt.Sprintf("site/content/doctors/doc-%d-nl.md", i),
			[]byte(fmt.Sprintf("---\nlang: nl\ntitle: Doctor %d\nurl: /dokters/doc-%d/\nspecialisms: [cardio]\n%s---\nLazy markdown body for doctor %d.\n", i, i, photoBlock, i)), "seed")
	}

	dbPath := filepath.Join(t.TempDir(), "draft-index.db")
	idx1, err := draftindex.Open(dbPath)
	if err != nil {
		t.Fatalf("draftindex.Open #1: %v", err)
	}
	tmplDir := filepath.Join("..", "..", "testdata", "site", "templates")
	rend1, err := renderer.New(tmplDir)
	if err != nil {
		t.Fatalf("renderer.New: %v", err)
	}
	remote1 := &diffRemoteProvider{countingRemoteProvider: countingRemoteProvider{inner: mem, headSHA: "sha-1"}}
	srv1 := &cmsServer{
		store:        remote1,
		rend:         rend1,
		draftIndex:   idx1,
		draftBranch:  "draft",
		templatesDir: tmplDir,
	}

	if err := srv1.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache #1: %v", err)
	}
	if srv1.draftCacheFiles != nil {
		t.Fatalf("expected draftCacheFiles to be nil when draftIndex is active")
	}
	site1, err := srv1.loadDraftSiteOnly(ctx)
	if err != nil {
		t.Fatalf("loadDraftSiteOnly: %v", err)
	}
	if got := site1.Entities["doctor"]["doc-1-nl"].Markdown; got != "" {
		t.Fatalf("expected non-component entity Markdown cleared in RAM, got %q", got)
	}

	// handleRoute lazily hydrates Markdown from SQLite and renders full body.
	req := httptest.NewRequest(http.MethodGet, "/dokters/doc-1/", nil)
	rec := httptest.NewRecorder()
	srv1.handleRoute(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Lazy markdown body for doctor 1.") {
		t.Fatalf("expected lazy-hydrated HTML body, got code=%d body=%s", rec.Code, rec.Body.String())
	}

	// handleAdminEntityList uses SQLite pagination & FTS5 query.
	req = httptest.NewRequest(http.MethodGet, "/admin/entities/doctor/?q=Doctor+2&page=1&limit=2", nil)
	req.SetPathValue("type", "doctor")
	rec = httptest.NewRecorder()
	srv1.handleAdminEntityList(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Doctor 2") {
		t.Fatalf("expected paginated admin list containing 'Doctor 2', got code=%d", rec.Code)
	}

	// findMediaUsages queries SQLite media_refs with 0 extra Git calls.
	getsBefore := remote1.getCalls.Load()
	usages, err := srv1.findMediaUsages(ctx, "/static/media_lib/hero-doc-aabbccdd", "")
	if err != nil {
		t.Fatalf("findMediaUsages: %v", err)
	}
	if remote1.getCalls.Load() != getsBefore {
		t.Fatalf("expected 0 extra Git GetFile calls in findMediaUsages, got %d", remote1.getCalls.Load()-getsBefore)
	}
	foundDoc2 := false
	for _, u := range usages {
		if u.Path == "site/content/doctors/doc-2-nl.md" {
			foundDoc2 = true
		}
	}
	if !foundDoc2 {
		t.Fatalf("expected doc-2-nl.md in media usages, got %+v", usages)
	}

	// findMCPEntityReferences queries SQLite relations table.
	refs, err := srv1.findMCPEntityReferences(ctx, "specialism", "cardio-nl")
	if err != nil || len(refs) != 5 {
		t.Fatalf("expected 5 incoming refs via SQLite, got %v (err=%v)", refs, err)
	}

	if err := srv1.Shutdown(ctx, nil); err != nil {
		t.Fatalf("Shutdown #1: %v", err)
	}

	// Case A: Restart server #2 on same SQLite DB with unchanged SHA -> 0 ListFiles & 0 GetFile calls.
	idx2, err := draftindex.Open(dbPath)
	if err != nil {
		t.Fatalf("draftindex.Open #2: %v", err)
	}
	remote2 := &diffRemoteProvider{countingRemoteProvider: countingRemoteProvider{inner: mem, headSHA: "sha-1"}}
	srv2 := &cmsServer{store: remote2, draftIndex: idx2, draftBranch: "draft", templatesDir: tmplDir}
	if err := srv2.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache #2 (unchanged): %v", err)
	}
	if remote2.listCalls.Load() != 0 || remote2.getCalls.Load() != 0 {
		t.Fatalf("expected 0 ListFiles & 0 GetFile on SQLite warm resume, got lists=%d gets=%d", remote2.listCalls.Load(), remote2.getCalls.Load())
	}
	_ = srv2.Shutdown(ctx, nil)

	// Case B: Restart server #3 when HEAD SHA moved by 1 modified file -> diff-sync fetches only 1 file.
	_ = mem.SaveFile(ctx, "draft", "site/content/doctors/doc-3-nl.md", []byte("---\nlang: nl\ntitle: Doctor 3 Resumed\nurl: /dokters/doc-3/\nspecialisms: [cardio]\n---\nUpdated after restart.\n"), "ext")
	idx3, err := draftindex.Open(dbPath)
	if err != nil {
		t.Fatalf("draftindex.Open #3: %v", err)
	}
	remote3 := &diffRemoteProvider{
		countingRemoteProvider: countingRemoteProvider{inner: mem, headSHA: "sha-2"},
		diffFn: func(base, head string) (*gitstore.BranchDiff, error) {
			return &gitstore.BranchDiff{
				BaseBranch: base,
				HeadBranch: head,
				AheadBy:    1,
				Files:      []gitstore.DiffFile{{Path: "site/content/doctors/doc-3-nl.md", Status: "modified"}},
			}, nil
		},
	}
	srv3 := &cmsServer{store: remote3, draftIndex: idx3, draftBranch: "draft", templatesDir: tmplDir}
	if err := srv3.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache #3 (diff resume): %v", err)
	}
	defer srv3.Shutdown(ctx, nil)
	if remote3.listCalls.Load() != 0 || remote3.getCalls.Load() != 1 {
		t.Fatalf("expected 0 ListFiles & 1 GetFile on diff resume, got lists=%d gets=%d", remote3.listCalls.Load(), remote3.getCalls.Load())
	}
	site3, err := srv3.loadDraftSiteOnly(ctx)
	if err != nil {
		t.Fatalf("loadDraftSiteOnly #3: %v", err)
	}
	if got := site3.Entities["doctor"]["doc-3-nl"]; got == nil || got.Title != "Doctor 3 Resumed" {
		t.Fatalf("expected doc-3-nl updated via diff resume, got %+v", got)
	}
	if md, ok, err := idx3.GetMarkdownBody(ctx, "doctor", "doc-3-nl"); err != nil || !ok || !strings.Contains(md, "Updated after restart.") {
		t.Fatalf("expected SQLite body updated after diff resume, got %q (ok=%v err=%v)", md, ok, err)
	}
}
