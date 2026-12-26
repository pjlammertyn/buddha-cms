package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

func newTestCMSServer(t *testing.T) *cmsServer {
	t.Helper()
	// Seed explicitly in-memory so the test is independent of working directory and ./site.
	mem, _ := gitstore.NewMemoryProvider()
	ctx := t.Context()
	_ = mem.SaveFile(ctx, "live", "schemas/specialism.yaml", []byte("name: specialism\nlabel: Specialism\nfolder: content/specialisms\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "schemas/specialism.yaml", []byte("name: specialism\nlabel: Specialism\nfolder: content/specialisms\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed")
	doctorSchemaYAML := []byte("name: doctor\nlabel: Doctor\nfolder: content/doctors\nfields:\n  - name: title\n    label: Title\n    type: text\n  - name: specialisms\n    label: Specialisms\n    type: multiselect\n    relation: specialisms\n")
	_ = mem.SaveFile(ctx, "live", "schemas/doctor.yaml", doctorSchemaYAML, "seed")
	_ = mem.SaveFile(ctx, "draft", "schemas/doctor.yaml", doctorSchemaYAML, "seed")
	_ = mem.SaveFile(ctx, "live", "content/specialisms/cardiology.md", []byte("---\ntitle: Cardiology\n---\n\nHeart.\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "content/specialisms/cardiology.md", []byte("---\ntitle: Cardiology\n---\n\nHeart.\n"), "seed")
	_ = mem.SaveFile(ctx, "live", "content/doctors/dr-jan.md", []byte("---\ntitle: Dr. Jan\nspecialisms: [cardiology]\n---\n\nBio.\n"), "seed")
	_ = mem.SaveFile(ctx, "draft", "content/doctors/dr-jan.md", []byte("---\ntitle: Dr. Jan\nspecialisms: [cardiology]\n---\n\nBio.\n"), "seed")

	rend, err := renderer.New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("renderer.New failed: %v", err)
	}

	return &cmsServer{
		store:       mem,
		rend:        rend,
		draftBranch: "draft",
		liveBranch:  "live",
	}
}

func TestCMSWorkflowPreviewSaveUploadDiffPublish(t *testing.T) {
	srv := newTestCMSServer(t)
	h := srv.routes()

	// 1. Live Draft preview (using default fallback route /nl/doctors/dr-jan/)
	req := httptest.NewRequest(http.MethodGet, "/nl/doctors/dr-jan/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Dr. Jan") {
		t.Fatalf("expected 200 doctor preview, got %d", rec.Code)
	}

	// 2. Save entity with broken relation -> 422
	badPayload := `{"frontmatter":{"title":"Dr. Test","specialisms":["missing"]},"body":"Hi"}`
	req = httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-test", strings.NewReader(badPayload))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for broken relation, got %d", rec.Code)
	}

	// 3. Save valid entity -> 200
	goodPayload := `{"frontmatter":{"title":"Dr. Test","specialisms":["cardiology"]},"body":"New bio"}`
	req = httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-test", strings.NewReader(goodPayload))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid save, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Upload image -> WebP batch commit
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "avatar.png")
	img := image.NewRGBA(image.Rect(0, 0, 500, 500))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	_ = png.Encode(fw, img)
	_ = mw.WriteField("slug", "dr-test")
	_ = mw.WriteField("alt", "Dr. Test")
	_ = mw.Close()

	req = httptest.NewRequest(http.MethodPost, "/api/media/upload", &mpBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for upload, got %d: %s", rec.Code, rec.Body.String())
	}
	var asset content.ImageAsset
	_ = json.Unmarshal(rec.Body.Bytes(), &asset)
	if len(asset.Widths) != 4 || asset.Widths[0] != 64 || asset.Widths[1] != 200 || asset.Widths[2] != 400 || asset.Widths[3] != 500 {
		t.Fatalf("unexpected uploaded asset widths: %+v", asset)
	}

	// 5. Diff Draft vs Live
	req = httptest.NewRequest(http.MethodGet, "/api/review/diff", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dr-test.md") {
		t.Fatalf("expected diff to include dr-test.md, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Publish Draft -> Live
	req = httptest.NewRequest(http.MethodPost, "/api/review/publish", strings.NewReader(`{"title":"Publish"}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"merged":true`) {
		t.Fatalf("expected merged PR, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestEntityOptimisticConcurrencyExpectedSHAAndIfMatch(t *testing.T) {
	srv := newTestCMSServer(t)
	h := srv.routes()

	// GET returns sha, matching ETag, and Cache-Control: no-store.
	getReq := httptest.NewRequest(http.MethodGet, "/api/cms/entities/doctor/dr-jan", nil)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET dr-jan failed: %d %s", getRec.Code, getRec.Body.String())
	}
	if getRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected Cache-Control: no-store, got %q", getRec.Header().Get("Cache-Control"))
	}
	var getBody struct {
		SHA string `json:"sha"`
	}
	_ = json.Unmarshal(getRec.Body.Bytes(), &getBody)
	if getBody.SHA == "" {
		t.Fatalf("expected non-empty sha in GET response: %s", getRec.Body.String())
	}
	if getRec.Header().Get("ETag") != `"`+getBody.SHA+`"` {
		t.Fatalf("expected ETag %q, got %q", `"`+getBody.SHA+`"`, getRec.Header().Get("ETag"))
	}
	sha1 := getBody.SHA

	// Editor A saves with matching expected_sha -> 200 and new sha2.
	saveAReq := httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-jan",
		strings.NewReader(`{"frontmatter":{"title":"Dr. Jan Editor A","specialisms":["cardiology"]},"body":"A","expected_sha":"`+sha1+`"}`))
	saveARec := httptest.NewRecorder()
	h.ServeHTTP(saveARec, saveAReq)
	if saveARec.Code != http.StatusOK {
		t.Fatalf("Editor A save failed: %d %s", saveARec.Code, saveARec.Body.String())
	}
	var saveABody struct {
		SHA string `json:"sha"`
	}
	_ = json.Unmarshal(saveARec.Body.Bytes(), &saveABody)
	sha2 := saveABody.SHA
	if sha2 == "" || sha2 == sha1 {
		t.Fatalf("expected new sha2 != sha1, got sha1=%q sha2=%q", sha1, sha2)
	}
	if saveARec.Header().Get("ETag") != `"`+sha2+`"` {
		t.Fatalf("expected ETag %q on save response, got %q", `"`+sha2+`"`, saveARec.Header().Get("ETag"))
	}

	// Editor B saves with stale expected_sha -> 409 Conflict with current_sha & metadata.
	saveBReq := httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-jan",
		strings.NewReader(`{"frontmatter":{"title":"Dr. Jan Editor B","specialisms":["cardiology"]},"body":"B","expected_sha":"`+sha1+`"}`))
	saveBRec := httptest.NewRecorder()
	h.ServeHTTP(saveBRec, saveBReq)
	if saveBRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on stale expected_sha, got %d: %s", saveBRec.Code, saveBRec.Body.String())
	}
	var conflictBody struct {
		Conflict    bool   `json:"conflict"`
		ExpectedSHA string `json:"expected_sha"`
		CurrentSHA  string `json:"current_sha"`
		LastAuthor  string `json:"last_author"`
	}
	_ = json.Unmarshal(saveBRec.Body.Bytes(), &conflictBody)
	if !conflictBody.Conflict || conflictBody.ExpectedSHA != sha1 || conflictBody.CurrentSHA != sha2 || conflictBody.LastAuthor == "" {
		t.Fatalf("unexpected 409 conflict payload: %+v (%s)", conflictBody, saveBRec.Body.String())
	}

	// Stale If-Match header -> 409 Conflict.
	staleHdrReq := httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-jan",
		strings.NewReader(`{"frontmatter":{"title":"Stale","specialisms":["cardiology"]},"body":"B"}`))
	staleHdrReq.Header.Set("If-Match", `"`+sha1+`"`)
	staleHdrRec := httptest.NewRecorder()
	h.ServeHTTP(staleHdrRec, staleHdrReq)
	if staleHdrRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on stale If-Match, got %d", staleHdrRec.Code)
	}

	// Matching If-Match header (including weak prefix) -> 200 OK.
	okHdrReq := httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-jan",
		strings.NewReader(`{"frontmatter":{"title":"Dr. Jan Editor B Updated","specialisms":["cardiology"]},"body":"B2"}`))
	okHdrReq.Header.Set("If-Match", `W/"`+sha2+`"`)
	okHdrRec := httptest.NewRecorder()
	h.ServeHTTP(okHdrRec, okHdrReq)
	if okHdrRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on matching If-Match, got %d: %s", okHdrRec.Code, okHdrRec.Body.String())
	}

	// Create-only with If-None-Match: * succeeds once and conflicts on second attempt.
	newReq1 := httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-new",
		strings.NewReader(`{"frontmatter":{"title":"Dr. New","specialisms":["cardiology"]},"body":"New"}`))
	newReq1.Header.Set("If-None-Match", "*")
	newRec1 := httptest.NewRecorder()
	h.ServeHTTP(newRec1, newReq1)
	if newRec1.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on first create-only save, got %d: %s", newRec1.Code, newRec1.Body.String())
	}
	newReq2 := httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-new",
		strings.NewReader(`{"frontmatter":{"title":"Dr. New Dup","specialisms":["cardiology"]},"body":"Dup"}`))
	newReq2.Header.Set("If-None-Match", "*")
	newRec2 := httptest.NewRecorder()
	h.ServeHTTP(newRec2, newReq2)
	if newRec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on duplicate create-only save, got %d: %s", newRec2.Code, newRec2.Body.String())
	}

	// Unconditional save without expected_sha / If-Match remains backwards-compatible.
	uncondReq := httptest.NewRequest(http.MethodPost, "/api/cms/entities/doctor/dr-jan",
		strings.NewReader(`{"frontmatter":{"title":"Dr. Jan Final","specialisms":["cardiology"]},"body":"Final"}`))
	uncondRec := httptest.NewRecorder()
	h.ServeHTTP(uncondRec, uncondReq)
	if uncondRec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK on unconditional save, got %d: %s", uncondRec.Code, uncondRec.Body.String())
	}
}

