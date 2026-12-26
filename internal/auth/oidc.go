package auth

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"buddha-cms/internal/proxyip"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	txCookieName                 = "cms_oidc_tx"
	sessionCookieName            = "cms_session"
	previewSessionCookieName     = "cms_preview_session"
	hostTxCookieName             = "__Host-cms_oidc_tx"
	hostSessionCookieName        = "__Host-cms_session"
	hostPreviewSessionCookieName = "__Host-cms_preview_session"

	cookieTypeSession        = "session"
	cookieTypePreviewSession = "preview_session"
	cookieTypeOIDCTx         = "oidc_tx"

	cookieHKDFSalt           = "buddha-cms-auth-hkdf-v1"
	cookieInfoSession        = "buddha-cms:cookie:session:v1"
	cookieInfoPreviewSession = "buddha-cms:cookie:preview_session:v1"
	cookieInfoOIDCTx         = "buddha-cms:cookie:oidc_tx:v1"

	previewHandoffTTL = 30 * time.Second

	defaultMaxSessions = 10000
	defaultMaxTxStates = 10000
)

var defaultAllowedSessionClaims = map[string]bool{
	"roles":              true,
	"groups":             true,
	"email":              true,
	"preferred_username": true,
	"upn":                true,
	"name":               true,
	"sub":                true,
	"oid":                true,
	"tid":                true,
	"scp":                true,
	"scope":              true,
}

// OIDCConfig configures OpenID Connect authentication for the CMS.
type OIDCConfig struct {
	Issuer           string
	ClientID         string
	ClientSecret     string
	RedirectURL      string
	PublicOrigin     string
	Scopes           string
	MCPAudience      string
	MCPRequiredScope string
	MCPScopes        string
	AllowedClaims    []string
	SessionSecret    string
	TrustedProxies   []*net.IPNet
	HTTPClient       *http.Client
}

// UserSession represents an authenticated OIDC user and their verified claims.
type UserSession struct {
	SID       string         `json:"sid,omitempty"`
	Sub       string         `json:"sub"`
	Name      string         `json:"name,omitempty"`
	Email     string         `json:"email,omitempty"`
	Claims    map[string]any `json:"claims,omitempty"`
	ExpiresAt int64          `json:"exp"`
}

type signedSessionCookie struct {
	Typ       string `json:"typ"`
	SID       string `json:"sid"`
	Sub       string `json:"sub"`
	ExpiresAt int64  `json:"exp"`
}

type txState struct {
	Typ          string `json:"typ"`
	State        string `json:"state"`
	Nonce        string `json:"nonce"`
	CodeVerifier string `json:"code_verifier"`
	ReturnTo     string `json:"return_to,omitempty"`
	ExpiresAt    int64  `json:"exp"`
}

type previewHandoffEntry struct {
	User      UserSession
	ReturnTo  string
	ExpiresAt int64
}

func sanitizeReturnTo(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 2048 || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/\\") {
		return "/admin/"
	}
	if strings.ContainsAny(s, "\r\n\x00\\") {
		return "/admin/"
	}
	parsed, err := url.Parse(s)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.Opaque != "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return "/admin/"
	}
	cleanPath := path.Clean(parsed.Path)
	if cleanPath != "/auth/preview-handoff" && (cleanPath == "/auth" || strings.HasPrefix(cleanPath, "/auth/")) {
		return "/admin/"
	}
	return parsed.RequestURI()
}

// SanitizePreviewReturnTo validates a relative return path for Draft preview redirects,
// allowing public preview routes and /_cms/preview/* while rejecting /auth, /admin, /api,
// and cross-origin URLs.
func SanitizePreviewReturnTo(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > 2048 || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/\\") {
		return "/"
	}
	if strings.ContainsAny(s, "\r\n\x00\\") {
		return "/"
	}
	parsed, err := url.Parse(s)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.Opaque != "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return "/"
	}
	cleanPath := path.Clean(parsed.Path)
	for _, blocked := range []string{"/auth", "/admin", "/api"} {
		if cleanPath == blocked || strings.HasPrefix(cleanPath, blocked+"/") {
			return "/"
		}
	}
	return parsed.RequestURI()
}

// Authenticator handles OIDC Discovery, PKCE Authorization Code Flow, ID/access token verification
// via coreos/go-oidc/v3, and revocable server-side sessions backed by compact HMAC-signed cookies.
type Authenticator struct {
	cfg               OIDCConfig
	enabled           bool
	sessionKey        []byte
	previewSessionKey []byte
	txKey             []byte
	trustedProxies    []*net.IPNet
	client            *http.Client
	mu                sync.Mutex
	provider          *oidc.Provider
	verifier          *oidc.IDTokenVerifier
	mcpVerifier       *oidc.IDTokenVerifier
	sessMu            sync.RWMutex
	sessions          map[string]UserSession
	maxSessions       int
	previewSessMu     sync.RWMutex
	previewSessions   map[string]UserSession
	handoffMu         sync.Mutex
	handoffCodes      map[string]previewHandoffEntry
	usedTxMu          sync.Mutex
	usedTxStates      map[string]int64
	maxTxStates       int
}

