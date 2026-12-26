package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestVerifyIDTokenAndSessionCookie(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	issuer := "https://idp.example.test/application/o/cms"
	kid := "key-1"

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			rec := httptest.NewRecorder()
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

	authn, err := NewAuthenticator(OIDCConfig{
		Issuer:        issuer,
		ClientID:      "cms-client",
		SessionSecret: "super-secret-test-key",
		HTTPClient:    client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !authn.Enabled() {
		t.Fatal("expected OIDC authenticator to be enabled")
	}

	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iss":   issuer,
		"aud":   "cms-client",
		"sub":   "user-123",
		"name":  "Dr. Alice",
		"email": "alice@example.org",
		"nonce": "n-1",
		"roles": []string{"cms.editor"},
		"exp":   time.Now().Add(time.Hour).Unix(),
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	jwt := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)

	sess, err := authn.VerifyIDToken(context.Background(), jwt, "n-1")
	if err != nil {
		t.Fatalf("VerifyIDToken failed: %v", err)
	}
	if sess.Sub != "user-123" || sess.Email != "alice@example.org" {
		t.Fatalf("unexpected session: %+v", sess)
	}

	// Verify session cookie round-trip
	req := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	if err := authn.SetTestSessionCookie(req, *sess); err != nil {
		t.Fatal(err)
	}
	got, ok := authn.CurrentSession(req)
	if !ok || got.Sub != "user-123" {
		t.Fatalf("expected valid session cookie, got ok=%v sess=%+v", ok, got)
	}
}

func TestOIDCCookiesSecureBehindHTTPSProxy(t *testing.T) {
	authn, err := NewAuthenticator(OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		RedirectURL:   "https://cms.example.test/auth/callback",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	rec := httptest.NewRecorder()
	authn.HandleLogout(rec, req)
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != hostSessionCookieName || !cookies[0].Secure {
		t.Fatalf("expected Secure %s cookie when RedirectURL is https, got %+v", hostSessionCookieName, cookies)
	}

	httpAuthn, err := NewAuthenticator(OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	fwdReq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	fwdReq.RemoteAddr = "127.0.0.1:12345"
	fwdReq.Header.Set("X-Forwarded-Proto", "https")
	fwdRec := httptest.NewRecorder()
	httpAuthn.HandleLogout(fwdRec, fwdReq)
	fwdCookies := fwdRec.Result().Cookies()
	if len(fwdCookies) == 0 || fwdCookies[0].Name != hostSessionCookieName || !fwdCookies[0].Secure {
		t.Fatalf("expected Secure %s cookie when X-Forwarded-Proto is https from trusted proxy, got %+v", hostSessionCookieName, fwdCookies)
	}

	// Untrusted direct peer spoofing X-Forwarded-Proto: https must NOT emit Secure or __Host- cookie.
	untrustedReq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	untrustedReq.RemoteAddr = "198.51.100.10:1234"
	untrustedReq.Header.Set("X-Forwarded-Proto", "https")
	untrustedRec := httptest.NewRecorder()
	httpAuthn.HandleLogout(untrustedRec, untrustedReq)
	untrustedCookies := untrustedRec.Result().Cookies()
	if len(untrustedCookies) == 0 || untrustedCookies[0].Name != sessionCookieName || untrustedCookies[0].Secure {
		t.Fatalf("expected non-Secure %s cookie when X-Forwarded-Proto comes from untrusted peer, got %+v", sessionCookieName, untrustedCookies)
	}
}

func TestCanonicalOriginIgnoresForwardedHostAndSanitizes(t *testing.T) {
	authn, err := NewAuthenticator(OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		PublicOrigin:  "https://cms.canonical.test",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Spoofed X-Forwarded-Host and Host must be ignored when PublicOrigin is configured.
	req := httptest.NewRequest(http.MethodGet, "https://spoof.example.net/.well-known/oauth-protected-resource", nil)
	req.Header.Set("X-Forwarded-Host", `evil.example.net", injected="1`)
	rec := httptest.NewRecorder()
	authn.HandleProtectedResourceMetadata(rec, req)
	if !strings.Contains(rec.Body.String(), `"https://cms.canonical.test/api/mcp"`) {
		t.Fatalf("expected canonical PublicOrigin in metadata, got %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "evil.example.net") {
		t.Fatalf("X-Forwarded-Host must not leak into metadata: %s", rec.Body.String())
	}

	// Malformed Host without PublicOrigin must not inject quotes into WWW-Authenticate.
	fallbackAuthn, err := NewAuthenticator(OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		SessionSecret: "test-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	badReq := httptest.NewRequest(http.MethodPost, "https://cms.example.test/api/mcp", nil)
	badReq.Host = `evil.test", error="invalid_token`
	badReq.Header.Set("X-Forwarded-Host", "also-evil.test")
	badRec := httptest.NewRecorder()
	fallbackAuthn.RequireMCPAuth(func(w http.ResponseWriter, r *http.Request) {})(badRec, badReq)
	www := badRec.Header().Get("WWW-Authenticate")
	if strings.Contains(www, "evil.test") || strings.Contains(www, "also-evil.test") {
		t.Fatalf("unexpected injected host in WWW-Authenticate: %q", www)
	}
}

func TestRequireAuthPreservesReturnToAcrossOIDCLogin(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	issuer := "https://idp.example.test/application/o/cms"
	kid := "key-1"
	var currentNonce string

	signTestIDToken := func(nonce string) string {
		hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
		claims, _ := json.Marshal(map[string]any{
			"iss":   issuer,
			"aud":   "cms-client",
			"sub":   "user-123",
			"name":  "Dr. Alice",
			"email": "alice@example.org",
			"nonce": nonce,
			"roles": []string{"cms.editor"},
			"exp":   time.Now().Add(time.Hour).Unix(),
		})
		signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
		digest := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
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
			case "/application/o/cms/token":
				_ = json.NewEncoder(rec).Encode(map[string]any{
					"access_token": "acc-123",
					"token_type":   "Bearer",
					"expires_in":   3600,
					"id_token":     signTestIDToken(currentNonce),
				})
			default:
				rec.WriteHeader(http.StatusNotFound)
			}
			return rec.Result(), nil
		}),
	}

	authn, err := NewAuthenticator(OIDCConfig{
		Issuer:        issuer,
		ClientID:      "cms-client",
		RedirectURL:   "https://draft.example.test/auth/callback",
		SessionSecret: "super-secret-test-key",
		HTTPClient:    client,
	})
	if err != nil {
		t.Fatal(err)
	}

	targetPath := "/admin/entities/page/edit/home?lang=nl&tab=content"
	protected := authn.RequireAuth(false, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// 1. Unauthenticated click on "Inhoud bewerken" redirects to /auth/login?next=...
	req1 := httptest.NewRequest(http.MethodGet, targetPath, nil)
	rec1 := httptest.NewRecorder()
	protected(rec1, req1)
	if rec1.Code != http.StatusFound {
		t.Fatalf("expected 302 from RequireAuth, got %d", rec1.Code)
	}
	wantLogin := "/auth/login?next=" + url.QueryEscape(targetPath)
	if got := rec1.Header().Get("Location"); got != wantLogin {
		t.Fatalf("expected Location %q, got %q", wantLogin, got)
	}

	// 2. HandleLogin stores return_to in tx cookie and redirects to IdP authorize URL.
	req2 := httptest.NewRequest(http.MethodGet, rec1.Header().Get("Location"), nil)
	rec2 := httptest.NewRecorder()
	authn.HandleLogin(rec2, req2)
	if rec2.Code != http.StatusFound {
		t.Fatalf("expected 302 from HandleLogin, got %d", rec2.Code)
	}
	authURL, err := url.Parse(rec2.Header().Get("Location"))
	if err != nil {
		t.Fatalf("invalid authorize Location: %v", err)
	}
	state := authURL.Query().Get("state")
	currentNonce = authURL.Query().Get("nonce")
	if state == "" || currentNonce == "" {
		t.Fatalf("expected state and nonce in authorize URL %q", authURL.String())
	}

	var txCookie *http.Cookie
	for _, c := range rec2.Result().Cookies() {
		if c.Name == hostTxCookieName {
			txCookie = c
			break
		}
	}
	if txCookie == nil {
		t.Fatalf("expected %s cookie from HandleLogin", hostTxCookieName)
	}

	// 3. HandleCallback verifies token, sets session cookie, and redirects back to targetPath.
	req3 := httptest.NewRequest(http.MethodGet, "/auth/callback?code=test-code&state="+url.QueryEscape(state), nil)
	req3.AddCookie(txCookie)
	rec3 := httptest.NewRecorder()
	authn.HandleCallback(rec3, req3)
	if rec3.Code != http.StatusFound {
		t.Fatalf("expected 302 from HandleCallback, got %d (%s)", rec3.Code, rec3.Body.String())
	}
	if got := rec3.Header().Get("Location"); got != targetPath {
		t.Fatalf("expected callback redirect to %q, got %q", targetPath, got)
	}

	// 3b. Replaying the same tx.State / callback must be rejected (single-use tx state).
	replayReq := httptest.NewRequest(http.MethodGet, "/auth/callback?code=test-code&state="+url.QueryEscape(state), nil)
	replayReq.AddCookie(txCookie)
	replayRec := httptest.NewRecorder()
	authn.HandleCallback(replayRec, replayReq)
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on replayed HandleCallback tx.State, got %d (%s)", replayRec.Code, replayRec.Body.String())
	}

	// 4. Open-redirect and loop safety checks for sanitizeReturnTo.
	unsafeInputs := []string{
		"",
		"https://evil.example/admin/",
		"//evil.example/admin/",
		"/\\evil.example",
		"/auth/login",
		"/auth/logout",
		"/admin/\r\nSet-Cookie: x=1",
	}
	for _, in := range unsafeInputs {
		if got := sanitizeReturnTo(in); got != "/admin/" {
			t.Fatalf("sanitizeReturnTo(%q) = %q, want /admin/", in, got)
		}
	}

	validInputs := []string{
		"/admin/entities/page/edit/home?lang=nl&tab=content",
		"/admin/templates/?file=blocks%2Fhero.html",
	}
	for _, in := range validInputs {
		if got := sanitizeReturnTo(in); got != in {
			t.Fatalf("sanitizeReturnTo(%q) = %q, want %q", in, got, in)
		}
	}
}

func TestCookieTypeConfusionAndAuthHardening(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	issuer := "https://idp.example.test/application/o/cms"
	kid := "key-1"

	signJWT := func(sub, nonce string) string {
		hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
		claims, _ := json.Marshal(map[string]any{
			"iss":   issuer,
			"aud":   "cms-client",
			"sub":   sub,
			"name":  "Test User",
			"email": "user@example.org",
			"nonce": nonce,
			"exp":   time.Now().Add(time.Hour).Unix(),
		})
		signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(claims)
		digest := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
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

	authn, err := NewAuthenticator(OIDCConfig{
		Issuer:        issuer,
		ClientID:      "cms-client",
		PublicOrigin:  "https://draft.example.test",
		SessionSecret: "super-secret-test-key",
		HTTPClient:    client,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. HandleLogin issues cms_oidc_tx with no-store headers.
	loginReq := httptest.NewRequest(http.MethodGet, "/auth/login", nil)
	loginRec := httptest.NewRecorder()
	authn.HandleLogin(loginRec, loginReq)
	if loginRec.Code != http.StatusFound {
		t.Fatalf("expected 302 from HandleLogin, got %d", loginRec.Code)
	}
	if got := loginRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on HandleLogin, got %q", got)
	}
	var txCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == hostTxCookieName {
			txCookie = c
			break
		}
	}
	if txCookie == nil {
		t.Fatalf("expected %s cookie", hostTxCookieName)
	}
	// PublicOrigin https:// must mark cookies Secure even without RedirectURL or X-Forwarded-Proto.
	if !txCookie.Secure {
		t.Fatal("expected Secure cookie when PublicOrigin is https")
	}

	// 2. Renaming __Host-cms_oidc_tx to __Host-cms_session or cms_session must be rejected by CurrentSession, RequireAuth, and RequireMCPAuth.
	confusedReq := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	confusedReq.AddCookie(&http.Cookie{Name: hostSessionCookieName, Value: txCookie.Value})
	confusedReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: txCookie.Value})
	if sess, ok := authn.CurrentSession(confusedReq); ok || sess != nil {
		t.Fatalf("expected tx cookie renamed to session cookie to be rejected, got sess=%+v", sess)
	}

	authRec := httptest.NewRecorder()
	authn.RequireAuth(true, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})(authRec, confusedReq)
	if authRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 from RequireAuth for renamed tx cookie, got %d", authRec.Code)
	}

	mcpRec := httptest.NewRecorder()
	authn.RequireMCPAuth(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})(mcpRec, confusedReq)
	if mcpRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 from RequireMCPAuth for renamed tx cookie, got %d", mcpRec.Code)
	}

	// 3. Reverse direction: valid session cookie renamed to tx cookie must be rejected and cleared by HandleCallback.
	validSessReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	if err := authn.SetTestSessionCookie(validSessReq, UserSession{Sub: "user-123", Email: "alice@example.org"}); err != nil {
		t.Fatal(err)
	}
	sessCookie, err := validSessReq.Cookie(hostSessionCookieName)
	if err != nil {
		t.Fatal(err)
	}
	for _, cbURL := range []string{"/auth/callback?code=abc", "/auth/callback?code=abc&state=xyz"} {
		cbReq := httptest.NewRequest(http.MethodGet, cbURL, nil)
		cbReq.AddCookie(&http.Cookie{Name: hostTxCookieName, Value: sessCookie.Value})
		cbRec := httptest.NewRecorder()
		authn.HandleCallback(cbRec, cbReq)
		if cbRec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 from HandleCallback(%s) with renamed session cookie, got %d", cbURL, cbRec.Code)
		}
		if got := cbRec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("expected Cache-Control: no-store on HandleCallback, got %q", got)
		}
		cleared := false
		for _, c := range cbRec.Result().Cookies() {
			if c.Name == hostTxCookieName && c.MaxAge < 0 {
				cleared = true
				break
			}
		}
		if !cleared {
			t.Fatalf("expected %s cookie cleared on failed HandleCallback(%s)", hostTxCookieName, cbURL)
		}
	}

	// 4. Forged/legacy session cookies signed with sessionKey missing typ, wrong typ, or empty sub must fail.
	futureExp := time.Now().Add(time.Hour).Unix()
	badPayloads := []map[string]any{
		{"sub": "user-123", "exp": futureExp},
		{"typ": cookieTypeOIDCTx, "sub": "user-123", "exp": futureExp},
		{"typ": cookieTypeSession, "sub": "", "exp": futureExp},
		{"typ": cookieTypeSession, "sub": "   ", "exp": futureExp},
	}
	for i, payload := range badPayloads {
		tok, err := signWithKey(authn.sessionKey, payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
		req.AddCookie(&http.Cookie{Name: hostSessionCookieName, Value: tok})
		if sess, ok := authn.CurrentSession(req); ok || sess != nil {
			t.Fatalf("case %d: expected invalid session payload rejected, got %+v", i, sess)
		}
	}

	// 5. VerifyIDToken rejects empty or whitespace-only sub claims even when signature is valid.
	for _, sub := range []string{"", "   "} {
		if _, err := authn.VerifyIDToken(context.Background(), signJWT(sub, "n-1"), "n-1"); err == nil {
			t.Fatalf("expected VerifyIDToken error for sub=%q", sub)
		}
	}

	// 6. Bare Authorization: Bearer header must NOT fall back to a valid session cookie.
	bearerReq := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	bearerReq.Header.Set("Authorization", "Bearer")
	bearerReq.AddCookie(sessCookie)
	if sess, ok := authn.CurrentSession(bearerReq); ok || sess != nil {
		t.Fatalf("expected bare Authorization: Bearer to fail closed without cookie fallback, got %+v", sess)
	}

	// 7. HandleLogout and HandleMe emit Cache-Control: no-store.
	logoutRec := httptest.NewRecorder()
	authn.HandleLogout(logoutRec, httptest.NewRequest(http.MethodPost, "/auth/logout", nil))
	if got := logoutRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on HandleLogout, got %q", got)
	}
	meRec := httptest.NewRecorder()
	authn.HandleMe(meRec, httptest.NewRequest(http.MethodGet, "/api/auth/me", nil))
	if got := meRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on HandleMe, got %q", got)
	}

	// 8. sanitizeReturnTo cleans dot-segments before blocking /auth paths.
	if got := sanitizeReturnTo("/admin/../auth/login"); got != "/admin/" {
		t.Fatalf("sanitizeReturnTo(/admin/../auth/login) = %q, want /admin/", got)
	}

	// 9. isSecureRequest honors https PublicOrigin without RedirectURL or X-Forwarded-Proto.
	plainReq := httptest.NewRequest(http.MethodGet, "http://draft.example.test/admin/", nil)
	if !authn.isSecureRequest(plainReq) {
		t.Fatal("expected isSecureRequest to return true for https PublicOrigin")
	}
}