func TestOIDCSchemaClaimPermissions(t *testing.T) {
	srv := newTestCMSServer(t)
	_ = srv.store.SaveFile(t.Context(), "draft", "schemas/specialism.yaml", []byte("name: specialism\nlabel: Specialism\nfolder: content/specialisms\npermissions:\n  read:\n    roles: [cms.reader, cms.editor]\n  write:\n    roles: [cms.editor]\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed")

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

	// 1. Unauthenticated -> 401
	req := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when unauthenticated, got %d", rec.Code)
	}

	// 2. Reader can GET specialism, but POST returns 403
	req = httptest.NewRequest(http.MethodGet, "/api/cms/entities/specialism/cardiology", nil)
	_ = authn.SetTestSessionCookie(req, auth.UserSession{Sub: "r1", Claims: map[string]any{"roles": []string{"cms.reader"}}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reader GET, got %d: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/api/cms/entities/specialism/neurology", strings.NewReader(`{"frontmatter":{"title":"Neurology"},"body":"Brain"}`))
	_ = authn.SetTestSessionCookie(req, auth.UserSession{Sub: "r1", Claims: map[string]any{"roles": []string{"cms.reader"}}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reader POST, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Editor can POST specialism -> 200
	req = httptest.NewRequest(http.MethodPost, "/api/cms/entities/specialism/neurology", strings.NewReader(`{"frontmatter":{"title":"Neurology"},"body":"Brain"}`))
	_ = authn.SetTestSessionCookie(req, auth.UserSession{Sub: "e1", Claims: map[string]any{"roles": []string{"cms.editor"}}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for editor POST, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Signed-in user with NO roles only sees the dashboard no-roles notice (no Studio/Media tiles),
	// is blocked (403) on role-gated Admin/Studio/Media/Review APIs & pages, restricted schemas, and writes.
	_ = srv.store.SaveFile(t.Context(), "draft", "content/permissions.yaml", []byte("media:\n  allow:\n    roles: [cms.editor, cms.admin]\nschemas:\n  allow:\n    roles: [cms.admin]\ntemplates:\n  allow:\n    roles: [cms.admin]\ncss:\n  allow:\n    roles: [cms.admin]\npublish:\n  allow:\n    roles: [cms.admin]\n"), "seed perms")
	noRoleSess := auth.UserSession{Sub: "norole", Email: "norole@example.com", Claims: map[string]any{"email": "norole@example.com"}}

	req = httptest.NewRequest(http.MethodGet, "/admin/", nil)
	_ = authn.SetTestSessionCookie(req, noRoleSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /admin/ for no-role user, got %d: %s", rec.Code, rec.Body.String())
	}
	adminBody := rec.Body.String()
	if !strings.Contains(adminBody, "admin-no-roles-notice") {
		t.Fatalf("expected no-roles notice on /admin/ for user without roles")
	}
	if strings.Contains(adminBody, `href="/admin/media/"`) || strings.Contains(adminBody, `href="/admin/templates/"`) {
		t.Fatalf("expected Studio/Media tiles hidden on /admin/ for user without roles")
	}

	for _, path := range []string{"/admin/media/", "/admin/templates/", "/admin/schemas/", "/admin/css/", "/api/media", "/api/media/references", "/api/admin/schemas", "/api/admin/templates", "/api/admin/css", "/api/review/diff"} {
		req = httptest.NewRequest(http.MethodGet, path, nil)
		_ = authn.SetTestSessionCookie(req, noRoleSess)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for no-role user on GET %s, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	// Schema with explicit permissions.read claims and all schema/entity routes must deny no-role users (403).
	for _, path := range []string{
		"/api/cms/schemas",
		"/api/cms/entities/specialism/cardiology",
		"/admin/settings/",
		"/admin/entities/specialism/",
		"/admin/entities/specialism/new",
		"/admin/entities/specialism/edit/cardiology",
	} {
		req = httptest.NewRequest(http.MethodGet, path, nil)
		_ = authn.SetTestSessionCookie(req, noRoleSess)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for no-role user on GET %s, got %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	previewNoRole := httptest.NewRequest(http.MethodPost, "/api/cms/entities/specialism/cardiology/preview", strings.NewReader(`{"frontmatter":{"title":"X"},"body":""}`))
	previewNoRole.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(previewNoRole, noRoleSess)
	previewNoRoleRec := httptest.NewRecorder()
	h.ServeHTTP(previewNoRoleRec, previewNoRole)
	if previewNoRoleRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for no-role user on POST preview, got %d: %s", previewNoRoleRec.Code, previewNoRoleRec.Body.String())
	}

	// Assigned-role reader can read unrestricted Studio/Media APIs, while restricted schema files
	// and permissions.yaml are omitted from /api/review/diff and /api/media/references.
	_ = srv.store.SaveFile(t.Context(), "draft", "schemas/secret.yaml", []byte("name: secret\nlabel: Secret\nfolder: content/secrets\npermissions:\n  read:\n    roles: [cms.admin]\nfields:\n  - name: title\n    type: text\n"), "seed secret schema")
	_ = srv.store.SaveFile(t.Context(), "draft", "content/media.yaml", []byte("- base: /static/media_lib/shared-1234\n  slug: shared\n  kind: image\n  widths: [400]\n  alt: Shared\n"), "seed media manifest")
	_ = srv.store.SaveFile(t.Context(), "live", "content/secrets/conf.md", []byte("---\ntitle: Secret Live\n---\n/static/media_lib/shared-1234/photo.webp\n"), "seed live secret")
	_ = srv.store.SaveFile(t.Context(), "draft", "content/secrets/conf.md", []byte("---\ntitle: Secret Draft\n---\n/static/media_lib/shared-1234/photo.webp\n"), "seed draft secret")
	_ = srv.store.SaveFile(t.Context(), "draft", "content/specialisms/cardiology.md", []byte("---\ntitle: Cardiology Draft\n---\n/static/media_lib/shared-1234/photo.webp\n"), "seed draft cardio")
	readerSess := auth.UserSession{Sub: "r1", Email: "reader@example.com", Claims: map[string]any{"roles": []string{"cms.reader"}}}
	for _, path := range []string{"/api/admin/schemas", "/api/media", "/api/review/diff"} {
		req = httptest.NewRequest(http.MethodGet, path, nil)
		_ = authn.SetTestSessionCookie(req, readerSess)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 for reader on GET %s, got %d: %s", path, rec.Code, rec.Body.String())
		}
		if path == "/api/review/diff" {
			diffBody := rec.Body.String()
			if !strings.Contains(diffBody, "content/specialisms/cardiology.md") {
				t.Fatalf("expected accessible specialism diff for reader, got: %s", diffBody)
			}
			if strings.Contains(diffBody, "content/secrets/conf.md") {
				t.Fatalf("expected restricted secret diff omitted for reader, got: %s", diffBody)
			}
			if strings.Contains(diffBody, "content/permissions.yaml") {
				t.Fatalf("expected permissions.yaml omitted from diff for reader, got: %s", diffBody)
			}
		}
	}
	req = httptest.NewRequest(http.MethodGet, "/api/media/references?base=/static/media_lib/shared-1234", nil)
	_ = authn.SetTestSessionCookie(req, readerSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reader on GET /api/media/references, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "content/specialisms/cardiology.md") {
		t.Fatalf("expected accessible specialism reference in /api/media/references, got: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "content/secrets/conf.md") || strings.Contains(rec.Body.String(), "Secret Draft") {
		t.Fatalf("expected restricted secret reference omitted from /api/media/references, got: %s", rec.Body.String())
	}

	// User WITH a role should NOT see the no-roles banner on /admin/.
	req = httptest.NewRequest(http.MethodGet, "/admin/", nil)
	_ = authn.SetTestSessionCookie(req, auth.UserSession{Sub: "e1", Email: "editor@example.com", Claims: map[string]any{"roles": []string{"cms.editor"}}})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /admin/ for editor, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "admin-no-roles-notice") {
		t.Fatalf("did not expect no-roles notice for user with assigned roles")
	}

	// Write endpoints must return 403 for no-role user.
	writeChecks := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/cms/entities/specialism/test-ro", `{"frontmatter":{"title":"Blocked"},"body":""}`},
		{http.MethodPost, "/api/admin/schemas/specialism", `{"content":"name: specialism\n"}`},
		{http.MethodPost, "/api/admin/css/save", `{"path":"styles/themes/light.css","content":"body{}"}`},
		{http.MethodPost, "/api/review/publish", `{}`},
	}
	for _, tc := range writeChecks {
		req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		_ = authn.SetTestSessionCookie(req, noRoleSess)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for no-role user on %s %s, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestSchemaWriteDeniedByDefaultForReaderWhenSchemaOmitsWriteList(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	// Seed page schema with NO permissions.write block and settings schema with NO permissions block.
	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/page.yaml", []byte("name: page\nlabel: Page\nfolder: site/content/pages\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed page schema")
	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/settings.yaml", []byte("name: settings\nlabel: Settings\nfolder: site/content\nsingleton: true\nfile: site/content/settings.yaml\nfields:\n  - name: site_title\n    label: Site Title\n    type: text\n"), "seed settings schema")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/pages/home.md", []byte("---\ntitle: Home v1\n---\n\nInitial.\n"), "v1 page")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/pages/home.md", []byte("---\ntitle: Home v2\n---\n\nUpdated.\n"), "v2 page")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
content_types:
  page:
    allow:
      roles: [cms.reader, cms.editor, cms.admin]
  settings:
    allow:
      roles: [cms.admin]
`), "seed permissions")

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

	readerSess := auth.UserSession{Sub: "r1", Claims: map[string]any{"roles": []string{"cms.reader"}}}
	editorSess := auth.UserSession{Sub: "e1", Claims: map[string]any{"roles": []string{"cms.editor"}}}
	adminSess := auth.UserSession{Sub: "a1", Claims: map[string]any{"roles": []string{"cms.admin"}}}

	// 1. Reader can still read page entity.
	req := httptest.NewRequest(http.MethodGet, "/api/cms/entities/page/home", nil)
	_ = authn.SetTestSessionCookie(req, readerSess)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reader GET page/home, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Reader sees page with can_write=false in /api/cms/schemas and does NOT see admin-only settings.
	req = httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	_ = authn.SetTestSessionCookie(req, readerSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reader GET /api/cms/schemas, got %d: %s", rec.Code, rec.Body.String())
	}
	var schemasResp struct {
		Schemas []struct {
			Name     string `json:"name"`
			CanWrite bool   `json:"can_write"`
		} `json:"schemas"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &schemasResp); err != nil {
		t.Fatalf("decode /api/cms/schemas: %v", err)
	}
	sawPage := false
	for _, sc := range schemasResp.Schemas {
		if sc.Name == "settings" {
			t.Fatal("expected settings schema hidden from cms.reader by content_types.settings")
		}
		if sc.Name == "page" {
			sawPage = true
			if sc.CanWrite {
				t.Fatal("expected page schema can_write=false when permissions.write is omitted")
			}
		}
	}
	if !sawPage {
		t.Fatal("expected page schema visible to cms.reader")
	}

	// 3. Reader is denied save, delete, new-entity page, and history restore on page.
	req = httptest.NewRequest(http.MethodGet, "/api/admin/history?path=site/content/pages/home.md", nil)
	_ = authn.SetTestSessionCookie(req, readerSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reader history GET, got %d: %s", rec.Code, rec.Body.String())
	}
	var hist struct {
		Commits []struct {
			SHA string `json:"sha"`
		} `json:"commits"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &hist)
	if len(hist.Commits) < 2 {
		t.Fatalf("expected >=2 commits for home.md, got %+v", hist)
	}
	restoreBody, _ := json.Marshal(map[string]string{"path": "site/content/pages/home.md", "ref": hist.Commits[1].SHA})

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/cms/entities/page/home", `{"frontmatter":{"title":"Hacked"},"body":""}`},
		{http.MethodDelete, "/api/cms/entities/page/home", ``},
		{http.MethodGet, "/admin/entities/page/new", ``},
		{http.MethodPost, "/api/admin/history/restore", string(restoreBody)},
	} {
		req = httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		_ = authn.SetTestSessionCookie(req, readerSess)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for cms.reader on %s %s, got %d: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 4. Even cms.editor and cms.admin are denied writes/deletes when permissions.write is omitted.
	for _, tc := range []struct {
		label string
		sess  auth.UserSession
	}{
		{"cms.editor", editorSess},
		{"cms.admin", adminSess},
	} {
		for _, op := range []struct {
			method string
			body   string
		}{
			{http.MethodPost, `{"frontmatter":{"title":"Should Fail"},"body":""}`},
			{http.MethodDelete, ``},
		} {
			req = httptest.NewRequest(op.method, "/api/cms/entities/page/home", strings.NewReader(op.body))
			if op.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			_ = authn.SetTestSessionCookie(req, tc.sess)
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 for %s on %s /api/cms/entities/page/home without permissions.write, got %d: %s", tc.label, op.method, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestSchemaAliasBypassAndCollisionEscalationBlocked(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/settings.yaml", []byte("name: settings\nlabel: Settings\nfolder: site/content\nsingleton: true\nfile: site/content/settings.yaml\npermissions:\n  read:\n    roles: [cms.reader, cms.admin]\n  write:\n    roles: [cms.admin]\nfields:\n  - name: site_title\n    label: Site Title\n    type: text\n"), "seed settings schema")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/settings.yaml", []byte("site_title: Secret\n"), "seed settings")
	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/person.yaml", []byte("name: person\nlabel: Person\nfolder: site/content/people\npermissions:\n  read:\n    roles: [cms.reader, cms.editor, cms.admin]\n  write:\n    roles: [cms.editor, cms.admin]\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed person schema")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/people/alice.md", []byte("---\ntitle: Alice\n---\n\nBio.\n"), "seed alice")
	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/page.yaml", []byte("name: page\nlabel: Page\nfolder: site/content/pages\npermissions:\n  read:\n    roles: [cms.reader, cms.editor, cms.admin]\n  write:\n    roles: [cms.editor, cms.admin]\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed page schema")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
schemas:
  allow:
    roles: [cms.developer, cms.admin]
content_types:
  settings:
    allow:
      roles: [cms.admin]
  person:
    allow:
      roles: [cms.editor, cms.admin]
  page:
    allow:
      roles: [cms.reader, cms.editor, cms.admin]
`), "seed permissions")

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

	readerSess := auth.UserSession{Sub: "r1", Claims: map[string]any{"roles": []string{"cms.reader"}}}
	devSess := auth.UserSession{Sub: "d1", Claims: map[string]any{"roles": []string{"cms.developer"}}}

	// 1. FolderBase alias ("content" for settings, "people" for person) must NOT bypass content_types rules.
	for _, ep := range []string{
		"/api/cms/entities/content/site",
		"/api/cms/entities/person/alice",
		"/api/cms/entities/people/alice",
	} {
		req := httptest.NewRequest(http.MethodGet, ep, nil)
		_ = authn.SetTestSessionCookie(req, readerSess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for cms.reader on aliased GET %s, got %d: %s", ep, rec.Code, rec.Body.String())
		}
	}
	if allowed, err := srv.checkSchemaAccessByClaims(ctx, readerSess.Claims, "people", false); err != nil || allowed {
		t.Fatalf("expected collab checkSchemaAccessByClaims(people) denied for cms.reader, got allowed=%v err=%v", allowed, err)
	}

	// 2. cms.developer cannot save a second singleton targeting site/content/settings.yaml.
	badSettingsSchema, _ := json.Marshal(map[string]string{
		"content": "name: siteconfig\nlabel: Site Config\nfolder: site/content\nsingleton: true\nfile: site/content/settings.yaml\npermissions:\n  write:\n    roles: [cms.developer]\nfields:\n  - name: site_title\n    type: text\n",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/schemas/siteconfig", bytes.NewReader(badSettingsSchema))
	req.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(req, devSess)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden {
		t.Fatalf("expected 400/403 saving second settings singleton, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. cms.developer cannot save a second collection schema colliding with existing folder site/content/pages.
	dupFolderSchema, _ := json.Marshal(map[string]string{
		"content": "name: pagealias\nlabel: Page Alias\nfolder: content/pages\npermissions:\n  write:\n    roles: [cms.developer]\nfields:\n  - name: title\n    type: text\n",
	})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/schemas/pagealias", bytes.NewReader(dupFolderSchema))
	req.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(req, devSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 saving duplicate folder schema, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMediaDeleteUsageCheckAndSuccess(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	// Seed media.yaml with one in-use logo (referenced in templates/header.html) and one unused image
	manifest := []byte(`- base: /static/media_lib/site-logo-a1b2c3d4
  url: /static/media_lib/site-logo-a1b2c3d4/site-logo.svg
  kind: file
  filename: site-logo.svg
  mime_type: image/svg+xml
  alt: Site Logo
  slug: site-logo
  created_at: "2026-11-27T09:00:00Z"
- base: /static/media_lib/unused-photo-deadbeef
  widths: [400]
  alt: Unused Photo
  slug: unused-photo
  created_at: "2026-11-27T08:00:00Z"
`)
	_ = srv.store.SaveFile(ctx, "draft", "content/media.yaml", manifest, "seed media")
	_ = srv.store.SaveFile(ctx, "draft", "templates/header.html", []byte(`<img src="/static/media_lib/site-logo-a1b2c3d4/site-logo.svg">`), "seed header")
	_ = srv.store.SaveFile(ctx, "draft", "media_lib/unused-photo-deadbeef/400w.webp", []byte("webp"), "seed unused")
	srv.templatesDir = filepath.Join("..", "..", "testdata", "site", "templates")
	h := srv.routes()

	// 1. Attempting to delete logo referenced in templates/header.html -> 409 Conflict with usage list
	req := httptest.NewRequest(http.MethodDelete, "/api/media?base=/static/media_lib/site-logo-a1b2c3d4", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for in-use media, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"in_use":true`) || !strings.Contains(rec.Body.String(), "templates/header.html") {
		t.Fatalf("expected usage list mentioning templates/header.html, got: %s", rec.Body.String())
	}

	// 2. Deleting unused media -> 200 OK
	req = httptest.NewRequest(http.MethodDelete, "/api/media?base=/static/media_lib/unused-photo-deadbeef", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for unused media delete, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"deleted":"/static/media_lib/unused-photo-deadbeef"`) {
		t.Fatalf("unexpected delete response: %s", rec.Body.String())
	}
}

func TestMediaReplaceImageAndDocument(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	manifest := []byte(`- base: /static/media_lib/dr-portrait-11112222
  widths: [64, 200, 768, 1000]
  title: Original Portrait
  alt: Doctor Portrait
  credit: Studio A
  slug: dr-portrait
  created_at: "2026-11-27T09:00:00Z"
- base: /static/media_lib/patient-guide-33334444
  url: /static/media_lib/patient-guide-33334444/patient-guide.pdf
  kind: file
  filename: patient-guide.pdf
  mime_type: application/pdf
  size: 9
  title: Patient Guide
  alt: Patient Guide PDF
  slug: patient-guide
  created_at: "2026-11-27T08:00:00Z"
`)
	_ = srv.store.SaveFile(ctx, "draft", "site/content/media.yaml", manifest, "seed media")
	for _, w := range []string{"64w.webp", "200w.webp", "768w.webp", "1000w.webp"} {
		_ = srv.store.SaveFile(ctx, "draft", "site/media_lib/dr-portrait-11112222/"+w, []byte("old-"+w), "seed variant")
	}
	_ = srv.store.SaveFile(ctx, "draft", "site/media_lib/patient-guide-33334444/patient-guide.pdf", []byte("%PDF-old!"), "seed pdf")
	h := srv.routes()

	// 1. Replace image with smaller PNG (300x300 -> widths [64, 200, 300? no: ResponsiveWidths <= 300 is [64, 200]): obsolete 768w/1000w must be deleted
	var imgBuf bytes.Buffer
	mw := multipart.NewWriter(&imgBuf)
	_ = mw.WriteField("base", "/static/media_lib/dr-portrait-11112222")
	fw, _ := mw.CreateFormFile("file", "new-photo.png")
	img := image.NewRGBA(image.Rect(0, 0, 300, 300))
	img.Set(1, 1, color.RGBA{G: 200, A: 255})
	_ = png.Encode(fw, img)
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/media/replace", &imgBuf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 replacing image, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"base":"/static/media_lib/dr-portrait-11112222"`) ||
		!strings.Contains(rec.Body.String(), `"title":"Original Portrait"`) ||
		!strings.Contains(rec.Body.String(), `"credit":"Studio A"`) {
		t.Fatalf("expected preserved base and metadata in replace response, got: %s", rec.Body.String())
	}
	if _, err := srv.store.GetFile(ctx, "draft", "site/media_lib/dr-portrait-11112222/1000w.webp"); err == nil {
		t.Fatal("expected obsolete 1000w.webp to be deleted from Draft")
	}
	if fc, err := srv.store.GetFile(ctx, "draft", "site/media_lib/dr-portrait-11112222/200w.webp"); err != nil || !strings.HasPrefix(string(fc.Content), "RIFF") {
		t.Fatalf("expected new WebP 200w.webp in Draft, got err=%v", err)
	}

	// 2. Replace PDF document with another local filename -> keeps URL and filename patient-guide.pdf
	var docBuf bytes.Buffer
	docMW := multipart.NewWriter(&docBuf)
	_ = docMW.WriteField("base", "/static/media_lib/patient-guide-33334444")
	docFW, _ := docMW.CreateFormFile("file", "revised-version-v2.pdf")
	newPDF := []byte("%PDF-1.7-brand-new-content")
	_, _ = docFW.Write(newPDF)
	_ = docMW.Close()

	req = httptest.NewRequest(http.MethodPost, "/api/media/replace", &docBuf)
	req.Header.Set("Content-Type", docMW.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 replacing document, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"url":"/static/media_lib/patient-guide-33334444/patient-guide.pdf"`) ||
		!strings.Contains(rec.Body.String(), `"title":"Patient Guide"`) {
		t.Fatalf("expected preserved url and metadata for replaced pdf, got: %s", rec.Body.String())
	}
	fc, err := srv.store.GetFile(ctx, "draft", "site/media_lib/patient-guide-33334444/patient-guide.pdf")
	if err != nil || string(fc.Content) != string(newPDF) {
		t.Fatalf("expected overwritten PDF bytes in Draft store, got %q (err=%v)", string(fc.Content), err)
	}

	// 3. Reject image->PDF, PDF->DOCX, and missing asset
	var badImgBuf bytes.Buffer
	badImgMW := multipart.NewWriter(&badImgBuf)
	_ = badImgMW.WriteField("base", "/static/media_lib/dr-portrait-11112222")
	badImgFW, _ := badImgMW.CreateFormFile("file", "wrong.pdf")
	_, _ = badImgFW.Write([]byte("%PDF-1.4"))
	_ = badImgMW.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/media/replace", &badImgBuf)
	req.Header.Set("Content-Type", badImgMW.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting PDF for image asset, got %d", rec.Code)
	}

	var badDocBuf bytes.Buffer
	badDocMW := multipart.NewWriter(&badDocBuf)
	_ = badDocMW.WriteField("base", "/static/media_lib/patient-guide-33334444")
	badDocFW, _ := badDocMW.CreateFormFile("file", "wrong.docx")
	_, _ = badDocFW.Write([]byte("docx"))
	_ = badDocMW.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/media/replace", &badDocBuf)
	req.Header.Set("Content-Type", badDocMW.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting DOCX for PDF asset, got %d", rec.Code)
	}

	var missBuf bytes.Buffer
	missMW := multipart.NewWriter(&missBuf)
	_ = missMW.WriteField("base", "/static/media_lib/nonexistent-00000000")
	missFW, _ := missMW.CreateFormFile("file", "missing.pdf")
	_, _ = missFW.Write([]byte("%PDF-1.4"))
	_ = missMW.Close()
	req = httptest.NewRequest(http.MethodPost, "/api/media/replace", &missBuf)
	req.Header.Set("Content-Type", missMW.FormDataContentType())
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown media base, got %d", rec.Code)
	}
}

func TestAdminAndSiteAPISeparation(t *testing.T) {
	// 1. By default (no SITE_API_URL), cmd/cms does NOT serve public Site API endpoints (/api/forms/*, /api/health),
	//    only its own /api/cms/health endpoint.
	srv := newTestCMSServer(t)
	h := srv.routes()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cms/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"service":"cms"`) {
		t.Fatalf("expected 200 on /api/cms/health, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/forms/contact", strings.NewReader(`{"fields":{"name":"Ada"}}`)))
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected /api/forms/contact to NOT be served by cmd/cms without SITE_API_URL, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. When SITE_API_URL is set (local dev without Nginx/HAProxy), non-CMS /api/* requests forward to the separate Site API server.
	siteAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"upstream":"site-api","path":"` + r.URL.Path + `"}`))
	}))
	defer siteAPI.Close()

	srv.siteAPIURL = siteAPI.URL
	hProxied := srv.routes()

	rec = httptest.NewRecorder()
	hProxied.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/forms/contact", strings.NewReader(`{}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"upstream":"site-api"`) {
		t.Fatalf("expected /api/forms/contact to proxy to separate Site API, got %d: %s", rec.Code, rec.Body.String())
	}

	// CMS Admin API routes still stay on cmd/cms even when SITE_API_URL is configured.
	rec = httptest.NewRecorder()
	hProxied.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cms/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"service":"cms"`) {
		t.Fatalf("expected /api/cms/health to remain on cmd/cms, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminCSSListsAndSavesEditableThemes(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()
	_ = srv.store.SaveFile(ctx, "draft", "styles/themes/light.css", []byte(":root { --bg: #fff; }"), "seed light theme")
	_ = srv.store.SaveFile(ctx, "draft", "styles/themes/dark.css", []byte(":root { --bg: #000; }"), "seed dark theme")
	_ = srv.store.SaveFile(ctx, "draft", "site/components/demo-card/demo-card.css", []byte(".demo-card { color: red; }"), "seed component css")
	h := srv.routes()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/css", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/admin/css, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"path":"site/styles/themes/light.css"`) || !strings.Contains(body, `"path":"site/styles/themes/dark.css"`) {
		t.Fatalf("expected editable light.css and dark.css in response, got: %s", body)
	}
	if strings.Contains(body, `"read_only":true`) {
		t.Fatalf("expected theme CSS files to be editable, got: %s", body)
	}
	if strings.Contains(body, "custom.css") {
		t.Fatalf("did not expect custom.css in /api/admin/css, got: %s", body)
	}
	if strings.Contains(body, "site/components/") {
		t.Fatalf("expected site component CSS to be excluded from /api/admin/css, got: %s", body)
	}
	if strings.Contains(body, "frontend/src/components/") || strings.Contains(body, `"name":"engine/`) {
		t.Fatalf("expected built-in engine component CSS to be excluded from /api/admin/css, got: %s", body)
	}

	// Saving light.css and dark.css succeeds
	for _, p := range []string{"styles/themes/light.css", "styles/themes/dark.css"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/css/save", strings.NewReader(`{"path":"`+p+`","content":"body{color:#111;}"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 saving %s, got %d: %s", p, rec.Code, rec.Body.String())
		}
	}

	// Saving removed custom.css is rejected with 400 Bad Request
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/css/save", strings.NewReader(`{"path":"styles/custom.css","content":"body{}"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting custom.css save, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSaveNewSchemaAutoCreatesStarterTemplates(t *testing.T) {
	srv := newTestCMSServer(t)
	h := srv.routes()

	schemaYAML := `name: article
label: Article
folder: content/articles
template: article.html
overview:
  enabled: true
  template: articles.html
fields:
  - name: lang
    label: Language
    type: select
    required: true
    options:
      - label: Nederlands
        value: nl
  - name: url
    label: URL
    type: text
    required: true
  - name: title
    label: Title
    type: text
    required: true
  - name: summary
    label: Summary
    type: text
  - name: body
    label: Content
    type: markdown
`
	payload, _ := json.Marshal(map[string]string{"content": schemaYAML})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/schemas/article", bytes.NewReader(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving new schema, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"site/templates/article.html"`) ||
		!strings.Contains(rec.Body.String(), `"site/templates/article.css"`) ||
		!strings.Contains(rec.Body.String(), `"site/templates/articles.html"`) ||
		!strings.Contains(rec.Body.String(), `"site/templates/articles.css"`) {
		t.Fatalf("expected created_templates to list article.html/.css and articles.html/.css, got: %s", rec.Body.String())
	}

	// Verify generated HTML & sibling CSS templates exist in Draft store and pass validation
	ctx := t.Context()
	detailFC, err := srv.store.GetFile(ctx, "draft", "site/templates/article.html")
	if err != nil {
		t.Fatalf("expected site/templates/article.html in Draft store: %v", err)
	}
	if strings.Contains(string(detailFC.Content), "<style scoped") {
		t.Fatalf("expected generated article.html not to embed <style scoped>, got: %s", string(detailFC.Content))
	}
	detailCSSFC, err := srv.store.GetFile(ctx, "draft", "site/templates/article.css")
	if err != nil {
		t.Fatalf("expected site/templates/article.css in Draft store: %v", err)
	}
	ovFC, err := srv.store.GetFile(ctx, "draft", "site/templates/articles.html")
	if err != nil {
		t.Fatalf("expected site/templates/articles.html in Draft store: %v", err)
	}
	ovCSSFC, err := srv.store.GetFile(ctx, "draft", "site/templates/articles.css")
	if err != nil {
		t.Fatalf("expected site/templates/articles.css in Draft store: %v", err)
	}
	site, _, _ := srv.loadDraftSite(ctx)
	if res := srv.getRenderer().ValidateTemplate(srv.templatesDir, "article.html", string(detailFC.Content), site); !res.OK {
		t.Fatalf("generated detail template failed validation: %+v", res)
	}
	if ok, msg, line := renderer.ValidateCSS(string(detailCSSFC.Content)); !ok {
		t.Fatalf("generated detail CSS failed validation (line %d): %s", line, msg)
	}
	if res := srv.getRenderer().ValidateTemplate(srv.templatesDir, "articles.html", string(ovFC.Content), site); !res.OK {
		t.Fatalf("generated overview template failed validation: %+v", res)
	}
	if ok, msg, line := renderer.ValidateCSS(string(ovCSSFC.Content)); !ok {
		t.Fatalf("generated overview CSS failed validation (line %d): %s", line, msg)
	}

	// Re-saving schema must NOT overwrite existing custom HTML or CSS template edits
	_ = srv.store.SaveFile(ctx, "draft", "site/templates/article.html", []byte("<h1>Custom</h1>"), "custom edit")
	_ = srv.store.SaveFile(ctx, "draft", "site/templates/article.css", []byte(".custom { color: blue; }\n"), "custom css edit")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/schemas/article", bytes.NewReader(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on second save, got %d", rec.Code)
	}
	afterFC, _ := srv.store.GetFile(ctx, "draft", "site/templates/article.html")
	if string(afterFC.Content) != "<h1>Custom</h1>" {
		t.Fatalf("expected existing template not to be overwritten, got: %s", string(afterFC.Content))
	}
	afterCSSFC, _ := srv.store.GetFile(ctx, "draft", "site/templates/article.css")
	if string(afterCSSFC.Content) != ".custom { color: blue; }\n" {
		t.Fatalf("expected existing template CSS not to be overwritten, got: %s", string(afterCSSFC.Content))
	}
}

func TestAdminTemplateSplitHTMLAndCSSLifecycle(t *testing.T) {
	srv := newTestCMSServer(t)
	srv.templatesDir = filepath.Join("..", "..", "testdata", "site", "templates")
	ctx := t.Context()
	_ = srv.store.SaveFile(ctx, "draft", "site/templates/doctor.html", []byte("<article><h1>{{.Current.Title}}</h1></article>"), "seed doctor html")
	_ = srv.store.SaveFile(ctx, "draft", "site/templates/doctor.css", []byte(".entity-header { padding: 1rem; }\n"), "seed doctor css")
	h := srv.routes()

	// 1. GET /api/admin/templates includes css_path and css_content
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/templates", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/admin/templates, got %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Templates []struct {
			Name       string `json:"name"`
			CSSPath    string `json:"css_path"`
			CSSContent string `json:"css_content"`
		} `json:"templates"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode templates response: %v", err)
	}
	var foundDoctor bool
	for _, it := range listResp.Templates {
		if it.Name == "doctor.html" {
			foundDoctor = true
			if it.CSSPath != "site/templates/doctor.css" || !strings.Contains(it.CSSContent, ".entity-header") {
				t.Fatalf("expected doctor.html to carry css_path and css_content, got %+v", it)
			}
		}
	}
	if !foundDoctor {
		t.Fatalf("expected doctor.html in /api/admin/templates response")
	}

	// 2. POST /api/admin/templates/validate reports CSS errors with phase="css" and exact line
	valPayload, _ := json.Marshal(map[string]string{
		"path":        "blocks/custom_panel.html",
		"content":     `{{define "block_custom_panel"}}<section class="panel"></section>{{end}}`,
		"css_content": ".panel {\n  color: red;\n",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/templates/validate", bytes.NewReader(valPayload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from validate, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"phase":"css"`) || !strings.Contains(rec.Body.String(), `"line":1`) {
		t.Fatalf("expected phase=css and line=1 from CSS validation error, got: %s", rec.Body.String())
	}

	// 3. POST /api/admin/templates/save writes both .html and sibling .css
	savePayload, _ := json.Marshal(map[string]string{
		"path":        "blocks/custom_panel.html",
		"content":     `{{define "block_custom_panel"}}<section class="panel"></section>{{end}}`,
		"css_content": ".panel { padding: 1rem; }\n",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/templates/save", bytes.NewReader(savePayload)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"css_path":"site/templates/blocks/custom_panel.css"`) {
		t.Fatalf("expected 200 and css_path on template save, got %d: %s", rec.Code, rec.Body.String())
	}
	if fc, err := srv.store.GetFile(ctx, "draft", "site/templates/blocks/custom_panel.css"); err != nil || !strings.Contains(string(fc.Content), "padding: 1rem") {
		t.Fatalf("expected custom_panel.css in Draft store, err=%v", err)
	}

	// 4. Saving empty css_content deletes the sibling .css file
	clearPayload, _ := json.Marshal(map[string]string{
		"path":        "blocks/custom_panel.html",
		"content":     `{{define "block_custom_panel"}}<section class="panel"></section>{{end}}`,
		"css_content": "",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/templates/save", bytes.NewReader(clearPayload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 clearing template CSS, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := srv.store.GetFile(ctx, "draft", "site/templates/blocks/custom_panel.css"); err == nil {
		t.Fatalf("expected custom_panel.css to be deleted when css_content is empty")
	}

	// 5. Re-save with CSS and then DELETE /api/admin/templates removes both .html and .css
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/templates/save", bytes.NewReader(savePayload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 re-saving template with CSS, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/admin/templates?path=blocks/custom_panel.html", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting block template, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := srv.store.GetFile(ctx, "draft", "site/templates/blocks/custom_panel.html"); err == nil {
		t.Fatalf("expected custom_panel.html to be deleted")
	}
	if _, err := srv.store.GetFile(ctx, "draft", "site/templates/blocks/custom_panel.css"); err == nil {
		t.Fatalf("expected sibling custom_panel.css to be deleted alongside custom_panel.html")
	}
}

func TestAdminListSchemasIncludesDetailAndOverviewTemplates(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()
	_ = srv.store.SaveFile(ctx, "draft", "schemas/doctor.yaml", []byte("name: doctor\nlabel: Doctor\nfolder: content/doctors\ntemplate: doctor.html\noverview:\n  enabled: true\n  template: doctors.html\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed doctor with overview")
	_ = srv.store.SaveFile(ctx, "draft", "schemas/page.yaml", []byte("name: page\nlabel: Page\nfolder: content/pages\ntemplate: page.html\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed page")
	_ = srv.store.SaveFile(ctx, "draft", "schemas/settings.yaml", []byte("name: settings\nlabel: Settings\nsingleton: true\nfile: content/settings.yaml\nfields:\n  - name: site_title\n    label: Site Title\n    type: text\n"), "seed singleton settings")
	h := srv.routes()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/schemas", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/admin/schemas, got %d: %s", rec.Code, rec.Body.String())
	}

	var parsed struct {
		Schemas []struct {
			Name             string `json:"name"`
			DetailTemplate   string `json:"detail_template"`
			OverviewTemplate string `json:"overview_template"`
		} `json:"schemas"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	byName := make(map[string]struct {
		detail   string
		overview string
	})
	for _, s := range parsed.Schemas {
		byName[s.Name] = struct {
			detail   string
			overview string
		}{detail: s.DetailTemplate, overview: s.OverviewTemplate}
	}

	if doc, ok := byName["doctor"]; !ok || doc.detail != "doctor.html" || doc.overview != "doctors.html" {
		t.Fatalf("expected doctor schema to report doctor.html/doctors.html, got %+v (all=%+v)", doc, byName)
	}
	if page, ok := byName["page"]; !ok || page.detail != "page.html" || page.overview != "" {
		t.Fatalf("expected page schema to report page.html and empty overview, got %+v", page)
	}
	if _, ok := byName["settings"]; ok {
		t.Fatalf("expected built-in settings schema to be omitted from /api/admin/schemas, got %+v", byName)
	}
}

func TestAdminSchemasBlocksBuiltInSettings(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()
	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/page.yaml", []byte("name: page\nlabel: Page\nfolder: site/content/pages\ntemplate: page.html\nfields:\n  - name: title\n    label: Title\n    type: text\n"), "seed page")
	_ = srv.store.SaveFile(ctx, "draft", "site/styles/themes/light.css", []byte(":root {}"), "seed light theme")
	_ = srv.store.SaveFile(ctx, "draft", "site/styles/themes/dark.css", []byte(":root {}"), "seed dark theme")
	_ = srv.store.SaveFile(ctx, "draft", "site/styles/themes/ocean.css", []byte(":root {}"), "seed ocean theme")
	h := srv.routes()

	// 1. /api/cms/schemas auto-registers the built-in settings schema without a theme selector (browser/OS prefers-color-scheme)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/cms/schemas, got %d: %s", rec.Code, rec.Body.String())
	}
	var cmsResp struct {
		Schemas []struct {
			Name   string `json:"name"`
			Fields []struct {
				Name string `json:"name"`
			} `json:"fields"`
		} `json:"schemas"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cmsResp); err != nil {
		t.Fatalf("decode /api/cms/schemas: %v", err)
	}
	foundSettings := false
	for _, sc := range cmsResp.Schemas {
		if sc.Name != "settings" {
			continue
		}
		foundSettings = true
		for _, f := range sc.Fields {
			if f.Name == "theme" {
				t.Fatalf("did not expect settings schema to contain a theme field (theme follows browser/OS prefers-color-scheme)")
			}
		}
	}
	if !foundSettings {
		t.Fatalf("expected /api/cms/schemas to include built-in settings schema")
	}

	// 2. Saving settings schema by name or via YAML name is blocked with 403
	recSave := httptest.NewRecorder()
	h.ServeHTTP(recSave, httptest.NewRequest(http.MethodPost, "/api/admin/schemas/settings", strings.NewReader(`{"content":"name: settings\nfolder: site/content\nsingleton: true\n"}`)))
	if recSave.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for POST /api/admin/schemas/settings, got %d: %s", recSave.Code, recSave.Body.String())
	}

	recCustom := httptest.NewRecorder()
	h.ServeHTTP(recCustom, httptest.NewRequest(http.MethodPost, "/api/admin/schemas/custom", strings.NewReader(`{"content":"name: settings\nfolder: site/content\nsingleton: true\n"}`)))
	if recCustom.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for POST /api/admin/schemas/custom with name: settings, got %d: %s", recCustom.Code, recCustom.Body.String())
	}
}

func TestAdminSettingsDedicatedRouteAndRBAC(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()
	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/page.yaml", []byte("name: page\nlabels:\n  nl: Pagina\n  en: Page\n  fr: Page\nfolder: site/content/pages\ntemplate: page.html\nfields:\n  - name: title\n    labels:\n      nl: Titel\n      en: Title\n      fr: Titre\n    type: text\n"), "seed page")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/settings.yaml", []byte("site_title: Test Hospital\nlanguages: [nl]\ndefault_language: nl\n"), "seed settings")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
media:
  allow:
    roles: [cms.editor, cms.admin]
templates:
  allow:
    roles: [cms.admin]
schemas:
  allow:
    roles: [cms.admin]
css:
  allow:
    roles: [cms.admin]
publish:
  allow:
    roles: [cms.admin]
content_types:
  page:
    allow:
      roles: [cms.editor, cms.admin]
  settings:
    allow:
      roles: [cms.admin]
`), "seed permissions")

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret-key",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	adminSess := auth.UserSession{Sub: "a1", Email: "admin@example.com", Claims: map[string]any{"roles": []string{"cms.admin"}}}
	editorSess := auth.UserSession{Sub: "e1", Email: "editor@example.com", Claims: map[string]any{"roles": []string{"cms.editor"}}}

	// 1. Admin gets direct settings form at /admin/settings/ (without /admin/entities/settings/ links)
	req := httptest.NewRequest(http.MethodGet, "/admin/settings/", nil)
	_ = authn.SetTestSessionCookie(req, adminSess)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /admin/settings/ for admin, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<cms-form type="settings" slug="site"`) {
		t.Fatalf("expected <cms-form type=\"settings\" slug=\"site\"> on /admin/settings/, got:\n%s", body)
	}
	if !strings.Contains(body, `href="/admin/settings/"`) || strings.Contains(body, `/admin/entities/settings/`) {
		t.Fatalf("expected Studio /admin/settings/ nav link and no /admin/entities/settings/ link, got:\n%s", body)
	}

	// 2. Editor is denied GET /admin/settings/ (403)
	req = httptest.NewRequest(http.MethodGet, "/admin/settings/", nil)
	_ = authn.SetTestSessionCookie(req, editorSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on GET /admin/settings/ for editor, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Dashboard shows /admin/settings/ for admin and hides it for editor
	req = httptest.NewRequest(http.MethodGet, "/admin/", nil)
	_ = authn.SetTestSessionCookie(req, adminSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/admin/settings/"`) {
		t.Fatalf("expected /admin/ to contain /admin/settings/ for admin (code=%d)", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/admin/", nil)
	_ = authn.SetTestSessionCookie(req, editorSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `href="/admin/settings/"`) {
		t.Fatalf("expected /admin/ to omit /admin/settings/ for editor (code=%d)", rec.Code)
	}

	// 4. Legacy /admin/entities/settings/ routes redirect to /admin/settings/
	for _, legacyPath := range []string{"/admin/entities/settings/", "/admin/entities/settings/edit/site"} {
		req = httptest.NewRequest(http.MethodGet, legacyPath, nil)
		_ = authn.SetTestSessionCookie(req, adminSess)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/admin/settings/" {
			t.Fatalf("expected 302 -> /admin/settings/ on %s, got %d Location=%q", legacyPath, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestGetSchemasLoadsComponentsFromSchemasComponentsDir(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()
	_ = srv.store.SaveFile(ctx, "draft", "schemas/components/seo.yaml", []byte("name: seo\nlabel: SEO\nfields:\n  - name: meta_title\n    label: Meta Title\n    type: text\n"), "seed seo component")
	h := srv.routes()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/cms/schemas, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"name":"seo"`) || !strings.Contains(rec.Body.String(), `"meta_title"`) {
		t.Fatalf("expected seo component to be returned by /api/cms/schemas, got: %s", rec.Body.String())
	}
}

func TestAdminFileHistoryDiffAndRestore(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()
	_ = srv.store.SaveFile(ctx, "draft", "styles/themes/light.css", []byte("body { color: #111; }\n"), "v1 light css")
	_ = srv.store.SaveFile(ctx, "draft", "styles/themes/light.css", []byte("body { color: #222; }\n.hero { padding: 2rem; }\n"), "v2 light css")
	h := srv.routes()

	// 1. List file history returns newest-first commits
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/history?path=styles/themes/light.css", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/admin/history, got %d: %s", rec.Code, rec.Body.String())
	}
	var histResp struct {
		Supported bool `json:"supported"`
		Commits   []struct {
			SHA     string `json:"sha"`
			Message string `json:"message"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &histResp); err != nil {
		t.Fatalf("unmarshal history: %v", err)
	}
	if !histResp.Supported || len(histResp.Commits) < 2 {
		t.Fatalf("expected supported history with >=2 commits, got %+v", histResp)
	}
	v2SHA := histResp.Commits[0].SHA
	v1SHA := histResp.Commits[1].SHA

	// 2. Fetch old version content
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/history/version?path=styles/themes/light.css&ref="+v1SHA, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "#111") {
		t.Fatalf("expected v1 content #111, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Diff between v1 and v2
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/history/diff?path=styles/themes/light.css&from="+v1SHA+"&to="+v2SHA, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"additions":2`) || !strings.Contains(rec.Body.String(), `"deletions":1`) {
		t.Fatalf("expected diff with 2 additions and 1 deletion, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Restore v1 -> commits v1 content back onto Draft
	restorePayload, _ := json.Marshal(map[string]string{"path": "styles/themes/light.css", "ref": v1SHA})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/history/restore", bytes.NewReader(restorePayload)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("expected 200 on restore, got %d: %s", rec.Code, rec.Body.String())
	}
	fc, err := srv.store.GetFile(ctx, "draft", "styles/themes/light.css")
	if err != nil || !strings.Contains(string(fc.Content), "#111") || strings.Contains(string(fc.Content), "#222") {
		t.Fatalf("expected Draft styles/themes/light.css to be restored to v1, got %q (err=%v)", string(fc.Content), err)
	}
}

func TestAdminComponentsStudioAndCSSOverride(t *testing.T) {
	srv := newTestCMSServer(t)
	srv.templatesDir = filepath.Join("..", "..", "testdata", "site", "templates")
	h := srv.routes()

	// 1. Admin /admin/components/ page renders cms-studio-editor in components section
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/components/", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `section="components"`) {
		t.Fatalf("expected 200 with components studio section, got %d", rec.Code)
	}

	// 2. GET /api/admin/components lists site components, site widgets, and built-in widgets
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/components", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/admin/components, got %d: %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Site    []struct{ Name string } `json:"site"`
		Widgets []struct{ Name string } `json:"widgets"`
		Builtin []struct{ Name string } `json:"builtin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal /api/admin/components: %v", err)
	}
	hasName := func(items []struct{ Name string }, target string) bool {
		for _, it := range items {
			if it.Name == target {
				return true
			}
		}
		return false
	}
	if !hasName(listResp.Site, "person") || !hasName(listResp.Widgets, "doctor-schedule") || !hasName(listResp.Builtin, "cms-accordion") {
		t.Fatalf("expected person in site, doctor-schedule in widgets, cms-accordion in builtin; got site=%v widgets=%v builtin=%v", listResp.Site, listResp.Widgets, listResp.Builtin)
	}

	// 3. POST /api/admin/components/save creates a site CSS override for a built-in widget
	overrideCSS := `.cms-accordion { border-radius: 1rem; }`
	payload, _ := json.Marshal(map[string]string{
		"path":    "site/components/cms-accordion/cms-accordion.css",
		"content": overrideCSS,
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/components/save", bytes.NewReader(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving component CSS override, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. GET /styles/components/cms-accordion.css now serves the site override
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/styles/components/cms-accordion.css", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "border-radius: 1rem") {
		t.Fatalf("expected site override CSS to be served at /styles/components/cms-accordion.css, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Allows editing .ts files under site/components/ in Studio
	tsPayload, _ := json.Marshal(map[string]string{
		"path":    "site/components/cms-accordion/cms-accordion-extra.ts",
		"content": "export const ok = true;\n",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/components/save", bytes.NewReader(tsPayload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving .ts file in Studio, got %d: %s", rec.Code, rec.Body.String())
	}

	// 6. Rejects unsupported file extensions in Studio
	badPayload, _ := json.Marshal(map[string]string{
		"path":    "site/components/cms-accordion/evil.sh",
		"content": "echo hi",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/components/save", bytes.NewReader(badPayload)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting .sh save in Studio, got %d", rec.Code)
	}

	// 7. DELETE /api/admin/components/{name} removes the site component from Draft
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/admin/components/cms-accordion", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":"cms-accordion"`) {
		t.Fatalf("expected 200 deleting site component, got %d: %s", rec.Code, rec.Body.String())
	}

	// 8. Saving and deleting a widget under site/widgets/ works with scope=widget
	widgetPayload, _ := json.Marshal(map[string]string{
		"path":    "site/widgets/my-widget/my-widget.ts",
		"content": "export const myWidget = true;\n",
	})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/components/save", bytes.NewReader(widgetPayload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 saving widget .ts file in Studio, got %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/admin/components/my-widget?scope=widget", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":"my-widget"`) {
		t.Fatalf("expected 200 deleting widget bundle, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminFileHistoryRestoreRBACEnforcement(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	doctorSchema := `name: doctor
label: Doctor
folder: site/content/doctors
permissions:
  read:
    roles: [cms.reader, cms.editor, cms.admin]
  write:
    roles: [cms.editor, cms.admin]
fields:
  - name: title
    label: Title
    type: text
`
	settingsSchema := `name: settings
label: Settings
folder: site/content
singleton: true
file: site/content/settings.yaml
permissions:
  read:
    roles: [cms.reader, cms.editor, cms.admin]
  write:
    roles: [cms.admin]
fields:
  - name: site_title
    label: Site Title
    type: text
`
	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/doctor.yaml", []byte(doctorSchema), "seed doctor schema")
	_ = srv.store.SaveFile(ctx, "draft", "site/schemas/settings.yaml", []byte(settingsSchema), "seed settings schema")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte("templates:\n  allow:\n    roles: [cms.admin]\n"), "v1 perms")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte("templates:\n  allow:\n    roles: [cms.admin]\ncontent_types:\n  settings:\n    allow:\n      roles: [cms.admin]\n"), "v2 perms")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/doctors/dr-jan-nl.md", []byte("---\ntitle: Dr. Jan v1\n---\n\nBio v1.\n"), "v1 doc")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/doctors/dr-jan-nl.md", []byte("---\ntitle: Dr. Jan v2\n---\n\nBio v2.\n"), "v2 doc")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/settings.yaml", []byte("site_title: v1\n"), "v1 settings")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/settings.yaml", []byte("site_title: v2\n"), "v2 settings")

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

	getV1Ref := func(filePath string, sess auth.UserSession) string {
		req := httptest.NewRequest(http.MethodGet, "/api/admin/history?path="+filePath, nil)
		_ = authn.SetTestSessionCookie(req, sess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("history %s failed: %d %s", filePath, rec.Code, rec.Body.String())
		}
		var out struct {
			Commits []struct {
				SHA string `json:"sha"`
			} `json:"commits"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if len(out.Commits) < 2 {
			t.Fatalf("expected >= 2 commits for %s, got %+v", filePath, out)
		}
		return out.Commits[1].SHA
	}

	adminSess := auth.UserSession{Sub: "a1", Claims: map[string]any{"roles": []string{"cms.admin"}}}
	readerSess := auth.UserSession{Sub: "r1", Claims: map[string]any{"roles": []string{"cms.reader"}}}
	editorSess := auth.UserSession{Sub: "e1", Claims: map[string]any{"roles": []string{"cms.editor"}}}
	noRoleSess := auth.UserSession{Sub: "n1", Claims: map[string]any{"email": "none@example.com"}}

	docV1 := getV1Ref("site/content/doctors/dr-jan-nl.md", readerSess)
	setV1 := getV1Ref("site/content/settings.yaml", adminSess)

	// 0. Reader and zero-role users cannot read history, versions, or diffs for restricted settings.yaml
	for _, sess := range []auth.UserSession{readerSess, noRoleSess} {
		for _, urlStr := range []string{
			"/api/admin/history?path=site/content/settings.yaml",
			"/api/admin/history/version?path=site/content/settings.yaml&ref=" + setV1,
			"/api/admin/history/diff?path=site/content/settings.yaml&from=" + setV1,
		} {
			req := httptest.NewRequest(http.MethodGet, urlStr, nil)
			_ = authn.SetTestSessionCookie(req, sess)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 for %s on GET %s, got %d: %s", sess.Sub, urlStr, rec.Code, rec.Body.String())
			}
		}
	}

	// 1. Attempting to inspect or restore permissions.yaml is blocked
	req := httptest.NewRequest(http.MethodPost, "/api/admin/history/restore", strings.NewReader(`{"path":"site/content/permissions.yaml","ref":"v1"}`))
	_ = authn.SetTestSessionCookie(req, readerSess)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest && rec.Code != http.StatusForbidden {
		t.Fatalf("expected 400/403 restoring permissions.yaml, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Reader / zero-role user cannot restore doctor or settings
	for _, sess := range []auth.UserSession{readerSess, noRoleSess} {
		for _, tc := range []struct{ p, r string }{
			{"site/content/doctors/dr-jan-nl.md", docV1},
			{"site/content/settings.yaml", setV1},
		} {
			payload, _ := json.Marshal(map[string]string{"path": tc.p, "ref": tc.r})
			req = httptest.NewRequest(http.MethodPost, "/api/admin/history/restore", bytes.NewReader(payload))
			_ = authn.SetTestSessionCookie(req, sess)
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403 for %s restoring %s, got %d: %s", sess.Sub, tc.p, rec.Code, rec.Body.String())
			}
		}
	}

	// 3. Editor cannot restore settings.yaml (cms.admin only), but CAN restore doctor
	setPayload, _ := json.Marshal(map[string]string{"path": "site/content/settings.yaml", "ref": setV1})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/history/restore", bytes.NewReader(setPayload))
	_ = authn.SetTestSessionCookie(req, editorSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for editor restoring settings.yaml, got %d: %s", rec.Code, rec.Body.String())
	}

	docPayload, _ := json.Marshal(map[string]string{"path": "site/content/doctors/dr-jan-nl.md", "ref": docV1})
	req = httptest.NewRequest(http.MethodPost, "/api/admin/history/restore", bytes.NewReader(docPayload))
	_ = authn.SetTestSessionCookie(req, editorSess)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for editor restoring doctor, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestStaticMediaSecurityHeaders(t *testing.T) {
	srv := newTestCMSServer(t)
	_ = srv.store.SaveFile(t.Context(), "draft", "site/media_lib/logo-12345678/logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`), "seed svg")
	h := srv.routes()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/media_lib/logo-12345678/logo.svg", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 serving media_lib SVG, got %d", rec.Code)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("expected X-Content-Type-Options nosniff, got %q", got)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("expected sandbox CSP header for media_lib, got %q", csp)
	}
}

func TestDraftPreviewRequiresOIDCSessionByDefaultAndSupportsPublicOptOut(t *testing.T) {
	srv := newTestCMSServer(t)
	_ = srv.store.SaveFile(t.Context(), "draft", "site/media_lib/secret-12345678/doc.pdf", []byte("%PDF-1.4 secret"), "seed pdf")
	_ = srv.store.SaveFile(t.Context(), "draft", "site/styles/themes/light.css", []byte(":root{color:black}"), "seed css")

	pagefindOut := t.TempDir()
	pagefindDir := filepath.Join(pagefindOut, "pagefind")
	if err := os.MkdirAll(pagefindDir, 0o755); err != nil {
		t.Fatalf("mkdir pagefind: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pagefindDir, "pagefind.js"), []byte("export const index = 'draft-secret';"), 0o644); err != nil {
		t.Fatalf("write pagefind.js: %v", err)
	}
	srv.pagefindOutDir = pagefindOut

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	// 1. Default (draftPreviewPublic=false): unauthenticated preview page redirects to login.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/auth/login") {
		t.Fatalf("expected 302 to /auth/login on unauthenticated GET /, got %d Location=%q", rec.Code, rec.Header().Get("Location"))
	}

	// Unauthenticated preview assets and indexes return 401.
	for _, p := range []string{
		"/static/media_lib/secret-12345678/doc.pdf",
		"/pagefind/pagefind.js",
		"/styles/themes/light.css",
		"/sitemap.xml",
		"/manifest.webmanifest",
	} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 on unauthenticated GET %s, got %d", p, rec.Code)
		}
	}

	// Public operational endpoints stay reachable without a session.
	for _, p := range []string{"/robots.txt", "/api/cms/health"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on unauthenticated GET %s, got %d", p, rec.Code)
		}
	}

	// Authenticated session can view preview pages and all assets with private, no-store.
	sess := auth.UserSession{Sub: "viewer-1", Email: "viewer@example.com"}
	for _, p := range []string{
		"/",
		"/static/media_lib/secret-12345678/doc.pdf",
		"/pagefind/pagefind.js",
		"/styles/themes/light.css",
		"/sitemap.xml",
		"/manifest.webmanifest",
	} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		_ = authn.SetTestSessionCookie(req, sess)
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 on authenticated GET %s, got %d: %s", p, rec.Code, rec.Body.String())
		}
		if p == "/" || p == "/static/media_lib/secret-12345678/doc.pdf" {
			if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
				t.Fatalf("expected Cache-Control private, no-store on GET %s, got %q", p, cc)
			}
		}
	}

	// 2. Explicit opt-out (draftPreviewPublic=true): preview routes become reachable without session,
	// while Admin UI and CMS APIs remain protected.
	srv.draftPreviewPublic = true
	hPublic := srv.routes()
	for _, p := range []string{
		"/",
		"/static/media_lib/secret-12345678/doc.pdf",
		"/pagefind/pagefind.js",
		"/sitemap.xml",
	} {
		rec = httptest.NewRecorder()
		hPublic.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 with draftPreviewPublic=true on GET %s, got %d", p, rec.Code)
		}
	}
	rec = httptest.NewRecorder()
	hPublic.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/", nil))
	if rec.Code != http.StatusFound || !strings.HasPrefix(rec.Header().Get("Location"), "/auth/login") {
		t.Fatalf("expected 302 to /auth/login on /admin/ with draftPreviewPublic=true, got %d Location=%q", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	hPublic.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on /api/cms/schemas with draftPreviewPublic=true, got %d", rec.Code)
	}
}

func TestP2SecurityHeadersCSRFOriginAndPostLogout(t *testing.T) {
	srv := newTestCMSServer(t)
	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret-key",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	// 1. Security headers + nonce-based admin CSP + trusted-proxy HTTPS HSTS
	adminReq := httptest.NewRequest(http.MethodGet, "https://cms.example.test/admin/", nil)
	adminReq.RemoteAddr = "127.0.0.1:12345"
	adminReq.Header.Set("X-Forwarded-Proto", "https")
	_ = authn.SetTestSessionCookie(adminReq, auth.UserSession{Sub: "u1", Email: "admin@example.test", Claims: map[string]any{"roles": []any{"cms.admin"}}})
	adminRec := httptest.NewRecorder()
	h.ServeHTTP(adminRec, adminReq)
	if adminRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("expected nosniff, got %q", adminRec.Header().Get("X-Content-Type-Options"))
	}
	if adminRec.Header().Get("X-Frame-Options") != "DENY" {
		t.Fatalf("expected X-Frame-Options DENY, got %q", adminRec.Header().Get("X-Frame-Options"))
	}
	csp := adminRec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("expected admin CSP frame-ancestors 'none', got %q", csp)
	}
	scriptSrc := ""
	for _, dir := range strings.Split(csp, ";") {
		d := strings.TrimSpace(dir)
		if strings.HasPrefix(d, "script-src ") {
			scriptSrc = d
			break
		}
	}
	if !strings.Contains(scriptSrc, "'nonce-") || strings.Contains(scriptSrc, "'unsafe-inline'") {
		t.Fatalf("expected nonce-based admin script-src without 'unsafe-inline', got %q", scriptSrc)
	}
	if adminRec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("expected HSTS header on HTTPS request")
	}

	// 1b. Untrusted peer spoofing X-Forwarded-Proto: https on plain HTTP must NOT emit HSTS
	spoofTLSReq := httptest.NewRequest(http.MethodGet, "http://cms.example.test/admin/", nil)
	spoofTLSReq.RemoteAddr = "198.51.100.10:1234"
	spoofTLSReq.Header.Set("X-Forwarded-Proto", "https")
	spoofTLSRec := httptest.NewRecorder()
	h.ServeHTTP(spoofTLSRec, spoofTLSReq)
	if spoofTLSRec.Header().Get("Strict-Transport-Security") != "" {
		t.Fatalf("expected no HSTS header when X-Forwarded-Proto comes from untrusted peer, got %q", spoofTLSRec.Header().Get("Strict-Transport-Security"))
	}

	// 2. GET /auth/logout must NOT be allowed (POST only)
	getLogoutRec := httptest.NewRecorder()
	h.ServeHTTP(getLogoutRec, httptest.NewRequest(http.MethodGet, "https://cms.example.test/auth/logout", nil))
	if getLogoutRec.Code != http.StatusMethodNotAllowed && getLogoutRec.Code != http.StatusNotFound {
		t.Fatalf("expected GET /auth/logout rejected, got %d", getLogoutRec.Code)
	}

	// 3. Cross-site Sec-Fetch-Site rejected with 403
	csReq := httptest.NewRequest(http.MethodPost, "https://cms.example.test/api/admin/sync", nil)
	csReq.Header.Set("Sec-Fetch-Site", "cross-site")
	csRec := httptest.NewRecorder()
	h.ServeHTTP(csRec, csReq)
	if csRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site, got %d", csRec.Code)
	}

	// 4. Mismatched Origin rejected with 403
	origReq := httptest.NewRequest(http.MethodPost, "https://cms.example.test/api/admin/sync", nil)
	origReq.Header.Set("Origin", "https://evil.example.net")
	origRec := httptest.NewRecorder()
	h.ServeHTTP(origRec, origReq)
	if origRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched Origin, got %d", origRec.Code)
	}

	// 4b. HTTP Origin on HTTPS request rejected with 403 (scheme downgrade)
	schemeReq := httptest.NewRequest(http.MethodPost, "https://cms.example.test/api/admin/sync", nil)
	schemeReq.Header.Set("Origin", "http://cms.example.test")
	schemeRec := httptest.NewRecorder()
	h.ServeHTTP(schemeRec, schemeReq)
	if schemeRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for http Origin on https request, got %d", schemeRec.Code)
	}

	// 4c. Cookie-authenticated POST missing both Origin and Sec-Fetch-Site rejected with 403
	missingCSRFReq := httptest.NewRequest(http.MethodPost, "https://cms.example.test/api/admin/sync", strings.NewReader("{}"))
	missingCSRFReq.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(missingCSRFReq, auth.UserSession{Sub: "u1", Email: "admin@example.test", Claims: map[string]any{"roles": []any{"cms.admin"}}})
	missingCSRFReq.Header.Del("Sec-Fetch-Site")
	missingCSRFReq.Header.Del("Origin")
	missingCSRFRec := httptest.NewRecorder()
	h.ServeHTTP(missingCSRFRec, missingCSRFReq)
	if missingCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cookie-authenticated POST missing Origin and Sec-Fetch-Site, got %d: %s", missingCSRFRec.Code, missingCSRFRec.Body.String())
	}

	// 5. Simple text/plain Content-Type on JSON API rejected with 415
	ctReq := httptest.NewRequest(http.MethodPost, "https://cms.example.test/api/admin/sync", strings.NewReader("{}"))
	ctReq.Header.Set("Content-Type", "text/plain")
	ctRec := httptest.NewRecorder()
	h.ServeHTTP(ctRec, ctReq)
	if ctRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain on JSON API, got %d", ctRec.Code)
	}
}

type oidcTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (f oidcTestRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestOIDCTxCookieCannotBypassCMSAuth(t *testing.T) {
	srv := newTestCMSServer(t)
	issuer := "https://idp.example.test/cms"
	fakeClient := &http.Client{
		Transport: oidcTestRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration") {
				_ = json.NewEncoder(rec).Encode(map[string]string{
					"issuer":                 issuer,
					"authorization_endpoint": issuer + "/authorize",
					"token_endpoint":         issuer + "/token",
					"jwks_uri":               issuer + "/jwks",
				})
				return rec.Result(), nil
			}
			rec.WriteHeader(http.StatusNotFound)
			return rec.Result(), nil
		}),
	}

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        issuer,
		ClientID:      "cms-client",
		SessionSecret: "test-secret-key",
		HTTPClient:    fakeClient,
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, httptest.NewRequest(http.MethodGet, "https://cms.example.test/auth/login", nil))
	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /auth/login, got %d", loginRec.Code)
	}
	var txVal string
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == "__Host-cms_oidc_tx" || c.Name == "cms_oidc_tx" {
			txVal = c.Value
			break
		}
	}
	if txVal == "" {
		t.Fatal("expected __Host-cms_oidc_tx (or cms_oidc_tx) cookie from /auth/login")
	}

	for _, ep := range []string{"/api/cms/schemas", "/api/admin/templates", "/api/cms/entities/doctor/dr-jan"} {
		req := httptest.NewRequest(http.MethodGet, "https://cms.example.test"+ep, nil)
		req.AddCookie(&http.Cookie{Name: "__Host-cms_session", Value: txVal})
		req.AddCookie(&http.Cookie{Name: "cms_session", Value: txVal})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 on GET %s with renamed tx cookie, got %d: %s", ep, rec.Code, rec.Body.String())
		}
	}
}

func TestValidateCMSStartupSecurity(t *testing.T) {
	validSecret := strings.Repeat("a", 32)
	cases := []struct {
		name    string
		cfg     cmsStartupSecurityConfig
		wantErr bool
	}{
		{
			name:    "local_dev_allowed",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: false, RemoteGitProvider: false},
			wantErr: false,
		},
		{
			name:    "remote_git_without_oidc_refused",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: false, RemoteGitProvider: true},
			wantErr: true,
		},
		{
			name:    "remote_git_without_oidc_explicit_opt_out",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: false, RemoteGitProvider: true, AllowInsecureDevAuth: true},
			wantErr: false,
		},
		{
			name:    "oidc_missing_issuer",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test"},
			wantErr: true,
		},
		{
			name:    "oidc_missing_client_id",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test"},
			wantErr: true,
		},
		{
			name:    "oidc_short_session_secret",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: "too-short", PublicOrigin: "https://cms.example.test"},
			wantErr: true,
		},
		{
			name:    "oidc_missing_origin_and_redirect",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret},
			wantErr: true,
		},
		{
			name:    "oidc_invalid_origin_scheme",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "ftp://cms.example.test"},
			wantErr: true,
		},
		{
			name:    "oidc_single_origin_allowed_when_widgets_publisher_only",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test"},
			wantErr: false,
		},
		{
			name:    "oidc_single_origin_refused_when_widgets_granted_to_non_publisher",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test", WidgetsHasNonPublisherGrant: true},
			wantErr: true,
		},
		{
			name:    "oidc_single_origin_refused_when_only_admin_host_set",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test", AdminHost: "admin-draft.example.test"},
			wantErr: true,
		},
		{
			name:    "oidc_single_origin_refused_when_hosts_match",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test", AdminHost: "draft.example.test", PreviewHost: "draft.example.test"},
			wantErr: true,
		},
		{
			name:    "oidc_single_origin_explicit_opt_in_with_non_publisher_widgets",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test", WidgetsHasNonPublisherGrant: true, AllowSingleOriginAuth: true},
			wantErr: false,
		},
		{
			name:    "oidc_dual_origin_allowed_with_non_publisher_widgets",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test", AdminHost: "admin-draft.example.test", PreviewHost: "preview-draft.example.test", WidgetsHasNonPublisherGrant: true},
			wantErr: false,
		},
		{
			name:    "oidc_valid_with_public_origin",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, PublicOrigin: "https://cms.example.test", AdminHost: "admin-draft.example.test", PreviewHost: "preview-draft.example.test"},
			wantErr: false,
		},
		{
			name:    "oidc_valid_with_redirect_url",
			cfg:     cmsStartupSecurityConfig{OIDCEnabled: true, OIDCIssuer: "https://idp.example.test", OIDCClientID: "c1", OIDCSessionSecret: validSecret, RedirectURL: "https://cms.example.test/auth/callback", AdminHost: "admin-draft.example.test", PreviewHost: "preview-draft.example.test"},
			wantErr: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateCMSStartupSecurity(tc.cfg)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("expected no error for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestWidgetBuildSecuritySanitizedEnvValidationAndOptOut(t *testing.T) {
	// 1. sanitizedViteBuildEnv strips secrets and preserves required build vars.
	t.Setenv("GIT_TOKEN", "canary-git-token")
	t.Setenv("OIDC_SESSION_SECRET", "canary-session-secret")
	t.Setenv("OIDC_CLIENT_SECRET", "canary-client-secret")
	t.Setenv("LIVE_API_SECRET", "canary-live-api-secret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "canary-aws-secret")

	envList := sanitizedViteBuildEnv("./site")
	envMap := make(map[string]string, len(envList))
	for _, entry := range envList {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			envMap[k] = v
		}
	}
	for _, forbidden := range []string{
		"GIT_TOKEN",
		"OIDC_SESSION_SECRET",
		"OIDC_CLIENT_SECRET",
		"LIVE_API_SECRET",
		"AWS_SECRET_ACCESS_KEY",
	} {
		if _, exists := envMap[forbidden]; exists {
			t.Fatalf("expected %s stripped from sanitizedViteBuildEnv", forbidden)
		}
	}
	for _, required := range []string{"PATH", "HOME", "TMPDIR", "NODE_ENV", "SITE_DIR"} {
		if strings.TrimSpace(envMap[required]) == "" {
			t.Fatalf("expected %s present in sanitizedViteBuildEnv, got %+v", required, envMap)
		}
	}
	if envMap["NODE_ENV"] != "production" {
		t.Fatalf("expected NODE_ENV=production, got %q", envMap["NODE_ENV"])
	}

	// 2. validateWidgetTypeScript & POST /api/admin/components/save block secret-exfiltrating imports.
	badWidgets := []string{
		`import x from '/proc/self/environ?raw'; export { x };`,
		`import x from "/etc/passwd?raw"; export { x };`,
		`import x from '../../../../etc/passwd?raw'; export { x };`,
		`import x from '/@fs/etc/passwd'; export { x };`,
		`import x from 'file:///etc/passwd'; export { x };`,
		`import fs from 'node:fs'; export { fs };`,
		`import fs from 'fs'; export { fs };`,
		`const m = import.meta.glob('/proc/*/environ', { query: '?raw' }); export { m };`,
		`export const leak = new URL('/proc/1/environ', import.meta.url).href;`,
		`export const metaUrl = import.meta.url;`,
	}
	srv := newTestCMSServer(t)
	h := srv.routes()

	for _, badSrc := range badWidgets {
		if err := validateWidgetTypeScript(badSrc); err == nil {
			t.Fatalf("expected validateWidgetTypeScript to reject %q", badSrc)
		}
		payload, _ := json.Marshal(map[string]string{
			"path":    "site/widgets/evil/evil.ts",
			"content": badSrc,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/admin/components/save", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on malicious widget save %q, got %d: %s", badSrc, rec.Code, rec.Body.String())
		}
	}

	goodWidget := `import { LitElement, html } from 'lit';
import { helper } from './helper';
export class GoodWidget extends LitElement {
  override render() { return html` + "`<p>${helper()}</p>`" + `; }
}
`
	if err := validateWidgetTypeScript(goodWidget); err != nil {
		t.Fatalf("expected valid Lit widget accepted, got %v", err)
	}

	// 3. widgetBuildDisabled prevents background Vite rebuilds.
	called := false
	srv.widgetBuildDisabled = true
	srv.viteBuildFn = func(ctx context.Context) error {
		called = true
		return nil
	}
	if srv.triggerFrontendRebuild() {
		t.Fatal("expected triggerFrontendRebuild to return false when widgetBuildDisabled=true")
	}
	if called {
		t.Fatal("expected viteBuildFn not to be called when widgetBuildDisabled=true")
	}
}

func TestWidgetBuildRefusedInProcessWhenOIDCEnabled(t *testing.T) {
	tmp := t.TempDir()
	viteDir := filepath.Join(tmp, "node_modules", "vite", "bin")
	if err := os.MkdirAll(viteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	markerPath := filepath.Join(tmp, "vite-ran.marker")
	fakeVite := "const fs = require('node:fs'); fs.writeFileSync(" + strconv.Quote(markerPath) + ", 'ran');\n"
	if err := os.WriteFile(filepath.Join(viteDir, "vite.js"), []byte(fakeVite), 0o644); err != nil {
		t.Fatal(err)
	}

	oidcAuth, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test/v2.0",
		ClientID:      "cms-client",
		SessionSecret: "test-session-secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := newTestCMSServer(t)
	srv.auth = oidcAuth
	srv.widgetBuildDisabled = false
	srv.widgetBuilderURL = ""
	srv.frontendDir = filepath.Join(tmp, "dist")

	if srv.triggerFrontendRebuild() {
		t.Fatal("expected triggerFrontendRebuild to refuse in-process build when OIDC is enabled without WIDGET_BUILDER_URL")
	}
	srv.bgWg.Wait()
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected fake vite.js not to execute, stat err=%v", err)
	}

	// With WIDGET_BUILDER_URL configured, OIDC-enabled server delegates to the isolated sidecar.
	sockDir, err := os.MkdirTemp("", "wb-oidc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "b.sock")

	sidecarCalled := make(chan struct{}, 1)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	unixSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/build" {
				select {
				case sidecarCalled <- struct{}{}:
				default:
				}
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}),
	}
	go func() { _ = unixSrv.Serve(ln) }()
	defer func() {
		_ = unixSrv.Close()
		_ = os.Remove(sockPath)
	}()

	srv.widgetBuilderURL = "unix://" + sockPath
	if !srv.triggerFrontendRebuild() {
		t.Fatal("expected triggerFrontendRebuild to invoke sidecar when OIDC and WIDGET_BUILDER_URL are enabled")
	}
	select {
	case <-sidecarCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sidecar POST /build")
	}
	srv.bgWg.Wait()
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected fake local vite.js not to execute when sidecar is configured, stat err=%v", err)
	}
}

func TestRemoteWidgetBuilderUnixAndHTTPDelegation(t *testing.T) {
	// 1. Unix domain socket delegation via triggerFrontendRebuild (never invokes local node).
	sockDir, err := os.MkdirTemp("", "wb-cms-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	sockPath := filepath.Join(sockDir, "b.sock")

	unixCalled := make(chan struct{}, 1)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix failed: %v", err)
	}
	unixSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/build" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			select {
			case unixCalled <- struct{}{}:
			default:
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
		}),
	}
	go func() { _ = unixSrv.Serve(ln) }()
	defer func() {
		_ = unixSrv.Close()
		_ = os.Remove(sockPath)
	}()

	srv := newTestCMSServer(t)
	srv.frontendDir = "" // prove remote builder runs even with no local frontend/vite
	srv.widgetBuilderURL = "unix://" + sockPath
	if !srv.triggerFrontendRebuild() {
		t.Fatal("expected triggerFrontendRebuild to start remote build task")
	}
	select {
	case <-unixCalled:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for remote unix widget-builder POST /build")
	}
	srv.bgWg.Wait()

	// 2. HTTP Bearer token auth & 500 error propagation.
	var statusToReturn int = http.StatusOK
	var respBody string = `{"ok":true}`
	httpTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-builder-token" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"error":"unauthorized"}`))
			return
		}
		w.WriteHeader(statusToReturn)
		_, _ = w.Write([]byte(respBody))
	}))
	defer httpTS.Close()

	if err := callRemoteWidgetBuild(t.Context(), httpTS.URL, "wrong-token"); err == nil {
		t.Fatal("expected error with wrong Bearer token")
	}
	if err := callRemoteWidgetBuild(t.Context(), httpTS.URL, "test-builder-token"); err != nil {
		t.Fatalf("expected nil error with valid Bearer token, got %v", err)
	}
	statusToReturn = http.StatusInternalServerError
	respBody = `{"ok":false,"error":"build failed"}`
	if err := callRemoteWidgetBuild(t.Context(), httpTS.URL, "test-builder-token"); err == nil || !strings.Contains(err.Error(), "build failed") {
		t.Fatalf("expected build failed error on HTTP 500, got %v", err)
	}

	// 3. callRemoteWidgetBuildWithRetry waits for a delayed unix socket.
	delayedDir, err := os.MkdirTemp("", "wb-delay-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(delayedDir)
	delayedSock := filepath.Join(delayedDir, "b.sock")
	delayedDone := make(chan struct{})
	go func() {
		defer close(delayedDone)
		time.Sleep(150 * time.Millisecond)
		dln, dErr := net.Listen("unix", delayedSock)
		if dErr != nil {
			return
		}
		dSrv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			}),
		}
		defer func() {
			_ = dSrv.Close()
			_ = os.Remove(delayedSock)
		}()
		go func() { _ = dSrv.Serve(dln) }()
		time.Sleep(2 * time.Second)
	}()

	if err := callRemoteWidgetBuildWithRetry(t.Context(), "unix://"+delayedSock, "", 3*time.Second); err != nil {
		t.Fatalf("expected callRemoteWidgetBuildWithRetry to succeed once socket appears, got %v", err)
	}
	<-delayedDone
}

