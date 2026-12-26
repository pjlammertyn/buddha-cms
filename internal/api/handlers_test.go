package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"buddha-cms/internal/forms"
	altcha "github.com/altcha-org/altcha-lib-go"
	"golang.org/x/time/rate"
)

func fetchAndSolveChallenge(t *testing.T, mux *http.ServeMux, remoteAddr string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/challenge", nil)
	req.RemoteAddr = remoteAddr
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/challenge, got %d: %s", rec.Code, rec.Body.String())
	}

	var ch altcha.Challenge
	if err := json.Unmarshal(rec.Body.Bytes(), &ch); err != nil {
		t.Fatalf("failed to decode challenge: %v", err)
	}
	sol, err := altcha.SolveChallenge(ch.Challenge, ch.Salt, altcha.Algorithm(ch.Algorithm), int(ch.MaxNumber), 0, nil)
	if err != nil || sol == nil {
		t.Fatalf("failed to solve challenge: %v", err)
	}

	payloadJSON, err := json.Marshal(altcha.Payload{
		Algorithm: ch.Algorithm,
		Challenge: ch.Challenge,
		Number:    int64(sol.Number),
		Salt:      ch.Salt,
		Signature: ch.Signature,
	})
	if err != nil {
		t.Fatalf("failed to marshal altcha payload: %v", err)
	}
	return base64.StdEncoding.EncodeToString(payloadJSON)
}

