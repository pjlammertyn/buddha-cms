package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/gitstore"
)

func TestReviewDiffFiltersOutNonCMSFiles(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	// Commit both CMS-managed files and non-CMS code/infra files to Draft.
	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Dr. Jan Updated\n---\n\nBio.\n"), "content edit")
	_ = srv.store.SaveFile(ctx, "draft", "templates/blocks/hero.html", []byte("<section>Hero</section>"), "template edit")
	_ = srv.store.SaveFile(ctx, "draft", "styles/themes/light.css", []byte("body{}"), "css edit")
	_ = srv.store.SaveFile(ctx, "draft", "internal/gitstore/gitlab.go", []byte("package gitstore\n"), "go code")
	_ = srv.store.SaveFile(ctx, "draft", "frontend/src/styles/admin.css", []byte(".x{}"), "frontend code")
	_ = srv.store.SaveFile(ctx, "draft", "templates_admin/index.html", []byte("<div>admin</div>"), "admin template")
	_ = srv.store.SaveFile(ctx, "draft", ".gitlab-ci.yml", []byte("stages: []\n"), "ci config")
	_ = srv.store.SaveFile(ctx, "draft", "README.md", []byte("# Docs\n"), "docs")

	req := httptest.NewRequest(http.MethodGet, "/api/review/diff", nil)
	rec := httptest.NewRecorder()
	srv.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var diff gitstore.BranchDiff
	if err := json.Unmarshal(rec.Body.Bytes(), &diff); err != nil {
		t.Fatalf("decode diff: %v", err)
	}

	got := make(map[string]bool, len(diff.Files))
	for _, f := range diff.Files {
		got[f.Path] = true
	}
	for _, want := range []string{"content/doctors/dr-jan.md", "templates/blocks/hero.html", "styles/themes/light.css"} {
		if !got[want] {
			t.Errorf("expected CMS-managed file %q in review diff, got %v", want, got)
		}
	}
	for _, hidden := range []string{"internal/gitstore/gitlab.go", "frontend/src/styles/admin.css", "templates_admin/index.html", ".gitlab-ci.yml", "README.md"} {
		if got[hidden] {
			t.Errorf("did not expect non-CMS file %q in review diff", hidden)
		}
	}
}