// NewAuthenticator creates an OIDC Authenticator.
// If Issuer or ClientID is empty, OIDC is disabled (local development mode).
func NewAuthenticator(cfg OIDCConfig) (*Authenticator, error) {
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	if strings.TrimSpace(cfg.Scopes) == "" {
		cfg.Scopes = "openid profile email"
	}

	var ikm []byte
	if cfg.SessionSecret != "" {
		ikm = []byte(cfg.SessionSecret)
	} else {
		ikm = make([]byte, 32)
		if _, err := rand.Read(ikm); err != nil {
			return nil, fmt.Errorf("auth: generate ephemeral session key: %w", err)
		}
	}

	sessionKey, err := hkdf.Key(sha256.New, ikm, []byte(cookieHKDFSalt), cookieInfoSession, 32)
	if err != nil {
		return nil, fmt.Errorf("auth: derive session key: %w", err)
	}
	previewSessionKey, err := hkdf.Key(sha256.New, ikm, []byte(cookieHKDFSalt), cookieInfoPreviewSession, 32)
	if err != nil {
		return nil, fmt.Errorf("auth: derive preview session key: %w", err)
	}
	txKey, err := hkdf.Key(sha256.New, ikm, []byte(cookieHKDFSalt), cookieInfoOIDCTx, 32)
	if err != nil {
		return nil, fmt.Errorf("auth: derive tx key: %w", err)
	}

	trusted := cfg.TrustedProxies
	if trusted == nil {
		trusted = proxyip.DefaultTrustedProxies()
	}

	enabled := strings.TrimSpace(cfg.Issuer) != "" && strings.TrimSpace(cfg.ClientID) != ""
	return &Authenticator{
		cfg:               cfg,
		enabled:           enabled,
		sessionKey:        sessionKey,
		previewSessionKey: previewSessionKey,
		txKey:             txKey,
		trustedProxies:    trusted,
		client:            cfg.HTTPClient,
		sessions:          make(map[string]UserSession),
		maxSessions:       defaultMaxSessions,
		previewSessions:   make(map[string]UserSession),
		handoffCodes:      make(map[string]previewHandoffEntry),
		usedTxStates:      make(map[string]int64),
		maxTxStates:       defaultMaxTxStates,
	}, nil
}

// Enabled reports whether OIDC authentication is active.
func (a *Authenticator) Enabled() bool {
	return a != nil && a.enabled
}

func (a *Authenticator) initProvider(ctx context.Context) (*oidc.Provider, *oidc.IDTokenVerifier, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.provider != nil && a.verifier != nil && a.mcpVerifier != nil {
		return a.provider, a.verifier, nil
	}

	oidcCtx := oidc.ClientContext(ctx, a.client)
	provider, err := oidc.NewProvider(oidcCtx, strings.TrimRight(a.cfg.Issuer, "/"))
	if err != nil {
		return nil, nil, fmt.Errorf("auth: OIDC discovery failed: %w", err)
	}
	verifier := provider.Verifier(&oidc.Config{ClientID: a.cfg.ClientID})
	mcpVerifier := provider.Verifier(&oidc.Config{SkipClientIDCheck: true})
	a.provider = provider
	a.verifier = verifier
	a.mcpVerifier = mcpVerifier
	return provider, verifier, nil
}

func (a *Authenticator) oauth2Config(provider *oidc.Provider, r *http.Request) oauth2.Config {
	redirectURL := strings.TrimSpace(a.cfg.RedirectURL)
	if redirectURL == "" && r != nil {
		if origin := a.canonicalOrigin(r); origin != "" {
			redirectURL = origin + "/auth/callback"
		}
	}
	scopes := strings.Fields(a.cfg.Scopes)
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	return oauth2.Config{
		ClientID:     a.cfg.ClientID,
		ClientSecret: a.cfg.ClientSecret,
		RedirectURL:  redirectURL,
		Endpoint:     provider.Endpoint(),
		Scopes:       scopes,
	}
}

func randomBase64URL(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func setNoStoreHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
}

func signWithKey(key []byte, v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

func verifyWithKey(key []byte, token string, dst any) error {
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return errors.New("auth: malformed cookie token")
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(parts[0]))
	expectedSig := mac.Sum(nil)
	actualSig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return errors.New("auth: invalid cookie signature encoding")
	}
	if !hmac.Equal(expectedSig, actualSig) {
		return errors.New("auth: invalid cookie signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return errors.New("auth: invalid cookie payload encoding")
	}
	return json.Unmarshal(raw, dst)
}

func filterSessionClaims(raw map[string]any, extraAllowed []string) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var extra map[string]bool
	if len(extraAllowed) > 0 {
		extra = make(map[string]bool, len(extraAllowed))
		for _, k := range extraAllowed {
			if trimmed := strings.TrimSpace(k); trimmed != "" {
				extra[trimmed] = true
			}
		}
	}
	filtered := make(map[string]any)
	for k, v := range raw {
		if defaultAllowedSessionClaims[k] || extra[k] {
			filtered[k] = v
		}
	}
	return filtered
}

func (a *Authenticator) createSession(sess UserSession) (string, error) {
	if strings.TrimSpace(sess.Sub) == "" {
		return "", errors.New("auth: empty session subject")
	}
	if sess.ExpiresAt <= 0 {
		return "", errors.New("auth: missing session expiry")
	}
	if sess.SID == "" {
		sid, err := randomBase64URL(24)
		if err != nil {
			return "", fmt.Errorf("auth: generate session id: %w", err)
		}
		sess.SID = sid
	}
	now := time.Now().Unix()
	maxCap := a.maxSessions
	if maxCap <= 0 {
		maxCap = defaultMaxSessions
	}
	a.sessMu.Lock()
	if a.sessions == nil {
		a.sessions = make(map[string]UserSession)
	}
	if len(a.sessions) >= maxCap {
		for k, v := range a.sessions {
			if v.ExpiresAt <= now {
				delete(a.sessions, k)
			}
		}
	}
	if len(a.sessions) >= maxCap {
		var oldestKey string
		var oldestExp int64
		for k, v := range a.sessions {
			if oldestKey == "" || v.ExpiresAt < oldestExp {
				oldestKey = k
				oldestExp = v.ExpiresAt
			}
		}
		if oldestKey != "" {
			delete(a.sessions, oldestKey)
		}
	}
	a.sessions[sess.SID] = sess
	a.sessMu.Unlock()

	return signWithKey(a.sessionKey, signedSessionCookie{
		Typ:       cookieTypeSession,
		SID:       sess.SID,
		Sub:       sess.Sub,
		ExpiresAt: sess.ExpiresAt,
	})
}