func TestSessionRevocationCompactCookieAndMCPBearerValidation(t *testing.T) {
	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://idp.example.test/application/o/cms"
	kid := "key-1"

	signClaims := func(claims map[string]any) string {
		hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
		payload, _ := json.Marshal(claims)
		signingInput := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(payload)
		digest := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, privKey, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	}

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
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

	authn, err := NewAuthenticator(OIDCConfig{
		Issuer:           issuer,
		ClientID:         "cms-client",
		PublicOrigin:     "https://draft.example.test",
		MCPRequiredScope: "cms.mcp",
		SessionSecret:    "super-secret-test-key",
		HTTPClient:       client,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Large Entra group claim + extraneous metadata produces a compact cookie (< 512 bytes)
	// while retaining groups and dropping aio/rh/uti server-side.
	groups := make([]string, 200)
	for i := range groups {
		groups[i] = fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
	}
	idTok := signClaims(map[string]any{
		"iss":    issuer,
		"aud":    "cms-client",
		"sub":    "entra-user-1",
		"name":   "Entra User",
		"email":  "entra@example.org",
		"nonce":  "n-big",
		"roles":  []string{"cms.editor"},
		"groups": groups,
		"aio":    "opaque-internal-blob",
		"rh":     "opaque-rh",
		"uti":    "opaque-uti",
		"exp":    time.Now().Add(time.Hour).Unix(),
	})
	sess, err := authn.VerifyIDToken(context.Background(), idTok, "n-big")
	if err != nil {
		t.Fatalf("VerifyIDToken failed: %v", err)
	}
	for _, dropped := range []string{"aio", "rh", "uti"} {
		if _, ok := sess.Claims[dropped]; ok {
			t.Fatalf("expected extraneous claim %q dropped, still present", dropped)
		}
	}
	gotGroups, ok := sess.Claims["groups"].([]any)
	if !ok || len(gotGroups) != 200 {
		t.Fatalf("expected 200 groups retained server-side, got ok=%v len=%d", ok, len(gotGroups))
	}

	req := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	if err := authn.SetTestSessionCookie(req, *sess); err != nil {
		t.Fatal(err)
	}
	cookie, err := req.Cookie(hostSessionCookieName)
	if err != nil {
		t.Fatal(err)
	}
	if len(cookie.Value) >= 512 {
		t.Fatalf("expected compact session cookie < 512 bytes, got %d", len(cookie.Value))
	}
	gotSess, ok := authn.CurrentSession(req)
	if !ok || gotSess.Sub != "entra-user-1" {
		t.Fatalf("expected valid session before logout, got ok=%v sess=%+v", ok, gotSess)
	}

	// 2. POST /auth/logout revokes server-side session so replayed cookie fails immediately.
	logoutReq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	logoutReq.AddCookie(cookie)
	logoutRec := httptest.NewRecorder()
	authn.HandleLogout(logoutRec, logoutReq)

	replayReq := httptest.NewRequest(http.MethodGet, "/api/cms/schemas", nil)
	replayReq.AddCookie(cookie)
	if s2, ok := authn.CurrentSession(replayReq); ok || s2 != nil {
		t.Fatalf("expected revoked session cookie rejected after logout, got %+v", s2)
	}
	replayRec := httptest.NewRecorder()
	authn.RequireAuth(true, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})(replayRec, replayReq)
	if replayRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 from RequireAuth for revoked cookie, got %d", replayRec.Code)
	}

	// 3. MCP Bearer validation rejects ID tokens (aud=ClientID or nonce present), missing scope, and wrong aud.
	exp := time.Now().Add(time.Hour).Unix()
	idAsBearer := signClaims(map[string]any{"iss": issuer, "aud": "cms-client", "sub": "u1", "scp": "cms.mcp", "exp": exp})
	nonceBearer := signClaims(map[string]any{"iss": issuer, "aud": "https://draft.example.test/api/mcp", "sub": "u1", "nonce": "n1", "scp": "cms.mcp", "exp": exp})
	noScopeBearer := signClaims(map[string]any{"iss": issuer, "aud": "https://draft.example.test/api/mcp", "sub": "u1", "exp": exp})
	wrongAudBearer := signClaims(map[string]any{"iss": issuer, "aud": "https://other.example.test/api/mcp", "sub": "u1", "scope": "cms.mcp", "exp": exp})
	validMCPBearer := signClaims(map[string]any{"iss": issuer, "aud": "https://draft.example.test/api/mcp", "sub": "mcp-1", "scp": "openid cms.mcp", "roles": []string{"cms.mcp"}, "exp": exp})

	for name, tok := range map[string]string{
		"id_token_client_id_aud": idAsBearer,
		"nonce_present":          nonceBearer,
		"missing_scope":          noScopeBearer,
		"wrong_audience":         wrongAudBearer,
	} {
		r := httptest.NewRequest(http.MethodPost, "https://draft.example.test/api/mcp", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		if got, ok := authn.CurrentMCPSession(r); ok || got != nil {
			t.Fatalf("%s: expected bearer token rejected by CurrentMCPSession, got %+v", name, got)
		}
		rec := httptest.NewRecorder()
		authn.RequireMCPAuth(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: expected 401 from RequireMCPAuth, got %d", name, rec.Code)
		}
	}

	okReq := httptest.NewRequest(http.MethodPost, "https://draft.example.test/api/mcp", nil)
	okReq.Header.Set("Authorization", "Bearer "+validMCPBearer)
	if got, ok := authn.CurrentMCPSession(okReq); !ok || got.Sub != "mcp-1" {
		t.Fatalf("expected valid MCP access token accepted by CurrentMCPSession, got ok=%v sess=%+v", ok, got)
	}
	mcpOK := false
	okRec := httptest.NewRecorder()
	authn.RequireMCPAuth(func(w http.ResponseWriter, r *http.Request) {
		if s, ok := authn.CurrentSession(r); ok && s.Sub == "mcp-1" {
			mcpOK = true
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})(okRec, okReq)
	if !mcpOK || okRec.Code != http.StatusOK {
		t.Fatalf("expected RequireMCPAuth to propagate verified MCP session to downstream CurrentSession, got ok=%v code=%d", mcpOK, okRec.Code)
	}

	// Valid MCP Bearer access token must be REJECTED on non-MCP routes (CurrentSession, RequireAuth, HandleMe),
	// even when paired with a valid session cookie.
	cookieReq := httptest.NewRequest(http.MethodGet, "https://draft.example.test/api/cms/schemas", nil)
	if err := authn.SetTestSessionCookie(cookieReq, UserSession{Sub: "browser-user", Email: "browser@example.org"}); err != nil {
		t.Fatal(err)
	}
	validBrowserCookie, err := cookieReq.Cookie(hostSessionCookieName)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/api/review/publish", "/api/cms/schemas"} {
		for _, withCookie := range []bool{false, true} {
			nr := httptest.NewRequest(http.MethodPost, "https://draft.example.test"+target, nil)
			nr.Header.Set("Authorization", "Bearer "+validMCPBearer)
			if withCookie {
				nr.AddCookie(validBrowserCookie)
			}
			if got, ok := authn.CurrentSession(nr); ok || got != nil {
				t.Fatalf("expected MCP bearer rejected on %s (withCookie=%v), got %+v", target, withCookie, got)
			}
			nRec := httptest.NewRecorder()
			authn.RequireAuth(true, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			})(nRec, nr)
			if nRec.Code != http.StatusUnauthorized {
				t.Fatalf("expected 401 from RequireAuth on %s (withCookie=%v), got %d", target, withCookie, nRec.Code)
			}
		}
	}
	meBearerReq := httptest.NewRequest(http.MethodGet, "https://draft.example.test/api/auth/me", nil)
	meBearerReq.Header.Set("Authorization", "Bearer "+validMCPBearer)
	meBearerReq.AddCookie(validBrowserCookie)
	meBearerRec := httptest.NewRecorder()
	authn.HandleMe(meBearerRec, meBearerReq)
	if !strings.Contains(meBearerRec.Body.String(), `"authenticated":false`) {
		t.Fatalf("expected HandleMe to reject Bearer token without falling back to cookie, got %s", meBearerRec.Body.String())
	}

	// 4. Explicit MCPAudience (e.g. api://cms-mcp) overrides default resource URL audience.
	customAuthn, err := NewAuthenticator(OIDCConfig{
		Issuer:           issuer,
		ClientID:         "cms-client",
		PublicOrigin:     "https://draft.example.test",
		MCPAudience:      "api://cms-mcp",
		MCPRequiredScope: "cms.mcp",
		SessionSecret:    "super-secret-test-key",
		HTTPClient:       client,
	})
	if err != nil {
		t.Fatal(err)
	}
	apiAudTok := signClaims(map[string]any{"iss": issuer, "aud": "api://cms-mcp", "sub": "mcp-2", "scope": "cms.mcp", "exp": exp})
	apiReq := httptest.NewRequest(http.MethodPost, "https://draft.example.test/api/mcp", nil)
	apiReq.Header.Set("Authorization", "Bearer "+apiAudTok)
	if got, ok := customAuthn.CurrentMCPSession(apiReq); !ok || got.Sub != "mcp-2" {
		t.Fatalf("expected explicit MCPAudience token accepted by CurrentMCPSession, got ok=%v sess=%+v", ok, got)
	}

	metaRec := httptest.NewRecorder()
	customAuthn.HandleProtectedResourceMetadata(metaRec, httptest.NewRequest(http.MethodGet, "https://draft.example.test/.well-known/oauth-protected-resource", nil))
	if !strings.Contains(metaRec.Body.String(), `"cms.mcp"`) {
		t.Fatalf("expected MCPRequiredScope advertised in metadata, got %s", metaRec.Body.String())
	}
}

