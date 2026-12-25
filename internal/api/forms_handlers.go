package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	altcha "github.com/altcha-org/altcha-lib-go"
	"buddha-cms/internal/forms"
	"golang.org/x/time/rate"
)

// FormSubmissionRequest is the JSON payload for POST /api/forms/{id}.
type FormSubmissionRequest struct {
	Fields     map[string]any `json:"fields"`
	Website    string         `json:"website"` // Honeypot field: must remain empty
	Altcha     string         `json:"altcha"`
	SourcePage string         `json:"source_page"`
	Lang       string         `json:"lang"`
}

// ParseAllowedIPs parses a comma-separated list of allowed IP addresses or CIDRs.
// Fail-closed: returns nil when raw is empty or yields zero valid IP/CIDR entries.
func ParseAllowedIPs(raw string) []*net.IPNet {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	parsed := parseTrustedCIDRs(strings.Split(trimmed, ","))
	if len(parsed) == 0 {
		return nil
	}
	return parsed
}

// FormRegistry loads form definitions from disk (with lightweight mtime reload)
// or from a pluggable forms.Storage backend (git, s3, sftp with TTL caching),
// combined with optional static in-memory forms (used by tests).
type FormRegistry struct {
	dir         string
	storage     forms.Storage
	cacheTTL    time.Duration
	staticForms map[string]*forms.Form

	mu          sync.RWMutex
	refreshMu   sync.Mutex
	loaded      map[string]*forms.Form
	lastMtimeNS int64
	lastCount   int
	lastFetch   time.Time
	hasLoaded   bool
	lastIDsKey  string
}

const defaultRemoteFormsCacheTTL = 30 * time.Second
const remoteFormsMissThrottle = 5 * time.Second

// NewFormRegistry creates a FormRegistry reading formsDir and/or staticForms.
func NewFormRegistry(formsDir string, staticForms map[string]*forms.Form) *FormRegistry {
	reg := &FormRegistry{
		dir:         strings.TrimSpace(formsDir),
		staticForms: staticForms,
		loaded:      make(map[string]*forms.Form),
		lastMtimeNS: -2,
		lastCount:   -1,
	}
	reg.refreshIfNeeded(false)
	return reg
}

// NewFormRegistryWithStorage creates a FormRegistry backed by storage (local, git, s3, or sftp)
// and/or staticForms. For local storage it uses lightweight mtime reloading; for remote backends
// it caches loaded forms for cacheTTL (default 30s) and logs loaded form IDs on change.
func NewFormRegistryWithStorage(storage forms.Storage, staticForms map[string]*forms.Form, cacheTTL time.Duration) *FormRegistry {
	if ls, ok := storage.(*forms.LocalStorage); ok && ls != nil {
		dir := strings.TrimSpace(ls.Dir)
		if dir == "" {
			dir = "./site/forms"
		}
		return NewFormRegistry(dir, staticForms)
	}
	if cacheTTL <= 0 {
		cacheTTL = defaultRemoteFormsCacheTTL
	}
	reg := &FormRegistry{
		storage:     storage,
		cacheTTL:    cacheTTL,
		staticForms: staticForms,
		loaded:      make(map[string]*forms.Form),
		lastMtimeNS: -2,
		lastCount:   -1,
	}
	reg.refreshIfNeeded(false)
	return reg
}

func (r *FormRegistry) dirStamp() (int64, int) {
	if r.dir == "" {
		return 0, 0
	}
	var maxNS int64
	if info, err := os.Stat(r.dir); err == nil {
		maxNS = info.ModTime().UnixNano()
	} else {
		return -1, 0
	}
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return -1, 0
	}
	count := 0
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".yaml" && ext != ".yml" && ext != ".json" {
			continue
		}
		count++
		if info, err := entry.Info(); err == nil {
			if ns := info.ModTime().UnixNano(); ns > maxNS {
				maxNS = ns
			}
		}
	}
	return maxNS, count
}

