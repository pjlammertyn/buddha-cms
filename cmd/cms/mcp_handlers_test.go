package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

func TestMCPAuthDiscoveryAndDraftTools(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider failed: %v", err)
	}

	_ = mem.SaveFile(ctx, "draft", "schemas/page.yaml", []byte(`name: page
label: Page
folder: content/pages
template: page.html
permissions:
  read:
    roles: [cms.reader, cms.editor, cms.admin, cms.mcp]
  write:
    roles: [cms.editor, cms.admin, cms.mcp]
fields:
  - name: lang
    label: Language
    type: select
    required: true
  - name: url
    label: URL
    type: text
    required: true
  - name: title
    label: Title
    type: text
    required: true
  - name: body
    label: Body
    type: markdown
    required: true
`), "seed schema")
	_ = mem.SaveFile(ctx, "live", "site/styles/themes/light.css", []byte("/* live css */\n"), "seed live css")
	_ = mem.SaveFile(ctx, "draft", "site/styles/themes/light.css", []byte("/* draft css */\n"), "seed draft css")
	_ = mem.SaveFile(ctx, "draft", "content/permissions.yaml", []byte(`
css:
  allow:
    roles: [cms.admin, cms.developer, cms.mcp]
templates:
  allow:
    roles: [cms.admin, cms.developer, cms.mcp]
publish:
  allow:
    roles: [cms.admin, cms.reviewer]
mcp:
  allow:
    roles: [cms.mcp]
content_types:
  page:
    allow:
      roles: [cms.admin, cms.editor, cms.mcp]
`), "seed perms")

	rend, err := renderer.New(filepath.Join("..", "..", "testdata", "site", "templates"), filepath.Join("..", "..", "frontend", "templates_admin"))
	if err != nil {
		t.Fatalf("renderer.New failed: %v", err)
	}

	// 1. Test OIDC enabled: RFC 9728 discovery + 401 WWW-Authenticate challenge
	oidcAuth, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.com/v2.0",
		ClientID:      "cms-client",
		SessionSecret: "test-secret-key",
	})
	if err != nil {
		t.Fatalf("NewAuthenticator failed: %v", err)
	}

	oidcSrv := &cmsServer{
		store:        mem,
		rend:         rend,
		auth:         oidcAuth,
		draftBranch:  "draft",
		liveBranch:   "live",
		templatesDir: filepath.Join("..", "..", "testdata", "site", "templates"),
	}
	oidcMux := oidcSrv.routes()

	metaReq := httptest.NewRequest(http.MethodGet, "https://draft.example.com/.well-known/oauth-protected-resource", nil)
	metaRec := httptest.NewRecorder()
	oidcMux.ServeHTTP(metaRec, metaReq)
	if metaRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for protected resource metadata, got %d", metaRec.Code)
	}
	if !strings.Contains(metaRec.Body.String(), `"https://idp.example.com/v2.0"`) ||
		!strings.Contains(metaRec.Body.String(), `"https://draft.example.com/api/mcp"`) {
		t.Fatalf("unexpected protected resource metadata: %s", metaRec.Body.String())
	}

	unauthReq := httptest.NewRequest(http.MethodPost, "https://draft.example.com/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	unauthRec := httptest.NewRecorder()
	oidcMux.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated MCP request, got %d", unauthRec.Code)
	}
	wwwAuth := unauthRec.Header().Get("WWW-Authenticate")
	if !strings.Contains(wwwAuth, `resource_metadata="https://draft.example.com/.well-known/oauth-protected-resource"`) {
		t.Fatalf("expected RFC 9728 WWW-Authenticate header, got %q", wwwAuth)
	}

	// 2. Test authenticated MCP session (local dev mode grants cms.admin + cms.mcp)
	devAuth, _ := auth.NewAuthenticator(auth.OIDCConfig{})
	srv := &cmsServer{
		store:        mem,
		rend:         rend,
		auth:         devAuth,
		draftBranch:  "draft",
		liveBranch:   "live",
		templatesDir: filepath.Join("..", "..", "testdata", "site", "templates"),
	}
	mux := srv.routes()

	callMCP := func(payload any) mcpResponse {
		t.Helper()
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(b))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 from /api/mcp, got %d: %s", rec.Code, rec.Body.String())
		}
		var out mcpResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode mcp response: %v", err)
		}
		return out
	}

	// initialize
	initResp := callMCP(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"})
	if initResp.Error != nil {
		t.Fatalf("initialize error: %+v", initResp.Error)
	}

	// tools/list must NOT expose any publish or merge tool (human-only Live merge)
	listResp := callMCP(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	listJSON, _ := json.Marshal(listResp.Result)
	if strings.Contains(strings.ToLower(string(listJSON)), `"name":"publish`) ||
		strings.Contains(strings.ToLower(string(listJSON)), `"name":"merge`) {
		t.Fatalf("MCP must never expose publish/merge tools, got: %s", string(listJSON))
	}

	// save_theme_css commits to Draft only (Live untouched)
	cssResp := callMCP(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "save_theme_css",
			"arguments": map[string]any{
				"theme":   "light",
				"content": "body { color: #04242c; }\n",
			},
		},
	})
	if cssResp.Error != nil {
		t.Fatalf("save_theme_css error: %+v", cssResp.Error)
	}
	draftCSS, err := mem.GetFile(ctx, "draft", "site/styles/themes/light.css")
	if err != nil || !strings.Contains(string(draftCSS.Content), "#04242c") {
		t.Fatalf("expected Draft light.css updated, got %v / %q", err, string(draftCSS.Content))
	}
	liveCSS, err := mem.GetFile(ctx, "live", "site/styles/themes/light.css")
	if err != nil || strings.Contains(string(liveCSS.Content), "#04242c") {
		t.Fatalf("expected Live light.css untouched, got %v / %q", err, string(liveCSS.Content))
	}

	// save_content commits validated page to Draft
	saveResp := callMCP(map[string]any{
		"jsonrpc": "2.0",
		"id":      4,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "save_content",
			"arguments": map[string]any{
				"type": "page",
				"slug": "ai-draft-nl",
				"frontmatter": map[string]any{
					"lang":  "nl",
					"url":   "/ai-draft",
					"title": "AI Draft Page",
				},
				"body": "Gegenereerd op Draft voor menselijke review.",
			},
		},
	})
	if saveResp.Error != nil {
		t.Fatalf("save_content error: %+v", saveResp.Error)
	}
	if _, err := mem.GetFile(ctx, "draft", "content/pages/ai-draft-nl.md"); err != nil {
		t.Fatalf("expected ai-draft-nl.md committed on Draft: %v", err)
	}
}

