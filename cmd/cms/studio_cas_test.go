package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"buddha-cms/internal/forms"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

func TestStudioAndFormsOptimisticConcurrency(t *testing.T) {
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "layout.html"), []byte("<!doctype html><html><body>{{template \"content\" .}}</body></html>"), 0o644); err != nil {
		t.Fatalf("write layout.html: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "page.html"), []byte("{{define \"content\"}}<h1>{{.Entity.Title}}</h1>{{end}}"), 0o644); err != nil {
		t.Fatalf("write page.html: %v", err)
	}
	rend, err := renderer.New(tmpDir)
	if err != nil {
		t.Fatalf("renderer.New: %v", err)
	}
	hub := newCollabHub()
	defer hub.Close()

	srv := &cmsServer{
		store:        mem,
		rend:         rend,
		draftBranch:  "draft",
		liveBranch:   "live",
		templatesDir: tmpDir,
		collab:       hub,
	}
	h := srv.routes()

	// 1. CSS save + CAS
	cssPath := "site/styles/themes/light.css"
	_ = mem.SaveFile(context.Background(), "draft", cssPath, []byte("body { color: #111; }\n"), "init css")
	cssSHA1 := gitstore.ContentSHA([]byte("body { color: #111; }\n"))

	staleCSS, _ := json.Marshal(map[string]any{"path": cssPath, "content": "body { color: red; }\n", "expected_sha": "stale-sha"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/css/save", bytes.NewReader(staleCSS)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale CSS expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	okCSS, _ := json.Marshal(map[string]any{"path": cssPath, "content": "body { color: #222; }\n", "expected_sha": cssSHA1})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/css/save", bytes.NewReader(okCSS)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching CSS expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Schema save + CAS
	schemaYAML := "name: article\nfolder: site/content/articles\nfields:\n  - name: title\n    type: text\n"
	schemaPath := "site/schemas/article.yaml"
	_ = mem.SaveFile(context.Background(), "draft", schemaPath, []byte(schemaYAML), "init schema")
	schemaSHA1 := gitstore.ContentSHA([]byte(schemaYAML))

	staleSchema, _ := json.Marshal(map[string]any{"content": schemaYAML + "# edit\n", "expected_sha": "bad-sha"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/schemas/article", bytes.NewReader(staleSchema)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale schema expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	okSchema, _ := json.Marshal(map[string]any{"content": schemaYAML + "# updated\n", "expected_sha": schemaSHA1})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/schemas/article", bytes.NewReader(okSchema)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching schema expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Template save + CAS
	tmplPath := "site/templates/page.html"
	tmplContent := "{{define \"content\"}}<h1>{{.Entity.Title}}</h1>{{end}}"
	_ = mem.SaveFile(context.Background(), "draft", tmplPath, []byte(tmplContent), "init tmpl")
	tmplSHA1 := gitstore.ContentSHA([]byte(tmplContent))

	staleTmpl, _ := json.Marshal(map[string]any{"path": "page.html", "content": "{{define \"content\"}}<h2>{{.Entity.Title}}</h2>{{end}}", "expected_sha": "wrong-sha"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/templates/save", bytes.NewReader(staleTmpl)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale template expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	okTmpl, _ := json.Marshal(map[string]any{"path": "page.html", "content": "{{define \"content\"}}<article>{{.Entity.Title}}</article>{{end}}", "expected_sha": tmplSHA1})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/templates/save", bytes.NewReader(okTmpl)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching template expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Component file save + CAS
	compPath := "site/components/hero/hero.css"
	compCSS := ".hero { padding: 1rem; }\n"
	_ = mem.SaveFile(context.Background(), "draft", compPath, []byte(compCSS), "init comp")
	compSHA1 := gitstore.ContentSHA([]byte(compCSS))

	staleComp, _ := json.Marshal(map[string]any{"path": compPath, "content": ".hero { padding: 2rem; }\n", "expected_sha": "bad-sha"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/components/save", bytes.NewReader(staleComp)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale component expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	okComp, _ := json.Marshal(map[string]any{"path": compPath, "content": ".hero { padding: 3rem; }\n", "expected_sha": compSHA1})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/components/save", bytes.NewReader(okComp)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching component expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Forms save + CAS (Git storage)
	formObj := forms.Form{
		ID:    "contact-us",
		Title: "Contact v1",
		Fields: []forms.Field{
			{Name: "email", Label: "Email", Type: "email", Required: true},
		},
	}
	save1Body, _ := json.Marshal(formObj)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/forms/contact-us", bytes.NewReader(save1Body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving initial form, got %d: %s", rec.Code, rec.Body.String())
	}
	var save1Resp struct {
		SHA string `json:"sha"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &save1Resp)
	if save1Resp.SHA == "" {
		t.Fatalf("expected sha in form save response")
	}

	// Stale expected_sha -> 409
	staleFormBody, _ := json.Marshal(map[string]any{
		"id":           "contact-us",
		"title":        "Contact stale",
		"fields":       formObj.Fields,
		"expected_sha": "stale-form-sha",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/forms/contact-us", bytes.NewReader(staleFormBody)))
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on stale form expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}

	// Matching expected_sha -> 200
	okFormBody, _ := json.Marshal(map[string]any{
		"id":           "contact-us",
		"title":        "Contact v2",
		"fields":       formObj.Fields,
		"expected_sha": save1Resp.SHA,
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/forms/contact-us", bytes.NewReader(okFormBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching form expected_sha, got %d: %s", rec.Code, rec.Body.String())
	}
}
