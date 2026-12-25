package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

type batchCountingRemoteProvider struct {
	*countingRemoteProvider
	batchCalls atomic.Int64
	lastFiles  atomic.Int64
}

func (b *batchCountingRemoteProvider) CommitBatch(ctx context.Context, branch string, files []gitstore.BatchFile, message string) error {
	b.batchCalls.Add(1)
	b.lastFiles.Store(int64(len(files)))
	return b.countingRemoteProvider.CommitBatch(ctx, branch, files, message)
}

func newBatchedTestCMSServer(t *testing.T, window time.Duration) (*cmsServer, *batchCountingRemoteProvider, *gitstore.BatchingProvider) {
	t.Helper()
	ctx := context.Background()
	base := newSeededRemoteProvider(t)
	remote := &batchCountingRemoteProvider{countingRemoteProvider: base}
	batcher := gitstore.NewBatchingProvider(remote, gitstore.BatchConfig{
		Window:   window,
		MaxDelay: 5 * time.Second,
	})
	store := gitstore.NewSitePrefixProvider(batcher, "site")
	tmplDir := filepath.Join(t.TempDir(), "site", "templates")
	if err := os.MkdirAll(tmplDir, 0o755); err != nil {
		t.Fatalf("mkdir temp templatesDir: %v", err)
	}
	srcTmplDir := "../../testdata/site/templates"
	if entries, err := os.ReadDir(srcTmplDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if data, readErr := os.ReadFile(filepath.Join(srcTmplDir, e.Name())); readErr == nil {
				_ = os.WriteFile(filepath.Join(tmplDir, e.Name()), data, 0o644)
			}
		}
	}
	rend, err := renderer.New(tmplDir)
	if err != nil {
		t.Fatalf("renderer.New: %v", err)
	}
	srv := &cmsServer{
		store:        store,
		rend:         rend,
		draftBranch:  "draft",
		liveBranch:   "live",
		templatesDir: tmplDir,
	}
	if err := srv.warmDraftCache(ctx); err != nil {
		t.Fatalf("warmDraftCache: %v", err)
	}
	t.Cleanup(func() {
		_ = batcher.Close(context.Background())
	})
	return srv, remote, batcher
}

func TestCMSBatchedEntitySavesCoalesceAndAutoFlush(t *testing.T) {
	srv, remote, _ := newBatchedTestCMSServer(t, 10*time.Second)
	h := srv.routes()

	// Save two entities rapidly -> 0 remote commits yet, both readable immediately
	for _, tc := range []struct {
		slug  string
		title string
	}{
		{"home", "Home Edited"},
		{"about", "About Edited"},
	} {
		body := `{"frontmatter":{"title":"` + tc.title + `"},"body":"Updated body"}`
		req := httptest.NewRequest(http.MethodPost, "/api/cms/entities/page/"+tc.slug, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s failed: %d %s", tc.slug, rec.Code, rec.Body.String())
		}
	}

	if remote.batchCalls.Load() != 0 {
		t.Fatalf("expected 0 remote CommitBatch calls before flush, got %d", remote.batchCalls.Load())
	}

	// GET entity immediately reflects buffered edit and returns a valid SHA
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cms/entities/page/home", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Home Edited") {
		t.Fatalf("expected buffered Home Edited on GET, got %d: %s", rec.Code, rec.Body.String())
	}

	// GET /api/admin/commits/status reports pending files
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/commits/status", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("commits status failed: %d %s", rec.Code, rec.Body.String())
	}
	var st gitstore.BatchStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Enabled || st.PendingFiles != 2 {
		t.Fatalf("expected Enabled=true PendingFiles=2, got %+v", st)
	}

	// GET /api/review/diff auto-flushes both buffered edits in 1 remote CommitBatch
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/review/diff", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("review diff failed: %d %s", rec.Code, rec.Body.String())
	}
	if remote.batchCalls.Load() != 1 || remote.lastFiles.Load() != 2 {
		t.Fatalf("expected 1 coalesced remote commit with 2 files, got calls=%d lastFiles=%d", remote.batchCalls.Load(), remote.lastFiles.Load())
	}

	// Edit again and trigger explicit POST /api/admin/commits/flush
	req := httptest.NewRequest(http.MethodPost, "/api/cms/entities/page/home", strings.NewReader(`{"frontmatter":{"title":"Home v3"},"body":"v3"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST home v3 failed: %d %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodPost, "/api/admin/commits/flush", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("flush failed: %d %s", rec.Code, rec.Body.String())
	}
	if remote.batchCalls.Load() != 2 {
		t.Fatalf("expected 2 total remote commits after explicit flush, got %d", remote.batchCalls.Load())
	}

	// Edit again and verify Shutdown flushes pending commits cleanly
	req = httptest.NewRequest(http.MethodPost, "/api/cms/entities/page/about", strings.NewReader(`{"frontmatter":{"title":"About v3"},"body":"v3"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST about v3 failed: %d %s", rec.Code, rec.Body.String())
	}
	if err := srv.Shutdown(t.Context(), nil); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}
	if remote.batchCalls.Load() != 3 {
		t.Fatalf("expected Shutdown to flush pending commit (3 total), got %d", remote.batchCalls.Load())
	}
}