func TestMCPSaveContentExpectedSHAConflict(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider failed: %v", err)
	}
	_ = mem.SaveFile(ctx, "draft", "schemas/page.yaml", []byte("name: page\nlabel: Page\nfolder: content/pages\nfields:\n  - name: lang\n    type: text\n  - name: url\n    type: text\n  - name: title\n    type: text\n"), "seed schema")
	_ = mem.SaveFile(ctx, "draft", "content/pages/home-nl.md", []byte("---\nlang: nl\nurl: /\ntitle: Home v1\n---\nBody v1\n"), "seed page")
	_ = mem.SaveFile(ctx, "draft", "content/permissions.yaml", []byte("mcp:\n  allow:\n    roles: [cms.mcp]\ncontent_types:\n  page:\n    allow:\n      roles: [cms.mcp]\n"), "seed perms")
	devAuth, _ := auth.NewAuthenticator(auth.OIDCConfig{})
	srv := &cmsServer{
		store:       mem,
		auth:        devAuth,
		draftBranch: "draft",
		liveBranch:  "live",
	}
	mux := srv.routes()

	callMCP := func(payload any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(b))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200 from /api/mcp, got %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	textOf := func(resp map[string]any) (string, bool) {
		res, _ := resp["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		contentArr, _ := res["content"].([]any)
		if len(contentArr) == 0 {
			return "", isErr
		}
		item, _ := contentArr[0].(map[string]any)
		txt, _ := item["text"].(string)
		return txt, isErr
	}

	getResp := callMCP(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "get_content", "arguments": map[string]any{"type": "page", "slug": "home-nl"}},
	})
	getTxt, isErr := textOf(getResp)
	if isErr {
		t.Fatalf("get_content failed: %s", getTxt)
	}
	var gotObj map[string]any
	_ = json.Unmarshal([]byte(getTxt), &gotObj)
	sha1, _ := gotObj["sha"].(string)
	if sha1 == "" {
		t.Fatalf("expected non-empty sha from get_content, got %s", getTxt)
	}

	saveOK := callMCP(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{
			"name": "save_content",
			"arguments": map[string]any{
				"type":         "page",
				"slug":         "home-nl",
				"frontmatter":  map[string]any{"lang": "nl", "url": "/", "title": "Home v2"},
				"body":         "Body v2",
				"expected_sha": sha1,
			},
		},
	})
	saveTxt, isErr := textOf(saveOK)
	if isErr {
		t.Fatalf("expected matching expected_sha save ok, got: %s", saveTxt)
	}
	var savedObj map[string]any
	_ = json.Unmarshal([]byte(saveTxt), &savedObj)
	sha2, _ := savedObj["sha"].(string)
	if sha2 == "" || sha2 == sha1 {
		t.Fatalf("expected updated sha from save_content, got %q (prev %q)", sha2, sha1)
	}

	saveStale := callMCP(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{
			"name": "save_content",
			"arguments": map[string]any{
				"type":         "page",
				"slug":         "home-nl",
				"frontmatter":  map[string]any{"lang": "nl", "url": "/", "title": "Stale"},
				"body":         "Stale",
				"expected_sha": sha1,
			},
		},
	})
	staleTxt, isErr := textOf(saveStale)
	if !isErr || !strings.Contains(strings.ToLower(staleTxt), "conflict") {
		t.Fatalf("expected conflict error on stale expected_sha, got isErr=%v text=%s", isErr, staleTxt)
	}
	cur, _ := mem.GetFile(ctx, "draft", "content/pages/home-nl.md")
	if !strings.Contains(string(cur.Content), "Home v2") {
		t.Fatalf("expected Draft content preserved as Home v2, got %q", string(cur.Content))
	}
}