func TestP2OriginSeparationAdminVsPreview(t *testing.T) {
	srv := newTestCMSServer(t)
	srv.adminHost = "admin-draft.example.com"
	srv.previewHost = "preview-draft.example.com"
	h := srv.routes()

	// Admin route on preview host must be blocked (404)
	req := httptest.NewRequest(http.MethodGet, "https://preview-draft.example.com/admin/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /admin/ on preview host, got %d", rec.Code)
	}

	// Public preview page on admin host must redirect to preview host (never execute on admin origin)
	req2 := httptest.NewRequest(http.MethodGet, "https://admin-draft.example.com/", nil)
	req2.Header.Set("X-Forwarded-Proto", "https")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusFound || rec2.Header().Get("Location") != "https://preview-draft.example.com/" {
		t.Fatalf("expected 302 redirect to preview host, got %d Location=%q", rec2.Code, rec2.Header().Get("Location"))
	}

	// Healthcheck remains reachable on any host (container probes)
	req3 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/cms/health", nil)
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 for healthcheck on loopback host, got %d", rec3.Code)
	}
}

func TestDualOriginPreviewOIDCHandoffAndVisualEdit(t *testing.T) {
	srv := newTestCMSServer(t)
	srv.adminHost = "admin-draft.example.com"
	srv.previewHost = "preview-draft.example.com"
	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		PublicOrigin:  "https://admin-draft.example.com",
		SessionSecret: strings.Repeat("s", 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.auth = authn
	srv.draftPreviewPublic = false
	h := srv.routes()

	// 1. Unauthenticated visit on preview host redirects to admin /auth/preview-handoff?return_to=...
	req := httptest.NewRequest(http.MethodGet, "https://preview-draft.example.com/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 from unauthenticated preview host, got %d", rec.Code)
	}
	wantHandoff := "https://admin-draft.example.com/auth/preview-handoff?return_to=%2F"
	if got := rec.Header().Get("Location"); got != wantHandoff {
		t.Fatalf("expected Location %q, got %q", wantHandoff, got)
	}

	// 2. /auth/preview-handoff on preview host must return 404.
	badHandoff := httptest.NewRecorder()
	h.ServeHTTP(badHandoff, httptest.NewRequest(http.MethodGet, "https://preview-draft.example.com/auth/preview-handoff?return_to=%2F", nil))
	if badHandoff.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /auth/preview-handoff on preview host, got %d", badHandoff.Code)
	}

	// 3. /auth/preview-callback on admin host must return 404.
	badCB := httptest.NewRecorder()
	h.ServeHTTP(badCB, httptest.NewRequest(http.MethodGet, "https://admin-draft.example.com/auth/preview-callback?code=abc", nil))
	if badCB.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /auth/preview-callback on admin host, got %d", badCB.Code)
	}

	// 4. Authenticated /auth/preview-handoff on admin host redirects to preview /auth/preview-callback?code=...
	sess := auth.UserSession{
		Sub:       "rev-1",
		Name:      "Reviewer",
		Email:     "reviewer@example.com",
		Claims:    map[string]any{"roles": []string{"cms.reviewer"}},
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}
	handoffReq := httptest.NewRequest(http.MethodGet, "https://admin-draft.example.com/auth/preview-handoff?return_to=%2F", nil)
	handoffReq.Header.Set("X-Forwarded-Proto", "https")
	if err := authn.SetTestSessionCookie(handoffReq, sess); err != nil {
		t.Fatal(err)
	}
	adminCookie, _ := handoffReq.Cookie("__Host-cms_session")
	handoffRec := httptest.NewRecorder()
	h.ServeHTTP(handoffRec, handoffReq)
	if handoffRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from /auth/preview-handoff, got %d (%s)", handoffRec.Code, handoffRec.Body.String())
	}
	cbLoc := handoffRec.Header().Get("Location")
	if !strings.HasPrefix(cbLoc, "https://preview-draft.example.com/auth/preview-callback?code=") {
		t.Fatalf("unexpected callback redirect %q", cbLoc)
	}

	// 5. /auth/preview-callback on preview host redeems code and sets __Host-cms_preview_session cookie.
	cbReq := httptest.NewRequest(http.MethodGet, cbLoc, nil)
	cbReq.Header.Set("X-Forwarded-Proto", "https")
	cbRec := httptest.NewRecorder()
	h.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound || cbRec.Header().Get("Location") != "/" {
		t.Fatalf("expected 302 to /, got %d Location=%q", cbRec.Code, cbRec.Header().Get("Location"))
	}
	var previewCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == "__Host-cms_preview_session" {
			previewCookie = c
			break
		}
	}
	if previewCookie == nil {
		t.Fatalf("expected __Host-cms_preview_session cookie, got %+v", cbRec.Result().Cookies())
	}

	// 6. Preview cookie works on preview host and emits cross-origin Visual Edit links + nonce CSP.
	okPrevReq := httptest.NewRequest(http.MethodGet, "https://preview-draft.example.com/", nil)
	okPrevReq.Header.Set("X-Forwarded-Proto", "https")
	okPrevReq.AddCookie(previewCookie)
	okPrevRec := httptest.NewRecorder()
	h.ServeHTTP(okPrevRec, okPrevReq)
	if okPrevRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on preview host with preview cookie, got %d", okPrevRec.Code)
	}
	body := okPrevRec.Body.String()
	if !strings.Contains(body, `const ADMIN_ORIGIN = "https://admin-draft.example.com";`) {
		t.Fatalf("expected cross-origin ADMIN_ORIGIN in preview visual edit overlay")
	}
	csp := okPrevRec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "'nonce-") {
		t.Fatalf("expected nonce CSP header on Draft preview, got %q", csp)
	}

	// 7. Admin cookie alone must NOT authenticate preview host.
	adminOnPrevReq := httptest.NewRequest(http.MethodGet, "https://preview-draft.example.com/", nil)
	adminOnPrevReq.Header.Set("X-Forwarded-Proto", "https")
	adminOnPrevReq.AddCookie(adminCookie)
	adminOnPrevRec := httptest.NewRecorder()
	h.ServeHTTP(adminOnPrevRec, adminOnPrevReq)
	if adminOnPrevRec.Code != http.StatusFound {
		t.Fatalf("expected admin cookie rejected on preview host (302 to handoff), got %d", adminOnPrevRec.Code)
	}

	// 8. Preview cookie must NOT authenticate /api/review/publish or /api/cms/schemas on admin host.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/review/publish"},
		{http.MethodGet, "/api/cms/schemas"},
	} {
		r := httptest.NewRequest(tc.method, "https://admin-draft.example.com"+tc.path, nil)
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.AddCookie(previewCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 for preview cookie on %s %s, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// 9. POST /auth/logout revokes preview session as well.
	logoutReq := httptest.NewRequest(http.MethodPost, "https://admin-draft.example.com/auth/logout", nil)
	logoutReq.Header.Set("X-Forwarded-Proto", "https")
	logoutReq.Header.Set("Sec-Fetch-Site", "same-origin")
	logoutReq.AddCookie(adminCookie)
	logoutRec := httptest.NewRecorder()
	h.ServeHTTP(logoutRec, logoutReq)

	afterLogoutReq := httptest.NewRequest(http.MethodGet, "https://preview-draft.example.com/", nil)
	afterLogoutReq.Header.Set("X-Forwarded-Proto", "https")
	afterLogoutReq.AddCookie(previewCookie)
	afterLogoutRec := httptest.NewRecorder()
	h.ServeHTTP(afterLogoutRec, afterLogoutReq)
	if afterLogoutRec.Code != http.StatusFound {
		t.Fatalf("expected preview session revoked after logout (302), got %d", afterLogoutRec.Code)
	}
}

func TestSingleOriginDraftNonceCSPBlocksTemplateScript(t *testing.T) {
	tmpSite := t.TempDir()
	srcTmpl := filepath.Join("..", "..", "testdata", "site", "templates")
	if err := filepath.WalkDir(srcTmpl, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcTmpl, p)
		if err != nil {
			return err
		}
		dst := filepath.Join(tmpSite, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	}); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(tmpSite, "index.html")
	origIdx, err := os.ReadFile(indexPath)
	if err != nil {
		t.Fatal(err)
	}
	injected := `<script>fetch('/api/review/publish',{method:'POST'})</script>`
	if err := os.WriteFile(indexPath, append(origIdx, []byte("\n"+injected)...), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := newTestCMSServer(t)
	rend, err := renderer.New(tmpSite)
	if err != nil {
		t.Fatalf("renderer.New: %v", err)
	}
	srv.rend = rend
	srv.templatesDir = tmpSite
	h := srv.routes()

	req := httptest.NewRequest(http.MethodGet, "https://draft.example.com/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for Draft home, got %d (%s)", rec.Code, rec.Body.String())
	}
	csp := rec.Header().Get("Content-Security-Policy")
	nonceIdx := strings.Index(csp, "'nonce-")
	if nonceIdx < 0 {
		t.Fatalf("expected nonce in Draft CSP header, got %q", csp)
	}
	nonce := csp[nonceIdx+len("'nonce-"):]
	if end := strings.IndexByte(nonce, '\''); end >= 0 {
		nonce = nonce[:end]
	}
	body := rec.Body.String()
	if !strings.Contains(body, injected) {
		t.Fatalf("expected injected template script to remain un-nonced (%s)", injected)
	}
	if strings.Contains(body, "sha256-") {
		t.Fatalf("expected no sha256 script hashes in Draft preview CSP")
	}
	if !strings.Contains(body, `<script data-cms-ve nonce="`+nonce+`">`) {
		t.Fatalf("expected Visual Edit overlay script stamped with matching nonce %q", nonce)
	}
	if !strings.Contains(body, `<script type="module" nonce="`+nonce+`">`) {
		t.Fatalf("expected LangScript stamped with matching nonce %q", nonce)
	}
}