// RevokeSession removes a server-side session by SID so replayed cookies are immediately rejected.
func (a *Authenticator) RevokeSession(sid string) {
	if a == nil || sid == "" {
		return
	}
	a.sessMu.Lock()
	delete(a.sessions, sid)
	a.sessMu.Unlock()
}

func (a *Authenticator) verifySession(token string) (*UserSession, error) {
	var env signedSessionCookie
	if err := verifyWithKey(a.sessionKey, token, &env); err != nil {
		return nil, err
	}
	if env.Typ != cookieTypeSession {
		return nil, errors.New("auth: invalid session cookie type")
	}
	if strings.TrimSpace(env.SID) == "" {
		return nil, errors.New("auth: missing session id")
	}
	if strings.TrimSpace(env.Sub) == "" {
		return nil, errors.New("auth: empty session subject")
	}
	now := time.Now().Unix()
	if env.ExpiresAt <= now {
		return nil, errors.New("auth: session expired")
	}
	a.sessMu.RLock()
	stored, ok := a.sessions[env.SID]
	a.sessMu.RUnlock()
	if !ok || stored.Sub != env.Sub {
		return nil, errors.New("auth: session revoked or unknown")
	}
	if stored.ExpiresAt <= now {
		a.RevokeSession(env.SID)
		return nil, errors.New("auth: session expired")
	}
	sess := stored
	return &sess, nil
}

func (a *Authenticator) signTx(tx txState) (string, error) {
	tx.Typ = cookieTypeOIDCTx
	if tx.State == "" || tx.Nonce == "" || tx.CodeVerifier == "" {
		return "", errors.New("auth: incomplete OIDC transaction state")
	}
	if tx.ExpiresAt <= 0 {
		return "", errors.New("auth: missing OIDC transaction expiry")
	}
	return signWithKey(a.txKey, tx)
}

func (a *Authenticator) verifyTx(token string) (*txState, error) {
	var tx txState
	if err := verifyWithKey(a.txKey, token, &tx); err != nil {
		return nil, err
	}
	if tx.Typ != cookieTypeOIDCTx {
		return nil, errors.New("auth: invalid OIDC transaction cookie type")
	}
	if tx.State == "" || tx.Nonce == "" || tx.CodeVerifier == "" {
		return nil, errors.New("auth: incomplete OIDC transaction state")
	}
	if tx.ExpiresAt <= time.Now().Unix() {
		return nil, errors.New("auth: expired OIDC transaction")
	}
	return &tx, nil
}

// VerifyIDToken validates a raw OIDC ID token using coreos/go-oidc/v3 and checks the nonce.
func (a *Authenticator) VerifyIDToken(ctx context.Context, rawJWT, expectedNonce string) (*UserSession, error) {
	_, verifier, err := a.initProvider(ctx)
	if err != nil {
		return nil, err
	}

	oidcCtx := oidc.ClientContext(ctx, a.client)
	idToken, err := verifier.Verify(oidcCtx, rawJWT)
	if err != nil {
		return nil, fmt.Errorf("auth: verify id_token: %w", err)
	}
	if strings.TrimSpace(idToken.Subject) == "" {
		return nil, errors.New("auth: missing subject claim")
	}
	if expectedNonce != "" && subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(expectedNonce)) != 1 {
		return nil, errors.New("auth: nonce mismatch")
	}

	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		return nil, fmt.Errorf("auth: decode id_token claims: %w", err)
	}

	name, _ := claims["name"].(string)
	email, _ := claims["email"].(string)
	if email == "" {
		// Entra ID v2.0 tokens commonly emit preferred_username or upn instead of email
		if pref, ok := claims["preferred_username"].(string); ok && strings.Contains(pref, "@") {
			email = pref
		} else if upn, ok := claims["upn"].(string); ok && strings.Contains(upn, "@") {
			email = upn
		}
	}
	if name == "" {
		name, _ = claims["preferred_username"].(string)
	}

	return &UserSession{
		Sub:       idToken.Subject,
		Name:      name,
		Email:     email,
		Claims:    filterSessionClaims(claims, a.cfg.AllowedClaims),
		ExpiresAt: idToken.Expiry.Unix(),
	}, nil
}

func splitListConfig(raw string) []string {
	return strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
}

func (a *Authenticator) expectedMCPAudiences(r *http.Request) []string {
	if configured := splitListConfig(a.cfg.MCPAudience); len(configured) > 0 {
		return configured
	}
	if origin := a.canonicalOrigin(r); origin != "" {
		return []string{origin + "/api/mcp"}
	}
	return nil
}

func hasRequiredScopes(claims map[string]any, required []string) bool {
	if len(required) == 0 {
		return true
	}
	present := make(map[string]bool)
	addFrom := func(v any) {
		switch s := v.(type) {
		case string:
			for _, tok := range strings.Fields(s) {
				present[tok] = true
			}
		case []string:
			for _, tok := range s {
				if trimmed := strings.TrimSpace(tok); trimmed != "" {
					present[trimmed] = true
				}
			}
		case []any:
			for _, item := range s {
				if tok, ok := item.(string); ok {
					if trimmed := strings.TrimSpace(tok); trimmed != "" {
						present[trimmed] = true
					}
				}
			}
		}
	}
	if claims != nil {
		addFrom(claims["scope"])
		addFrom(claims["scp"])
	}
	for _, req := range required {
		if !present[req] {
			return false
		}
	}
	return true
}