type failingPermsStore struct {
	gitstore.Provider
}

func (f *failingPermsStore) GetFile(ctx context.Context, branch, p string) (*gitstore.FileContent, error) {
	if strings.HasSuffix(p, "permissions.yaml") {
		return nil, context.DeadlineExceeded
	}
	return f.Provider.GetFile(ctx, branch, p)
}

func TestP2MCPCSSValidationDeleteIntegrityAndFailClosedPermissions(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(ctx, "draft", "schemas/specialism.yaml", []byte(`name: specialism
label: Specialism
folder: content/specialisms
template: specialism.html
fields:
  - name: lang
    label: Language
    type: select
    required: true
  - name: title
    label: Title
    type: text
    required: true
`), "seed specialism schema")
	_ = mem.SaveFile(ctx, "draft", "schemas/doctor.yaml", []byte(`name: doctor
label: Doctor
folder: content/doctors
template: doctor.html
fields:
  - name: lang
    label: Language
    type: select
    required: true
  - name: title
    label: Title
    type: text
    required: true
  - name: specialism
    label: Specialism
    type: relation
    relation: specialism
`), "seed doctor schema")
	_ = mem.SaveFile(ctx, "draft", "content/specialisms/cardio-nl.md", []byte("---\nlang: nl\ntitle: Cardiologie\n---\nInfo"), "seed cardio")
	_ = mem.SaveFile(ctx, "draft", "content/doctors/dr-jan-nl.md", []byte("---\nlang: nl\ntitle: Dr. Jan\nspecialism: cardio-nl\n---\nBio"), "seed dr")

	rend, err := renderer.New(filepath.Join("..", "..", "testdata", "site", "templates"), filepath.Join("..", "..", "frontend", "templates_admin"))
	if err != nil {
		t.Fatalf("renderer.New: %v", err)
	}
	devAuth, _ := auth.NewAuthenticator(auth.OIDCConfig{})
	srv := &cmsServer{
		store:        mem,
		rend:         rend,
		auth:         devAuth,
		draftBranch:  "draft",
		liveBranch:   "live",
		templatesDir: filepath.Join("..", "..", "testdata", "site", "templates"),
	}
	mux := srv.routes()

	callMCP := func(payload any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode mcp response: %v (body=%s)", err, rec.Body.String())
		}
		return out
	}

	// 1. save_custom_css rejects invalid CSS (unclosed brace)
	badCSS := callMCP(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "save_custom_css",
			"arguments": map[string]any{"content": "body { color: red;"},
		},
	})
	res1, _ := badCSS["result"].(map[string]any)
	if isErr, _ := res1["isError"].(bool); !isErr {
		t.Fatalf("expected invalid CSS rejected by MCP save_custom_css, got %+v", badCSS)
	}

	// 2. delete_content blocks deleting specialism referenced by doctor
	delRef := callMCP(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "delete_content",
			"arguments": map[string]any{"type": "specialism", "slug": "cardio-nl"},
		},
	})
	res2, _ := delRef["result"].(map[string]any)
	if isErr, _ := res2["isError"].(bool); !isErr {
		t.Fatalf("expected referenced entity deletion blocked, got %+v", delRef)
	}
	if _, err := mem.GetFile(ctx, "draft", "content/specialisms/cardio-nl.md"); err != nil {
		t.Fatalf("referenced file should still exist after blocked delete: %v", err)
	}

	// 3. resolveMCPContentSchema fails closed when permissions.yaml fails to load
	oidcAuth, _ := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret-key",
	})
	failSrv := &cmsServer{
		store:       &failingPermsStore{Provider: mem},
		auth:        oidcAuth,
		draftBranch: "draft",
	}
	req := httptest.NewRequest(http.MethodPost, "/api/mcp", nil)
	_ = oidcAuth.SetTestSessionCookie(req, auth.UserSession{Sub: "m1", Claims: map[string]any{"roles": []any{"cms.mcp"}}})
	if sc, errMsg := failSrv.resolveMCPContentSchema(ctx, req, "doctor", false); sc != nil || errMsg == "" {
		t.Fatalf("expected resolveMCPContentSchema to fail closed on permissions error, got sc=%v err=%q", sc, errMsg)
	}
}

