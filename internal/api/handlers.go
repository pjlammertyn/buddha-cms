package api

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"buddha-cms/internal/forms"
	altcha "github.com/altcha-org/altcha-lib-go"
	"golang.org/x/time/rate"
)

const (
	// DefaultChallengeTTL is the default validity duration for ALTCHA challenges.
	DefaultChallengeTTL = 5 * time.Minute
	// DefaultChallengeMaxNumber is the default proof-of-work upper bound.
	DefaultChallengeMaxNumber = 100000

	defaultMaxReplayEntries = 50000
	defaultMaxRateVisitors  = 10000
	defaultMaxRateClients   = 10000
)

var defaultTrustedProxies = parseTrustedCIDRs([]string{
	"127.0.0.0/8",
	"::1/128",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"fc00::/7",
})

func parseTrustedCIDRs(cidrs []string) []*net.IPNet {
	var out []*net.IPNet
	for _, entry := range cidrs {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.Contains(entry, "/") {
			ip := net.ParseIP(entry)
			if ip == nil {
				continue
			}
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		if _, network, err := net.ParseCIDR(entry); err == nil {
			out = append(out, network)
		}
	}
	return out
}

// DefaultTrustedProxies returns the default private and loopback CIDR ranges trusted for forwarding headers.
func DefaultTrustedProxies() []*net.IPNet {
	out := make([]*net.IPNet, len(defaultTrustedProxies))
	copy(out, defaultTrustedProxies)
	return out
}

// ParseTrustedProxies parses a comma-separated list of proxy CIDRs or IPs.
// When raw is empty, DefaultTrustedProxies() is returned; "none" trusts no proxies.
func ParseTrustedProxies(raw string) []*net.IPNet {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return DefaultTrustedProxies()
	}
	if strings.EqualFold(trimmed, "none") {
		return []*net.IPNet{}
	}
	parsed := parseTrustedCIDRs(strings.Split(trimmed, ","))
	if len(parsed) == 0 {
		return DefaultTrustedProxies()
	}
	return parsed
}

func isTrustedIP(ip net.IP, trusted []*net.IPNet) bool {
	if ip == nil {
		return false
	}
	for _, network := range trusted {
		if network != nil && network.Contains(ip) {
			return true
		}
	}
	return false
}

// ReplayStore tracks used ALTCHA payloads to prevent replay attacks.
type ReplayStore struct {
	mu         sync.Mutex
	used       map[[32]byte]time.Time
	maxEntries int
}

// NewReplayStore creates a ReplayStore and periodically evicts expired entries.
func NewReplayStore() *ReplayStore {
	s := &ReplayStore{
		used:       make(map[[32]byte]time.Time),
		maxEntries: defaultMaxReplayEntries,
	}
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			now := time.Now()
			s.mu.Lock()
			for hash, exp := range s.used {
				if !now.Before(exp) {
					delete(s.used, hash)
				}
			}
			s.mu.Unlock()
		}
	}()
	return s
}

// Claim returns false if payload was already claimed and has not yet expired,
// or if the store is full of active unexpired entries.
func (s *ReplayStore) Claim(payload string, ttl time.Duration) bool {
	if s == nil {
		return true
	}
	hash := sha256.Sum256([]byte(payload))
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	exp, exists := s.used[hash]
	if exists && now.Before(exp) {
		return false
	}
	if !exists && s.maxEntries > 0 && len(s.used) >= s.maxEntries {
		for k, e := range s.used {
			if !now.Before(e) {
				delete(s.used, k)
			}
		}
		if len(s.used) >= s.maxEntries {
			return false
		}
	}
	s.used[hash] = now.Add(ttl)
	return true
}

type visitor struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// IPRateLimiter enforces a per-IP token-bucket rate limit with idle eviction and bounded memory.
type IPRateLimiter struct {
	mu          sync.Mutex
	visitors    map[string]*visitor
	rate        rate.Limit
	burst       int
	maxVisitors int
}

// NewIPRateLimiter creates a per-IP token-bucket rate limiter.
func NewIPRateLimiter(r rate.Limit, burst int) *IPRateLimiter {
	rl := &IPRateLimiter{
		visitors:    make(map[string]*visitor),
		rate:        r,
		burst:       burst,
		maxVisitors: defaultMaxRateVisitors,
	}
	go func() {
		ticker := time.NewTicker(3 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			rl.mu.Lock()
			for ip, v := range rl.visitors {
				if time.Since(v.lastSeen) > 5*time.Minute {
					delete(rl.visitors, ip)
				}
			}
			rl.mu.Unlock()
		}
	}()
	return rl
}