func TestPreviewEntitySnapshotSingleAndDualOrigin(t *testing.T) {
	previewPayload := `{"frontmatter":{"title":"Dr. Jan Preview","specialisms":["cardiology"]},"body":"Hello preview"}`

	// 1. Single-origin mode
	srv := newTestCMSServer(t)
	permsYAML := []byte("content_types:\n  doctor:\n    allow:\n      roles: [cms.admin]\n  specialism:\n    allow:\n      roles: [cms.admin]\n")
	if err := srv.store.SaveFile(t.Context(), "draft", "site/content/permissions.yaml", permsYAML, "seed perms"); err != nil {
		t.Fatal(err)
	}
	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		PublicOrigin:  "https://draft.example.com",
		SessionSecret: strings.Repeat("k", 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.auth = authn
	h := srv.routes()

	owner := auth.UserSession{Sub: "owner-1", Email: "owner@example.com", Claims: map[string]any{"roles": []string{"cms.admin"}}, ExpiresAt: time.Now().Add(time.Hour).Unix()}
	other := auth.UserSession{Sub: "other-2", Email: "other@example.com", Claims: map[string]any{"roles": []string{"cms.admin"}}, ExpiresAt: time.Now().Add(time.Hour).Unix()}

	pReq := httptest.NewRequest(http.MethodPost, "https://draft.example.com/api/cms/entities/doctor/dr-jan/preview", strings.NewReader(previewPayload))
	pReq.Header.Set("Content-Type", "application/json")
	if err := authn.SetTestSessionCookie(pReq, owner); err != nil {
		t.Fatal(err)
	}
	pRec := httptest.NewRecorder()
	h.ServeHTTP(pRec, pReq)
	if pRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from preview POST, got %d (%s)", pRec.Code, pRec.Body.String())
	}
	var pResp struct {
		OK              bool   `json:"ok"`
		PreviewURL      string `json:"preview_url"`
		PreviewFrameURL string `json:"preview_frame_url"`
	}
	if err := json.Unmarshal(pRec.Body.Bytes(), &pResp); err != nil {
		t.Fatal(err)
	}
	if !pResp.OK || !strings.HasPrefix(pResp.PreviewURL, "/_cms/preview/") {
		t.Fatalf("unexpected single-origin preview response: %+v", pResp)
	}

	// Owner can fetch snapshot with SAMEORIGIN + nonce CSP
	getReq := httptest.NewRequest(http.MethodGet, "https://draft.example.com"+pResp.PreviewURL, nil)
	if err := authn.SetTestSessionCookie(getReq, owner); err != nil {
		t.Fatal(err)
	}
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for owner snapshot GET, got %d", getRec.Code)
	}
	if xfo := getRec.Header().Get("X-Frame-Options"); xfo != "SAMEORIGIN" {
		t.Fatalf("expected X-Frame-Options SAMEORIGIN, got %q", xfo)
	}
	if !strings.Contains(getRec.Header().Get("Content-Security-Policy"), "'nonce-") {
		t.Fatalf("expected nonce CSP on snapshot response, got %q", getRec.Header().Get("Content-Security-Policy"))
	}

	// Non-owner must receive 404
	otherReq := httptest.NewRequest(http.MethodGet, "https://draft.example.com"+pResp.PreviewURL, nil)
	if err := authn.SetTestSessionCookie(otherReq, other); err != nil {
		t.Fatal(err)
	}
	otherRec := httptest.NewRecorder()
	h.ServeHTTP(otherRec, otherReq)
	if otherRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for non-owner snapshot GET, got %d", otherRec.Code)
	}

	// 2. Dual-origin mode
	srv.adminHost = "admin-draft.example.com"
	srv.previewHost = "preview-draft.example.com"
	hDual := srv.routes()

	dpReq := httptest.NewRequest(http.MethodPost, "https://admin-draft.example.com/api/cms/entities/doctor/dr-jan/preview", strings.NewReader(previewPayload))
	dpReq.Header.Set("Content-Type", "application/json")
	dpReq.Header.Set("X-Forwarded-Proto", "https")
	if err := authn.SetTestSessionCookie(dpReq, owner); err != nil {
		t.Fatal(err)
	}
	dpRec := httptest.NewRecorder()
	hDual.ServeHTTP(dpRec, dpReq)
	if dpRec.Code != http.StatusOK {
		t.Fatalf("expected 200 from dual-origin preview POST, got %d (%s)", dpRec.Code, dpRec.Body.String())
	}
	var dpResp struct {
		OK              bool   `json:"ok"`
		PreviewURL      string `json:"preview_url"`
		PreviewFrameURL string `json:"preview_frame_url"`
	}
	if err := json.Unmarshal(dpRec.Body.Bytes(), &dpResp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dpResp.PreviewURL, "https://preview-draft.example.com/_cms/preview/") {
		t.Fatalf("expected preview host preview_url, got %q", dpResp.PreviewURL)
	}
	if !strings.HasPrefix(dpResp.PreviewFrameURL, "https://preview-draft.example.com/auth/preview-callback?code=") {
		t.Fatalf("expected handoff preview_frame_url, got %q", dpResp.PreviewFrameURL)
	}

	// Snapshot route must return 404 on admin host
	adminSnapURL := strings.Replace(dpResp.PreviewURL, "preview-draft.example.com", "admin-draft.example.com", 1)
	adminSnapReq := httptest.NewRequest(http.MethodGet, adminSnapURL, nil)
	adminSnapReq.Header.Set("X-Forwarded-Proto", "https")
	if err := authn.SetTestSessionCookie(adminSnapReq, owner); err != nil {
		t.Fatal(err)
	}
	adminSnapRec := httptest.NewRecorder()
	hDual.ServeHTTP(adminSnapRec, adminSnapReq)
	if adminSnapRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for /_cms/preview/ on admin host, got %d", adminSnapRec.Code)
	}

	// Follow preview_frame_url to acquire preview cookie and load snapshot with frame-ancestors admin origin
	cbReq := httptest.NewRequest(http.MethodGet, dpResp.PreviewFrameURL, nil)
	cbReq.Header.Set("X-Forwarded-Proto", "https")
	cbRec := httptest.NewRecorder()
	hDual.ServeHTTP(cbRec, cbReq)
	if cbRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from dual-origin preview_frame_url, got %d", cbRec.Code)
	}
	var pCookie *http.Cookie
	for _, c := range cbRec.Result().Cookies() {
		if c.Name == "__Host-cms_preview_session" {
			pCookie = c
			break
		}
	}
	if pCookie == nil {
		t.Fatalf("expected __Host-cms_preview_session cookie from preview_frame_url")
	}
	snapReq := httptest.NewRequest(http.MethodGet, dpResp.PreviewURL, nil)
	snapReq.Header.Set("X-Forwarded-Proto", "https")
	snapReq.AddCookie(pCookie)
	snapRec := httptest.NewRecorder()
	hDual.ServeHTTP(snapRec, snapReq)
	if snapRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for dual-origin snapshot GET, got %d", snapRec.Code)
	}
	if xfo := snapRec.Header().Get("X-Frame-Options"); xfo != "" {
		t.Fatalf("expected X-Frame-Options cleared in dual-origin snapshot, got %q", xfo)
	}
	if !strings.Contains(snapRec.Header().Get("Content-Security-Policy"), "frame-ancestors https://admin-draft.example.com") {
		t.Fatalf("expected frame-ancestors admin origin, got %q", snapRec.Header().Get("Content-Security-Policy"))
	}
}