func (r *FormRegistry) refreshIfNeeded(forceOnMiss bool) {
	if r.storage != nil {
		r.refreshRemote(forceOnMiss)
		return
	}
	if r.dir == "" {
		return
	}
	stamp, count := r.dirStamp()
	r.mu.RLock()
	upToDate := stamp == r.lastMtimeNS && count == r.lastCount && stamp >= 0
	r.mu.RUnlock()
	if upToDate {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	stamp, count = r.dirStamp()
	if stamp == r.lastMtimeNS && count == r.lastCount && stamp >= 0 {
		return
	}
	if stamp < 0 {
		if r.lastMtimeNS != -1 {
			log.Printf("api: forms dir %q not found or unreadable; 0 forms loaded", r.dir)
		}
		r.loaded = make(map[string]*forms.Form)
		r.lastMtimeNS = -1
		r.lastCount = 0
		return
	}
	loaded, err := forms.LoadDir(r.dir)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("api: load forms dir %q: %v", r.dir, err)
		}
		return
	}
	r.loaded = loaded
	r.lastMtimeNS = stamp
	r.lastCount = count
	ids := make([]string, 0, len(loaded))
	for id := range loaded {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	log.Printf("api: loaded %d form(s) from %q: %v", len(loaded), r.dir, ids)
}

