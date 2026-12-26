package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

func newSecurityTestServer(t *testing.T, permsYAML string) (*cmsServer, *gitstore.MemoryProvider, *auth.Authenticator) {
	t.Helper()
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	if err := mem.SaveFile(ctx, "draft", "site/content/settings.yaml", []byte("site_title: SecTest\ndefault_language: en\nlanguages: [en]\n"), "init settings"); err != nil {
		t.Fatalf("save settings: %v", err)
	}
	if err := mem.SaveFile(ctx, "draft", "site/content/permissions.yaml", []byte(permsYAML), "init perms"); err != nil {
		t.Fatalf("save perms: %v", err)
	}
	if err := mem.SaveFile(ctx, "draft", "site/templates/layout.html", []byte("<html><body>{{.BodyHTML}}</body></html>"), "init layout"); err != nil {
		t.Fatalf("save layout: %v", err)
	}
	authn, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "0123456789abcdef0123456789abcdef",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator: %v", err)
	}
	rend, err := renderer.New("../../testdata/site/templates", "../../frontend/templates_admin")
	if err != nil {
		t.Fatalf("renderer.New: %v", err)
	}
	hub := newCollabHubWithOptions(30*time.Second, 10*time.Second, time.Now)
	t.Cleanup(hub.Close)
	srv := &cmsServer{
		store:        mem,
		auth:         authn,
		rend:         rend,
		draftBranch:  "draft",
		liveBranch:   "live",
		collab:       hub,
		templatesDir: "../../testdata/site/templates",
	}
	return srv, mem, authn
}