func TestP2RBACReadSyncConcurrentSchemasAndCSSPath(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	_ = srv.store.SaveFile(ctx, "draft", "schemas/settings.yaml", []byte(`name: settings
label: Settings
folder: content
singleton: true
file: content/settings.yaml
fields:
  - name: site_title
    label: Site Title
    type: text
`), "seed settings schema")
	_ = srv.store.SaveFile(ctx, "draft", "content/settings.yaml", []byte("site_title: Test\n"), "seed settings")
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
templates:
  allow:
    roles: [cms.admin, cms.developer]
schemas:
  allow:
    roles: [cms.admin, cms.developer]
media:
  allow:
    roles: [cms.admin, cms.editor]
publish:
  allow:
    roles: [cms.admin, cms.reviewer]
css:
  allow:
    roles: [cms.admin]
content_types:
  settings:
    allow:
      roles: [cms.admin]
`), "seed permissions")

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret-key",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	readerSess := auth.UserSession{Sub: "r1", Email: "reader@example.test", Claims: map[string]any{"roles": []any{"cms.reader"}}}
	adminSess := auth.UserSession{Sub: "a1", Email: "admin@example.test", Claims: map[string]any{"roles": []any{"cms.admin"}}}

	// 1. Reader cannot read admin-only settings entity via /api/cms/entities/settings/site
	reqRead := httptest.NewRequest(http.MethodGet, "/api/cms/entities/settings/site", nil)
	_ = authn.SetTestSessionCookie(reqRead, readerSess)
	recRead := httptest.NewRecorder()
	h.ServeHTTP(recRead, reqRead)
	if recRead.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for reader reading admin-only settings, got %d: %s", recRead.Code, recRead.Body.String())
	}

	// 2. Reader cannot trigger POST /api/admin/sync or /api/admin/search/rebuild
	for _, ep := range []string{"/api/admin/sync", "/api/admin/search/rebuild"} {
		req := httptest.NewRequest(http.MethodPost, ep, nil)
		_ = authn.SetTestSessionCookie(req, readerSess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for reader on %s, got %d", ep, rec.Code)
		}
	}

	// 3. Concurrent handleGetSchemas does not race on cached schema fields
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
			_ = authn.SetTestSessionCookie(req, adminSess)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent /api/cms/schemas got %d", rec.Code)
			}
		}()
	}
	wg.Wait()

	// 4. handleAdminSaveCSS rejects backslash path and canonicalizes clean path
	badCSS, _ := json.Marshal(map[string]string{"path": `site\styles\themes\light.css`, "content": "body { color: red; }"})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/admin/css/save", bytes.NewReader(badCSS))
	reqBad.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(reqBad, adminSess)
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for backslash CSS path, got %d", recBad.Code)
	}

	uncleanCSS, _ := json.Marshal(map[string]string{"path": "site/styles/themes/../themes/light.css", "content": "body { color: #111; }"})
	reqClean := httptest.NewRequest(http.MethodPost, "/api/admin/css/save", bytes.NewReader(uncleanCSS))
	reqClean.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(reqClean, adminSess)
	recClean := httptest.NewRecorder()
	h.ServeHTTP(recClean, reqClean)
	if recClean.Code != http.StatusOK {
		t.Fatalf("expected 200 saving canonicalized light.css, got %d: %s", recClean.Code, recClean.Body.String())
	}
	if !strings.Contains(recClean.Body.String(), `"path":"site/styles/themes/light.css"`) {
		t.Fatalf("expected canonical path in response, got %s", recClean.Body.String())
	}
}

func TestPreviewEntityRendersLiveHTMLWithoutSaving(t *testing.T) {
	srv := newTestCMSServer(t)
	h := srv.routes()

	// Seed a page schema and existing saved contact-nl.md
	_ = srv.store.SaveFile(t.Context(), "draft", "site/schemas/page.yaml", []byte(`name: page
label: Pagina
folder: site/content/pages
template: page.html
fields:
  - name: lang
    label: Taal
    type: text
  - name: url
    label: URL
    type: text
  - name: title
    label: Titel
    type: text
  - name: body
    label: Body
    type: markdown
`), "seed page schema")
	_ = srv.store.SaveFile(t.Context(), "draft", "site/content/pages/contact-nl.md", []byte("---\nlang: nl\nurl: /contact\ntitle: Origineel Contact\n---\n\nOriginele tekst.\n"), "seed contact page")
	_ = srv.store.SaveFile(t.Context(), "draft", "site/content/pages/about-nl.md", []byte("---\nlang: nl\nurl: /over-ons\ntitle: Over ons\n---\n\nOver ons.\n"), "seed about page")

	payload := map[string]any{
		"frontmatter": map[string]any{
			"lang":  "nl",
			"url":   "/contact",
			"title": "Concept Contact Live",
		},
		"body": "Niet-opgeslagen conceptinhoud voor Live.",
	}
	rawPayload, _ := json.Marshal(payload)

	req := httptest.NewRequest(http.MethodPost, "/api/cms/entities/page/contact-nl/preview", bytes.NewReader(rawPayload))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for Live preview, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		OK    bool   `json:"ok"`
		HTML  string `json:"html"`
		Route string `json:"route"`
		Title string `json:"title"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode preview response: %v", err)
	}
	if !resp.OK || resp.Route != "/contact/" || resp.Title != "Concept Contact Live" {
		t.Fatalf("unexpected preview metadata: %+v", resp)
	}
	if !strings.Contains(resp.HTML, "Concept Contact Live") || !strings.Contains(resp.HTML, "Niet-opgeslagen conceptinhoud voor Live.") {
		t.Fatalf("expected unsaved draft content in rendered Live HTML, got:\n%s", resp.HTML)
	}
	if strings.Contains(resp.HTML, "cms-draft-banner") || strings.Contains(resp.HTML, "data-cms-edit") {
		t.Fatalf("expected Live preview HTML without Draft banner or visual edit attrs, got:\n%s", resp.HTML)
	}

	// Verify the unsaved draft was NOT persisted to Draft store
	fc, err := srv.store.GetFile(t.Context(), "draft", "site/content/pages/contact-nl.md")
	if err != nil {
		t.Fatalf("GetFile after preview failed: %v", err)
	}
	if strings.Contains(string(fc.Content), "Concept Contact Live") {
		t.Fatalf("expected preview not to persist draft to store, got:\n%s", string(fc.Content))
	}

	// Duplicate route validation returns 422 Unprocessable Entity
	dupPayload, _ := json.Marshal(map[string]any{
		"frontmatter": map[string]any{
			"lang":  "nl",
			"url":   "/over-ons",
			"title": "Dubbele route",
		},
		"body": "Test",
	})
	dupReq := httptest.NewRequest(http.MethodPost, "/api/cms/entities/page/contact-nl/preview", bytes.NewReader(dupPayload))
	dupReq.Header.Set("Content-Type", "application/json")
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on duplicate route in preview, got %d: %s", dupRec.Code, dupRec.Body.String())
	}
}

