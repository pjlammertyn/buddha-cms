package gitstore

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGitLabListFilesRecursiveAndPaginated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("recursive") != "true" {
			t.Errorf("expected recursive=true, got %q", r.URL.RawQuery)
		}
		page := r.URL.Query().Get("page")
		type entry struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		var out []entry
		switch page {
		case "1":
			// 99 blobs + 1 tree = 100 entries (triggers page 2 fetch)
			out = append(out, entry{Path: "templates/blocks", Type: "tree"})
			for i := 0; i < 99; i++ {
				out = append(out, entry{Path: fmt.Sprintf("templates/file-%02d.html", i), Type: "blob"})
			}
		case "2":
			out = append(out,
				entry{Path: "templates/blocks/hero.html", Type: "blob"},
				entry{Path: "templates/blocks/cta.html", Type: "blob"},
			)
		default:
			t.Errorf("unexpected page %q", page)
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()

	gl, err := NewGitLabProvider(Config{
		Owner:      "org",
		Repo:       "site",
		Token:      "tok",
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewGitLabProvider: %v", err)
	}

	files, err := gl.ListFiles(context.Background(), "draft", "templates")
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(files) != 101 {
		t.Fatalf("expected 101 files (99 page 1 + 2 page 2), got %d", len(files))
	}
	foundHero := false
	for _, f := range files {
		if f == "templates/blocks/hero.html" {
			foundHero = true
		}
	}
	if !foundHero {
		t.Fatalf("expected nested file templates/blocks/hero.html in result")
	}
}

func TestGitHubAndForgejoListFilesRecursive(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		type entry struct {
			Path string `json:"path"`
			Type string `json:"type"`
		}
		switch {
		case r.URL.Path == "/repos/org/site/contents/templates" || r.URL.Path == "/api/v1/repos/org/site/contents/templates":
			_ = json.NewEncoder(w).Encode([]entry{
				{Path: "templates/index.html", Type: "file"},
				{Path: "templates/blocks", Type: "dir"},
			})
		case r.URL.Path == "/repos/org/site/contents/templates/blocks" || r.URL.Path == "/api/v1/repos/org/site/contents/templates/blocks":
			_ = json.NewEncoder(w).Encode([]entry{
				{Path: "templates/blocks/hero.html", Type: "file"},
			})
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()

	gh, err := NewGitHubProvider(Config{Owner: "org", Repo: "site", Token: "tok", BaseURL: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatalf("NewGitHubProvider: %v", err)
	}
	ghFiles, err := gh.ListFiles(context.Background(), "draft", "templates")
	if err != nil {
		t.Fatalf("GitHub ListFiles: %v", err)
	}
	if len(ghFiles) != 2 || ghFiles[0] != "templates/blocks/hero.html" || ghFiles[1] != "templates/index.html" {
		t.Fatalf("unexpected GitHub recursive files: %v", ghFiles)
	}

	fg, err := NewForgejoProvider(Config{Owner: "org", Repo: "site", Token: "tok", BaseURL: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatalf("NewForgejoProvider: %v", err)
	}
	fgFiles, err := fg.ListFiles(context.Background(), "draft", "templates")
	if err != nil {
		t.Fatalf("Forgejo ListFiles: %v", err)
	}
	if len(fgFiles) != 2 || fgFiles[0] != "templates/blocks/hero.html" || fgFiles[1] != "templates/index.html" {
		t.Fatalf("unexpected Forgejo recursive files: %v", fgFiles)
	}
}

func TestGitLabCreateAndMergePRRetries405AndReuses409(t *testing.T) {
	origDelays := gitlabMergeRetryDelays
	gitlabMergeRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	defer func() { gitlabMergeRetryDelays = origDelays }()

	var mergeAttempts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/projects/org/site/merge_requests":
			// Simulate existing open MR (409 Conflict)
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"message":["Another open merge request already exists"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/org/site/merge_requests":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"iid": 42, "web_url": "https://gitlab.test/org/site/-/merge_requests/42", "title": "Publish Draft", "state": "opened"},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v4/projects/org/site/merge_requests/42/merge":
			mergeAttempts++
			if mergeAttempts < 3 {
				w.WriteHeader(http.StatusMethodNotAllowed)
				_, _ = w.Write([]byte(`{"message":"405 Method Not Allowed"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "merged"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	gl, err := NewGitLabProvider(Config{Owner: "org", Repo: "site", Token: "tok", BaseURL: srv.URL, HTTPClient: srv.Client()})
	if err != nil {
		t.Fatalf("NewGitLabProvider: %v", err)
	}
	pr, err := gl.CreateAndMergePR(context.Background(), "draft", "live", "Publish Draft", "Ready")
	if err != nil {
		t.Fatalf("CreateAndMergePR failed: %v", err)
	}
	if !pr.Merged || pr.Number != 42 || mergeAttempts != 3 {
		t.Fatalf("expected merged MR !42 after 3 attempts, got pr=%+v attempts=%d", pr, mergeAttempts)
	}
}

func TestEscapeGitPathEscapesSegments(t *testing.T) {
	got := escapeGitPath("/site/content/my file #1?ref=evil%20.md")
	want := "site/content/my%20file%20%231%3Fref=evil%2520.md"
	if got != want {
		t.Fatalf("escapeGitPath = %q, want %q", got, want)
	}
}