// VerifyBearerToken validates a raw OAuth 2.0 Bearer access token for MCP without request context.
func (a *Authenticator) VerifyBearerToken(ctx context.Context, rawJWT string) (*UserSession, error) {
	return a.VerifyBearerTokenForRequest(ctx, nil, rawJWT)
}

// VerifyBearerTokenForRequest validates a raw OAuth 2.0 Bearer access token for /api/mcp.
// Browser OIDC ID tokens (carrying nonce or targeting only ClientID) are rejected unless
// OIDC_MCP_AUDIENCE explicitly permits that audience.
func (a *Authenticator) VerifyBearerTokenForRequest(ctx context.Context, r *http.Request, rawJWT string) (*UserSession, error) {
	if _, _, err := a.initProvider(ctx); err != nil {
		return nil, err
	}
	expectedAuds := a.expectedMCPAudiences(r)
	if len(expectedAuds) == 0 {
		return nil, errors.New("auth: MCP bearer audience is not configured")
	}

	a.mu.Lock()
	verifier := a.mcpVerifier
	a.mu.Unlock()

	oidcCtx := oidc.ClientContext(ctx, a.client)
	token, err := verifier.Verify(oidcCtx, rawJWT)
	if err != nil {
		return nil, fmt.Errorf("auth: verify bearer token: %w", err)
	}
	if strings.TrimSpace(token.Subject) == "" {
		return nil, errors.New("auth: missing subject claim")
	}
	if token.Nonce != "" {
		return nil, errors.New("auth: ID tokens are not accepted as Bearer access tokens")
	}

	audMatched := false
	for _, tokAud := range token.Audience {
		for _, wantAud := range expectedAuds {
			if tokAud == wantAud {
				audMatched = true
				break
			}
		}
		if audMatched {
			break
		}
	}
	if !audMatched {
		return nil, errors.New("auth: bearer token audience mismatch")
	}

	var claims map[string]any
	if err := token.Claims(&claims); err != nil {
		return nil, fmt.Errorf("auth: decode bearer token claims: %w", err)
	}
	if reqScopes := splitListConfig(a.cfg.MCPRequiredScope); len(reqScopes) > 0 {
		if !hasRequiredScopes(claims, reqScopes) {
			return nil, errors.New("auth: bearer token missing required scope")
		}
	}

	name, _ := claims["name"].(string)
	email, _ := claims["email"].(string)
	if email == "" {
		if pref, ok := claims["preferred_username"].(string); ok && strings.Contains(pref, "@") {
			email = pref
		} else if upn, ok := claims["upn"].(string); ok && strings.Contains(upn, "@") {
			email = upn
		}
	}
	if name == "" {
		name, _ = claims["preferred_username"].(string)
	}

	return &UserSession{
		Sub:       token.Subject,
		Name:      name,
		Email:     email,
		Claims:    filterSessionClaims(claims, a.cfg.AllowedClaims),
		ExpiresAt: token.Expiry.Unix(),
	}, nil
}

func isSafeHostValue(host string) bool {
	if host == "" || len(host) > 255 {
		return false
	}
	if strings.ContainsAny(host, "\"'\\/@ \t\r\n") {
		return false
	}
	parsed, err := url.Parse("https://" + host)
	return err == nil && parsed.Host == host && parsed.User == nil
}

func sanitizeOriginURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || !isSafeHostValue(parsed.Host) {
		return ""
	}
	return scheme + "://" + parsed.Host
}

func (a *Authenticator) canonicalOrigin(r *http.Request) string {
	if a != nil {
		if origin := sanitizeOriginURL(a.cfg.PublicOrigin); origin != "" {
			return origin
		}
		if origin := sanitizeOriginURL(a.cfg.RedirectURL); origin != "" {
			return origin
		}
	}
	if r == nil {
		return ""
	}
	host := strings.TrimSpace(r.Host)
	if !isSafeHostValue(host) {
		return ""
	}
	scheme := "http"
	if a.isSecureRequest(r) {
		scheme = "https"
	}
	return scheme + "://" + host
}

// HandleProtectedResourceMetadata serves RFC 9728 OAuth 2.0 Protected Resource Metadata
// at /.well-known/oauth-protected-resource so MCP clients automatically discover OIDC login.
func (a *Authenticator) HandleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	origin := a.canonicalOrigin(r)
	resource := "/api/mcp"
	if origin != "" {
		resource = origin + "/api/mcp"
	}
	if auds := splitListConfig(a.cfg.MCPAudience); len(auds) == 1 {
		lower := strings.ToLower(auds[0])
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			resource = auds[0]
		}
	}
	scopes := splitListConfig(a.cfg.MCPScopes)
	if len(scopes) == 0 {
		scopes = splitListConfig(a.cfg.MCPRequiredScope)
	}
	if len(scopes) == 0 {
		scopes = strings.Fields(a.cfg.Scopes)
	}
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email"}
	}
	var authServers []string
	if strings.TrimSpace(a.cfg.Issuer) != "" {
		authServers = []string{strings.TrimSpace(a.cfg.Issuer)}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"resource":                 resource,
		"authorization_servers":    authServers,
		"scopes_supported":         scopes,
		"bearer_methods_supported": []string{"header"},
	})
}

type mcpSessionContextKey struct{}