// Allow reports whether ip is allowed to perform a request now.
func (rl *IPRateLimiter) Allow(ip string) bool {
	if rl == nil {
		return true
	}
	rl.mu.Lock()
	now := time.Now()
	v, exists := rl.visitors[ip]
	if !exists {
		if rl.maxVisitors > 0 && len(rl.visitors) >= rl.maxVisitors {
			for k, vis := range rl.visitors {
				if now.Sub(vis.lastSeen) > 3*time.Minute {
					delete(rl.visitors, k)
				}
			}
			if len(rl.visitors) >= rl.maxVisitors {
				var oldestIP string
				var oldestTime time.Time
				first := true
				for k, vis := range rl.visitors {
					if first || vis.lastSeen.Before(oldestTime) {
						oldestIP = k
						oldestTime = vis.lastSeen
						first = false
					}
				}
				if !first {
					delete(rl.visitors, oldestIP)
				}
			}
		}
		v = &visitor{limiter: rate.NewLimiter(rl.rate, rl.burst)}
		rl.visitors[ip] = v
	}
	v.lastSeen = now
	rl.mu.Unlock()
	return v.limiter.Allow()
}

// Middleware wraps an http.HandlerFunc with per-IP rate limiting using DefaultTrustedProxies.
func (rl *IPRateLimiter) Middleware(next http.HandlerFunc) http.HandlerFunc {
	return rl.MiddlewareWithTrusted(defaultTrustedProxies, next)
}

// MiddlewareWithTrusted wraps an http.HandlerFunc with per-IP rate limiting,
// honoring forwarded headers (excluding CF-Connecting-IP) only from peers in trusted.
func (rl *IPRateLimiter) MiddlewareWithTrusted(trusted []*net.IPNet, next http.HandlerFunc) http.HandlerFunc {
	return rl.MiddlewareWithOptions(trusted, false, next)
}

// MiddlewareWithOptions wraps an http.HandlerFunc with per-IP rate limiting,
// honoring forwarded headers only from peers in trusted and CF-Connecting-IP
// only when trustCF is true.
func (rl *IPRateLimiter) MiddlewareWithOptions(trusted []*net.IPNet, trustCF bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !rl.Allow(clientIPWithOptions(r, trusted, trustCF)) {
			writeJSON(w, http.StatusTooManyRequests, JSONResponse{
				OK:    false,
				Error: "Too many requests. Please wait a moment before trying again.",
			})
			return
		}
		next(w, r)
	}
}

// SecurityHeadersMiddleware attaches strict API security headers to all responses.
func SecurityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

type loggingResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int
	errBuf bytes.Buffer
}

func (lrw *loggingResponseWriter) WriteHeader(code int) {
	lrw.status = code
	lrw.ResponseWriter.WriteHeader(code)
}

func (lrw *loggingResponseWriter) Write(b []byte) (int, error) {
	if lrw.status == 0 {
		lrw.status = http.StatusOK
	}
	if lrw.status >= http.StatusBadRequest && lrw.errBuf.Len() < 512 {
		remaining := 512 - lrw.errBuf.Len()
		if len(b) < remaining {
			remaining = len(b)
		}
		_, _ = lrw.errBuf.Write(b[:remaining])
	}
	n, err := lrw.ResponseWriter.Write(b)
	lrw.bytes += n
	return n, err
}

func (lrw *loggingResponseWriter) Unwrap() http.ResponseWriter {
	return lrw.ResponseWriter
}

func extractLoggedError(body []byte) string {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return ""
	}
	var payload struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err == nil {
		if msg := strings.TrimSpace(payload.Error); msg != "" {
			return msg
		}
	}
	if len(trimmed) > 200 {
		return trimmed[:200]
	}
	return trimmed
}

// RequestLoggingMiddleware logs every API request, resolved client IP, proxy headers,
// status code, duration, and response error message (for status >= 400) without logging secrets or form values.
func RequestLoggingMiddleware(trusted []*net.IPNet, next http.Handler) http.Handler {
	return RequestLoggingMiddlewareWithOptions(trusted, false, next)
}

