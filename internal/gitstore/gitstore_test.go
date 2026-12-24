package gitstore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newHandlerClient(h http.HandlerFunc) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			h(rec, r)
			return rec.Result(), nil
		}),
	}
}

func TestNewProviderValidation(t *testing.T) {
	if _, err := NewProvider(Config{Provider: "unknown"}); err == nil {
		t.Fatal("expected error for unsupported provider")
	}
	if _, err := NewProvider(Config{Provider: "forgejo", Owner: "org", Repo: "site"}); err == nil {
		t.Fatal("expected error when forgejo BaseURL is missing")
	}
}

func TestGitHubProvider(t *testing.T) {
	client := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/contents/content/doctors/dr-jan.md":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"path":     "content/doctors/dr-jan.md",
				"sha":      "abc123",
				"content":  base64.StdEncoding.EncodeToString([]byte("# Dr. Jan")),
				"encoding": "base64",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/contents/missing.md":
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/contents/content/doctors":
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"path": "content/doctors/dr-jan.md", "type": "file"},
				{"path": "content/doctors/sub", "type": "dir"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/contents/content/doctors/sub":
			_ = json.NewEncoder(w).Encode([]map[string]string{})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/site/contents/content/doctors/dr-jan.md":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/git/ref/heads/draft":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": "commit1"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/git/commits/commit1":
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]string{"sha": "tree1"}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/site/git/blobs":
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": "blob1"})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/site/git/trees":
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": "tree2"})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/site/git/commits":
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": "commit2"})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/site/git/ref/heads/draft":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/compare/live...draft":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ahead_by": 1,
				"files":    []map[string]any{{"filename": "content/doctors/dr-jan.md", "status": "modified", "additions": 2, "deletions": 1, "patch": "@@ -1 +1 @@"}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/site/pulls":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "html_url": "https://github.com/acme/site/pull/7", "title": "Publish Draft", "state": "open"})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/acme/site/pulls/7/merge":
			_ = json.NewEncoder(w).Encode(map[string]any{"merged": true})
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	})

	p, err := NewProvider(Config{Provider: "github", BaseURL: "https://api.github.test", Token: "tok", Owner: "acme", Repo: "site", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	fc, err := p.GetFile(ctx, "draft", "content/doctors/dr-jan.md")
	if err != nil || string(fc.Content) != "# Dr. Jan" {
		t.Fatalf("GetFile failed: %v, %+v", err, fc)
	}
	if _, err := p.GetFile(ctx, "draft", "missing.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	files, err := p.ListFiles(ctx, "draft", "content/doctors")
	if err != nil || len(files) != 1 || files[0] != "content/doctors/dr-jan.md" {
		t.Fatalf("ListFiles failed: %v, %v", err, files)
	}
	if err := p.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("updated"), "update"); err != nil {
		t.Fatalf("SaveFile failed: %v", err)
	}
	if err := p.CommitBatch(ctx, "draft", []BatchFile{{Path: "static/uploads/a/400w.webp", Content: []byte("webp")}}, "upload"); err != nil {
		t.Fatalf("CommitBatch failed: %v", err)
	}
	diff, err := p.CompareBranches(ctx, "live", "draft")
	if err != nil || diff.AheadBy != 1 || len(diff.Files) != 1 {
		t.Fatalf("CompareBranches failed: %v, %+v", err, diff)
	}
	pr, err := p.CreateAndMergePR(ctx, "draft", "live", "Publish Draft", "Ready")
	if err != nil || !pr.Merged || pr.Number != 7 {
		t.Fatalf("CreateAndMergePR failed: %v, %+v", err, pr)
	}
}

func TestGitLabAndForgejoProviders(t *testing.T) {
	glClient := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.RawPath+r.URL.Path, "/repository/files/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"file_path": "content/a.md",
				"blob_id":   "b1",
				"content":   base64.StdEncoding.EncodeToString([]byte("hello")),
			})
		case r.Method == http.MethodPut && strings.Contains(r.URL.RawPath+r.URL.Path, "/repository/files/"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repository/tree"):
			_ = json.NewEncoder(w).Encode([]map[string]string{{"path": "content/a.md", "type": "blob"}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/commits"):
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repository/compare"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"commits": []any{map[string]string{"id": "1"}},
				"diffs":   []map[string]any{{"new_path": "content/a.md", "new_file": true, "diff": "@@"}},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/merge_requests"):
			_ = json.NewEncoder(w).Encode(map[string]any{"iid": 3, "web_url": "https://gitlab.example/mr/3", "title": "Promote", "state": "opened"})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge_requests/3/merge"):
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "merged"})
		default:
			t.Fatalf("unexpected gitlab request: %s %s", r.Method, r.URL.Path)
		}
	})

	gl, err := NewProvider(Config{Provider: "gitlab", BaseURL: "https://gitlab.test", Token: "gltok", Owner: "acme", Repo: "site", HTTPClient: glClient})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if fc, err := gl.GetFile(ctx, "draft", "content/a.md"); err != nil || string(fc.Content) != "hello" {
		t.Fatalf("gitlab GetFile failed: %v", err)
	}
	if err := gl.SaveFile(ctx, "draft", "content/a.md", []byte("v2"), "msg"); err != nil {
		t.Fatalf("gitlab SaveFile failed: %v", err)
	}
	if err := gl.CommitBatch(ctx, "draft", []BatchFile{{Path: "content/a.md", Content: []byte("v3")}}, "batch"); err != nil {
		t.Fatalf("gitlab CommitBatch failed: %v", err)
	}
	if diff, err := gl.CompareBranches(ctx, "live", "draft"); err != nil || len(diff.Files) != 1 || diff.Files[0].Status != "added" {
		t.Fatalf("gitlab CompareBranches failed: %v, %+v", err, diff)
	}
	if pr, err := gl.CreateAndMergePR(ctx, "draft", "live", "Promote", ""); err != nil || !pr.Merged {
		t.Fatalf("gitlab CreateAndMergePR failed: %v", err)
	}

	fgClient := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/contents/content/a.md"):
			_ = json.NewEncoder(w).Encode(map[string]any{"path": "content/a.md", "sha": "s1", "content": base64.StdEncoding.EncodeToString([]byte("fg"))})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/contents/content/a.md"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/contents"):
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/compare/live...draft"):
			_ = json.NewEncoder(w).Encode(map[string]any{"total_commits": 2, "files": []map[string]any{{"filename": "content/a.md", "status": "modified"}}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls"):
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 9, "html_url": "https://git.example/pulls/9", "title": "Promote", "state": "open"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls/9/merge"):
			w.WriteHeader(http.StatusOK)
		default:
			t.Fatalf("unexpected forgejo request: %s %s", r.Method, r.URL.Path)
		}
	})

	fg, err := NewProvider(Config{Provider: "forgejo", BaseURL: "https://forgejo.test", Token: "fgtok", Owner: "acme", Repo: "site", HTTPClient: fgClient})
	if err != nil {
		t.Fatal(err)
	}
	if fc, err := fg.GetFile(ctx, "draft", "content/a.md"); err != nil || string(fc.Content) != "fg" {
		t.Fatalf("forgejo GetFile failed: %v", err)
	}
	if err := fg.CommitBatch(ctx, "draft", []BatchFile{{Path: "content/a.md", Content: []byte("fg2")}}, "batch"); err != nil {
		t.Fatalf("forgejo CommitBatch failed: %v", err)
	}
	if pr, err := fg.CreateAndMergePR(ctx, "draft", "live", "Promote", ""); err != nil || !pr.Merged {
		t.Fatalf("forgejo CreateAndMergePR failed: %v", err)
	}
}

