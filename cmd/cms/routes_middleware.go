package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/proxyip"
)

func (s *cmsServer) routes() http.Handler {
	if s.rend != nil {
		s.configureRenderer(s.rend)
	}
	mux := http.NewServeMux()

	// Dedicated CMS healthcheck (dynamic public site endpoints such as /api/health and /api/contact
	// belong exclusively to the separate cmd/api container, never cmd/cms).
	mux.HandleFunc("GET /api/cms/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "cms"})
	})

	// OIDC Authentication routes
	if s.auth != nil {
		mux.HandleFunc("GET /auth/login", s.auth.HandleLogin)
		mux.HandleFunc("GET /auth/callback", s.auth.HandleCallback)
		mux.HandleFunc("POST /auth/logout", s.auth.HandleLogout)
		mux.HandleFunc("GET /auth/logout", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		})
		mux.HandleFunc("GET /api/auth/me", s.auth.HandleMe)
		mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.auth.HandleProtectedResourceMetadata)
		mux.HandleFunc("POST /api/mcp", s.auth.RequireMCPAuth(s.requireSectionAPI("mcp", s.handleMCP)))
	} else {
		mux.HandleFunc("POST /api/mcp", s.handleMCP)
	}

	requireAPI := func(h http.HandlerFunc) http.HandlerFunc {
		if s.auth == nil {
			return h
		}
		return s.auth.RequireAuth(true, h)
	}
	requirePage := func(h http.HandlerFunc) http.HandlerFunc {
		if s.auth == nil {
			return h
		}
		return s.auth.RequireAuth(false, h)
	}
	requirePreviewAPI := func(h http.HandlerFunc) http.HandlerFunc {
		if s.auth == nil || !s.auth.Enabled() || s.draftPreviewPublic {
			return h
		}
		if s.isDualOrigin() {
			return func(w http.ResponseWriter, r *http.Request) {
				if hostMatches(r.Host, s.adminHost) {
					s.auth.RequireAuth(true, func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Cache-Control", "private, no-store")
						h(w, r)
					})(w, r)
					return
				}
				if _, ok := s.auth.CurrentPreviewSession(r); !ok {
					w.Header().Set("Cache-Control", "private, no-store")
					writeJSON(w, http.StatusUnauthorized, map[string]string{
						"error":     "authentication required",
						"login_url": s.adminOriginURL(r) + "/auth/preview-handoff",
					})
					return
				}
				w.Header().Set("Cache-Control", "private, no-store")
				h(w, r)
			}
		}
		return s.auth.RequireAuth(true, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			h(w, r)
		})
	}
	requirePreviewPage := func(h http.HandlerFunc) http.HandlerFunc {
		if s.auth == nil || !s.auth.Enabled() || s.draftPreviewPublic {
			return h
		}
		if s.isDualOrigin() {
			return func(w http.ResponseWriter, r *http.Request) {
				if _, ok := s.auth.CurrentPreviewSession(r); !ok {
					w.Header().Set("Cache-Control", "private, no-store")
					target := s.adminOriginURL(r) + "/auth/preview-handoff?return_to=" + url.QueryEscape(auth.SanitizePreviewReturnTo(r.URL.RequestURI()))
					http.Redirect(w, r, target, http.StatusFound)
					return
				}
				w.Header().Set("Cache-Control", "private, no-store")
				h(w, r)
			}
		}
		return s.auth.RequireAuth(false, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "private, no-store")
			h(w, r)
		})
	}

	// OIDC dual-origin preview handoff routes
	if s.auth != nil {
		mux.HandleFunc("GET /auth/preview-handoff", requirePage(s.handlePreviewHandoff))
		mux.HandleFunc("GET /auth/preview-callback", s.handlePreviewCallback)
	}
	// Owner-scoped ephemeral preview snapshots (used by /admin inline preview modal & new-tab preview)
	mux.HandleFunc("GET /_cms/preview/{token}", requirePreviewPage(s.handlePreviewSnapshot))

	requireRoleAPI := func(h http.HandlerFunc) http.HandlerFunc {
		return requireAPI(s.requireAssignedRoleAPI(h))
	}
	requireRolePage := func(h http.HandlerFunc) http.HandlerFunc {
		return requirePage(s.requireAssignedRolePage(h))
	}

	// CMS Schema & Entity APIs (protected by OIDC + assigned role + schema claims)
	mux.HandleFunc("GET /api/cms/schemas", requireRoleAPI(s.handleGetSchemas))
	mux.HandleFunc("GET /api/cms/entities/{type}/{slug}", requireRoleAPI(s.handleGetEntity))
	mux.HandleFunc("POST /api/cms/entities/{type}/{slug}/preview", requireRoleAPI(s.handlePreviewEntity))
	mux.HandleFunc("POST /api/cms/entities/{type}/{slug}", requireRoleAPI(s.handleSaveEntity))
	mux.HandleFunc("DELETE /api/cms/entities/{type}/{slug}", requireRoleAPI(s.handleDeleteEntity))

	// Responsive WebP Media Upload & Management API (read-only for role-bearing users; write requires claims)
	mux.HandleFunc("GET /api/media", requireRoleAPI(s.handleMediaList))
	mux.HandleFunc("GET /api/media/references", requireRoleAPI(s.handleMediaReferences))
	mux.HandleFunc("PATCH /api/media", requireAPI(s.requireSectionAPI("media", s.handleMediaUpdate)))
	mux.HandleFunc("POST /api/media/upload", requireAPI(s.requireSectionAPI("media", s.handleMediaUpload)))
	mux.HandleFunc("POST /api/media/replace", requireAPI(s.requireSectionAPI("media", s.handleMediaReplace)))
	mux.HandleFunc("DELETE /api/media", requireAPI(s.requireSectionAPI("media", s.handleMediaDelete)))

	// Schema, Public Template, Component & Site CSS Studio API (read-only for role-bearing users; write requires claims)
	mux.HandleFunc("GET /api/admin/schemas", requireRoleAPI(s.handleAdminListSchemas))
	mux.HandleFunc("POST /api/admin/schemas/{name}", requireAPI(s.requireSectionAPI("schemas", s.handleAdminSaveSchema)))
	mux.HandleFunc("GET /api/admin/templates", requireRoleAPI(s.handleAdminListTemplates))
	mux.HandleFunc("POST /api/admin/templates/validate", requireAPI(s.requireAnySectionAPI([]string{"templates", "widgets"}, s.handleAdminValidateTemplate)))
	mux.HandleFunc("POST /api/admin/templates/save", requireAPI(s.requireSectionAPI("templates", s.handleAdminSaveTemplate)))
	mux.HandleFunc("DELETE /api/admin/templates", requireAPI(s.requireSectionAPI("templates", s.handleAdminDeleteTemplate)))
	mux.HandleFunc("GET /api/admin/components", requireRoleAPI(s.handleAdminListComponents))
	mux.HandleFunc("POST /api/admin/components/create", requireAPI(s.requireAnySectionAPI([]string{"templates", "widgets"}, s.handleAdminCreateComponent)))
	mux.HandleFunc("POST /api/admin/components/save", requireAPI(s.requireAnySectionAPI([]string{"templates", "widgets"}, s.handleAdminSaveComponentFile)))
	mux.HandleFunc("DELETE /api/admin/components/{name}", requireAPI(s.requireAnySectionAPI([]string{"templates", "widgets"}, s.handleAdminDeleteComponent)))
	mux.HandleFunc("GET /api/admin/css", requireRoleAPI(s.handleAdminListCSS))
	mux.HandleFunc("POST /api/admin/css/save", requireAPI(s.requireSectionAPI("css", s.handleAdminSaveCSS)))

	// Git File Version History, Diff & Restore API (when backed by a Git provider)
	mux.HandleFunc("GET /api/admin/history", requireRoleAPI(s.handleAdminFileHistory))
	mux.HandleFunc("GET /api/admin/history/version", requireRoleAPI(s.handleAdminFileVersion))
	mux.HandleFunc("GET /api/admin/history/diff", requireRoleAPI(s.handleAdminFileDiff))
	mux.HandleFunc("POST /api/admin/history/restore", requireRoleAPI(s.handleAdminFileRestore))

	// Review & Promotion API (Draft -> Live)
	mux.HandleFunc("GET /api/review/diff", requireRoleAPI(s.handleReviewDiff))
	mux.HandleFunc("POST /api/review/publish", requireAPI(s.requireSectionAPI("publish", s.handleReviewPublish)))
	mux.HandleFunc("POST /api/review/revert", requireAPI(s.requireSectionAPI("publish", s.handleReviewRevert)))
	mux.HandleFunc("GET /api/review/schedule", requireRoleAPI(s.handleGetReviewSchedule))
	mux.HandleFunc("POST /api/review/schedule", requireAPI(s.requireSectionAPI("publish", s.handleSaveReviewSchedule)))
	mux.HandleFunc("DELETE /api/review/schedule", requireAPI(s.requireSectionAPI("publish", s.handleCancelReviewSchedule)))

	// Manual Pagefind Search Index Rebuild & Git Asset Sync API (Draft)
	mux.HandleFunc("POST /api/admin/search/rebuild", requireAPI(s.requireAnySectionAPI([]string{"templates", "widgets", "schemas", "media", "publish"}, s.handleAdminSearchRebuild)))
	mux.HandleFunc("POST /api/admin/sync", requireAPI(s.requireAnySectionAPI([]string{"templates", "widgets", "schemas", "media", "publish"}, s.handleAdminSync)))
	mux.HandleFunc("GET /api/admin/commits/status", requireRoleAPI(s.handleAdminCommitsStatus))
	mux.HandleFunc("POST /api/admin/commits/flush", requireAPI(s.requireAnySectionAPI([]string{"templates", "widgets", "schemas", "media", "publish"}, s.handleAdminCommitsFlush)))
	mux.HandleFunc("GET /api/admin/i18n", requireAPI(s.handleAdminI18n))

	// Real-time presence, advisory soft locks, and live mutation broadcasts (SSE)
	mux.HandleFunc("GET /api/admin/events", requireRoleAPI(s.handleAdminEvents))
	mux.HandleFunc("POST /api/admin/presence", requireRoleAPI(s.handleAdminPresence))
	mux.HandleFunc("POST /api/admin/presence/takeover", requireRoleAPI(s.handleAdminPresenceTakeover))

	// Static assets: serve built frontend assets, styles/, or Draft-committed static uploads
	mux.HandleFunc("GET /static/", requirePreviewAPI(s.handleStatic))
	mux.HandleFunc("GET /styles/", requirePreviewAPI(s.handleStyles))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		for _, rp := range []string{"site/static/favicon.ico", "static/favicon.ico"} {
			if fc, err := s.store.GetFile(r.Context(), s.draftBranch, rp); err == nil {
				w.Header().Set("Content-Type", "image/x-icon")
				_, _ = w.Write(fc.Content)
				return
			}
		}
		http.ServeFile(w, r, filepath.Join(siteRootFromTemplatesDir(s.templatesDir), "static", "favicon.ico"))
	})
	mux.HandleFunc("GET /robots.txt", s.handleRobotsTxt)
	mux.HandleFunc("GET /sitemap.xml", requirePreviewAPI(s.handleSitemapXML))
	mux.HandleFunc("GET /manifest.webmanifest", requirePreviewAPI(s.handleWebManifest))

	// Serve real Pagefind static assets directly from dist/pagefind/ (WebAssembly client-side search)
	pagefindOut := s.pagefindOutDir
	if pagefindOut == "" {
		pagefindOut = "./dist"
	}
	pagefindDir := filepath.Join(pagefindOut, "pagefind")
	pagefindHandler := http.StripPrefix("/pagefind", http.FileServer(http.Dir(pagefindDir)))
	mux.HandleFunc("GET /pagefind/", requirePreviewAPI(pagefindHandler.ServeHTTP))

	// Live Draft Preview Routes & Admin Studio (multi-page CMS workspace; read-only for role-bearing users)
	mux.HandleFunc("GET /admin/", requirePage(s.handleAdminDashboard))
	mux.HandleFunc("GET /admin/content-types/", requireRolePage(s.handleAdminContentTypes))
	mux.HandleFunc("GET /admin/media/", requireRolePage(s.handleAdminMedia))
	mux.HandleFunc("GET /admin/forms/", requireRolePage(s.handleAdminFormsPage))
	mux.HandleFunc("GET /api/admin/forms", requireRoleAPI(s.handleAdminListForms))
	mux.HandleFunc("GET /api/admin/forms/{id}", requireRoleAPI(s.handleAdminGetForm))
	mux.HandleFunc("POST /api/admin/forms/{id}", requireAPI(s.requireSectionAPI("forms", s.handleAdminSaveForm)))
	mux.HandleFunc("DELETE /api/admin/forms/{id}", requireAPI(s.requireSectionAPI("forms", s.handleAdminDeleteForm)))
	mux.HandleFunc("GET /api/admin/form-results/forms", requireAPI(s.requireSectionAPI("forms", s.handleAdminFormResultsForms)))
	mux.HandleFunc("GET /api/admin/form-results", requireAPI(s.requireSectionAPI("forms", s.handleAdminFormResultsList)))
	mux.HandleFunc("GET /api/admin/form-results/export", requireAPI(s.requireSectionAPI("forms", s.handleAdminFormResultsExport)))
	mux.HandleFunc("DELETE /api/admin/form-results/{id}", requireAPI(s.requireSectionAPI("forms", s.handleAdminFormResultsDelete)))
	mux.HandleFunc("GET /admin/templates/", requireRolePage(s.handleAdminTemplatesPage))
	mux.HandleFunc("GET /admin/components/", requireRolePage(s.handleAdminComponentsPage))
	mux.HandleFunc("GET /admin/schemas/", requireRolePage(s.handleAdminSchemasPage))
	mux.HandleFunc("GET /admin/css/", requireRolePage(s.handleAdminCSSPage))
	mux.HandleFunc("GET /admin/settings/", requireRolePage(s.handleAdminSettingsPage))
	mux.HandleFunc("GET /admin/studio/", requirePage(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/templates/", http.StatusFound)
	}))
	mux.HandleFunc("GET /admin/entities/{type}/", requireRolePage(s.handleAdminEntityList))
	mux.HandleFunc("GET /admin/entities/{type}/new", requireRolePage(s.handleAdminEntityNew))
	mux.HandleFunc("GET /admin/entities/{type}/edit/{slug}", requireRolePage(s.handleAdminEntityEdit))
	mux.HandleFunc("GET /", requirePreviewPage(s.handleRoute))

	// Optional local-dev convenience: when SITE_API_URL or BOT_API_URL is explicitly set
	// (without an external Nginx/HAProxy/Caddy reverse proxy), forward /api/chat* to cmd/bot
	// and other public /api/* requests to the separate cmd/api service.
	var siteProxy *httputil.ReverseProxy
	if target := strings.TrimSpace(s.siteAPIURL); target != "" {
		if parsed, err := url.Parse(target); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			siteProxy = httputil.NewSingleHostReverseProxy(parsed)
		} else {
			log.Printf("warning: ignoring invalid SITE_API_URL %q", target)
		}
	}
	var botProxy *httputil.ReverseProxy
	if target := strings.TrimSpace(s.botAPIURL); target != "" {
		if parsed, err := url.Parse(target); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			botProxy = httputil.NewSingleHostReverseProxy(parsed)
		} else {
			log.Printf("warning: ignoring invalid BOT_API_URL %q", target)
		}
	}
	var handler http.Handler = mux
	if siteProxy != nil || botProxy != nil {
		innerMux := mux
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if botProxy != nil && (r.URL.Path == "/api/chat" || strings.HasPrefix(r.URL.Path, "/api/chat/")) {
				botProxy.ServeHTTP(w, r)
				return
			}
			if siteProxy != nil && isPublicSiteAPIPath(r.URL.Path) {
				siteProxy.ServeHTTP(w, r)
				return
			}
			innerMux.ServeHTTP(w, r)
		})
	}

	return requestLoggingMiddleware(s.securityHeadersMiddleware(s.enforceOriginSeparation(s.csrfOriginProtection(handler))))
}

type cmsLoggingResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int
	errBuf bytes.Buffer
}

func (lrw *cmsLoggingResponseWriter) WriteHeader(code int) {
	lrw.status = code
	lrw.ResponseWriter.WriteHeader(code)
}

func (lrw *cmsLoggingResponseWriter) Write(b []byte) (int, error) {
	if lrw.status == 0 {
		lrw.status = http.StatusOK
	}
	if lrw.status >= http.StatusBadRequest && lrw.errBuf.Len() < 512 {
		ct := strings.ToLower(strings.TrimSpace(lrw.Header().Get("Content-Type")))
		if ct == "" || strings.Contains(ct, "application/json") || strings.Contains(ct, "text/plain") {
			remaining := 512 - lrw.errBuf.Len()
			if len(b) < remaining {
				remaining = len(b)
			}
			_, _ = lrw.errBuf.Write(b[:remaining])
		}
	}
	n, err := lrw.ResponseWriter.Write(b)
	lrw.bytes += n
	return n, err
}

func (lrw *cmsLoggingResponseWriter) Unwrap() http.ResponseWriter {
	return lrw.ResponseWriter
}

func extractCMSLoggedError(body []byte) string {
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

func requestLoggingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		lrw := &cmsLoggingResponseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(lrw, r)

		p := r.URL.Path
		if lrw.status < http.StatusBadRequest &&
			(strings.HasPrefix(p, "/static/") ||
				strings.HasPrefix(p, "/styles/") ||
				strings.HasPrefix(p, "/pagefind/") ||
				p == "/favicon.ico") {
			return
		}

		xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
		xRealIP := strings.TrimSpace(r.Header.Get("X-Real-IP"))

		var msg strings.Builder
		fmt.Fprintf(&msg, "cms: method=%s path=%q status=%d duration=%s bytes=%d remote=%q",
			r.Method, p, lrw.status, time.Since(start).Round(time.Microsecond), lrw.bytes, r.RemoteAddr)
		if xff != "" {
			fmt.Fprintf(&msg, " xff=%q", xff)
		}
		if xRealIP != "" {
			fmt.Fprintf(&msg, " x_real_ip=%q", xRealIP)
		}
		if lrw.status >= http.StatusBadRequest {
			if errMsg := extractCMSLoggedError(lrw.errBuf.Bytes()); errMsg != "" {
				fmt.Fprintf(&msg, " error=%q", errMsg)
			}
		}
		log.Print(msg.String())
	})
}

func normalizeConfiguredHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "://") {
		if parsed, err := url.Parse(trimmed); err == nil && parsed.Host != "" {
			trimmed = parsed.Host
		}
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if idx := strings.Index(trimmed, "/"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	return strings.ToLower(strings.TrimSpace(trimmed))
}

func splitHostOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return strings.ToLower(strings.TrimSpace(h))
	}
	return strings.ToLower(strings.TrimSpace(strings.Trim(hostport, "[]")))
}

func hostMatches(reqHost, configured string) bool {
	cfg := normalizeConfiguredHost(configured)
	if cfg == "" {
		return false
	}
	rh := strings.ToLower(strings.TrimSpace(reqHost))
	if rh == "" {
		return false
	}
	if _, _, err := net.SplitHostPort(cfg); err == nil {
		return rh == cfg
	}
	return splitHostOnly(rh) == splitHostOnly(cfg)
}

func hasPathSegmentPrefix(p, prefix string) bool {
	if p == prefix {
		return true
	}
	if strings.HasSuffix(prefix, "/") {
		return strings.HasPrefix(p, prefix)
	}
	return strings.HasPrefix(p, prefix+"/")
}

func isAdminOrCMSRoute(p string) bool {
	for _, prefix := range []string{
		"/admin",
		"/auth",
		"/api/cms/",
		"/api/admin/",
		"/api/media",
		"/api/review/",
		"/api/auth/",
		"/api/mcp",
		"/.well-known/oauth-protected-resource",
	} {
		if hasPathSegmentPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func isSharedAssetRoute(p string) bool {
	return strings.HasPrefix(p, "/static/") ||
		strings.HasPrefix(p, "/styles/") ||
		strings.HasPrefix(p, "/pagefind/") ||
		p == "/favicon.ico" ||
		p == "/robots.txt" ||
		p == "/sitemap.xml" ||
		p == "/manifest.webmanifest"
}

func (s *cmsServer) enforceOriginSeparation(next http.Handler) http.Handler {
	adminHost := normalizeConfiguredHost(s.adminHost)
	previewHost := normalizeConfiguredHost(s.previewHost)
	if adminHost == "" && previewHost == "" {
		return next
	}
	if adminHost != "" && previewHost != "" && hostMatches(previewHost, adminHost) {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/api/cms/health" || isSharedAssetRoute(p) {
			next.ServeHTTP(w, r)
			return
		}
		if p == "/auth/preview-callback" {
			if previewHost != "" && hostMatches(r.Host, previewHost) {
				next.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(p, "/_cms/preview/") {
			if adminHost != "" && hostMatches(r.Host, adminHost) {
				http.NotFound(w, r)
				return
			}
		}
		if adminHost != "" && isAdminOrCMSRoute(p) && !hostMatches(r.Host, adminHost) {
			http.NotFound(w, r)
			return
		}
		if previewHost != "" && !isAdminOrCMSRoute(p) {
			if adminHost != "" && hostMatches(r.Host, adminHost) {
				if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !isPublicSiteAPIPath(p) {
					scheme := "http"
					if proxyip.IsHTTPS(r, s.trustedProxiesOrDefault()) {
						scheme = "https"
					}
					target := (&url.URL{
						Scheme:   scheme,
						Host:     previewHost,
						Path:     r.URL.Path,
						RawQuery: r.URL.RawQuery,
					}).String()
					http.Redirect(w, r, target, http.StatusFound)
					return
				}
				http.NotFound(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type cspNonceContextKey struct{}

func cspNonceFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(cspNonceContextKey{}).(string)
	return v
}

func generateCSPNonce() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return base64.RawStdEncoding.EncodeToString(b)
}

func (s *cmsServer) trustedProxiesOrDefault() []*net.IPNet {
	if s != nil && s.trustedProxies != nil {
		return s.trustedProxies
	}
	return proxyip.DefaultTrustedProxies()
}

func (s *cmsServer) securityHeadersMiddleware(next http.Handler) http.Handler {
	trusted := s.trustedProxiesOrDefault()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if proxyip.IsHTTPS(r, trusted) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		if strings.HasPrefix(r.URL.Path, "/admin") {
			nonce := generateCSPNonce()
			scriptSrc := "script-src 'self' 'wasm-unsafe-eval'"
			if nonce != "" {
				scriptSrc += " 'nonce-" + nonce + "'"
				r = r.WithContext(context.WithValue(r.Context(), cspNonceContextKey{}, nonce))
			}
			frameSrc := "frame-src 'self'"
			if po := s.previewOriginURL(r); po != "" {
				frameSrc += " " + po
			}
			h.Set("Content-Security-Policy", "default-src 'self'; "+scriptSrc+"; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; media-src 'self' blob:; "+frameSrc+"; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'")
		}
		next.ServeHTTP(w, r)
	})
}

func isJSONProtectedRoute(method, p string) bool {
	for _, prefix := range []string{"/api/cms/", "/api/admin/", "/api/review/", "/api/mcp"} {
		if p == prefix || strings.HasPrefix(p, prefix) {
			return true
		}
	}
	if p == "/api/media" && (method == http.MethodPatch || method == http.MethodDelete) {
		return true
	}
	return false
}

func (s *cmsServer) csrfOriginProtection(next http.Handler) http.Handler {
	trusted := s.trustedProxiesOrDefault()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			next.ServeHTTP(w, r)
			return
		}

		// Bearer-authenticated MCP requests do not rely on ambient browser cookies.
		if r.URL.Path == "/api/mcp" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Authorization"))), "bearer ") {
			next.ServeHTTP(w, r)
			return
		}

		sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
		rawOrigin := strings.TrimSpace(r.Header.Get("Origin"))

		// Require Origin or Sec-Fetch-Site on cookie-authenticated mutations.
		if auth.HasSessionCookie(r) && sfs == "" && rawOrigin == "" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "missing Origin or Sec-Fetch-Site header"})
			return
		}

		if sfs != "" {
			if sfs != "same-origin" && sfs != "none" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request rejected"})
				return
			}
		}

		if rawOrigin != "" {
			parsed, err := url.Parse(rawOrigin)
			if err != nil || parsed.Host == "" || r.Host == "" || !strings.EqualFold(parsed.Host, r.Host) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
				return
			}
			if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
				return
			}
			if proxyip.IsHTTPS(r, trusted) && !strings.EqualFold(parsed.Scheme, "https") {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-origin request rejected"})
				return
			}
		}

		if isJSONProtectedRoute(r.Method, r.URL.Path) {
			if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
				mediaType, _, err := mime.ParseMediaType(ct)
				if err != nil || mediaType != "application/json" {
					writeJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "Content-Type must be application/json"})
					return
				}
			}
		}

		next.ServeHTTP(w, r)
	})
}