func TestHealthAndChallengeEndpoints(t *testing.T) {
	mux := http.NewServeMux()
	RegisterRoutesWithConfig(mux, Config{
		HMACSecret:         "test-secret-key",
		ChallengeMaxNumber: 1000,
		ChallengeLimiter:   NewIPRateLimiter(rate.Every(time.Second), 20),
		ReplayStore:        NewReplayStore(),
	})

	// Health check
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"ok"`) {
		t.Fatalf("expected 200 for health, got %d: %s", rec.Code, rec.Body.String())
	}

	// Challenge endpoint returns a valid solvable ALTCHA challenge
	_ = fetchAndSolveChallenge(t, mux, "192.0.2.1:1234")

	// Missing HMAC secret fails closed
	muxNoSecret := http.NewServeMux()
	RegisterRoutes(muxNoSecret, nil)
	req = httptest.NewRequest(http.MethodGet, "/api/challenge", nil)
	req.RemoteAddr = "192.0.2.2:1234"
	rec = httptest.NewRecorder()
	muxNoSecret.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when HMAC secret missing, got %d", rec.Code)
	}

	// Removed domain-specific routes return 404
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/contact"},
		{http.MethodGet, "/api/cost-estimates"},
		{http.MethodPost, "/api/feedback/incident"},
		{http.MethodPost, "/api/surveys/test"},
	} {
		req = httptest.NewRequest(tc.method, tc.path, nil)
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected removed route %s %s to be absent, got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestCORSMiddlewareAndClientIP(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := CORSMiddleware("https://example.com/", mux)

	// Allowed origin preflight
	req := httptest.NewRequest(http.MethodOptions, "/api/forms/contact", nil)
	req.Header.Set("Origin", "https://example.com")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
		t.Fatalf("expected Access-Control-Allow-Origin https://example.com, got %q", got)
	}

	// Disallowed origin does not receive ACAO header
	req = httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty Access-Control-Allow-Origin, got %q", got)
	}

	// clientIP priority: X-Real-IP > rightmost X-Forwarded-For > RemoteAddr
	// CF-Connecting-IP is ignored by default unless explicitly opted in.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
	if got := clientIP(r); got != "2.2.2.2" {
		t.Fatalf("expected rightmost XFF 2.2.2.2, got %q", got)
	}
	r.Header.Set("X-Real-IP", "3.3.3.3")
	if got := clientIP(r); got != "3.3.3.3" {
		t.Fatalf("expected X-Real-IP 3.3.3.3, got %q", got)
	}
	r.Header.Set("CF-Connecting-IP", "4.4.4.4")
	if got := clientIP(r); got != "3.3.3.3" {
		t.Fatalf("expected CF-Connecting-IP ignored by default (X-Real-IP 3.3.3.3), got %q", got)
	}
	if got := clientIPWithOptions(r, DefaultTrustedProxies(), true); got != "4.4.4.4" {
		t.Fatalf("expected CF-Connecting-IP 4.4.4.4 when opt-in enabled from trusted peer, got %q", got)
	}
	rPrivate := httptest.NewRequest(http.MethodGet, "/", nil)
	rPrivate.RemoteAddr = "10.0.0.2:4321"
	rPrivate.Header.Set("X-Real-IP", "203.0.113.99")
	if got := clientIP(rPrivate); got != "10.0.0.2" {
		t.Fatalf("expected RFC 1918 peer X-Real-IP ignored under loopback-only default, got %q", got)
	}
	rUntrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	rUntrusted.RemoteAddr = "198.51.100.42:4321"
	rUntrusted.Header.Set("CF-Connecting-IP", "4.4.4.4")
	if got := clientIPWithOptions(rUntrusted, DefaultTrustedProxies(), true); got != "198.51.100.42" {
		t.Fatalf("expected CF-Connecting-IP ignored from untrusted peer even when opt-in enabled, got %q", got)
	}
}

func TestTrustedProxyClientIPAndLimiterBounds(t *testing.T) {
	// Untrusted public peer attempting to spoof forwarding headers is ignored.
	req := httptest.NewRequest(http.MethodGet, "/api/challenge", nil)
	req.RemoteAddr = "198.51.100.42:4321"
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	req.Header.Set("X-Real-IP", "203.0.113.10")
	req.Header.Set("X-Forwarded-For", "203.0.113.11")
	if got := clientIP(req); got != "198.51.100.42" {
		t.Fatalf("expected untrusted peer headers ignored, got %q", got)
	}

	// Trusted proxy with spoofed left XFF entry + internal hop: must pick rightmost untrusted IP.
	explicitProxies := ParseTrustedProxies("127.0.0.0/8,10.0.0.0/8,192.168.0.0/16")
	req2 := httptest.NewRequest(http.MethodGet, "/api/challenge", nil)
	req2.RemoteAddr = "10.0.0.2:4321"
	req2.Header.Set("X-Forwarded-For", "203.0.113.1, 198.51.100.77, 192.168.1.10")
	if got := clientIPWithTrusted(req2, explicitProxies); got != "198.51.100.77" {
		t.Fatalf("expected rightmost untrusted XFF hop 198.51.100.77, got %q", got)
	}

	// Empty-proxy policy ("none") ignores headers even from loopback.
	noProxies := ParseTrustedProxies("none")
	req3 := httptest.NewRequest(http.MethodGet, "/api/challenge", nil)
	req3.RemoteAddr = "127.0.0.1:4321"
	req3.Header.Set("X-Forwarded-For", "203.0.113.55")
	if got := clientIPWithTrusted(req3, noProxies); got != "127.0.0.1" {
		t.Fatalf("expected 'none' trusted proxies to use direct IP 127.0.0.1, got %q", got)
	}

	// Custom CIDR list restricts header trust to the configured proxy subnet.
	customProxies := ParseTrustedProxies("198.51.100.0/24")
	req4 := httptest.NewRequest(http.MethodGet, "/api/challenge", nil)
	req4.RemoteAddr = "198.51.100.5:4321"
	req4.Header.Set("X-Real-IP", "203.0.113.88")
	if got := clientIPWithTrusted(req4, customProxies); got != "203.0.113.88" {
		t.Fatalf("expected configured CIDR proxy to honor valid X-Real-IP, got %q", got)
	}

	// Rotating spoofed CF-Connecting-IP behind a trusted proxy must NOT bypass rate limiting when opt-in is false.
	cfRL := NewIPRateLimiter(rate.Every(time.Minute), 2)
	cfHandler := cfRL.MiddlewareWithOptions(DefaultTrustedProxies(), false, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	for i := 0; i < 3; i++ {
		cfReq := httptest.NewRequest(http.MethodGet, "/api/challenge", nil)
		cfReq.RemoteAddr = "127.0.0.1:4321"
		cfReq.Header.Set("X-Forwarded-For", "198.51.100.77")
		cfReq.Header.Set("CF-Connecting-IP", fmt.Sprintf("203.0.113.%d", i+1))
		cfRec := httptest.NewRecorder()
		cfHandler.ServeHTTP(cfRec, cfReq)
		if i < 2 && cfRec.Code != http.StatusOK {
			t.Fatalf("expected request %d allowed, got %d", i+1, cfRec.Code)
		}
		if i == 2 && cfRec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 when rotating spoofed CF-Connecting-IP, got %d", cfRec.Code)
		}
	}

	// RateLimiter enforces maxClients memory bound.
	rl := NewRateLimiter(5, time.Minute)
	rl.maxClients = 3
	now := time.Now()
	for i := 0; i < 10; i++ {
		rl.Allow(fmt.Sprintf("198.51.100.%d", i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(rl.clients) > 3 {
		t.Fatalf("expected RateLimiter map bounded to 3, got %d", len(rl.clients))
	}

	// IPRateLimiter enforces maxVisitors memory bound.
	irl := NewIPRateLimiter(rate.Every(time.Second), 2)
	irl.maxVisitors = 4
	for i := 0; i < 12; i++ {
		irl.Allow(fmt.Sprintf("198.51.100.%d", i))
	}
	if len(irl.visitors) > 4 {
		t.Fatalf("expected IPRateLimiter map bounded to 4, got %d", len(irl.visitors))
	}

	// ReplayStore enforces maxEntries memory bound and fails closed when saturated.
	rs := &ReplayStore{used: make(map[[32]byte]time.Time), maxEntries: 2}
	if !rs.Claim("p1", time.Minute) || !rs.Claim("p2", time.Minute) {
		t.Fatal("expected initial ReplayStore claims to succeed")
	}
	if rs.Claim("p3", time.Minute) {
		t.Fatal("expected ReplayStore claim to fail closed once active entries reach maxEntries")
	}
	if len(rs.used) > 2 {
		t.Fatalf("expected ReplayStore entries bounded to 2, got %d", len(rs.used))
	}
}

func TestSecurityHeadersAndJSONContentType(t *testing.T) {
	mux := http.NewServeMux()
	RegisterRoutesWithConfig(mux, Config{
		StaticForms: map[string]*forms.Form{
			"contact": {
				ID:    "contact",
				Title: "Contact",
				Fields: []forms.Field{
					{Name: "message", Label: "Message", Type: "textarea", Required: true},
				},
			},
		},
	})
	h := SecurityHeadersMiddleware(mux)

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("X-Frame-Options") != "DENY" ||
		rec.Header().Get("Content-Security-Policy") != "default-src 'none'; frame-ancestors 'none'" {
		t.Fatalf("missing security headers: %+v", rec.Header())
	}

	// Non-JSON Content-Type on JSON POST endpoint rejected with 415
	postReq := httptest.NewRequest(http.MethodPost, "/api/forms/contact", strings.NewReader(`{"fields":{"message":"hello"}}`))
	postReq.Header.Set("Content-Type", "text/plain")
	postReq.RemoteAddr = "192.0.2.50:1234"
	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain Content-Type, got %d", postRec.Code)
	}
}

func TestDecodeStrictJSONRejectsTrailingData(t *testing.T) {
	type sample struct {
		Name string `json:"name"`
	}
	cases := []struct {
		name   string
		body   string
		wantOK bool
	}{
		{"single_object_with_whitespace", "{\"name\":\"Alice\"}   \n", true},
		{"two_objects", `{"name":"Alice"} {"name":"Bob"}`, false},
		{"trailing_garbage", `{"name":"Alice"} garbage`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/forms/contact", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			var dst sample
			ok := decodeStrictJSON(rec, req, &dst)
			if ok != tc.wantOK {
				t.Fatalf("decodeStrictJSON(%q) = %v, want %v (status=%d body=%s)", tc.body, ok, tc.wantOK, rec.Code, rec.Body.String())
			}
			if !tc.wantOK && rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400 for trailing data, got %d", rec.Code)
			}
		})
	}
}