func (r *FormRegistry) refreshRemote(forceOnMiss bool) {
	if r.storage == nil {
		return
	}
	now := time.Now()
	r.mu.RLock()
	loaded := r.hasLoaded
	age := now.Sub(r.lastFetch)
	r.mu.RUnlock()

	if loaded {
		if forceOnMiss {
			throttle := remoteFormsMissThrottle
			if r.cacheTTL < throttle {
				throttle = r.cacheTTL
			}
			if age < throttle {
				return
			}
		} else if age < r.cacheTTL {
			return
		}
	}

	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()

	// Re-check under refreshMu in case another goroutine just refreshed.
	now = time.Now()
	r.mu.RLock()
	loaded = r.hasLoaded
	age = now.Sub(r.lastFetch)
	r.mu.RUnlock()
	if loaded {
		if forceOnMiss {
			throttle := remoteFormsMissThrottle
			if r.cacheTTL < throttle {
				throttle = r.cacheTTL
			}
			if age < throttle {
				return
			}
		} else if age < r.cacheTTL {
			return
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	fetched, err := r.storage.LoadAll(ctx)
	if err != nil {
		log.Printf("api: load forms (%s): %v", r.storage.Mode(), err)
		r.mu.Lock()
		r.lastFetch = time.Now()
		r.mu.Unlock()
		return
	}
	if fetched == nil {
		fetched = make(map[string]*forms.Form)
	}

	ids := make([]string, 0, len(fetched))
	for id := range fetched {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	idsKey := strings.Join(ids, ",")

	r.mu.Lock()
	firstLoad := !r.hasLoaded
	changed := firstLoad || idsKey != r.lastIDsKey
	r.loaded = fetched
	r.lastFetch = time.Now()
	r.hasLoaded = true
	r.lastIDsKey = idsKey
	r.mu.Unlock()

	if changed {
		log.Printf("api: loaded %d form(s) via %s storage: %v", len(fetched), r.storage.Mode(), ids)
	}
}

// Get returns a form definition by ID.
func (r *FormRegistry) Get(id string) (*forms.Form, bool) {
	cleanID := strings.TrimSpace(id)
	if !forms.ValidFormID(cleanID) {
		return nil, false
	}
	if r.staticForms != nil {
		if f, ok := r.staticForms[cleanID]; ok && f != nil {
			return f, true
		}
	}
	r.refreshIfNeeded(false)
	r.mu.RLock()
	f, ok := r.loaded[cleanID]
	r.mu.RUnlock()
	if ok && f != nil {
		return f, true
	}
	if r.storage != nil {
		r.refreshIfNeeded(true)
		r.mu.RLock()
		f, ok = r.loaded[cleanID]
		r.mu.RUnlock()
		return f, ok && f != nil
	}
	return nil, false
}

func extractFormResultsSecret(r *http.Request) string {
	if s := strings.TrimSpace(r.Header.Get("X-Form-Results-Secret")); s != "" {
		return s
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

func constantTimeSecretMatch(provided, expected string) bool {
	if provided == "" || expected == "" {
		return false
	}
	pHash := sha256.Sum256([]byte(provided))
	eHash := sha256.Sum256([]byte(expected))
	return subtle.ConstantTimeCompare(pHash[:], eHash[:]) == 1
}

// requireFormResultsAccess enforces fail-closed IP allowlisting, shared-secret authentication,
// and rate limiting on Live form-results endpoints.
func requireFormResultsAccess(
	allowedIPs []*net.IPNet,
	secret string,
	trusted []*net.IPNet,
	trustCF bool,
	limiter *IPRateLimiter,
	next http.HandlerFunc,
) http.HandlerFunc {
	trimmedSecret := strings.TrimSpace(secret)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if trimmedSecret == "" || len(allowedIPs) == 0 {
			writeJSON(w, http.StatusForbidden, JSONResponse{
				OK:    false,
				Error: "Form results API is not enabled.",
			})
			return
		}

		ipStr := clientIPWithOptions(r, trusted, trustCF)
		ip := net.ParseIP(ipStr)
		if !isTrustedIP(ip, allowedIPs) {
			writeJSON(w, http.StatusForbidden, JSONResponse{
				OK:    false,
				Error: "Client IP is not allowed.",
			})
			return
		}

		provided := extractFormResultsSecret(r)
		if !constantTimeSecretMatch(provided, trimmedSecret) {
			writeJSON(w, http.StatusUnauthorized, JSONResponse{
				OK:    false,
				Error: "Invalid or missing form results secret.",
			})
			return
		}

		if limiter != nil && !limiter.Allow(ipStr) {
			writeJSON(w, http.StatusTooManyRequests, JSONResponse{
				OK:    false,
				Error: "Too many requests. Please wait a moment before trying again.",
			})
			return
		}

		next(w, r)
	}
}

func sanitizeSourcePage(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") {
		return ""
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return ""
	}
	if len(s) > 256 {
		s = s[:256]
	}
	return s
}

func sanitizeLang(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if len(s) > 16 {
		s = s[:16]
	}
	return s
}

func registerFormRoutes(
	mux *http.ServeMux,
	cfg Config,
	contactLimiter *IPRateLimiter,
	replays *ReplayStore,
	challengeTTL time.Duration,
	trusted []*net.IPNet,
) {
	var registry *FormRegistry
	if cfg.FormStorage != nil {
		registry = NewFormRegistryWithStorage(cfg.FormStorage, cfg.StaticForms, cfg.FormsCacheTTL)
	} else {
		registry = NewFormRegistry(cfg.FormsDir, cfg.StaticForms)
	}
	resultsLimiter := cfg.FormResultsLimiter
	if resultsLimiter == nil {
		resultsLimiter = NewIPRateLimiter(rate.Every(500*time.Millisecond), 30)
	}

	// Public schema endpoint for <cms-public-form>
	mux.HandleFunc("GET /api/forms/{id}", func(w http.ResponseWriter, r *http.Request) {
		formID := strings.TrimSpace(r.PathValue("id"))
		form, ok := registry.Get(formID)
		if !ok {
			writeJSON(w, http.StatusNotFound, JSONResponse{OK: false, Error: "Formulier niet gevonden."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"form": form,
		})
	})

	// Public form submission endpoint -> validates & writes to SQLite
	mux.HandleFunc("POST /api/forms/{id}", contactLimiter.MiddlewareWithOptions(trusted, cfg.TrustCFConnectingIP, func(w http.ResponseWriter, r *http.Request) {
		formID := strings.TrimSpace(r.PathValue("id"))
		form, ok := registry.Get(formID)
		if !ok {
			writeJSON(w, http.StatusNotFound, JSONResponse{OK: false, Error: "Formulier niet gevonden."})
			return
		}

		var req FormSubmissionRequest
		if !decodeStrictJSON(w, r, &req) {
			return
		}

		// 1. Honeypot check: pretend success without storing spam
		if strings.TrimSpace(req.Website) != "" {
			msg := form.SuccessMessage
			if msg == "" {
				msg = "Bedankt! Uw formulier werd ontvangen."
			}
			writeJSON(w, http.StatusOK, JSONResponse{OK: true, Message: msg})
			return
		}

		// 2. ALTCHA verification when required by form definition
		if form.CaptchaRequired() {
			if cfg.HMACSecret == "" {
				writeJSON(w, http.StatusInternalServerError, JSONResponse{OK: false, Error: "Captcha is not configured."})
				return
			}
			verified, err := altcha.VerifySolution(req.Altcha, cfg.HMACSecret, true)
			if err != nil || !verified {
				writeJSON(w, http.StatusForbidden, JSONResponse{OK: false, Error: "Invalid or expired captcha."})
				return
			}
			if !replays.Claim(req.Altcha, challengeTTL+time.Minute) {
				writeJSON(w, http.StatusForbidden, JSONResponse{OK: false, Error: "Captcha already used."})
				return
			}
		}

		// 3. Validate fields against form definition
		cleaned, err := forms.ValidateSubmission(form, req.Fields)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, JSONResponse{OK: false, Error: err.Error()})
			return
		}

		// 4. Persist to SQLite
		if cfg.FormStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, JSONResponse{OK: false, Error: "Formulieropslag is niet geconfigureerd."})
			return
		}

		ref := newRefID("FRM")
		ua := strings.TrimSpace(r.UserAgent())
		if len(ua) > 256 {
			ua = ua[:256]
		}
		_, err = cfg.FormStore.Insert(r.Context(), Submission{
			ReferenceID: ref,
			FormID:      form.ID,
			FormTitle:   form.Title,
			Data:        cleaned,
			SourcePage:  sanitizeSourcePage(req.SourcePage),
			Lang:        sanitizeLang(req.Lang),
			ClientIP:    clientIPWithOptions(r, trusted, cfg.TrustCFConnectingIP),
			UserAgent:   ua,
			CreatedAt:   time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			log.Printf("api: form %q insert failed: %v", form.ID, err)
			writeJSON(w, http.StatusInternalServerError, JSONResponse{OK: false, Error: "Kon inzending niet opslaan."})
			return
		}

		msg := form.SuccessMessage
		if msg == "" {
			msg = "Bedankt! Uw formulier werd ontvangen."
		}
		writeJSON(w, http.StatusOK, JSONResponse{
			OK:          true,
			ReferenceID: ref,
			Message:     msg,
		})
	}))

	// Protected Live form results read/delete endpoints (used by Draft Admin server-side)
	protect := func(h http.HandlerFunc) http.HandlerFunc {
		return requireFormResultsAccess(cfg.FormResultsAllowedIPs, cfg.FormResultsSecret, trusted, cfg.TrustCFConnectingIP, resultsLimiter, h)
	}

	mux.HandleFunc("GET /api/form-results/forms", protect(func(w http.ResponseWriter, r *http.Request) {
		if cfg.FormStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, JSONResponse{OK: false, Error: "Form store is not configured."})
			return
		}
		list, err := cfg.FormStore.ListForms(r.Context())
		if err != nil {
			log.Printf("api: form-results forms query failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, JSONResponse{OK: false, Error: "Failed to query forms."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"forms": list,
		})
	}))

	mux.HandleFunc("GET /api/form-results", protect(func(w http.ResponseWriter, r *http.Request) {
		if cfg.FormStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, JSONResponse{OK: false, Error: "Form store is not configured."})
			return
		}
		formID := strings.TrimSpace(r.URL.Query().Get("form_id"))
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		if offset < 0 {
			offset = 0
		}

		items, total, err := cfg.FormStore.List(r.Context(), formID, q, limit, offset)
		if err != nil {
			log.Printf("api: form-results list failed: %v", err)
			writeJSON(w, http.StatusInternalServerError, JSONResponse{OK: false, Error: "Failed to list form submissions."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"total":  total,
			"limit":  limit,
			"offset": offset,
			"items":  items,
		})
	}))

	mux.HandleFunc("GET /api/form-results/{id}", protect(func(w http.ResponseWriter, r *http.Request) {
		if cfg.FormStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, JSONResponse{OK: false, Error: "Form store is not configured."})
			return
		}
		id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, JSONResponse{OK: false, Error: "Invalid submission ID."})
			return
		}
		item, err := cfg.FormStore.Get(r.Context(), id)
		if err != nil {
			log.Printf("api: form-results get %d failed: %v", id, err)
			writeJSON(w, http.StatusInternalServerError, JSONResponse{OK: false, Error: "Failed to fetch submission."})
			return
		}
		if item == nil {
			writeJSON(w, http.StatusNotFound, JSONResponse{OK: false, Error: "Submission not found."})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"item": item,
		})
	}))

	mux.HandleFunc("DELETE /api/form-results/{id}", protect(func(w http.ResponseWriter, r *http.Request) {
		if cfg.FormStore == nil {
			writeJSON(w, http.StatusServiceUnavailable, JSONResponse{OK: false, Error: "Form store is not configured."})
			return
		}
		id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, JSONResponse{OK: false, Error: "Invalid submission ID."})
			return
		}
		deleted, err := cfg.FormStore.Delete(r.Context(), id)
		if err != nil {
			log.Printf("api: form-results delete %d failed: %v", id, err)
			writeJSON(w, http.StatusInternalServerError, JSONResponse{OK: false, Error: "Failed to delete submission."})
			return
		}
		if !deleted {
			writeJSON(w, http.StatusNotFound, JSONResponse{OK: false, Error: "Submission not found."})
			return
		}
		writeJSON(w, http.StatusOK, JSONResponse{OK: true})
	}))
}