// RequestLoggingMiddlewareWithOptions behaves like RequestLoggingMiddleware and honors
// CF-Connecting-IP from trusted peers only when trustCF is true.
func RequestLoggingMiddlewareWithOptions(trusted []*net.IPNet, trustCF bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lrw := &loggingResponseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(lrw, r)

		clientIP := clientIPWithOptions(r, trusted, trustCF)
		remote := r.RemoteAddr
		xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
		xRealIP := strings.TrimSpace(r.Header.Get("X-Real-IP"))

		var msg strings.Builder
		fmt.Fprintf(&msg, "api: method=%s path=%q status=%d duration=%s bytes=%d client_ip=%q remote=%q",
			r.Method, r.URL.Path, lrw.status, time.Since(start).Round(time.Microsecond), lrw.bytes, clientIP, remote)
		if xff != "" {
			fmt.Fprintf(&msg, " xff=%q", xff)
		}
		if xRealIP != "" {
			fmt.Fprintf(&msg, " x_real_ip=%q", xRealIP)
		}
		if lrw.status >= http.StatusBadRequest {
			if errMsg := extractLoggedError(lrw.errBuf.Bytes()); errMsg != "" {
				fmt.Fprintf(&msg, " error=%q", errMsg)
			}
		}
		log.Print(msg.String())
	})
}