// RequireMCPAuth enforces OIDC Bearer token (or session cookie) authentication for /api/mcp.
// Unauthenticated requests receive HTTP 401 with an RFC 9728 WWW-Authenticate header so
// MCP clients automatically prompt the user to sign in via OIDC.
func (a *Authenticator) RequireMCPAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess, ok := a.CurrentMCPSession(r)
		if !ok || sess == nil {
			metaURL := "/.well-known/oauth-protected-resource"
			if origin := a.canonicalOrigin(r); origin != "" {
				metaURL = origin + "/.well-known/oauth-protected-resource"
			}
			safeMetaURL := strings.NewReplacer("\"", "", "\r", "", "\n", "").Replace(metaURL)
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm="cms-mcp", resource_metadata="%s"`, safeMetaURL))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":             "authentication required",
				"resource_metadata": metaURL,
				"login_url":         "/auth/login",
			})
			return
		}
		ctx := context.WithValue(r.Context(), mcpSessionContextKey{}, sess)
		next(w, r.WithContext(ctx))
	}
}

// HasSessionCookie reports whether r carries a CMS session cookie (either __Host- or plain).
func HasSessionCookie(r *http.Request) bool {
	if r == nil {
		return false
	}
	if _, err := r.Cookie(hostSessionCookieName); err == nil {
		return true
	}
	if _, err := r.Cookie(sessionCookieName); err == nil {
		return true
	}
	return false
}

func (a *Authenticator) sessionCookieNameForRequest(r *http.Request) string {
	if a.isSecureRequest(r) {
		return hostSessionCookieName
	}
	return sessionCookieName
}

func (a *Authenticator) previewSessionCookieNameForRequest(r *http.Request) string {
	if a.isSecureRequest(r) {
		return hostPreviewSessionCookieName
	}
	return previewSessionCookieName
}

// IsHTTPSConfigured reports whether RedirectURL or PublicOrigin is configured with https://.
func (a *Authenticator) IsHTTPSConfigured() bool {
	if a == nil {
		return false
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.cfg.RedirectURL)), "https://") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.cfg.PublicOrigin)), "https://")
}

func hashTokenKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// IssuePreviewHandoff mints a short-lived, single-use handoff code that the Draft preview host
// can exchange for a preview-only session cookie without sharing the Admin session cookie or claims.
func (a *Authenticator) IssuePreviewHandoff(sess UserSession, returnTo string) (string, error) {
	if a == nil {
		return "", errors.New("auth: nil authenticator")
	}
	if strings.TrimSpace(sess.Sub) == "" {
		return "", errors.New("auth: empty session subject")
	}
	now := time.Now().Unix()
	userExp := sess.ExpiresAt
	if userExp <= 0 {
		userExp = time.Now().Add(time.Hour).Unix()
	}
	if userExp <= now {
		return "", errors.New("auth: session expired")
	}
	code, err := randomBase64URL(32)
	if err != nil {
		return "", fmt.Errorf("auth: generate preview handoff code: %w", err)
	}
	key := hashTokenKey(code)
	maxCap := a.maxTxStates
	if maxCap <= 0 {
		maxCap = defaultMaxTxStates
	}
	a.handoffMu.Lock()
	defer a.handoffMu.Unlock()
	if a.handoffCodes == nil {
		a.handoffCodes = make(map[string]previewHandoffEntry)
	}
	if len(a.handoffCodes) >= maxCap {
		for k, entry := range a.handoffCodes {
			if entry.ExpiresAt <= now {
				delete(a.handoffCodes, k)
			}
		}
		if len(a.handoffCodes) >= maxCap {
			return "", errors.New("auth: preview handoff store full")
		}
	}
	a.handoffCodes[key] = previewHandoffEntry{
		User: UserSession{
			Sub:       sess.Sub,
			Name:      sess.Name,
			Email:     sess.Email,
			ExpiresAt: userExp,
		},
		ReturnTo:  SanitizePreviewReturnTo(returnTo),
		ExpiresAt: time.Now().Add(previewHandoffTTL).Unix(),
	}
	return code, nil
}

func (a *Authenticator) createPreviewSession(sess UserSession) (string, error) {
	if strings.TrimSpace(sess.Sub) == "" {
		return "", errors.New("auth: empty preview session subject")
	}
	if sess.ExpiresAt <= 0 {
		return "", errors.New("auth: missing preview session expiry")
	}
	sid, err := randomBase64URL(24)
	if err != nil {
		return "", fmt.Errorf("auth: generate preview session id: %w", err)
	}
	sess.SID = sid
	sess.Claims = nil

	now := time.Now().Unix()
	maxCap := a.maxSessions
	if maxCap <= 0 {
		maxCap = defaultMaxSessions
	}
	a.previewSessMu.Lock()
	if a.previewSessions == nil {
		a.previewSessions = make(map[string]UserSession)
	}
	if len(a.previewSessions) >= maxCap {
		for k, v := range a.previewSessions {
			if v.ExpiresAt <= now {
				delete(a.previewSessions, k)
			}
		}
	}
	if len(a.previewSessions) >= maxCap {
		var oldestKey string
		var oldestExp int64
		for k, v := range a.previewSessions {
			if oldestKey == "" || v.ExpiresAt < oldestExp {
				oldestKey = k
				oldestExp = v.ExpiresAt
			}
		}
		if oldestKey != "" {
			delete(a.previewSessions, oldestKey)
		}
	}
	a.previewSessions[sid] = sess
	a.previewSessMu.Unlock()

	return signWithKey(a.previewSessionKey, signedSessionCookie{
		Typ:       cookieTypePreviewSession,
		SID:       sid,
		Sub:       sess.Sub,
		ExpiresAt: sess.ExpiresAt,
	})
}

// RedeemPreviewHandoff atomically consumes a single-use handoff code and creates a preview-only
// server-side session signed with the isolated previewSessionKey.
func (a *Authenticator) RedeemPreviewHandoff(code string) (token string, returnTo string, expiresAt int64, ok bool) {
	if a == nil || strings.TrimSpace(code) == "" {
		return "", "", 0, false
	}
	key := hashTokenKey(code)
	a.handoffMu.Lock()
	entry, exists := a.handoffCodes[key]
	if exists {
		delete(a.handoffCodes, key)
	}
	a.handoffMu.Unlock()
	if !exists {
		return "", "", 0, false
	}
	now := time.Now().Unix()
	if entry.ExpiresAt <= now || entry.User.ExpiresAt <= now {
		return "", "", 0, false
	}
	tok, err := a.createPreviewSession(entry.User)
	if err != nil {
		return "", "", 0, false
	}
	return tok, entry.ReturnTo, entry.User.ExpiresAt, true
}

// SetPreviewSessionCookie attaches the isolated preview-only session cookie to w.
func (a *Authenticator) SetPreviewSessionCookie(w http.ResponseWriter, r *http.Request, token string, expiresAt int64) {
	http.SetCookie(w, &http.Cookie{
		Name:     a.previewSessionCookieNameForRequest(r),
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.isSecureRequest(r),
		MaxAge:   int(max(60, expiresAt-time.Now().Unix())),
	})
}

func (a *Authenticator) revokePreviewSession(sid string) {
	if a == nil || sid == "" {
		return
	}
	a.previewSessMu.Lock()
	delete(a.previewSessions, sid)
	a.previewSessMu.Unlock()
}

// RevokePreviewSessionsBySub removes all preview sessions and pending handoff codes for sub.
func (a *Authenticator) RevokePreviewSessionsBySub(sub string) {
	if a == nil || strings.TrimSpace(sub) == "" {
		return
	}
	a.previewSessMu.Lock()
	for sid, sess := range a.previewSessions {
		if sess.Sub == sub {
			delete(a.previewSessions, sid)
		}
	}
	a.previewSessMu.Unlock()

	a.handoffMu.Lock()
	for k, entry := range a.handoffCodes {
		if entry.User.Sub == sub {
			delete(a.handoffCodes, k)
		}
	}
	a.handoffMu.Unlock()
}

func (a *Authenticator) verifyPreviewSession(token string) (*UserSession, error) {
	var env signedSessionCookie
	if err := verifyWithKey(a.previewSessionKey, token, &env); err != nil {
		return nil, err
	}
	if env.Typ != cookieTypePreviewSession {
		return nil, errors.New("auth: invalid preview session cookie type")
	}
	if strings.TrimSpace(env.SID) == "" {
		return nil, errors.New("auth: missing preview session id")
	}
	if strings.TrimSpace(env.Sub) == "" {
		return nil, errors.New("auth: empty preview session subject")
	}
	now := time.Now().Unix()
	if env.ExpiresAt <= now {
		return nil, errors.New("auth: preview session expired")
	}
	a.previewSessMu.RLock()
	stored, ok := a.previewSessions[env.SID]
	a.previewSessMu.RUnlock()
	if !ok || stored.Sub != env.Sub {
		return nil, errors.New("auth: preview session revoked or unknown")
	}
	if stored.ExpiresAt <= now {
		a.revokePreviewSession(env.SID)
		return nil, errors.New("auth: preview session expired")
	}
	sess := stored
	return &sess, nil
}

// CurrentPreviewSession extracts and verifies the isolated preview-only session cookie.
// Admin session cookies and Bearer tokens are strictly rejected.
func (a *Authenticator) CurrentPreviewSession(r *http.Request) (*UserSession, bool) {
	if !a.Enabled() {
		return a.localDevSession(), true
	}
	if _, isBearer := parseBearerHeader(r); isBearer {
		return nil, false
	}
	cookie, err := r.Cookie(a.previewSessionCookieNameForRequest(r))
	if err != nil {
		return nil, false
	}
	sess, err := a.verifyPreviewSession(cookie.Value)
	if err != nil {
		return nil, false
	}
	return sess, true
}

// SetTestPreviewSessionCookie is a helper for tests to attach a preview-only session cookie.
func (a *Authenticator) SetTestPreviewSessionCookie(req *http.Request, sess UserSession) error {
	if sess.ExpiresAt == 0 {
		sess.ExpiresAt = time.Now().Add(time.Hour).Unix()
	}
	tok, err := a.createPreviewSession(sess)
	if err != nil {
		return err
	}
	req.AddCookie(&http.Cookie{Name: a.previewSessionCookieNameForRequest(req), Value: tok})
	return nil
}

func (a *Authenticator) txCookieNameForRequest(r *http.Request) string {
	if a.isSecureRequest(r) {
		return hostTxCookieName
	}
	return txCookieName
}

func (a *Authenticator) claimTxState(state string, expiresAt int64) bool {
	if state == "" {
		return false
	}
	now := time.Now().Unix()
	sum := sha256.Sum256([]byte(state))
	key := base64.RawURLEncoding.EncodeToString(sum[:])

	maxCap := a.maxTxStates
	if maxCap <= 0 {
		maxCap = defaultMaxTxStates
	}
	a.usedTxMu.Lock()
	defer a.usedTxMu.Unlock()
	if a.usedTxStates == nil {
		a.usedTxStates = make(map[string]int64)
	}
	if exp, exists := a.usedTxStates[key]; exists && exp > now {
		return false
	}
	if len(a.usedTxStates) >= maxCap {
		for k, exp := range a.usedTxStates {
			if exp <= now {
				delete(a.usedTxStates, k)
			}
		}
		if len(a.usedTxStates) >= maxCap {
			return false
		}
	}
	if expiresAt <= now {
		expiresAt = now + 600
	}
	a.usedTxStates[key] = expiresAt
	return true
}

func (a *Authenticator) isSecureRequest(r *http.Request) bool {
	var trusted []*net.IPNet
	if a != nil {
		trusted = a.trustedProxies
	}
	if proxyip.IsHTTPS(r, trusted) {
		return true
	}
	if a == nil {
		return false
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.cfg.RedirectURL)), "https://") ||
		strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.cfg.PublicOrigin)), "https://")
}

// HandleLogin initiates the OIDC Authorization Code + PKCE redirect.
func (a *Authenticator) HandleLogin(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	returnTo := sanitizeReturnTo(r.URL.Query().Get("next"))
	if !a.Enabled() {
		http.Redirect(w, r, returnTo, http.StatusFound)
		return
	}
	provider, _, err := a.initProvider(r.Context())
	if err != nil {
		log.Printf("auth: OIDC login provider init failed: %v", err)
		http.Error(w, "authentication provider unavailable", http.StatusBadGateway)
		return
	}

	state, err := randomBase64URL(24)
	if err != nil {
		log.Printf("auth: OIDC state generation failed: %v", err)
		http.Error(w, "internal authentication error", http.StatusInternalServerError)
		return
	}
	nonce, err := randomBase64URL(24)
	if err != nil {
		log.Printf("auth: OIDC nonce generation failed: %v", err)
		http.Error(w, "internal authentication error", http.StatusInternalServerError)
		return
	}
	verifier := oauth2.GenerateVerifier()

	txToken, err := a.signTx(txState{
		State:        state,
		Nonce:        nonce,
		CodeVerifier: verifier,
		ReturnTo:     returnTo,
		ExpiresAt:    time.Now().Add(10 * time.Minute).Unix(),
	})
	if err != nil {
		log.Printf("auth: OIDC transaction signing failed: %v", err)
		http.Error(w, "internal authentication error", http.StatusInternalServerError)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     a.txCookieNameForRequest(r),
		Value:    txToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   a.isSecureRequest(r),
		MaxAge:   600,
	})

	oauthCfg := a.oauth2Config(provider, r)
	authURL := oauthCfg.AuthCodeURL(
		state,
		oidc.Nonce(nonce),
		oauth2.S256ChallengeOption(verifier),
	)
	http.Redirect(w, r, authURL, http.StatusFound)
}

// HandleCallback completes the OIDC code exchange, verifies the ID token, and sets the session cookie.
func (a *Authenticator) HandleCallback(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	if !a.Enabled() {
		http.Redirect(w, r, "/admin/", http.StatusFound)
		return
	}

	secureCookie := a.isSecureRequest(r)
	activeTxName := a.txCookieNameForRequest(r)
	clearTxCookie := func() {
		http.SetCookie(w, &http.Cookie{Name: activeTxName, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secureCookie, MaxAge: -1})
		if activeTxName != txCookieName {
			http.SetCookie(w, &http.Cookie{Name: txCookieName, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secureCookie, MaxAge: -1})
		}
	}

	cookie, err := r.Cookie(activeTxName)
	if err != nil {
		http.Error(w, "missing OIDC transaction cookie", http.StatusBadRequest)
		return
	}
	tx, err := a.verifyTx(cookie.Value)
	if err != nil {
		clearTxCookie()
		http.Error(w, "invalid or expired OIDC transaction", http.StatusBadRequest)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("state")), []byte(tx.State)) != 1 {
		clearTxCookie()
		http.Error(w, "OIDC state mismatch", http.StatusBadRequest)
		return
	}
	if !a.claimTxState(tx.State, tx.ExpiresAt) {
		clearTxCookie()
		http.Error(w, "OIDC transaction already used", http.StatusBadRequest)
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		clearTxCookie()
		http.Error(w, "missing authorization code", http.StatusBadRequest)
		return
	}

	provider, _, err := a.initProvider(r.Context())
	if err != nil {
		log.Printf("auth: OIDC callback provider init failed: %v", err)
		http.Error(w, "authentication provider unavailable", http.StatusBadGateway)
		return
	}

	oidcCtx := oidc.ClientContext(r.Context(), a.client)
	oauthCfg := a.oauth2Config(provider, r)
	oauthToken, err := oauthCfg.Exchange(oidcCtx, code, oauth2.VerifierOption(tx.CodeVerifier))
	if err != nil {
		clearTxCookie()
		log.Printf("auth: OIDC token exchange failed: %v", err)
		http.Error(w, "token exchange failed", http.StatusBadGateway)
		return
	}

	rawIDToken, ok := oauthToken.Extra("id_token").(string)
	if !ok || rawIDToken == "" {
		clearTxCookie()
		http.Error(w, "missing id_token in token response", http.StatusBadGateway)
		return
	}

	sess, err := a.VerifyIDToken(r.Context(), rawIDToken, tx.Nonce)
	if err != nil {
		clearTxCookie()
		log.Printf("auth: OIDC ID token verification failed: %v", err)
		http.Error(w, "ID token verification failed", http.StatusUnauthorized)
		return
	}

	sessToken, err := a.createSession(*sess)
	if err != nil {
		clearTxCookie()
		log.Printf("auth: OIDC session creation failed: %v", err)
		http.Error(w, "internal authentication error", http.StatusInternalServerError)
		return
	}

	clearTxCookie()
	http.SetCookie(w, &http.Cookie{
		Name:     a.sessionCookieNameForRequest(r),
		Value:    sessToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secureCookie,
		MaxAge:   int(max(60, sess.ExpiresAt-time.Now().Unix())),
	})

	http.Redirect(w, r, sanitizeReturnTo(tx.ReturnTo), http.StatusFound)
}

// HandleLogout revokes the server-side admin and preview sessions and clears both cookies.
func (a *Authenticator) HandleLogout(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	secureCookie := a.isSecureRequest(r)
	for _, name := range []string{hostSessionCookieName, sessionCookieName} {
		if cookie, err := r.Cookie(name); err == nil {
			var env signedSessionCookie
			if verifyWithKey(a.sessionKey, cookie.Value, &env) == nil && env.Typ == cookieTypeSession {
				if env.SID != "" {
					a.RevokeSession(env.SID)
				}
				if env.Sub != "" {
					a.RevokePreviewSessionsBySub(env.Sub)
				}
			}
		}
	}
	for _, name := range []string{hostPreviewSessionCookieName, previewSessionCookieName} {
		if cookie, err := r.Cookie(name); err == nil {
			var env signedSessionCookie
			if verifyWithKey(a.previewSessionKey, cookie.Value, &env) == nil && env.Typ == cookieTypePreviewSession {
				if env.SID != "" {
					a.revokePreviewSession(env.SID)
				}
				if env.Sub != "" {
					a.RevokePreviewSessionsBySub(env.Sub)
				}
			}
		}
	}
	if secureCookie {
		http.SetCookie(w, &http.Cookie{
			Name:     hostSessionCookieName,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   true,
			MaxAge:   -1,
		})
		http.SetCookie(w, &http.Cookie{
			Name:     hostPreviewSessionCookieName,
			Value:    "",
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
			Secure:   true,
			MaxAge:   -1,
		})
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secureCookie,
		MaxAge:   -1,
	})
	http.SetCookie(w, &http.Cookie{
		Name:     previewSessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secureCookie,
		MaxAge:   -1,
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

func parseBearerHeader(r *http.Request) (rawJWT string, isBearer bool) {
	if r == nil {
		return "", false
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.EqualFold(authz, "Bearer") {
		return "", true
	}
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return strings.TrimSpace(authz[7:]), true
	}
	return "", false
}

func (a *Authenticator) localDevSession() *UserSession {
	return &UserSession{
		Sub:   "local-dev",
		Name:  "Local Dev",
		Email: "dev@localhost",
		Claims: map[string]any{
			"roles": []string{"cms.admin", "cms.mcp"},
		},
	}
}

// CurrentMCPSession extracts and verifies either an OAuth 2.0 Bearer access token
// or a signed browser session cookie. Used exclusively by RequireMCPAuth (/api/mcp).
func (a *Authenticator) CurrentMCPSession(r *http.Request) (*UserSession, bool) {
	if !a.Enabled() {
		return a.localDevSession(), true
	}

	if rawJWT, isBearer := parseBearerHeader(r); isBearer {
		if rawJWT == "" {
			return nil, false
		}
		sess, err := a.VerifyBearerTokenForRequest(r.Context(), r, rawJWT)
		if err != nil || sess == nil {
			return nil, false
		}
		return sess, true
	}

	cookie, err := r.Cookie(a.sessionCookieNameForRequest(r))
	if err != nil {
		return nil, false
	}
	sess, err := a.verifySession(cookie.Value)
	if err != nil {
		return nil, false
	}
	return sess, true
}

// CurrentSession extracts and verifies the signed browser session cookie (or an
// MCP session already verified and stamped onto the request context by RequireMCPAuth).
// Authorization: Bearer tokens are strictly rejected outside RequireMCPAuth.
func (a *Authenticator) CurrentSession(r *http.Request) (*UserSession, bool) {
	if !a.Enabled() {
		return a.localDevSession(), true
	}

	if sess, ok := r.Context().Value(mcpSessionContextKey{}).(*UserSession); ok && sess != nil {
		return sess, true
	}

	if _, isBearer := parseBearerHeader(r); isBearer {
		return nil, false
	}

	cookie, err := r.Cookie(a.sessionCookieNameForRequest(r))
	if err != nil {
		return nil, false
	}
	sess, err := a.verifySession(cookie.Value)
	if err != nil {
		return nil, false
	}
	return sess, true
}

// HandleMe returns the current authentication status and user claims as JSON.
func (a *Authenticator) HandleMe(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	sess, ok := a.CurrentSession(r)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"enabled":       a.Enabled(),
		"authenticated": ok,
		"user":          sess,
		"login_url":     "/auth/login",
		"logout_url":    "/auth/logout",
	})
}

// RequireAuth wraps an HTTP handler to enforce OIDC authentication when enabled.
func (a *Authenticator) RequireAuth(isAPI bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := a.CurrentSession(r); !ok {
			if isAPI {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":     "authentication required",
					"login_url": "/auth/login",
				})
				return
			}
			loginURL := "/auth/login"
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				if target := sanitizeReturnTo(r.URL.RequestURI()); target != "/admin/" {
					loginURL = "/auth/login?next=" + url.QueryEscape(target)
				}
			}
			http.Redirect(w, r, loginURL, http.StatusFound)
			return
		}
		next(w, r)
	}
}

// SetTestSessionCookie is a helper for tests to register a server-side session and attach its compact cookie.
// For state-changing methods without Origin or Sec-Fetch-Site headers, it sets Sec-Fetch-Site: same-origin
// to match normal browser behavior (CSRF tests should construct cookies directly).
func (a *Authenticator) SetTestSessionCookie(req *http.Request, sess UserSession) error {
	if sess.ExpiresAt == 0 {
		sess.ExpiresAt = time.Now().Add(time.Hour).Unix()
	}
	tok, err := a.createSession(sess)
	if err != nil {
		return err
	}
	req.AddCookie(&http.Cookie{Name: a.sessionCookieNameForRequest(req), Value: tok})
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		if strings.TrimSpace(req.Header.Get("Sec-Fetch-Site")) == "" && strings.TrimSpace(req.Header.Get("Origin")) == "" {
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
	}
	return nil
}