func TestAuthorFromContext(t *testing.T) {
	ctx := context.Background()
	def := AuthorFromContext(ctx, "CMS Bot", "cms@example.com")
	if def.Name != "CMS Bot" || def.Email != "cms@example.com" {
		t.Fatalf("unexpected fallback author: %+v", def)
	}

	ctxWithUser := WithAuthor(ctx, CommitAuthor{Name: "Dr. Alice", Email: "alice@hospital.org"})
	got := AuthorFromContext(ctxWithUser, "CMS Bot", "cms@example.com")
	if got.Name != "Dr. Alice" || got.Email != "alice@hospital.org" {
		t.Fatalf("unexpected context author: %+v", got)
	}
}

func TestOptimisticConcurrencyAcrossProviders(t *testing.T) {
	ctx := context.Background()

	// 1. MemoryProvider
	mem, err := NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	if err := mem.SaveFile(WithCreateOnly(ctx), "draft", "content/a.md", []byte("v1"), "create"); err != nil {
		t.Fatalf("memory create-only failed: %v", err)
	}
	if err := mem.SaveFile(WithCreateOnly(ctx), "draft", "content/a.md", []byte("dup"), "dup"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected memory create-only conflict, got %v", err)
	}
	fc1, err := mem.GetFile(ctx, "draft", "content/a.md")
	if err != nil || fc1.SHA == "" || fc1.SHA == "mem" {
		t.Fatalf("expected real content SHA from MemoryProvider, got %+v err=%v", fc1, err)
	}
	if err := mem.SaveFile(WithExpectedSHA(ctx, fc1.SHA), "draft", "content/a.md", []byte("v2"), "update"); err != nil {
		t.Fatalf("memory expected_sha save failed: %v", err)
	}
	fc2, _ := mem.GetFile(ctx, "draft", "content/a.md")
	if fc2.SHA == fc1.SHA {
		t.Fatalf("expected SHA to change after update")
	}
	if err := mem.SaveFile(WithExpectedSHA(ctx, fc1.SHA), "draft", "content/a.md", []byte("stale"), "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected memory stale SHA conflict, got %v", err)
	}
	if after, _ := mem.GetFile(ctx, "draft", "content/a.md"); string(after.Content) != "v2" {
		t.Fatalf("expected file content preserved as v2, got %q", string(after.Content))
	}

	// 2. LocalFSProvider
	dir := t.TempDir()
	local, err := NewLocalFSProvider(dir, "live", "content")
	if err != nil {
		t.Fatalf("NewLocalFSProvider: %v", err)
	}
	if err := local.SaveFile(WithCreateOnly(ctx), "draft", "content/b.md", []byte("lv1"), "create"); err != nil {
		t.Fatalf("local create-only failed: %v", err)
	}
	if err := local.SaveFile(WithCreateOnly(ctx), "draft", "content/b.md", []byte("dup"), "dup"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected local create-only conflict, got %v", err)
	}
	lfc1, err := local.GetFile(ctx, "draft", "content/b.md")
	if err != nil || lfc1.SHA == "" || lfc1.SHA == "local-fs" {
		t.Fatalf("expected real content SHA from LocalFSProvider, got %+v err=%v", lfc1, err)
	}
	if err := local.SaveFile(WithExpectedSHA(ctx, lfc1.SHA), "draft", "content/b.md", []byte("lv2"), "update"); err != nil {
		t.Fatalf("local expected_sha save failed: %v", err)
	}
	if err := local.SaveFile(WithExpectedSHA(ctx, lfc1.SHA), "draft", "content/b.md", []byte("stale"), "stale"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected local stale SHA conflict, got %v", err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "content", "b.md")); string(raw) != "lv2" {
		t.Fatalf("expected local file preserved as lv2, got %q", string(raw))
	}

	// 3. GitHubProvider (must NOT call GET before conditional PUT)
	var ghGetCalled bool
	var ghPutSHA any
	ghStatus := http.StatusConflict
	ghBody := `{"message":"does not match"}`
	ghClient := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			ghGetCalled = true
			t.Fatalf("GitHubProvider.SaveFile must not call GET on conditional save")
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		ghPutSHA = payload["sha"]
		w.WriteHeader(ghStatus)
		_, _ = io.WriteString(w, ghBody)
	})
	gh, _ := NewProvider(Config{Provider: "github", BaseURL: "https://api.github.test", Token: "t", Owner: "acme", Repo: "site", HTTPClient: ghClient})
	if err := gh.SaveFile(WithExpectedSHA(ctx, "sha-abc"), "draft", "content/a.md", []byte("x"), "m"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected GitHub 409 -> ErrConflict, got %v", err)
	}
	if ghGetCalled || ghPutSHA != "sha-abc" {
		t.Fatalf("unexpected GitHub behavior: getCalled=%v putSHA=%v", ghGetCalled, ghPutSHA)
	}
	ghStatus = http.StatusUnprocessableEntity
	ghBody = `{"message":"Invalid request.\n\n\"sha\" wasn't supplied."}`
	if err := gh.SaveFile(WithCreateOnly(ctx), "draft", "content/a.md", []byte("x"), "m"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected GitHub create-only 422 -> ErrConflict, got %v", err)
	}
	if ghPutSHA != nil {
		t.Fatalf("expected no sha sent for GitHub create-only, got %v", ghPutSHA)
	}

	// 4. GitLabProvider (checks blob_id and sends last_commit_id)
	var glPutCommitID string
	glStatus := http.StatusOK
	glBody := `{}`
	glClient := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"file_path":      "content/a.md",
				"blob_id":        "blob-cur",
				"last_commit_id": "commit-123",
				"content":        base64.StdEncoding.EncodeToString([]byte("cur")),
			})
		case http.MethodPut:
			var payload map[string]string
			_ = json.NewDecoder(r.Body).Decode(&payload)
			glPutCommitID = payload["last_commit_id"]
			w.WriteHeader(glStatus)
			_, _ = io.WriteString(w, glBody)
		case http.MethodPost:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"message":"A file with this name already exists"}`)
		default:
			t.Fatalf("unexpected gitlab method %s", r.Method)
		}
	})
	gl, _ := NewProvider(Config{Provider: "gitlab", BaseURL: "https://gitlab.test", Token: "t", Owner: "acme", Repo: "site", HTTPClient: glClient})
	if err := gl.SaveFile(WithExpectedSHA(ctx, "blob-stale"), "draft", "content/a.md", []byte("x"), "m"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected GitLab blob_id mismatch -> ErrConflict, got %v", err)
	}
	if err := gl.SaveFile(WithExpectedSHA(ctx, "blob-cur"), "draft", "content/a.md", []byte("x"), "m"); err != nil {
		t.Fatalf("expected GitLab matching blob_id save ok, got %v", err)
	}
	if glPutCommitID != "commit-123" {
		t.Fatalf("expected GitLab PUT to include last_commit_id commit-123, got %q", glPutCommitID)
	}
	glStatus = http.StatusBadRequest
	glBody = `{"message":"You can only create or edit files when you are on a branch / last_commit_id doesn't match"}`
	if err := gl.SaveFile(WithExpectedSHA(ctx, "blob-cur"), "draft", "content/a.md", []byte("x"), "m"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected GitLab stale last_commit_id -> ErrConflict, got %v", err)
	}
	if err := gl.SaveFile(WithCreateOnly(ctx), "draft", "content/a.md", []byte("x"), "m"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected GitLab create-only already exists -> ErrConflict, got %v", err)
	}

	// 5. ForgejoProvider (must NOT call GET before conditional PUT/POST)
	var fgMethod string
	var fgPutSHA any
	fgStatus := http.StatusUnprocessableEntity
	fgClient := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			t.Fatalf("ForgejoProvider.SaveFile must not call GET on conditional save")
		}
		fgMethod = r.Method
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		fgPutSHA = payload["sha"]
		w.WriteHeader(fgStatus)
		_, _ = io.WriteString(w, `{"message":"conflict"}`)
	})
	fg, _ := NewProvider(Config{Provider: "forgejo", BaseURL: "https://forgejo.test", Token: "t", Owner: "acme", Repo: "site", HTTPClient: fgClient})
	if err := fg.SaveFile(WithExpectedSHA(ctx, "fg-sha"), "draft", "content/a.md", []byte("x"), "m"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected Forgejo 422 -> ErrConflict, got %v", err)
	}
	if fgMethod != http.MethodPut || fgPutSHA != "fg-sha" {
		t.Fatalf("unexpected Forgejo conditional PUT: method=%s sha=%v", fgMethod, fgPutSHA)
	}
	fgStatus = http.StatusUnprocessableEntity
	if err := fg.SaveFile(WithCreateOnly(ctx), "draft", "content/a.md", []byte("x"), "m"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected Forgejo create-only 422 -> ErrConflict, got %v", err)
	}
	if fgMethod != http.MethodPost {
		t.Fatalf("expected Forgejo create-only POST, got %s", fgMethod)
	}
}

func TestParallelCommitBatchAndGitHubRefRetry(t *testing.T) {
	ctx := context.Background()

	// 1. GitHub parallel blobs + deterministic tree entry order + retry on 422 without re-uploading blobs
	var blobCalls atomic.Int32
	var patchCalls atomic.Int32
	var treePathsMu sync.Mutex
	var lastTreePaths []string
	ghClient := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/git/ref/heads/draft":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": map[string]string{"sha": "head-sha"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/site/git/commits/head-sha":
			_ = json.NewEncoder(w).Encode(map[string]any{"tree": map[string]string{"sha": "base-tree"}})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/site/git/blobs":
			n := blobCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": "blob-" + string(rune('0'+n))})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/site/git/trees":
			var req struct {
				Tree []struct {
					Path string `json:"path"`
				} `json:"tree"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			treePathsMu.Lock()
			lastTreePaths = nil
			for _, e := range req.Tree {
				lastTreePaths = append(lastTreePaths, e.Path)
			}
			treePathsMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": "new-tree"})
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/site/git/commits":
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": "new-commit"})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/acme/site/git/ref/heads/draft":
			if patchCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"message":"Update is not a fast forward"}`)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected github request: %s %s", r.Method, r.URL.Path)
		}
	})
	gh, _ := NewProvider(Config{Provider: "github", BaseURL: "https://api.github.test", Token: "t", Owner: "acme", Repo: "site", HTTPClient: ghClient})
	ghFiles := []BatchFile{
		{Path: "content/a.md", Content: []byte("a")},
		{Path: "content/b.md", Content: []byte("b")},
		{Path: "content/c.md", Content: []byte("c")},
		{Path: "content/old.md", Delete: true},
	}
	if err := gh.CommitBatch(ctx, "draft", ghFiles, "batch"); err != nil {
		t.Fatalf("GitHub parallel CommitBatch failed: %v", err)
	}
	if blobCalls.Load() != 3 {
		t.Fatalf("expected exactly 3 blob uploads (reused on retry), got %d", blobCalls.Load())
	}
	if patchCalls.Load() != 2 {
		t.Fatalf("expected 1 retry on 422 non-fast-forward PATCH (2 calls total), got %d", patchCalls.Load())
	}
	wantOrder := []string{"content/a.md", "content/b.md", "content/c.md", "content/old.md"}
	if strings.Join(lastTreePaths, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("expected deterministic tree order %v, got %v", wantOrder, lastTreePaths)
	}

	// 2. GitLab parallel action resolution preserving order
	var glActionsMu sync.Mutex
	var glActions []string
	glClient := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.RawPath+r.URL.Path, "/repository/files/"):
			if strings.Contains(r.URL.RawPath+r.URL.Path, "new.md") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"file_path": "x", "blob_id": "b1", "content": base64.StdEncoding.EncodeToString([]byte("x"))})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repository/commits"):
			var req struct {
				Actions []struct {
					Action   string `json:"action"`
					FilePath string `json:"file_path"`
				} `json:"actions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			glActionsMu.Lock()
			for _, a := range req.Actions {
				glActions = append(glActions, a.Action+":"+a.FilePath)
			}
			glActionsMu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected gitlab request: %s %s", r.Method, r.URL.Path)
		}
	})
	gl, _ := NewProvider(Config{Provider: "gitlab", BaseURL: "https://gitlab.test", Token: "t", Owner: "acme", Repo: "site", HTTPClient: glClient})
	if err := gl.CommitBatch(ctx, "draft", []BatchFile{
		{Path: "content/existing.md", Content: []byte("u")},
		{Path: "content/new.md", Content: []byte("n")},
		{Path: "content/del.md", Delete: true},
	}, "gl batch"); err != nil {
		t.Fatalf("GitLab parallel CommitBatch failed: %v", err)
	}
	wantGL := "update:content/existing.md,create:content/new.md,delete:content/del.md"
	if strings.Join(glActions, ",") != wantGL {
		t.Fatalf("expected GitLab actions %q, got %q", wantGL, strings.Join(glActions, ","))
	}

	// 3. Forgejo parallel op resolution preserving order and skipping missing deletes
	var fgOpsMu sync.Mutex
	var fgOps []string
	fgClient := newHandlerClient(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/contents/"):
			if strings.Contains(r.URL.Path, "missing.md") || strings.Contains(r.URL.Path, "new.md") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"path": "x", "sha": "s1", "content": base64.StdEncoding.EncodeToString([]byte("x"))})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/contents"):
			var req struct {
				Files []struct {
					Operation string `json:"operation"`
					Path      string `json:"path"`
				} `json:"files"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			fgOpsMu.Lock()
			for _, f := range req.Files {
				fgOps = append(fgOps, f.Operation+":"+f.Path)
			}
			fgOpsMu.Unlock()
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected forgejo request: %s %s", r.Method, r.URL.Path)
		}
	})
	fg, _ := NewProvider(Config{Provider: "forgejo", BaseURL: "https://forgejo.test", Token: "t", Owner: "acme", Repo: "site", HTTPClient: fgClient})
	if err := fg.CommitBatch(ctx, "draft", []BatchFile{
		{Path: "content/existing.md", Content: []byte("u")},
		{Path: "content/new.md", Content: []byte("n")},
		{Path: "content/missing.md", Delete: true},
		{Path: "content/del.md", Delete: true},
	}, "fg batch"); err != nil {
		t.Fatalf("Forgejo parallel CommitBatch failed: %v", err)
	}
	wantFG := "update:content/existing.md,create:content/new.md,delete:content/del.md"
	if strings.Join(fgOps, ",") != wantFG {
		t.Fatalf("expected Forgejo ops %q, got %q", wantFG, strings.Join(fgOps, ","))
	}
}