func TestSecurityH1TemplateValidateRBACAndSchemaFiltering(t *testing.T) {
	perms := `
templates:
  allow:
    roles: [cms.tpl]
  deny:
    roles: [cms.editor]
widgets:
  allow:
    roles: [cms.admin]
`
	srv, mem, authn := newSecurityTestServer(t, perms)
	ctx := context.Background()
	_ = mem.SaveFile(ctx, "draft", "site/schemas/public_page.yaml", []byte(`
name: public_page
folder: site/content/public
permissions:
  read:
    roles: [cms.tpl, cms.editor]
  write:
    roles: [cms.editor]
fields:
  - name: title
    type: text
`), "public schema")
	_ = mem.SaveFile(ctx, "draft", "site/schemas/secret_note.yaml", []byte(`
name: secret_note
folder: site/content/secret
permissions:
  read:
    roles: [cms.admin]
  write:
    roles: [cms.admin]
fields:
  - name: title
    type: text
`), "secret schema")
	_ = mem.SaveFile(ctx, "draft", "site/content/secret/top-secret-en.md", []byte("---\nlang: en\ntitle: TOP_SECRET_CANARY\n---\nSecret body\n"), "secret content")

	h := srv.routes()

	postValidate := func(sess auth.UserSession, file, content string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]string{"path": file, "content": content})
		req := httptest.NewRequest(http.MethodPost, "/api/admin/templates/validate", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		_ = authn.SetTestSessionCookie(req, sess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// User without templates or widgets access is denied (403).
	editorSess := auth.UserSession{Sub: "ed-1", Claims: map[string]any{"roles": []string{"cms.editor"}}}
	if rec := postValidate(editorSess, "page.html", "<p>hi</p>"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for user without templates/widgets, got %d: %s", rec.Code, rec.Body.String())
	}

	// Templates editor cannot validate widgets/* files.
	tplSess := auth.UserSession{Sub: "tpl-1", Claims: map[string]any{"roles": []string{"cms.tpl"}}}
	if rec := postValidate(tplSess, "widgets/evil/evil.html", "<p>hi</p>"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for templates-only user validating widgets/*, got %d: %s", rec.Code, rec.Body.String())
	}

	// Templates editor cannot exfiltrate restricted schema names or entity data via template validation errors.
	schemaRec := postValidate(tplSess, "page.html", `{{range index .Entities "nonexistent"}}{{.Title}}{{end}}`)
	schemaBody := schemaRec.Body.String()
	if !strings.Contains(schemaBody, "(available: public_page)") || strings.Contains(schemaBody, "secret_note") || strings.Contains(schemaBody, "TOP_SECRET_CANARY") {
		t.Fatalf("expected restricted schema name hidden from validation available list, got: %s", schemaBody)
	}
	execRec := postValidate(tplSess, "page.html", `{{range $k, $list := .Entities}}{{$k}}:{{range $list}}{{.Title}}{{end}}{{end}}{{.Current.DoesNotExist}}`)
	execBody := execRec.Body.String()
	if strings.Contains(execBody, "TOP_SECRET_CANARY") || strings.Contains(execBody, "secret_note") {
		t.Fatalf("expected restricted schema/entity data filtered from template validation execution, got: %s", execBody)
	}
}

func TestSecurityH2SchemaSaveAndRestoreRBAC(t *testing.T) {
	perms := `
schemas:
  allow:
    roles: [cms.schema]
templates:
  allow:
    roles: [cms.admin]
publish:
  allow:
    roles: [cms.admin]
`
	srv, mem, authn := newSecurityTestServer(t, perms)
	ctx := context.Background()
	_ = mem.SaveFile(ctx, "draft", "site/schemas/restricted.yaml", []byte(`
name: restricted
folder: site/content/restricted
permissions:
  read:
    roles: [cms.admin]
  write:
    roles: [cms.admin]
fields:
  - name: title
    type: text
`), "restricted schema")
	_ = mem.SaveFile(ctx, "draft", "site/content/existing/item-en.md", []byte("---\nlang: en\ntitle: Existing\n---\nBody\n"), "existing content")

	h := srv.routes()
	schemaSess := auth.UserSession{Sub: "sc-1", Claims: map[string]any{"roles": []string{"cms.schema"}}}

	putSchema := func(slug, yamlContent string) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]string{"content": yamlContent})
		req := httptest.NewRequest(http.MethodPost, "/api/admin/schemas/"+slug, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		_ = authn.SetTestSessionCookie(req, schemaSess)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// 1. Filename/name mismatch rejected (400).
	if rec := putSchema("foo", "name: bar\nfolder: site/content/bars\nfields:\n  - name: title\n    type: text\n"); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on schema name/filename mismatch, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Modifying restricted schema rejected (403).
	if rec := putSchema("restricted", "name: restricted\nfolder: site/content/restricted\npermissions:\n  read:\n    roles: [cms.schema]\n  write:\n    roles: [cms.schema]\nfields:\n  - name: title\n    type: text\n"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 modifying restricted schema, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Pointing a new schema at an existing content folder without publish rejected (403).
	if rec := putSchema("hijack", "name: hijack\nfolder: site/content/existing\npermissions:\n  read:\n    roles: [cms.schema]\n  write:\n    roles: [cms.schema]\nfields:\n  - name: title\n    type: text\n"); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 pointing new schema at existing folder without publish, got %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Creating an allowed new schema succeeds without auto-creating starter templates (no templates access).
	rec := putSchema("widget_note", "name: widget_note\nfolder: site/content/widget_notes\npermissions:\n  read:\n    roles: [cms.schema]\n  write:\n    roles: [cms.schema]\nfields:\n  - name: title\n    type: text\n")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 creating allowed schema, got %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := mem.GetFile(ctx, "draft", "site/templates/widget_note.html"); err == nil {
		t.Fatal("expected starter template NOT auto-created when caller lacks templates permission")
	}

	// 5. History restore rejects invalid/mismatched schema YAML.
	_ = mem.SaveFile(ctx, "draft", "site/schemas/bad_hist.yaml", []byte("name: wrong_name\nfolder: site/content/bad\nfields:\n  - name: title\n    type: text\n"), "bad rev")
	hist, err := mem.ListFileHistory(ctx, "draft", "site/schemas/bad_hist.yaml", 5)
	if err != nil || len(hist) == 0 {
		t.Fatalf("ListHistory failed: %v (len=%d)", err, len(hist))
	}
	reqBody, _ := json.Marshal(map[string]string{"path": "site/schemas/bad_hist.yaml", "ref": hist[0].SHA})
	req := httptest.NewRequest(http.MethodPost, "/api/admin/history/restore", bytes.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(req, schemaSess)
	restRec := httptest.NewRecorder()
	h.ServeHTTP(restRec, req)
	if restRec.Code != http.StatusBadRequest && restRec.Code != http.StatusForbidden {
		t.Fatalf("expected restore of mismatched schema YAML to be rejected, got %d: %s", restRec.Code, restRec.Body.String())
	}
}

func TestSecurityL3HistoryComponentPathRBAC(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"site/components/card/card.ts", "widgets"},
		{"site/components/card/card.html", "templates"},
		{"site/components/card/card.yaml", "templates"},
		{"site/components/card/card.css", "css|templates"},
	}
	for _, tc := range cases {
		_, sec, ok := sanitizeHistoryRepoPath(tc.path)
		if !ok || sec != tc.want {
			t.Fatalf("sanitizeHistoryRepoPath(%q) = (sec=%q, ok=%v), want (%q, true)", tc.path, sec, ok, tc.want)
		}
	}
}

func TestSecurityM1CollabOwnershipRevocationAndSubscriberCap(t *testing.T) {
	perms := `
schemas:
  allow:
    roles: [cms.editor]
`
	srv, mem, authn := newSecurityTestServer(t, perms)
	_ = mem.SaveFile(context.Background(), "draft", "site/schemas/page.yaml", []byte(`
name: page
folder: site/content/pages
permissions:
  read:
    roles: [cms.editor]
  write:
    roles: [cms.editor]
fields:
  - name: title
    type: text
`), "page schema")
	httpSrv := httptest.NewServer(srv.routes())
	defer httpSrv.Close()

	alice := auth.UserSession{Sub: "alice-1", Name: "Alice", Claims: map[string]any{"roles": []string{"cms.editor"}}}
	bob := auth.UserSession{Sub: "bob-1", Name: "Bob", Claims: map[string]any{"roles": []string{"cms.editor"}}}

	// Alice acquires lock with client_id=shared-tab.
	postBody, _ := json.Marshal(map[string]any{
		"client_id": "shared-tab",
		"resource":  "entity:page/home-en",
		"mode":      "editing",
		"dirty":     true,
	})
	postReq, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/api/admin/presence", bytes.NewReader(postBody))
	postReq.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(postReq, alice)
	postResp, err := http.DefaultClient.Do(postReq)
	if err != nil {
		t.Fatalf("alice presence failed: %v", err)
	}
	_ = postResp.Body.Close()

	// Bob connects SSE with the same client_id=shared-tab and immediately disconnects.
	bobCtx, bobCancel := context.WithCancel(context.Background())
	bobReq, _ := http.NewRequestWithContext(bobCtx, http.MethodGet, httpSrv.URL+"/api/admin/events?client_id=shared-tab", nil)
	_ = authn.SetTestSessionCookie(bobReq, bob)
	bobResp, err := http.DefaultClient.Do(bobReq)
	if err != nil {
		t.Fatalf("bob SSE failed: %v", err)
	}
	bobCancel()
	_ = bobResp.Body.Close()
	time.Sleep(50 * time.Millisecond)

	// Alice's lock and presence must still exist.
	_, lSnap := srv.collab.Snapshot(nil)
	if lk, ok := lSnap["entity:page/home-en"]; !ok || lk.HolderUserID != "alice-1" {
		t.Fatalf("expected alice lock preserved after bob disconnect, got %+v", lSnap)
	}

	// Bob posting viewing with the same client_id must NOT drop Alice's lock.
	viewBody, _ := json.Marshal(map[string]any{
		"client_id": "shared-tab",
		"resource":  "entity:page/home-en",
		"mode":      "viewing",
	})
	viewReq, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/api/admin/presence", bytes.NewReader(viewBody))
	viewReq.Header.Set("Content-Type", "application/json")
	_ = authn.SetTestSessionCookie(viewReq, bob)
	viewResp, err := http.DefaultClient.Do(viewReq)
	if err != nil {
		t.Fatalf("bob viewing failed: %v", err)
	}
	_ = viewResp.Body.Close()
	_, lSnap = srv.collab.Snapshot(nil)
	if lk, ok := lSnap["entity:page/home-en"]; !ok || lk.HolderUserID != "alice-1" {
		t.Fatalf("expected alice lock preserved after bob viewing, got %+v", lSnap)
	}

	// Revoking session via POST /auth/logout closes Alice's open SSE stream.
	sseCtx, sseCancel := context.WithCancel(context.Background())
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, httpSrv.URL+"/api/admin/events?client_id=alice-sse", nil)
	_ = authn.SetTestSessionCookie(sseReq, alice)
	sseCookie := sseReq.Cookies()[0]
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("alice SSE failed: %v", err)
	}
	defer sseResp.Body.Close()
	reader := bufio.NewReader(sseResp.Body)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("read initial SSE line: %v", err)
	}

	logoutReq, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/auth/logout", nil)
	logoutReq.AddCookie(sseCookie)
	logoutReq.Header.Set("Sec-Fetch-Site", "same-origin")
	logoutResp, err := http.DefaultClient.Do(logoutReq)
	if err != nil {
		t.Fatalf("logout failed: %v", err)
	}
	_ = logoutResp.Body.Close()

	// Broadcast an event to trigger immediate session re-validation on the SSE loop.
	srv.collab.BroadcastResourceUpdate(ResourceUpdateEvent{Resource: "entity:page/home-en", SHA: "rev1", Source: "ui"})
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, err := reader.ReadString('\n'); err != nil {
				return
			}
		}
	}()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("expected SSE stream to close after session logout")
	}

	// Exceeding per-user subscriber limit returns 429.
	var unsubs []func()
	defer func() {
		for _, u := range unsubs {
			u()
		}
	}()
	for i := 0; i < maxCollabSubsPerUser; i++ {
		_, unsub, err := srv.collab.SubscribeOwned(fmt.Sprintf("cap-%d", i), "cap-user", nil, nil)
		if err != nil {
			t.Fatalf("unexpected cap error at %d: %v", i, err)
		}
		unsubs = append(unsubs, unsub)
	}
	capUser := auth.UserSession{Sub: "cap-user", Name: "Cap", Claims: map[string]any{"roles": []string{"cms.editor"}}}
	capReq, _ := http.NewRequest(http.MethodGet, httpSrv.URL+"/api/admin/events?client_id=overflow", nil)
	_ = authn.SetTestSessionCookie(capReq, capUser)
	capResp, err := http.DefaultClient.Do(capReq)
	if err != nil {
		t.Fatalf("overflow SSE request failed: %v", err)
	}
	_ = capResp.Body.Close()
	if capResp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 when exceeding per-user SSE subscriber cap, got %d", capResp.StatusCode)
	}
}

func TestSecurityM3AndL2MediaDeleteFilteringAndVariantCap(t *testing.T) {
	perms := `
media:
  allow:
    roles: [cms.editor]
`
	srv, mem, authn := newSecurityTestServer(t, perms)
	ctx := context.Background()
	_ = mem.SaveFile(ctx, "draft", "site/schemas/public_doc.yaml", []byte(`
name: public_doc
folder: site/content/public
permissions:
  read:
    roles: [cms.editor]
  write:
    roles: [cms.editor]
fields:
  - name: title
    type: text
`), "public schema")
	_ = mem.SaveFile(ctx, "draft", "site/schemas/secret_doc.yaml", []byte(`
name: secret_doc
folder: site/content/secret
permissions:
  read:
    roles: [cms.admin]
  write:
    roles: [cms.admin]
fields:
  - name: title
    type: text
`), "secret schema")
	_ = mem.SaveFile(ctx, "draft", "site/content/media.yaml", []byte(`- base: /static/media_lib/shared-12345678
  url: /static/media_lib/shared-12345678/shared.png
  filename: shared.png
  kind: image
  widths: [400]
`), "media manifest")
	_ = mem.SaveFile(ctx, "draft", "site/content/public/pub-en.md", []byte("---\nlang: en\ntitle: Pub\n---\n![ok](/static/media_lib/shared-12345678/400w.webp)\n"), "pub ref")
	_ = mem.SaveFile(ctx, "draft", "site/content/secret/sec-en.md", []byte("---\nlang: en\ntitle: TOP_SECRET_TITLE\n---\n![no](/static/media_lib/shared-12345678/400w.webp)\n"), "sec ref")

	h := srv.routes()
	editor := auth.UserSession{Sub: "ed-1", Claims: map[string]any{"roles": []string{"cms.editor"}}}

	// M3: DELETE /api/media returns 409 with filtered usages + hidden_usages: 1.
	req := httptest.NewRequest(http.MethodDelete, "/api/media?base=/static/media_lib/shared-12345678", nil)
	_ = authn.SetTestSessionCookie(req, editor)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict deleting referenced media, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "TOP_SECRET_TITLE") || strings.Contains(rec.Body.String(), "secret/sec-en.md") {
		t.Fatalf("expected restricted usage redacted from delete conflict, got: %s", rec.Body.String())
	}
	var delResp struct {
		HiddenUsages int `json:"hidden_usages"`
		Usages       []struct {
			Path string `json:"path"`
		} `json:"usages"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &delResp); err != nil {
		t.Fatalf("decode delete response: %v", err)
	}
	if delResp.HiddenUsages != 1 || len(delResp.Usages) != 1 {
		t.Fatalf("expected 1 visible usage and hidden_usages=1, got %+v", delResp)
	}

	// L2: >12 variant_* parts rejected with 400.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for i := 1; i <= maxMediaUploadVariants+1; i++ {
		fw, err := mw.CreateFormFile(fmt.Sprintf("variant_%dw", i*100), fmt.Sprintf("%dw.webp", i*100))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write([]byte("RIFF\x00\x00\x00\x00WEBP"))
	}
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "/api/media/upload", &buf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	_ = authn.SetTestSessionCookie(upReq, editor)
	upRec := httptest.NewRecorder()
	h.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when uploading >%d variants, got %d: %s", maxMediaUploadVariants, upRec.Code, upRec.Body.String())
	}
}

func TestSecurityM6AndM7ResultsProxyRedirectAndErrorSanitization(t *testing.T) {
	secretForwarded := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Form-Results-Secret") != "" || r.Header.Get("Authorization") != "" {
			secretForwarded = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/leak", http.StatusFound)
	}))
	defer redirector.Close()

	srv := &cmsServer{
		liveAPIURL:    redirector.URL,
		liveAPISecret: "top-secret-results-token-0123456789",
	}

	// M6: doResultsBackendRequest must not follow redirects or forward secret.
	req := httptest.NewRequest(http.MethodGet, "/api/admin/form-results/forms", nil)
	resp, err := srv.doResultsBackendRequest(req, http.MethodGet, "/api/form-results/forms", "live")
	if err != nil {
		t.Fatalf("doResultsBackendRequest: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected raw 302 response (no redirect follow), got %d", resp.StatusCode)
	}
	if secretForwarded {
		t.Fatal("expected secret NOT forwarded across redirect")
	}

	// M7: proxyResultsRequest must hide raw upstream/network errors.
	srv.liveAPIURL = "http://127.0.0.1:1"
	rec := httptest.NewRecorder()
	srv.proxyResultsRequest(rec, req, http.MethodGet, "/api/form-results/forms")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on upstream dial error, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "connection refused") || strings.Contains(rec.Body.String(), "127.0.0.1:1") {
		t.Fatalf("expected sanitized error message, got: %s", rec.Body.String())
	}
}

func TestSecurityL1RequestOriginTrustedProxyProto(t *testing.T) {
	t.Setenv("SITE_URL", "")
	_, cidr, _ := net.ParseCIDR("10.0.0.1/32")
	srv := &cmsServer{
		trustedProxies: []*net.IPNet{cidr},
	}

	// Untrusted peer spoofing X-Forwarded-Proto: https stays http://.
	untrusted := httptest.NewRequest(http.MethodGet, "http://draft.example.com/admin/", nil)
	untrusted.RemoteAddr = "203.0.113.5:12345"
	untrusted.Host = "draft.example.com"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := srv.requestOrigin(untrusted, ""); got != "http://draft.example.com" {
		t.Fatalf("expected untrusted spoofed X-Forwarded-Proto ignored, got %q", got)
	}

	// Trusted proxy setting X-Forwarded-Proto: https yields https://.
	trusted := httptest.NewRequest(http.MethodGet, "http://draft.example.com/admin/", nil)
	trusted.RemoteAddr = "10.0.0.1:54321"
	trusted.Host = "draft.example.com"
	trusted.Header.Set("X-Forwarded-Proto", "https")
	if got := srv.requestOrigin(trusted, ""); got != "https://draft.example.com" {
		t.Fatalf("expected trusted X-Forwarded-Proto honored, got %q", got)
	}
}