type mcpTestRoundTripFunc func(*http.Request) (*http.Response, error)

func (f mcpTestRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestMCPBearerTokenScopedOnlyToMCPAndBlockedOnPublish(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(ctx, "live", "content/pages/home-nl.md", []byte("---\nlang: nl\nurl: /\ntitle: Live v1\n---\nLive\n"), "seed live")
	_ = mem.SaveFile(ctx, "draft", "content/pages/home-nl.md", []byte("---\nlang: nl\nurl: /\ntitle: Draft v2\n---\nDraft\n"), "seed draft")
	_ = mem.SaveFile(ctx, "draft", "content/permissions.yaml", []byte(`
mcp:
  allow:
    roles: [cms.mcp]
publish:
  allow:
    roles: [cms.admin, cms.reviewer]
widgets:
  allow:
    roles: [cms.admin]
`), "seed perms")

	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://idp.example.test/application/o/cms"
	kid := "mcp-scope-key-1"

	httpClient := &http.Client{
		Transport: mcpTestRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/application/o/cms/.well-known/openid-configuration":
				_ = json.NewEncoder(rec).Encode(map[string]string{
					"issuer":                 issuer,
					"authorization_endpoint": issuer + "/authorize",
					"token_endpoint":         issuer + "/token",
					"jwks_uri":               issuer + "/jwks",
				})
			case "/application/o/cms/jwks":
				_ = json.NewEncoder(rec).Encode(map[string]any{
					"keys": []map[string]string{{
						"kty": "RSA",
						"kid": kid,
						"alg": "RS256",
						"n":   base64.RawURLEncoding.EncodeToString(privKey.N.Bytes()),
						"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(privKey.E)).Bytes()),
					}},
				})
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	oidcAuth, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        issuer,
		ClientID:      "cms-client",
		PublicOrigin:  "https://draft.example.test",
		SessionSecret: "test-secret-key",
		HTTPClient:    httpClient,
	})
	if err != nil {
		t.Fatal(err)
	}

	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss":   issuer,
		"aud":   "https://draft.example.test/api/mcp",
		"sub":   "ai-agent-1",
		"email": "agent@example.test",
		"roles": []string{"cms.mcp", "cms.admin", "cms.reviewer"},
		"exp":   time.Now().Add(time.Hour).Unix(),
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	bearerJWT := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)

	srv := &cmsServer{
		store:       mem,
		auth:        oidcAuth,
		draftBranch: "draft",
		liveBranch:  "live",
	}
	h := srv.routes()

	// 1. Valid MCP Bearer token succeeds on POST /api/mcp.
	mcpReq := httptest.NewRequest(http.MethodPost, "https://draft.example.test/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	mcpReq.Header.Set("Authorization", "Bearer "+bearerJWT)
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpRec := httptest.NewRecorder()
	h.ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST /api/mcp with valid MCP Bearer token, got %d: %s", mcpRec.Code, mcpRec.Body.String())
	}

	// 2. Same MCP Bearer token (even with cms.admin + cms.reviewer roles) MUST be rejected on /api/review/publish.
	pubReq := httptest.NewRequest(http.MethodPost, "https://draft.example.test/api/review/publish", strings.NewReader(`{}`))
	pubReq.Header.Set("Authorization", "Bearer "+bearerJWT)
	pubReq.Header.Set("Content-Type", "application/json")
	pubRec := httptest.NewRecorder()
	h.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on POST /api/review/publish with MCP Bearer token, got %d: %s", pubRec.Code, pubRec.Body.String())
	}
	liveFC, err := mem.GetFile(ctx, "live", "content/pages/home-nl.md")
	if err != nil || !strings.Contains(string(liveFC.Content), "Live v1") {
		t.Fatalf("expected Live branch untouched after rejected Bearer publish, got err=%v content=%q", err, string(liveFC.Content))
	}

	// 3. Same MCP Bearer token MUST be rejected on /api/cms/schemas and /api/admin/components/save.
	schemasReq := httptest.NewRequest(http.MethodGet, "https://draft.example.test/api/cms/schemas", nil)
	schemasReq.Header.Set("Authorization", "Bearer "+bearerJWT)
	schemasRec := httptest.NewRecorder()
	h.ServeHTTP(schemasRec, schemasReq)
	if schemasRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on GET /api/cms/schemas with MCP Bearer token, got %d: %s", schemasRec.Code, schemasRec.Body.String())
	}

	saveReq := httptest.NewRequest(http.MethodPost, "https://draft.example.test/api/admin/components/save", strings.NewReader(`{"path":"site/widgets/x/x.ts","content":"export const x = 1;"}`))
	saveReq.Header.Set("Authorization", "Bearer "+bearerJWT)
	saveReq.Header.Set("Content-Type", "application/json")
	saveRec := httptest.NewRecorder()
	h.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on POST /api/admin/components/save with MCP Bearer token, got %d: %s", saveRec.Code, saveRec.Body.String())
	}

	// 4. GET /api/auth/me with MCP Bearer token must report authenticated: false.
	meReq := httptest.NewRequest(http.MethodGet, "https://draft.example.test/api/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+bearerJWT)
	meRec := httptest.NewRecorder()
	h.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK || !strings.Contains(meRec.Body.String(), `"authenticated":false`) {
		t.Fatalf("expected 200 with authenticated:false on GET /api/auth/me with MCP Bearer token, got %d: %s", meRec.Code, meRec.Body.String())
	}
}