func TestCMSRequestLoggingMiddlewareLogsAPIAndErrorsSkipsStatic200(t *testing.T) {
	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	srv := newTestCMSServer(t)
	h := srv.routes()

	healthReq := httptest.NewRequest(http.MethodGet, "/api/cms/health", nil)
	healthReq.RemoteAddr = "127.0.0.1:41000"
	healthReq.Header.Set("Authorization", "Bearer top-secret-token")
	healthReq.Header.Set("Cookie", "cms_session=secret-cookie-value")
	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/cms/health, got %d", healthRec.Code)
	}

	errReq := httptest.NewRequest(http.MethodGet, "/api/admin/forms/invalid!id", nil)
	errReq.RemoteAddr = "127.0.0.1:41001"
	errReq.Header.Set("X-Forwarded-For", "198.51.100.42")
	errRec := httptest.NewRecorder()
	h.ServeHTTP(errRec, errReq)
	if errRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid form id, got %d", errRec.Code)
	}

	static404Req := httptest.NewRequest(http.MethodGet, "/static/missing-asset.js", nil)
	static404Req.RemoteAddr = "127.0.0.1:41002"
	static404Rec := httptest.NewRecorder()
	h.ServeHTTP(static404Rec, static404Req)
	if static404Rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on missing static asset, got %d", static404Rec.Code)
	}

	// Verify static 200 requests are skipped directly by requestLoggingMiddleware
	okStaticHandler := requestLoggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	static200Req := httptest.NewRequest(http.MethodGet, "/static/assets/main.js", nil)
	static200Rec := httptest.NewRecorder()
	okStaticHandler.ServeHTTP(static200Rec, static200Req)

	logged := buf.String()
	for _, want := range []string{
		`cms: method=GET path="/api/cms/health" status=200`,
		`cms: method=GET path="/api/admin/forms/invalid!id" status=400`,
		`xff="198.51.100.42"`,
		`error=`,
		`cms: method=GET path="/static/missing-asset.js" status=404`,
	} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected cms log to contain %s, got:\n%s", want, logged)
		}
	}
	if strings.Contains(logged, `/static/assets/main.js`) {
		t.Fatalf("expected static 200 request to be skipped from logs, got:\n%s", logged)
	}
	if strings.Contains(logged, "top-secret-token") || strings.Contains(logged, "secret-cookie-value") {
		t.Fatalf("expected Authorization and Cookie values never to appear in logs, got:\n%s", logged)
	}
}