func TestPreviewHandoffAndSessionIsolation(t *testing.T) {
	authn, err := NewAuthenticator(OIDCConfig{
		Issuer:        "https://idp.example.test",
		ClientID:      "cms-client",
		PublicOrigin:  "https://admin-draft.example.test",
		SessionSecret: "super-secret-test-key-with-length-32+",
	})
	if err != nil {
		t.Fatal(err)
	}

	adminSess := UserSession{
		Sub:       "user-42",
		Name:      "Alice Reviewer",
		Email:     "alice@example.org",
		Claims:    map[string]any{"roles": []string{"cms.reviewer"}},
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}

	// 1. Issue & redeem preview handoff code (single-use).
	code, err := authn.IssuePreviewHandoff(adminSess, "/nl/about/?tab=1")
	if err != nil {
		t.Fatalf("IssuePreviewHandoff failed: %v", err)
	}
	tok, returnTo, exp, ok := authn.RedeemPreviewHandoff(code)
	if !ok || tok == "" || returnTo != "/nl/about/?tab=1" || exp <= time.Now().Unix() {
		t.Fatalf("unexpected RedeemPreviewHandoff result: ok=%v returnTo=%q exp=%d", ok, returnTo, exp)
	}
	if _, _, _, ok2 := authn.RedeemPreviewHandoff(code); ok2 {
		t.Fatal("expected second RedeemPreviewHandoff of same code to fail")
	}

	// 2. Expired handoff code fails.
	expiredCode, err := authn.IssuePreviewHandoff(adminSess, "/en/")
	if err != nil {
		t.Fatalf("IssuePreviewHandoff expiredCode failed: %v", err)
	}
	authn.handoffMu.Lock()
	if entry, exists := authn.handoffCodes[hashTokenKey(expiredCode)]; exists {
		entry.ExpiresAt = time.Now().Add(-time.Second).Unix()
		authn.handoffCodes[hashTokenKey(expiredCode)] = entry
	}
	authn.handoffMu.Unlock()
	if _, _, _, okExp := authn.RedeemPreviewHandoff(expiredCode); okExp {
		t.Fatal("expected expired handoff code redemption to fail")
	}

	// 3. Session isolation: preview cookie fails CurrentSession, admin cookie fails CurrentPreviewSession.
	previewRec := httptest.NewRecorder()
	previewSetReq := httptest.NewRequest(http.MethodGet, "https://preview-draft.example.test/auth/preview-callback", nil)
	authn.SetPreviewSessionCookie(previewRec, previewSetReq, tok, exp)
	var previewCookie *http.Cookie
	for _, c := range previewRec.Result().Cookies() {
		if c.Name == hostPreviewSessionCookieName {
			previewCookie = c
			break
		}
	}
	if previewCookie == nil || !previewCookie.Secure || !previewCookie.HttpOnly {
		t.Fatalf("expected Secure HttpOnly %s cookie, got %+v", hostPreviewSessionCookieName, previewRec.Result().Cookies())
	}

	previewReq := httptest.NewRequest(http.MethodGet, "https://preview-draft.example.test/nl/about/", nil)
	previewReq.AddCookie(previewCookie)
	gotPreview, okPrev := authn.CurrentPreviewSession(previewReq)
	if !okPrev || gotPreview == nil || gotPreview.Sub != "user-42" || len(gotPreview.Claims) != 0 {
		t.Fatalf("expected valid claims-free preview session, got ok=%v sess=%+v", okPrev, gotPreview)
	}
	if gotAdmin, okAdmin := authn.CurrentSession(previewReq); okAdmin || gotAdmin != nil {
		t.Fatalf("expected preview cookie rejected by CurrentSession, got %+v", gotAdmin)
	}

	// Renaming preview cookie to admin cookie name must also fail.
	renamedReq := httptest.NewRequest(http.MethodGet, "https://admin-draft.example.test/api/review/publish", nil)
	renamedReq.AddCookie(&http.Cookie{Name: hostSessionCookieName, Value: previewCookie.Value})
	if gotAdmin, okAdmin := authn.CurrentSession(renamedReq); okAdmin || gotAdmin != nil {
		t.Fatalf("expected renamed preview cookie rejected by CurrentSession, got %+v", gotAdmin)
	}

	// Admin cookie must be rejected by CurrentPreviewSession.
	adminReq := httptest.NewRequest(http.MethodGet, "https://admin-draft.example.test/admin/", nil)
	if err := authn.SetTestSessionCookie(adminReq, adminSess); err != nil {
		t.Fatal(err)
	}
	adminCookie, err := adminReq.Cookie(hostSessionCookieName)
	if err != nil {
		t.Fatal(err)
	}
	if gotPrev2, okPrev2 := authn.CurrentPreviewSession(adminReq); okPrev2 || gotPrev2 != nil {
		t.Fatalf("expected admin cookie rejected by CurrentPreviewSession, got %+v", gotPrev2)
	}
	renamedAdminReq := httptest.NewRequest(http.MethodGet, "https://preview-draft.example.test/", nil)
	renamedAdminReq.AddCookie(&http.Cookie{Name: hostPreviewSessionCookieName, Value: adminCookie.Value})
	if gotPrev3, okPrev3 := authn.CurrentPreviewSession(renamedAdminReq); okPrev3 || gotPrev3 != nil {
		t.Fatalf("expected renamed admin cookie rejected by CurrentPreviewSession, got %+v", gotPrev3)
	}

	// 4. Logout revokes both admin session and all preview sessions for that sub.
	pendingCode, err := authn.IssuePreviewHandoff(adminSess, "/en/page/")
	if err != nil {
		t.Fatal(err)
	}
	logoutReq := httptest.NewRequest(http.MethodPost, "https://admin-draft.example.test/auth/logout", nil)
	logoutReq.AddCookie(adminCookie)
	logoutRec := httptest.NewRecorder()
	authn.HandleLogout(logoutRec, logoutReq)

	if _, okA := authn.CurrentSession(adminReq); okA {
		t.Fatal("expected admin session revoked after logout")
	}
	if _, okP := authn.CurrentPreviewSession(previewReq); okP {
		t.Fatal("expected preview session revoked after logout")
	}
	if _, _, _, okPending := authn.RedeemPreviewHandoff(pendingCode); okPending {
		t.Fatal("expected pending handoff code revoked after logout")
	}

	// 5. ReturnTo sanitization rules.
	if got := sanitizeReturnTo("/auth/preview-handoff?return_to=%2Fnl%2Fabout%2F"); got != "/auth/preview-handoff?return_to=%2Fnl%2Fabout%2F" {
		t.Fatalf("expected sanitizeReturnTo to allow /auth/preview-handoff, got %q", got)
	}
	for _, blocked := range []string{"/auth/login", "/auth/preview-callback", "/auth/logout", "//evil.com"} {
		if got := sanitizeReturnTo(blocked); got != "/admin/" {
			t.Fatalf("sanitizeReturnTo(%q) = %q, want /admin/", blocked, got)
		}
	}
	for _, allowed := range []string{"/", "/nl/about/", "/_cms/preview/abc123"} {
		if got := SanitizePreviewReturnTo(allowed); got != allowed {
			t.Fatalf("SanitizePreviewReturnTo(%q) = %q, want %q", allowed, got, allowed)
		}
	}
	for _, blocked := range []string{"/admin/", "/api/review/publish", "/auth/login", "https://evil.com", "//evil.com"} {
		if got := SanitizePreviewReturnTo(blocked); got != "/" {
			t.Fatalf("SanitizePreviewReturnTo(%q) = %q, want /", blocked, got)
		}
	}
}