func TestMCPGetDraftDiffFiltersRestrictedSchemasAndPermissions(t *testing.T) {
	ctx := context.Background()
	mem, err := gitstore.NewMemoryProvider()
	if err != nil {
		t.Fatalf("NewMemoryProvider: %v", err)
	}
	_ = mem.SaveFile(ctx, "draft", "schemas/page.yaml", []byte(`name: page
label: Page
folder: content/pages
permissions:
  read:
    roles: [cms.mcp, cms.admin]
fields:
  - name: title
    type: text
`), "seed page schema")
	_ = mem.SaveFile(ctx, "draft", "schemas/secret.yaml", []byte(`name: secret
label: Secret
folder: content/secrets
permissions:
  read:
    roles: [cms.admin]
fields:
  - name: title
    type: text
`), "seed secret schema")
	_ = mem.SaveFile(ctx, "draft", "content/permissions.yaml", []byte(`
mcp:
  allow:
    roles: [cms.mcp]
publish:
  allow:
    roles: [cms.admin]
schemas:
  allow:
    roles: [cms.admin]
`), "seed perms")
	_ = mem.SaveFile(ctx, "live", "content/pages/home-nl.md", []byte("---\ntitle: Live Home\n---\nLive\n"), "live home")
	_ = mem.SaveFile(ctx, "draft", "content/pages/home-nl.md", []byte("---\ntitle: Draft Home\n---\nDraft\n"), "draft home")
	_ = mem.SaveFile(ctx, "live", "content/secrets/item.md", []byte("---\ntitle: Live Secret\n---\nOld\n"), "live secret")
	_ = mem.SaveFile(ctx, "draft", "content/secrets/item.md", []byte("---\ntitle: Draft Secret\n---\nNew\n"), "draft secret")

	oidcAuth, err := auth.NewAuthenticator(auth.OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := &cmsServer{
		store:       mem,
		auth:        oidcAuth,
		draftBranch: "draft",
		liveBranch:  "live",
	}
	h := srv.routes()

	req := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_draft_diff","arguments":{}}}`))
	req.Header.Set("Content-Type", "application/json")
	_ = oidcAuth.SetTestSessionCookie(req, auth.UserSession{Sub: "m1", Claims: map[string]any{"roles": []string{"cms.mcp"}}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from MCP get_draft_diff, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "content/pages/home-nl.md") {
		t.Fatalf("expected accessible page diff in get_draft_diff output, got: %s", body)
	}
	if strings.Contains(body, "content/secrets/item.md") {
		t.Fatalf("expected restricted secret schema diff omitted from get_draft_diff, got: %s", body)
	}
	if strings.Contains(body, "content/permissions.yaml") {
		t.Fatalf("expected permissions.yaml diff omitted from get_draft_diff for non-admin, got: %s", body)
	}
}