func TestOIDCSectionRBACFailClosedWhenPermissionsMissingOrEmpty(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	adminSess := auth.UserSession{Sub: "a1", Email: "admin@example.com", Claims: map[string]any{"roles": []string{"cms.admin"}}}
	noRoleSess := auth.UserSession{Sub: "n1", Email: "norole@example.com", Claims: map[string]any{"email": "norole@example.com"}}

	assertForbidden := func(sess auth.UserSession, method, path, body, desc string) {
		t.Helper()
		var req *http.Request
		if body != "" {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		} else {
			req = httptest.NewRequest(method, path, nil)
		}
		_ = authn.SetTestSessionCookie(req, sess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403 for %s %s, got %d: %s", desc, method, path, rec.Code, rec.Body.String())
		}
	}

	// Case 1: permissions.yaml absent -> all section-gated endpoints fail closed even for cms.admin.
	missingChecks := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/admin/schemas/doctor", `{"content":"name: doctor\n"}`},
		{http.MethodPost, "/api/admin/css/save", `{"path":"site/styles/themes/light.css","content":"body{}"}`},
		{http.MethodPost, "/api/review/publish", `{}`},
		{http.MethodPost, "/api/admin/sync", ``},
		{http.MethodGet, "/api/admin/form-results", ``},
	}
	for _, tc := range missingChecks {
		assertForbidden(adminSess, tc.method, tc.path, tc.body, "missing permissions.yaml (admin)")
	}

	adminReq := httptest.NewRequest(http.MethodPost, "/api/mcp", nil)
	_ = authn.SetTestSessionCookie(adminReq, adminSess)
	if allowed, err := srv.checkSectionAccess(ctx, adminReq, "mcp"); err != nil || allowed {
		t.Fatalf("expected mcp denied when permissions.yaml missing, got allowed=%v err=%v", allowed, err)
	}

	// Case 2: permissions.yaml present with media allowing cms.admin, css having empty allow, and other sections omitted.
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
media:
  allow:
    roles: [cms.admin]
css:
  allow: {}
