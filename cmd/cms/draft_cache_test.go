package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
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