func TestReviewRevertSingleAndAllChanges(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	origJan, err := srv.store.GetFile(ctx, "live", "content/doctors/dr-jan.md")
	if err != nil {
		t.Fatalf("read Live dr-jan: %v", err)
	}
	origCardio, err := srv.store.GetFile(ctx, "live", "content/specialisms/cardiology.md")
	if err != nil {
		t.Fatalf("read Live cardiology: %v", err)
	}

	// Create 1 modified, 1 added, and 1 deleted file on Draft.
	if err := srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Dr. Jan Edited\n---\n\nChanged.\n"), "edit"); err != nil {
		t.Fatalf("save modified: %v", err)
	}
	if err := srv.store.SaveFile(ctx, "draft", "content/doctors/dr-new.md", []byte("---\ntitle: Dr. New\n---\n\nNew.\n"), "add"); err != nil {
		t.Fatalf("save added: %v", err)
	}
	if err := srv.store.CommitBatch(ctx, "draft", []gitstore.BatchFile{{Path: "content/specialisms/cardiology.md", Delete: true}}, "delete"); err != nil {
		t.Fatalf("delete cardiology: %v", err)
	}

	h := srv.routes()

	// 1. Revert single modified file -> restored to Live content, other 2 remain.
	req := httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(`{"paths":["content/doctors/dr-jan.md"]}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 reverting modified file, got %d: %s", rec.Code, rec.Body.String())
	}
	draftJan, err := srv.store.GetFile(ctx, "draft", "content/doctors/dr-jan.md")
	if err != nil || string(draftJan.Content) != string(origJan.Content) {
		t.Fatalf("expected dr-jan.md restored to Live content, got err=%v content=%q", err, string(draftJan.Content))
	}

	// Verify /api/review/diff now has 2 pending files.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/review/diff", nil))
	var diff gitstore.BranchDiff
	if err := json.Unmarshal(rec.Body.Bytes(), &diff); err != nil {
		t.Fatalf("decode diff: %v", err)
	}
	if len(diff.Files) != 2 {
		t.Fatalf("expected 2 remaining diff files, got %d: %+v", len(diff.Files), diff.Files)
	}

	// 2. Revert single added file -> deleted from Draft.
	req = httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(`{"paths":["content/doctors/dr-new.md"]}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 reverting added file, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := srv.store.GetFile(ctx, "draft", "content/doctors/dr-new.md"); !errors.Is(err, gitstore.ErrNotFound) {
		t.Fatalf("expected dr-new.md to be deleted from Draft, got err=%v", err)
	}

	// 3. Revert remaining deleted file via all=true -> restored from Live, diff becomes empty.
	req = httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(`{"all":true}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 reverting all remaining files, got %d: %s", rec.Code, rec.Body.String())
	}
	draftCardio, err := srv.store.GetFile(ctx, "draft", "content/specialisms/cardiology.md")
	if err != nil || string(draftCardio.Content) != string(origCardio.Content) {
		t.Fatalf("expected cardiology.md restored to Live content, got err=%v", err)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/review/diff", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &diff); err != nil {
		t.Fatalf("decode diff: %v", err)
	}
	if len(diff.Files) != 0 {
		t.Fatalf("expected 0 diff files after revert all, got %d: %+v", len(diff.Files), diff.Files)
	}
}

func TestReviewRevertValidationAndRBAC(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	// Seed a pending change to permissions.yaml and a normal content file.
	_ = srv.store.SaveFile(ctx, "draft", "content/permissions.yaml", []byte("publish:\n  allow:\n    roles: [cms.admin]\n"), "perms")
	_ = srv.store.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Dr. Jan Edited\n---\n\nBio.\n"), "edit")

	h := srv.routes()

	cases := []struct {
		name string
		body string
		want int
	}{
		{"empty", `{}`, http.StatusBadRequest},
		{"non_cms_path", `{"paths":["README.md"]}`, http.StatusBadRequest},
		{"path_traversal", `{"paths":["../secret"]}`, http.StatusBadRequest},
		{"permissions_forbidden", `{"paths":["content/permissions.yaml"]}`, http.StatusForbidden},
		{"site_permissions_forbidden", `{"paths":["site/content/permissions.yaml"]}`, http.StatusForbidden},
		{"not_pending", `{"paths":["content/specialisms/cardiology.md"]}`, http.StatusNotFound},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: expected status %d, got %d: %s", tc.name, tc.want, rec.Code, rec.Body.String())
		}
	}

	// Enable OIDC RBAC and verify only publish role can revert.
	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.auth = authn
	h = srv.routes()

	payload := []byte(`{"paths":["content/doctors/dr-jan.md"]}`)

	// Editor without publish role -> 403
	req := httptest.NewRequest(http.MethodPost, "/api/review/revert", bytes.NewReader(payload))
	_ = authn.SetTestSessionCookie(req, auth.UserSession{Sub: "e1", Claims: map[string]any{"roles": []string{"cms.editor"}}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for editor without publish role, got %d: %s", rec.Code, rec.Body.String())
	}

	// Admin with publish role -> 200
	req = httptest.NewRequest(http.MethodPost, "/api/review/revert", bytes.NewReader(payload))
	_ = authn.SetTestSessionCookie(req, auth.UserSession{Sub: "a1", Claims: map[string]any{"roles": []string{"cms.admin"}}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin with publish role, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestReviewRevertInvalidatesMediaCache(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	liveManifest := []byte("- base: /static/uploads/old\n  slug: old-img\n  filename: old.webp\n  kind: image\n  url: /static/uploads/old/800w.webp\n")
	draftManifest := []byte("- base: /static/uploads/old\n  slug: old-img\n  filename: old.webp\n  kind: image\n  url: /static/uploads/old/800w.webp\n- base: /static/uploads/new\n  slug: new-img\n  filename: new.webp\n  kind: image\n  url: /static/uploads/new/800w.webp\n")

	if err := srv.store.SaveFile(ctx, "live", "site/content/media.yaml", liveManifest, "seed live media"); err != nil {
		t.Fatalf("save Live media manifest: %v", err)
	}
	if err := srv.store.SaveFile(ctx, "draft", "site/content/media.yaml", draftManifest, "seed draft media"); err != nil {
		t.Fatalf("save Draft media manifest: %v", err)
	}

	h := srv.routes()

	// 1. Warm media cache from Draft (2 items)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/media", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/media failed: %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []struct {
			Slug string `json:"slug"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /api/media: %v", err)
	}
	if len(listResp.Items) != 2 {
		t.Fatalf("expected 2 cached Draft media items before revert, got %d", len(listResp.Items))
	}

	// 2. Revert site/content/media.yaml via /api/review/revert
	req := httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(`{"paths":["site/content/media.yaml"]}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/review/revert failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Verify GET /api/media immediately reflects Live manifest (1 item)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/media", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/media after revert failed: %d: %s", rec.Code, rec.Body.String())
	}
	listResp.Items = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /api/media after revert: %v", err)
	}
	if len(listResp.Items) != 1 || listResp.Items[0].Slug != "old-img" {
		t.Fatalf("expected 1 media item (old-img) after revert, got %+v", listResp.Items)
	}
}

func TestReviewRevertValidatesWidgetTypeScript(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	badWidget := []byte("export const leak = import.meta.env;\n")
	cleanWidget := []byte("export class BadWidget {}\n")
	if err := srv.store.SaveFile(ctx, "live", "site/widgets/bad/bad.ts", badWidget, "seed live bad widget"); err != nil {
		t.Fatalf("save live widget: %v", err)
	}
	if err := srv.store.SaveFile(ctx, "draft", "site/widgets/bad/bad.ts", cleanWidget, "seed draft clean widget"); err != nil {
		t.Fatalf("save draft widget: %v", err)
	}

	h := srv.routes()
	req := httptest.NewRequest(http.MethodPost, "/api/review/revert", strings.NewReader(`{"paths":["site/widgets/bad/bad.ts"]}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when reverting to unsafe Live widget TS, got %d: %s", rec.Code, rec.Body.String())
	}

	draftFC, err := srv.store.GetFile(ctx, "draft", "site/widgets/bad/bad.ts")
	if err != nil || string(draftFC.Content) != string(cleanWidget) {
		t.Fatalf("expected Draft widget untouched after rejected revert, got err=%v content=%q", err, string(draftFC.Content))
	}
}