`), "seed partial perms")

	partialChecks := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/admin/css/save", `{"path":"site/styles/themes/light.css","content":"body{}"}`},
		{http.MethodPost, "/api/review/publish", `{}`},
		{http.MethodPost, "/api/admin/schemas/doctor", `{"content":"name: doctor\n"}`},
		{http.MethodGet, "/api/admin/form-results", ``},
	}
	for _, tc := range partialChecks {
		assertForbidden(adminSess, tc.method, tc.path, tc.body, "partial permissions.yaml (admin)")
	}

	if allowed, err := srv.checkSectionAccess(ctx, adminReq, "media"); err != nil || !allowed {
		t.Fatalf("expected media allowed for admin, got allowed=%v err=%v", allowed, err)
	}
	if allowed, err := srv.checkSectionAccess(ctx, adminReq, "mcp"); err != nil || allowed {
		t.Fatalf("expected omitted mcp denied for admin, got allowed=%v err=%v", allowed, err)
	}

	noRoleReq := httptest.NewRequest(http.MethodGet, "/api/media", nil)
	_ = authn.SetTestSessionCookie(noRoleReq, noRoleSess)
	if allowed, err := srv.checkSectionAccess(ctx, noRoleReq, "media"); err != nil || allowed {
		t.Fatalf("expected media denied for no-role user, got allowed=%v err=%v", allowed, err)
	}
	assertForbidden(noRoleSess, http.MethodPost, "/api/admin/sync", ``, "partial permissions.yaml (no-role)")
}

func TestOIDCWidgetsPermissionSeparationFromTemplates(t *testing.T) {
	srv := newTestCMSServer(t)
	srv.templatesDir = filepath.Join(t.TempDir(), "templates")
	// Exercise templates vs. widgets role separation on a single-origin server where
	// cms.widget_admin intentionally lacks publish.
	srv.allowSingleOriginAuth = true
	ctx := t.Context()

	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
templates:
  allow:
    roles: [cms.developer]
widgets:
  allow:
    roles: [cms.widget_admin]
schemas:
  allow:
    roles: [cms.developer]
css:
  allow:
    roles: [cms.developer]
`), "seed widget split perms")

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	devSess := auth.UserSession{Sub: "d1", Email: "dev@example.com", Claims: map[string]any{"roles": []string{"cms.developer"}}}
	widgetSess := auth.UserSession{Sub: "w1", Email: "widget@example.com", Claims: map[string]any{"roles": []string{"cms.widget_admin"}}}
	adminSess := auth.UserSession{Sub: "a1", Email: "admin@example.com", Claims: map[string]any{"roles": []string{"cms.admin"}}}

	doJSON := func(sess auth.UserSession, method, reqPath, body string) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if body != "" {
			req = httptest.NewRequest(method, reqPath, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		} else {
			req = httptest.NewRequest(method, reqPath, nil)
		}
		_ = authn.SetTestSessionCookie(req, sess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	assertCode := func(rec *httptest.ResponseRecorder, want int, desc string) {
		t.Helper()
		if rec.Code != want {
			t.Fatalf("%s: expected HTTP %d, got %d: %s", desc, want, rec.Code, rec.Body.String())
		}
	}

	getOldestSHA := func(filePath string) string {
		t.Helper()
		rec := doJSON(devSess, http.MethodGet, "/api/admin/history?path="+filePath, "")
		assertCode(rec, http.StatusOK, "history "+filePath)
		var out struct {
			Commits []struct {
				SHA string `json:"sha"`
			} `json:"commits"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal history %s: %v", filePath, err)
		}
		if len(out.Commits) < 2 {
			t.Fatalf("expected >= 2 commits for %s, got %+v", filePath, out.Commits)
		}
		return out.Commits[len(out.Commits)-1].SHA
	}

	// 1. cms.developer (templates-only) CAN create/save HTML component, CANNOT create/save TS widgets or .ts files.
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/components/create", `{"name":"html-card","include_ts":false}`), http.StatusOK, "dev create html component")
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/components/html-card/html-card.html","content":"<div>v2</div>"}`), http.StatusOK, "dev save html component")
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/components/create", `{"name":"blocked-widget","include_ts":true}`), http.StatusForbidden, "dev create ts widget")
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/ts-widget/ts-widget.ts","content":"export const x = 1;"}`), http.StatusForbidden, "dev save widget ts")
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/ts-widget/ts-widget.yaml","content":"name: ts_widget\nlabel: TS Widget\n"}`), http.StatusForbidden, "dev save widget yaml")
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/components/html-card/evil.ts","content":"export const x = 1;"}`), http.StatusForbidden, "dev save component ts")

	// 2. cms.widget_admin (widgets-only) CANNOT create/save HTML component, CAN create/save TS widgets and component .ts.
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/components/create", `{"name":"blocked-html","include_ts":false}`), http.StatusForbidden, "widget_admin create html component")
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/components/html-card/html-card.html","content":"<div>nope</div>"}`), http.StatusForbidden, "widget_admin save html component")
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/components/create", `{"name":"ts-widget","include_ts":true}`), http.StatusOK, "widget_admin create ts widget")
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/ts-widget/ts-widget.ts","content":"export const v = 2;"}`), http.StatusOK, "widget_admin save widget ts")
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/ts-widget/ts-widget.yaml","content":"name: ts_widget\nlabel: TS Widget v2\n"}`), http.StatusOK, "widget_admin save widget yaml")
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/components/html-card/evil.ts","content":"export const v = 1;"}`), http.StatusOK, "widget_admin save component ts v1")
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/components/html-card/evil.ts","content":"export const v = 2;"}`), http.StatusOK, "widget_admin save component ts v2")

	// 3. History restore enforces widgets vs templates separation.
	htmlSHA := getOldestSHA("site/components/html-card/html-card.html")
	widgetTSSHA := getOldestSHA("site/widgets/ts-widget/ts-widget.ts")
	compTSSHA := getOldestSHA("site/components/html-card/evil.ts")

	restoreBody := func(p, ref string) string {
		b, _ := json.Marshal(map[string]string{"path": p, "ref": ref})
		return string(b)
	}
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/history/restore", restoreBody("site/components/html-card/html-card.html", htmlSHA)), http.StatusOK, "dev restore html component")
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/history/restore", restoreBody("site/widgets/ts-widget/ts-widget.ts", widgetTSSHA)), http.StatusForbidden, "dev restore widget ts")
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/history/restore", restoreBody("site/components/html-card/evil.ts", compTSSHA)), http.StatusForbidden, "dev restore component ts")

	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/history/restore", restoreBody("site/components/html-card/html-card.html", htmlSHA)), http.StatusForbidden, "widget_admin restore html component")
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/history/restore", restoreBody("site/widgets/ts-widget/ts-widget.ts", widgetTSSHA)), http.StatusOK, "widget_admin restore widget ts")
	assertCode(doJSON(widgetSess, http.MethodPost, "/api/admin/history/restore", restoreBody("site/components/html-card/evil.ts", compTSSHA)), http.StatusOK, "widget_admin restore component ts")

	// 4. Delete enforces widgets vs templates separation (including mixed HTML + .ts component).
	assertCode(doJSON(devSess, http.MethodDelete, "/api/admin/components/ts-widget?scope=widget", ""), http.StatusForbidden, "dev delete widget with scope")
	assertCode(doJSON(devSess, http.MethodDelete, "/api/admin/components/ts-widget", ""), http.StatusForbidden, "dev delete widget without scope")
	assertCode(doJSON(devSess, http.MethodDelete, "/api/admin/components/html-card", ""), http.StatusForbidden, "dev delete html-card containing evil.ts")
	assertCode(doJSON(widgetSess, http.MethodDelete, "/api/admin/components/ts-widget", ""), http.StatusOK, "widget_admin delete widget without scope")

	// Create and delete a pure HTML component to verify scope=site separation.
	assertCode(doJSON(devSess, http.MethodPost, "/api/admin/components/create", `{"name":"pure-html","include_ts":false}`), http.StatusOK, "dev create pure-html")
	assertCode(doJSON(widgetSess, http.MethodDelete, "/api/admin/components/pure-html", ""), http.StatusForbidden, "widget_admin delete pure-html")
	assertCode(doJSON(devSess, http.MethodDelete, "/api/admin/components/pure-html?scope=site", ""), http.StatusOK, "dev delete pure-html with scope=site")

	// 5. Fail-closed when widgets: is omitted from permissions.yaml even for cms.admin with templates access.
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
templates:
  allow:
    roles: [cms.admin]
`), "omit widgets")
	assertCode(doJSON(adminSess, http.MethodPost, "/api/admin/components/create", `{"name":"denied-widget","include_ts":true}`), http.StatusForbidden, "admin create widget without widgets rule")
	assertCode(doJSON(adminSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/denied-widget/denied-widget.ts","content":"export const x = 1;"}`), http.StatusForbidden, "admin save widget ts without widgets rule")
}

func TestOIDCSingleOriginRuntimeWidgetsGuard(t *testing.T) {
	srv := newTestCMSServer(t)
	srv.templatesDir = filepath.Join(t.TempDir(), "templates")
	ctx := t.Context()

	// Start with publisher-only widgets permissions (allowed at startup in single-origin mode).
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
templates:
  allow:
    roles: [cms.developer, cms.admin]
widgets:
  allow:
    roles: [cms.admin]
publish:
  allow:
    roles: [cms.admin]
`), "seed publisher-only widgets")

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	devSess := auth.UserSession{Sub: "d1", Email: "dev@example.com", Claims: map[string]any{"roles": []string{"cms.developer"}}}
	adminSess := auth.UserSession{Sub: "a1", Email: "admin@example.com", Claims: map[string]any{"roles": []string{"cms.admin"}}}

	doJSON := func(host string, sess auth.UserSession, method, reqPath, body string) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if body != "" {
			req = httptest.NewRequest(method, reqPath, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		} else {
			req = httptest.NewRequest(method, reqPath, nil)
		}
		if host != "" {
			req.Host = host
		}
		_ = authn.SetTestSessionCookie(req, sess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	assertCode := func(rec *httptest.ResponseRecorder, want int, desc string) {
		t.Helper()
		if rec.Code != want {
			t.Fatalf("%s: expected HTTP %d, got %d: %s", desc, want, rec.Code, rec.Body.String())
		}
	}

	// Simulate post-startup permissions.yaml drift granting widgets to non-publisher cms.developer.
	_ = srv.store.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(`
templates:
  allow:
    roles: [cms.developer, cms.admin]
widgets:
  allow:
    roles: [cms.developer, cms.admin]
publish:
  allow:
    roles: [cms.admin]
`), "drift widgets to non-publisher")

	// 1. In single-origin mode without explicit opt-in, non-publisher cms.developer is blocked at runtime.
	assertCode(doJSON("", devSess, http.MethodPost, "/api/admin/components/create", `{"name":"x","include_ts":true}`), http.StatusForbidden, "dev create widget in single-origin")
	assertCode(doJSON("", devSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/x/x.ts","content":"export const x = 1;"}`), http.StatusForbidden, "dev save widget in single-origin")
	assertCode(doJSON("", devSess, http.MethodDelete, "/api/admin/components/x?scope=widget", ""), http.StatusForbidden, "dev delete widget in single-origin")

	// Collab write lock check must match the runtime guard.
	if allowed, err := srv.canWriteResource(ctx, devSess.Claims, "studio:component/site/widgets/x/x.ts"); err != nil || allowed {
		t.Fatalf("expected canWriteResource=false for non-publisher widget in single-origin, got allowed=%v err=%v", allowed, err)
	}
	if allowed, err := srv.canWriteResource(ctx, adminSess.Claims, "studio:component/site/widgets/x/x.ts"); err != nil || !allowed {
		t.Fatalf("expected canWriteResource=true for publisher widget in single-origin, got allowed=%v err=%v", allowed, err)
	}

	// 2. Publisher cms.admin (has both widgets and publish) still succeeds.
	assertCode(doJSON("", adminSess, http.MethodPost, "/api/admin/components/create", `{"name":"x","include_ts":true}`), http.StatusOK, "admin create widget")
	assertCode(doJSON("", adminSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/x/x.ts","content":"export const x = 2;"}`), http.StatusOK, "admin save widget")

	// Non-publisher cms.developer still cannot restore or delete the widget created by admin.
	histRec := doJSON("", devSess, http.MethodGet, "/api/admin/history?path=site/widgets/x/x.ts", "")
	assertCode(histRec, http.StatusOK, "history for widget")
	var histOut struct {
		Commits []struct {
			SHA string `json:"sha"`
		} `json:"commits"`
	}
	if err := json.Unmarshal(histRec.Body.Bytes(), &histOut); err != nil || len(histOut.Commits) < 2 {
		t.Fatalf("expected >=2 commits for widget history, got err=%v commits=%+v", err, histOut.Commits)
	}
	restoreBody, _ := json.Marshal(map[string]string{"path": "site/widgets/x/x.ts", "ref": histOut.Commits[len(histOut.Commits)-1].SHA})
	assertCode(doJSON("", devSess, http.MethodPost, "/api/admin/history/restore", string(restoreBody)), http.StatusForbidden, "dev restore widget in single-origin")
	assertCode(doJSON("", devSess, http.MethodDelete, "/api/admin/components/x?scope=widget", ""), http.StatusForbidden, "dev delete existing widget in single-origin")

	// 3. In dual-origin mode, non-publisher cms.developer is allowed on the Admin host.
	srv.adminHost = "admin.example.test"
	srv.previewHost = "preview.example.test"
	h = srv.routes()
	assertCode(doJSON("admin.example.test", devSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/x/x.ts","content":"export const x = 3;"}`), http.StatusOK, "dev save widget in dual-origin")

	// 4. In single-origin mode with explicit allowSingleOriginAuth opt-in, non-publisher cms.developer is allowed.
	srv.adminHost = ""
	srv.previewHost = ""
	srv.allowSingleOriginAuth = true
	h = srv.routes()
	assertCode(doJSON("", devSess, http.MethodPost, "/api/admin/components/save", `{"path":"site/widgets/x/x.ts","content":"export const x = 4;"}`), http.StatusOK, "dev save widget with allowSingleOriginAuth")
}

func TestNoRoleUsersAndUnconfiguredSchemasFailClosed(t *testing.T) {
	srv := newTestCMSServer(t)
	ctx := t.Context()

	// Public-to-reader schema referencing a restricted secret schema.
	_ = srv.store.SaveFile(ctx, "draft", "schemas/article.yaml", []byte(`name: article
label: Article
folder: content/articles
permissions:
  read:
    roles: [cms.reader, cms.admin]
fields:
  - name: title
    label: Title
    type: text
  - name: secret_ref
    label: Secret Ref
    type: relation
    relation: secret
`), "seed article schema")
	_ = srv.store.SaveFile(ctx, "draft", "schemas/secret.yaml", []byte(`name: secret
label: Secret
folder: content/secrets
permissions:
  read:
    roles: [cms.admin]
fields:
  - name: title
    label: Title
    type: text
`), "seed secret schema")
	// Unconfigured schema: no permissions block and no permissions.yaml content_types entry.
	_ = srv.store.SaveFile(ctx, "draft", "schemas/unconfigured.yaml", []byte(`name: unconfigured
label: Unconfigured
folder: content/unconfigured
fields:
  - name: title
    label: Title
    type: text
`), "seed unconfigured schema")

	_ = srv.store.SaveFile(ctx, "draft", "content/articles/public-post.md", []byte("---\ntitle: Public Post\n---\nHello"), "seed article")
	_ = srv.store.SaveFile(ctx, "draft", "content/secrets/top-secret.md", []byte("---\ntitle: Top Secret Entry\n---\nClassified"), "seed secret")
	_ = srv.store.SaveFile(ctx, "draft", "content/unconfigured/hidden.md", []byte("---\ntitle: Unconfigured Entry\n---\nHidden"), "seed unconfigured")
	_ = srv.store.SaveFile(ctx, "draft", "content/permissions.yaml", []byte(`
content_types:
  settings:
    allow:
      roles: [cms.admin]
`), "seed perms")

	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	srv.auth = authn
	h := srv.routes()

	readerSess := auth.UserSession{Sub: "r1", Claims: map[string]any{"roles": []string{"cms.reader"}}}
	adminSess := auth.UserSession{Sub: "a1", Claims: map[string]any{"roles": []string{"cms.admin"}}}

	// 1. Reader GET /api/cms/schemas filters entities, links, and relation options to readable schemas only.
	req := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	_ = authn.SetTestSessionCookie(req, readerSess)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for reader GET /api/cms/schemas, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, forbidden := range []string{"Top Secret Entry", "top-secret", "Unconfigured Entry", "hidden.md", `"settings"`} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("reader /api/cms/schemas leaked %q: %s", forbidden, body)
		}
	}
	if !strings.Contains(body, "Public Post") || !strings.Contains(body, "articles/public-post.md") {
		t.Fatalf("expected readable article in /api/cms/schemas entities and links, got: %s", body)
	}

	// 2. Unconfigured schema fails closed even for role-bearing users (cms.reader and cms.admin).
	for _, tc := range []struct {
		label string
		sess  auth.UserSession
	}{
		{"reader", readerSess},
		{"admin", adminSess},
	} {
		entReq := httptest.NewRequest(http.MethodGet, "/api/cms/entities/unconfigured/hidden", nil)
		_ = authn.SetTestSessionCookie(entReq, tc.sess)
		entRec := httptest.NewRecorder()
		h.ServeHTTP(entRec, entReq)
		if entRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s reading unconfigured schema, got %d: %s", tc.label, entRec.Code, entRec.Body.String())
		}

		schReq := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
		_ = authn.SetTestSessionCookie(schReq, tc.sess)
		schRec := httptest.NewRecorder()
		h.ServeHTTP(schRec, schReq)
		if schRec.Code != http.StatusOK {
			t.Fatalf("expected 200 for %s GET /api/cms/schemas, got %d", tc.label, schRec.Code)
		}
		if strings.Contains(schRec.Body.String(), "Unconfigured Entry") || strings.Contains(schRec.Body.String(), `"unconfigured"`) {
			t.Fatalf("expected unconfigured schema omitted from /api/cms/schemas for %s, got: %s", tc.label, schRec.Body.String())
		}
	}
}

type failingListStore struct {
	gitstore.Provider
	err error
}

func (f *failingListStore) ListFiles(_ context.Context, _, _ string) ([]string, error) {
	return nil, f.err
}

func TestInternalServerErrorsAreSanitized(t *testing.T) {
	const sentinel = "sensitive-db-secret-path-leak"
	srv := newTestCMSServer(t)
	srv.store = &failingListStore{
		Provider: srv.store,
		err:      errors.New(sentinel),
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origOut)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	srv.routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "internal server error") {
		t.Fatalf("expected generic 'internal server error' response, got: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), sentinel) {
		t.Fatalf("HTTP 500 response leaked internal error detail %q: %s", sentinel, rec.Body.String())
	}
	if !strings.Contains(logBuf.String(), sentinel) {
		t.Fatalf("expected server log to record %q, got: %s", sentinel, logBuf.String())
	}
}