func TestCMSSchemaSaveBatchesStarterTemplates(t *testing.T) {
	srv, remote, _ := newBatchedTestCMSServer(t, 10*time.Second)
	h := srv.routes()

	schemaYAML := `name: article
label: Article
folder: content/articles
template: article.html
overview:
  enabled: true
  template: articles.html
fields:
  - name: title
    label: Title
    type: text
    required: true
`
	payload, _ := json.Marshal(map[string]string{"content": schemaYAML})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/schemas/article", bytes.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save schema failed: %d %s", rec.Code, rec.Body.String())
	}

	// Explicit flush commits schema + 4 starter template files in a single CommitBatch call
	req = httptest.NewRequest(http.MethodPost, "/api/admin/commits/flush", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("flush failed: %d %s", rec.Code, rec.Body.String())
	}
	if remote.batchCalls.Load() != 1 || remote.lastFiles.Load() != 5 {
		t.Fatalf("expected 1 CommitBatch with 5 files (schema + 4 starter templates), got calls=%d lastFiles=%d", remote.batchCalls.Load(), remote.lastFiles.Load())
	}
}

func TestCMSCommitsFlushRBAC(t *testing.T) {
	srv, _, _ := newBatchedTestCMSServer(t, 10*time.Second)
	_ = srv.store.SaveFile(t.Context(), "draft", "content/permissions.yaml", []byte("schemas:\n  allow:\n    roles: [cms.admin]\n"), "seed perms")
	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.auth = authn
	h := srv.routes()

	noRole := auth.UserSession{Sub: "u1", Email: "u1@example.com", Claims: map[string]any{"roles": []string{}}}
	reader := auth.UserSession{Sub: "r1", Email: "r1@example.com", Claims: map[string]any{"roles": []string{"cms.reader"}}}
	admin := auth.UserSession{Sub: "a1", Email: "admin@example.com", Claims: map[string]any{"roles": []string{"cms.admin"}}}

	// Status is denied for users with no assigned roles
	req := httptest.NewRequest(http.MethodGet, "/api/admin/commits/status", nil)
	_ = authn.SetTestSessionCookie(req, noRole)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on commits/status for no-role user, got %d", rec.Code)
	}

	// Status is readable by an authenticated user with an assigned role
	req = httptest.NewRequest(http.MethodGet, "/api/admin/commits/status", nil)
	_ = authn.SetTestSessionCookie(req, reader)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on commits/status for assigned-role user, got %d", rec.Code)
	}

	// Flush is forbidden without section permissions
	req = httptest.NewRequest(http.MethodPost, "/api/admin/commits/flush", nil)
	_ = authn.SetTestSessionCookie(req, noRole)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on commits/flush for no-role user, got %d", rec.Code)
	}

	// Flush succeeds for authorized admin
	req = httptest.NewRequest(http.MethodPost, "/api/admin/commits/flush", nil)
	_ = authn.SetTestSessionCookie(req, admin)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on commits/flush for admin, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestGitCommitBatchEnvParsers(t *testing.T) {
	t.Setenv("GIT_COMMIT_BATCH_WINDOW_SEC", "")
	if got := gitCommitBatchWindowFromEnv(); got != defaultGitCommitBatchWindow {
		t.Fatalf("expected default window %s, got %s", defaultGitCommitBatchWindow, got)
	}
	t.Setenv("GIT_COMMIT_BATCH_WINDOW_SEC", "0")
	if got := gitCommitBatchWindowFromEnv(); got != 0 {
		t.Fatalf("expected 0 window to disable, got %s", got)
	}
	t.Setenv("GIT_COMMIT_BATCH_WINDOW_SEC", "off")
	if got := gitCommitBatchWindowFromEnv(); got != 0 {
		t.Fatalf("expected off to disable, got %s", got)
	}
	t.Setenv("GIT_COMMIT_BATCH_WINDOW_SEC", "500ms")
	if got := gitCommitBatchWindowFromEnv(); got != 500*time.Millisecond {
		t.Fatalf("expected 500ms, got %s", got)
	}
	t.Setenv("GIT_COMMIT_BATCH_WINDOW_SEC", "12")
	if got := gitCommitBatchWindowFromEnv(); got != 12*time.Second {
		t.Fatalf("expected 12s, got %s", got)
	}
	t.Setenv("GIT_COMMIT_BATCH_MAX_DELAY_SEC", "45")
	if got := gitCommitBatchMaxDelayFromEnv(); got != 45*time.Second {
		t.Fatalf("expected 45s max delay, got %s", got)
	}
	t.Setenv("GIT_COMMIT_BATCH_MAX_FILES", "10")
	if got := gitCommitBatchMaxFilesFromEnv(); got != 10 {
		t.Fatalf("expected 10 max files, got %d", got)
	}
	t.Setenv("GIT_COMMIT_BATCH_MAX_BYTES", "1024")
	if got := gitCommitBatchMaxBytesFromEnv(); got != 1024 {
		t.Fatalf("expected 1024 max bytes, got %d", got)
	}
}