// CORSMiddleware enforces a strict single-origin CORS policy when allowedOrigin is configured.
func CORSMiddleware(allowedOrigin string, next http.Handler) http.Handler {
	allowedOrigin = strings.TrimRight(strings.TrimSpace(allowedOrigin), "/")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if allowedOrigin != "" && origin == allowedOrigin {
			w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RateLimiter implements a simple bounded-memory per-IP sliding window rate limiter.
type RateLimiter struct {
	mu         sync.Mutex
	window     time.Duration
	limit      int
	maxClients int
	clients    map[string][]time.Time
}

// NewRateLimiter creates a per-IP rate limiter allowing limit requests per window.
func NewRateLimiter(limit int, window time.Duration) *RateLimiter {
	return &RateLimiter{
		window:     window,
		limit:      limit,
		maxClients: defaultMaxRateClients,
		clients:    make(map[string][]time.Time),
	}
}

// Allow checks whether ip may perform a request at now.
func (rl *RateLimiter) Allow(ip string, now time.Time) bool {
	if rl == nil {
		return true
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()

	cutoff := now.Add(-rl.window)
	timestamps, exists := rl.clients[ip]
	if !exists && rl.maxClients > 0 && len(rl.clients) >= rl.maxClients {
		for k, list := range rl.clients {
			keptK := list[:0]
			for _, ts := range list {
				if ts.After(cutoff) {
					keptK = append(keptK, ts)
				}
			}
			if len(keptK) == 0 {
				delete(rl.clients, k)
			} else {
				rl.clients[k] = keptK
			}
		}
		if len(rl.clients) >= rl.maxClients {
			var oldestIP string
			var oldestTS time.Time
			first := true
			for k, list := range rl.clients {
				last := list[len(list)-1]
				if first || last.Before(oldestTS) {
					oldestIP = k
					oldestTS = last
					first = false
				}
			}
			if !first {
				delete(rl.clients, oldestIP)
			}
		}
	}

	kept := timestamps[:0]
	for _, ts := range timestamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= rl.limit {
		if len(kept) == 0 {
			delete(rl.clients, ip)
		} else {
			rl.clients[ip] = kept
		}
		return false
	}
	kept = append(kept, now)
	rl.clients[ip] = kept
	return true
}

// JSONResponse is the structured response returned by /api/* endpoints.
type JSONResponse struct {
	OK          bool   `json:"ok"`
	Message     string `json:"message,omitempty"`
	ReferenceID string `json:"reference_id,omitempty"`
	Error       string `json:"error,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func clientIP(r *http.Request) string {
	return clientIPWithTrusted(r, defaultTrustedProxies)
}

func clientIPWithTrusted(r *http.Request, trusted []*net.IPNet) string {
	return clientIPWithOptions(r, trusted, false)
}

func clientIPWithOptions(r *http.Request, trusted []*net.IPNet, trustCF bool) string {
	remoteHost := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(remoteHost); err == nil {
		remoteHost = strings.TrimSpace(h)
	}
	remoteIP := net.ParseIP(remoteHost)
	if remoteIP == nil || !isTrustedIP(remoteIP, trusted) {
		return remoteHost
	}

	// Only trust forwarding headers when the immediate TCP peer is a trusted proxy.
	// 1. Cloudflare (opt-in only: must restrict origin ingress to Cloudflare IPs)
	if trustCF {
		if raw := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); raw != "" {
			if ip := net.ParseIP(raw); ip != nil {
				return ip.String()
			}
		}
	}
	// 2. Nginx / Caddy / Traefik single-IP header
	if raw := strings.TrimSpace(r.Header.Get("X-Real-IP")); raw != "" {
		if ip := net.ParseIP(raw); ip != nil {
			return ip.String()
		}
	}
	// 3. X-Forwarded-For: walk right-to-left and pick the rightmost valid non-trusted IP.
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		var leftmostValid net.IP
		for i := len(parts) - 1; i >= 0; i-- {
			candidate := strings.TrimSpace(parts[i])
			ip := net.ParseIP(candidate)
			if ip == nil {
				continue
			}
			leftmostValid = ip
			if !isTrustedIP(ip, trusted) {
				return ip.String()
			}
		}
		if leftmostValid != nil {
			return leftmostValid.String()
		}
	}
	return remoteHost
}

func newRefID(prefix string) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s-%s-%s", prefix, time.Now().UTC().Format("20060102"), strings.ToUpper(hex.EncodeToString(b)))
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || mediaType != "application/json" {
			writeJSON(w, http.StatusUnsupportedMediaType, JSONResponse{
				OK:    false,
				Error: "Content-Type must be application/json.",
			})
			return false
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()

	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, JSONResponse{
				OK:    false,
				Error: "Request payload too large.",
			})
			return false
		}
		writeJSON(w, http.StatusBadRequest, JSONResponse{
			OK:    false,
			Error: "Invalid JSON payload.",
		})
		return false
	}
	return true
}

// Config configures API routes, rate limiters, ALTCHA verification, and generic form persistence.
type Config struct {
	HMACSecret            string
	ChallengeTTL          time.Duration
	ChallengeMaxNumber    int64
	Limiter               *RateLimiter
	ContactLimiter        *IPRateLimiter
	ChallengeLimiter      *IPRateLimiter
	ReplayStore           *ReplayStore
	TrustedProxies        []*net.IPNet
	TrustCFConnectingIP   bool
	FormsDir              string
	FormStorage           forms.Storage
	FormsCacheTTL         time.Duration
	StaticForms           map[string]*forms.Form
	FormStore             *SubmissionStore
	FormResultsAllowedIPs []*net.IPNet
	FormResultsSecret     string
	FormResultsLimiter    *IPRateLimiter
}

// RegisterRoutes mounts the stateless production API routes on mux using defaults and ALTCHA_HMAC_SECRET.
func RegisterRoutes(mux *http.ServeMux, limiter *RateLimiter) {
	RegisterRoutesWithConfig(mux, Config{
		HMACSecret: strings.TrimSpace(os.Getenv("ALTCHA_HMAC_SECRET")),
		Limiter:    limiter,
	})
}

// RegisterRoutesWithConfig mounts the stateless production API routes on mux with explicit configuration.
func RegisterRoutesWithConfig(mux *http.ServeMux, cfg Config) {
	contactLimiter := cfg.ContactLimiter
	if contactLimiter == nil {
		contactLimiter = NewIPRateLimiter(rate.Every(20*time.Second), 3)
	}
	challengeLimiter := cfg.ChallengeLimiter
	if challengeLimiter == nil {
		challengeLimiter = NewIPRateLimiter(rate.Every(5*time.Second), 10)
	}
	replays := cfg.ReplayStore
	if replays == nil {
		replays = NewReplayStore()
	}
	challengeTTL := cfg.ChallengeTTL
	if challengeTTL <= 0 {
		challengeTTL = DefaultChallengeTTL
	}
	challengeMaxNumber := cfg.ChallengeMaxNumber
	if challengeMaxNumber <= 0 {
		challengeMaxNumber = DefaultChallengeMaxNumber
	}
	trusted := cfg.TrustedProxies
	if trusted == nil {
		trusted = defaultTrustedProxies
	}

	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	mux.HandleFunc("GET /api/challenge", challengeLimiter.MiddlewareWithOptions(trusted, cfg.TrustCFConnectingIP, func(w http.ResponseWriter, r *http.Request) {
		if cfg.HMACSecret == "" {
			writeJSON(w, http.StatusInternalServerError, JSONResponse{OK: false, Error: "Captcha is not configured."})
			return
		}
		expires := time.Now().Add(challengeTTL)
		challenge, err := altcha.CreateChallenge(altcha.ChallengeOptions{
			HMACKey:   cfg.HMACSecret,
			MaxNumber: challengeMaxNumber,
			Expires:   &expires,
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, JSONResponse{OK: false, Error: "Failed to create challenge."})
			return
		}
		writeJSON(w, http.StatusOK, challenge)
	}))

	registerFormRoutes(mux, cfg, contactLimiter, replays, challengeTTL, trusted)
}