func isPublicSiteAPIPath(p string) bool {
	if !strings.HasPrefix(p, "/api/") {
		return false
	}
	for _, prefix := range []string{"/api/cms/", "/api/admin/", "/api/media", "/api/review/", "/api/auth/", "/api/mcp", "/api/chat"} {
		if p == prefix || strings.HasPrefix(p, prefix) {
			if (prefix == "/api/media" || prefix == "/api/mcp" || prefix == "/api/chat") && len(p) > len(prefix) && p[len(prefix)] != '/' {
				continue
			}
			return false
		}
	}
	return true
}

func (s *cmsServer) requestOrigin(r *http.Request, fallback string) string {
	for _, raw := range []string{os.Getenv("SITE_URL"), fallback} {
		trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
		if parsed, err := url.Parse(trimmed); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" {
			return parsed.Scheme + "://" + parsed.Host
		}
	}
	if r != nil {
		host := strings.TrimSpace(r.Host)
		if host != "" && !strings.ContainsAny(host, "\"'\\/@ \t\r\n") {
			if parsed, err := url.Parse("https://" + host); err == nil && parsed.Host == host && parsed.User == nil {
				scheme := "http"
				if proxyip.IsHTTPS(r, s.trustedProxiesOrDefault()) {
					scheme = "https"
				}
				return scheme + "://" + host
			}
		}
	}
	return ""
}
