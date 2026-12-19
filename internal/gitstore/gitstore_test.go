package gitstore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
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
