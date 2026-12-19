package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"buddha-cms/internal/auth"
	"buddha-cms/internal/content"
	"buddha-cms/internal/forms"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/media"
	"buddha-cms/internal/renderer"
)

type cmsServer struct {
	store               gitstore.Provider
	rend                *renderer.Renderer
	auth                *auth.Authenticator
	mediaStore          media.Storage
	formsStore          forms.Storage
	draftBranch         string
	liveBranch          string
	frontendDir         string
	templatesDir        string
	pagefindOutDir      string
	siteAPIURL          string
	botAPIURL           string
	liveAPIURL          string
	liveAPISecret       string
	draftAPISecret      string
	adminHost           string
	previewHost         string
	devReload           bool
	aiBotEnabled        bool
	clientRouterEnabled bool
	searchSync          *searchRebuilder

	rendMu      sync.RWMutex
	rendModTime time.Time
	syncMu      sync.Mutex
	viteBuildMu sync.Mutex

	mediaMu     sync.RWMutex
	mediaItems  []media.MediaItem
	mediaLoaded bool

	draftCacheMu          sync.RWMutex
	draftLoadMu           sync.Mutex
	draftCacheLoaded      bool
	draftCacheSite        *content.SiteData
	draftCacheFiles       map[string][]byte
	draftCacheSchemas     []*content.Schema
	draftCacheSchemaFiles map[string][]byte
	lastSyncedSHA       string
}

func maxMtimeInPaths(paths ...string) time.Time {
	var latest time.Time
	for _, root := range paths {
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			if info.ModTime().After(latest) {
				latest = info.ModTime()
			}
			continue
		}
		_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if fi, err := d.Info(); err == nil && fi.ModTime().After(latest) {
				latest = fi.ModTime()
			}
			return nil
		})
	}
	return latest
}

func (s *cmsServer) getRenderer() *renderer.Renderer {
	if !s.devReload {
		return s.rend
	}
	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	siteRoot := siteRootFromTemplatesDir(tmplDir)
	frontendRoot := resolveFrontendDir(repoRootFromTemplatesDir(tmplDir))
	adminDir := filepath.Join(frontendRoot, "templates_admin")
	localesDir := filepath.Join(adminDir, "locales")
	siteCompDir := filepath.Join(siteRoot, "components")
	siteWidgetDir := filepath.Join(siteRoot, "widgets")
	siteFormsDir := filepath.Join(siteRoot, "forms")
	compStylesDir := filepath.Join(siteRoot, "styles", "components")
	builtinCompDir := filepath.Join(frontendRoot, "src", "components")
	manifestPath := filepath.Join(s.frontendDir, ".vite", "manifest.json")
	latest := maxMtimeInPaths(tmplDir, adminDir, localesDir, siteCompDir, siteWidgetDir, siteFormsDir, compStylesDir, builtinCompDir, manifestPath)

	s.rendMu.RLock()
	if !latest.After(s.rendModTime) && s.rend != nil {
		r := s.rend
		s.rendMu.RUnlock()
		return r
	}
	s.rendMu.RUnlock()

	s.rendMu.Lock()
	defer s.rendMu.Unlock()
	if !latest.After(s.rendModTime) && s.rend != nil {
		return s.rend
	}
	fresh, err := renderer.New(tmplDir)
	if err != nil {
		log.Printf("dev-reload: template reload error (keeping previous renderer): %v", err)
		return s.rend
	}
	if s.frontendDir != "" {
		_ = fresh.SetAssetManifest(s.frontendDir)
	}
	fresh.SetAIBotEnabled(s.aiBotEnabled)
	fresh.SetClientRouterEnabled(s.clientRouterEnabled)
	s.syncRendererForms(context.Background(), fresh)
	s.rend = fresh
	s.rendModTime = latest
	log.Printf("dev-reload: reloaded templates & Vite asset manifest")
	return s.rend
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	if w.Header().Get("Cache-Control") == "" {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *cmsServer) loadDraftSite(ctx context.Context) (*content.SiteData, map[string][]byte, error) {
	if !isRemoteGitStore(s.store) {
		site, files, _, _, err := s.fetchDraftSiteUncached(ctx)
		return site, files, err
	}
	s.draftCacheMu.RLock()
	if s.draftCacheLoaded {
		site := s.draftCacheSite
		files := cloneFilesMap(s.draftCacheFiles)
		s.draftCacheMu.RUnlock()
		return site, files, nil
	}
	s.draftCacheMu.RUnlock()

	s.draftLoadMu.Lock()
	defer s.draftLoadMu.Unlock()

	s.draftCacheMu.RLock()
	if s.draftCacheLoaded {
		site := s.draftCacheSite
		files := cloneFilesMap(s.draftCacheFiles)
		s.draftCacheMu.RUnlock()
		return site, files, nil
	}
	s.draftCacheMu.RUnlock()

	site, files, _, err := s.refreshDraftCacheLocked(ctx)
	return site, files, err
}

func (s *cmsServer) loadDraftSchemas(ctx context.Context) ([]*content.Schema, error) {
	if !isRemoteGitStore(s.store) {
		schemas, _, err := s.fetchDraftSchemasUncached(ctx)
		return schemas, err
	}
	s.draftCacheMu.RLock()
	if s.draftCacheLoaded {
		schemas := s.draftCacheSchemas
		s.draftCacheMu.RUnlock()
		return schemas, nil
	}
	s.draftCacheMu.RUnlock()

	s.draftLoadMu.Lock()
	defer s.draftLoadMu.Unlock()

	s.draftCacheMu.RLock()
	if s.draftCacheLoaded {
		schemas := s.draftCacheSchemas
		s.draftCacheMu.RUnlock()
		return schemas, nil
	}
	s.draftCacheMu.RUnlock()

	_, _, schemas, err := s.refreshDraftCacheLocked(ctx)
	return schemas, err
}

func (s *cmsServer) loadDraftComponents(ctx context.Context) ([]*content.Component, error) {
	seen := make(map[string]*content.Component)
	// Built-in engine components (frontend/src/components/<name>/*.yaml) first
	builtinCompDir := filepath.Join(resolveFrontendDir(repoRootFromTemplatesDir(s.templatesDir)), "src", "components")
	if builtinComps, err := content.LoadComponents(builtinCompDir); err == nil {
		for k, c := range builtinComps {
			seen[k] = c
		}
	}
	loadFromDir := func(dir string, nested bool) error {
		paths, err := s.store.ListFiles(ctx, s.draftBranch, dir)
		if err != nil {
			if errors.Is(err, gitstore.ErrNotFound) {
				return nil
			}
			return err
		}
		for _, p := range paths {
			if !strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".yml") {
				continue
			}
			if !nested && path.Dir(p) != dir {
				continue
			}
			if nested && path.Dir(path.Dir(p)) != dir {
				continue
			}
			fc, err := s.store.GetFile(ctx, s.draftBranch, p)
			if err != nil {
				return err
			}
			c, err := content.ParseComponent(fc.Content)
			if err != nil {
				return err
			}
			seen[c.Name] = c
		}
		return nil
	}
	// Legacy fallback next, then co-located site/components/<name>/<name>.yaml and site/widgets/<name>/<name>.yaml
	if err := loadFromDir("schemas/components", false); err != nil {
		return nil, err
	}
	if err := loadFromDir("site/components", true); err != nil {
		return nil, err
	}
	if err := loadFromDir("site/widgets", true); err != nil {
		return nil, err
	}
	if len(seen) == 0 {
		return nil, nil
	}
	comps := make([]*content.Component, 0, len(seen))
	for _, c := range seen {
		comps = append(comps, c)
	}
	sort.Slice(comps, func(i, j int) bool { return comps[i].Name < comps[j].Name })
	return comps, nil
}

func (s *cmsServer) routes() http.Handler {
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

	// CMS Schema & Entity APIs (protected by OIDC + schema claims)
	mux.HandleFunc("GET /api/cms/schemas", requireAPI(s.handleGetSchemas))
	mux.HandleFunc("GET /api/cms/entities/{type}/{slug}", requireAPI(s.handleGetEntity))
	mux.HandleFunc("POST /api/cms/entities/{type}/{slug}/preview", requireAPI(s.handlePreviewEntity))
	mux.HandleFunc("POST /api/cms/entities/{type}/{slug}", requireAPI(s.handleSaveEntity))
	mux.HandleFunc("DELETE /api/cms/entities/{type}/{slug}", requireAPI(s.handleDeleteEntity))

	// Responsive WebP Media Upload & Management API (read-only for all signed-in users; write requires claims)
	mux.HandleFunc("GET /api/media", requireAPI(s.handleMediaList))
	mux.HandleFunc("GET /api/media/references", requireAPI(s.handleMediaReferences))
	mux.HandleFunc("PATCH /api/media", requireAPI(s.requireSectionAPI("media", s.handleMediaUpdate)))
	mux.HandleFunc("POST /api/media/upload", requireAPI(s.requireSectionAPI("media", s.handleMediaUpload)))
	mux.HandleFunc("POST /api/media/replace", requireAPI(s.requireSectionAPI("media", s.handleMediaReplace)))
	mux.HandleFunc("DELETE /api/media", requireAPI(s.requireSectionAPI("media", s.handleMediaDelete)))

	// Schema, Public Template, Component & Site CSS Studio API (read-only for all signed-in users; write requires claims)
	mux.HandleFunc("GET /api/admin/schemas", requireAPI(s.handleAdminListSchemas))
	mux.HandleFunc("POST /api/admin/schemas/{name}", requireAPI(s.requireSectionAPI("schemas", s.handleAdminSaveSchema)))
	mux.HandleFunc("GET /api/admin/templates", requireAPI(s.handleAdminListTemplates))
	mux.HandleFunc("POST /api/admin/templates/validate", requireAPI(s.handleAdminValidateTemplate))
	mux.HandleFunc("POST /api/admin/templates/save", requireAPI(s.requireSectionAPI("templates", s.handleAdminSaveTemplate)))
	mux.HandleFunc("DELETE /api/admin/templates", requireAPI(s.requireSectionAPI("templates", s.handleAdminDeleteTemplate)))
	mux.HandleFunc("GET /api/admin/components", requireAPI(s.handleAdminListComponents))
	mux.HandleFunc("POST /api/admin/components/create", requireAPI(s.requireSectionAPI("templates", s.handleAdminCreateComponent)))
	mux.HandleFunc("POST /api/admin/components/save", requireAPI(s.requireSectionAPI("templates", s.handleAdminSaveComponentFile)))
	mux.HandleFunc("DELETE /api/admin/components/{name}", requireAPI(s.requireSectionAPI("templates", s.handleAdminDeleteComponent)))
	mux.HandleFunc("GET /api/admin/css", requireAPI(s.handleAdminListCSS))
	mux.HandleFunc("POST /api/admin/css/save", requireAPI(s.requireSectionAPI("css", s.handleAdminSaveCSS)))

	// Git File Version History, Diff & Restore API (when backed by a Git provider)
	mux.HandleFunc("GET /api/admin/history", requireAPI(s.handleAdminFileHistory))
	mux.HandleFunc("GET /api/admin/history/version", requireAPI(s.handleAdminFileVersion))
	mux.HandleFunc("GET /api/admin/history/diff", requireAPI(s.handleAdminFileDiff))
	mux.HandleFunc("POST /api/admin/history/restore", requireAPI(s.handleAdminFileRestore))

	// Review & Promotion API (Draft -> Live)
	mux.HandleFunc("GET /api/review/diff", requireAPI(s.handleReviewDiff))
	mux.HandleFunc("POST /api/review/publish", requireAPI(s.requireSectionAPI("publish", s.handleReviewPublish)))
	mux.HandleFunc("POST /api/review/revert", requireAPI(s.requireSectionAPI("publish", s.handleReviewRevert)))

	// Manual Pagefind Search Index Rebuild & Git Asset Sync API (Draft)
	mux.HandleFunc("POST /api/admin/search/rebuild", requireAPI(s.requireAnySectionAPI([]string{"templates", "schemas", "media", "publish"}, s.handleAdminSearchRebuild)))
	mux.HandleFunc("POST /api/admin/sync", requireAPI(s.requireAnySectionAPI([]string{"templates", "schemas", "media", "publish"}, s.handleAdminSync)))
	mux.HandleFunc("GET /api/admin/i18n", requireAPI(s.handleAdminI18n))

	// Static assets: serve built frontend assets, styles/, or Draft-committed static uploads
	mux.HandleFunc("GET /static/", s.handleStatic)
	mux.HandleFunc("GET /styles/", s.handleStyles)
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
	mux.HandleFunc("GET /sitemap.xml", s.handleSitemapXML)
	mux.HandleFunc("GET /manifest.webmanifest", s.handleWebManifest)

	// Serve real Pagefind static assets directly from dist/pagefind/ (WebAssembly client-side search)
	pagefindOut := s.pagefindOutDir
	if pagefindOut == "" {
		pagefindOut = "./dist"
	}
	pagefindDir := filepath.Join(pagefindOut, "pagefind")
	mux.Handle("GET /pagefind/", http.StripPrefix("/pagefind", http.FileServer(http.Dir(pagefindDir))))

	// Live Draft Preview Routes & Admin Studio (multi-page CMS workspace; read-only for all signed-in users)
	mux.HandleFunc("GET /admin/", requirePage(s.handleAdminDashboard))
	mux.HandleFunc("GET /admin/content-types/", requirePage(s.handleAdminContentTypes))
	mux.HandleFunc("GET /admin/media/", requirePage(s.handleAdminMedia))
	mux.HandleFunc("GET /admin/forms/", requirePage(s.handleAdminFormsPage))
	mux.HandleFunc("GET /api/admin/forms", requireAPI(s.handleAdminListForms))
	mux.HandleFunc("GET /api/admin/forms/{id}", requireAPI(s.handleAdminGetForm))
	mux.HandleFunc("POST /api/admin/forms/{id}", requireAPI(s.requireSectionAPI("forms", s.handleAdminSaveForm)))
	mux.HandleFunc("DELETE /api/admin/forms/{id}", requireAPI(s.requireSectionAPI("forms", s.handleAdminDeleteForm)))
	mux.HandleFunc("GET /api/admin/form-results/forms", requireAPI(s.requireSectionAPI("forms", s.handleAdminFormResultsForms)))
	mux.HandleFunc("GET /api/admin/form-results", requireAPI(s.requireSectionAPI("forms", s.handleAdminFormResultsList)))
	mux.HandleFunc("GET /api/admin/form-results/export", requireAPI(s.requireSectionAPI("forms", s.handleAdminFormResultsExport)))
	mux.HandleFunc("DELETE /api/admin/form-results/{id}", requireAPI(s.requireSectionAPI("forms", s.handleAdminFormResultsDelete)))
	mux.HandleFunc("GET /admin/templates/", requirePage(s.handleAdminTemplatesPage))
	mux.HandleFunc("GET /admin/components/", requirePage(s.handleAdminComponentsPage))
	mux.HandleFunc("GET /admin/schemas/", requirePage(s.handleAdminSchemasPage))
	mux.HandleFunc("GET /admin/css/", requirePage(s.handleAdminCSSPage))
	mux.HandleFunc("GET /admin/settings/", requirePage(s.handleAdminSettingsPage))
	mux.HandleFunc("GET /admin/studio/", requirePage(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/admin/templates/", http.StatusFound)
	}))
	mux.HandleFunc("GET /admin/entities/{type}/", requirePage(s.handleAdminEntityList))
	mux.HandleFunc("GET /admin/entities/{type}/new", requirePage(s.handleAdminEntityNew))
	mux.HandleFunc("GET /admin/entities/{type}/edit/{slug}", requirePage(s.handleAdminEntityEdit))
	mux.HandleFunc("GET /", s.handleRoute)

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

	return requestLoggingMiddleware(securityHeadersMiddleware(s.enforceOriginSeparation(csrfOriginProtection(handler))))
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
		if adminHost != "" && isAdminOrCMSRoute(p) && !hostMatches(r.Host, adminHost) {
			http.NotFound(w, r)
			return
		}
		if previewHost != "" && !isAdminOrCMSRoute(p) {
			if adminHost != "" && hostMatches(r.Host, adminHost) {
				if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !isPublicSiteAPIPath(p) {
					scheme := "http"
					if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
						scheme = "https"
					}
					http.Redirect(w, r, scheme+"://"+previewHost+r.URL.RequestURI(), http.StatusFound)
					return
				}
				http.NotFound(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		if strings.HasPrefix(r.URL.Path, "/admin") {
			h.Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'self'; object-src 'none'; form-action 'self'")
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

func csrfOriginProtection(next http.Handler) http.Handler {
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

		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" {
			if sfs != "same-origin" && sfs != "none" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request rejected"})
				return
			}
		}

		if rawOrigin := strings.TrimSpace(r.Header.Get("Origin")); rawOrigin != "" {
			parsed, err := url.Parse(rawOrigin)
			if err != nil || parsed.Host == "" || r.Host == "" || !strings.EqualFold(parsed.Host, r.Host) {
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
				if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
					scheme = "https"
				}
				return scheme + "://" + host
			}
		}
	}
	return ""
}

func (s *cmsServer) handleRobotsTxt(w http.ResponseWriter, r *http.Request) {
	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base := s.requestOrigin(r, site.Settings.SiteURL)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(renderer.BuildRobotsTxt(base, true))
}

func (s *cmsServer) handleWebManifest(w http.ResponseWriter, r *http.Request) {
	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	_, _ = w.Write(renderer.BuildWebManifest(site.Settings))
}

func (s *cmsServer) handleSitemapXML(w http.ResponseWriter, r *http.Request) {
	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base := s.requestOrigin(r, site.Settings.SiteURL)
	xmlBytes, err := renderer.BuildSitemapXML(site, schemas, base, nil, true, nil, time.Now().UTC())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write(xmlBytes)
}

func (s *cmsServer) handleRoute(w http.ResponseWriter, r *http.Request) {
	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(site.Schemas) > 0 {
		s.getRenderer().SetSchemas(site.Schemas)
	}

	reqPath := r.URL.Path
	if reqPath != "/" && !strings.HasSuffix(reqPath, "/") {
		reqPath += "/"
	}

	if reqPath == "/" {
		html, err := s.getRenderer().RenderIndex(site, true)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(html)
		return
	}

	trimmedLang := strings.Trim(reqPath, "/")
	for _, l := range site.Settings.Languages {
		if trimmedLang == l {
			html, err := s.getRenderer().RenderIndexForLang(site, l, true)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(html)
			return
		}
	}

	// Dynamic schema-driven overview pages (if any schema still uses overview routing)
	for _, l := range site.Settings.Languages {
		for _, sc := range site.Schemas {
			if sc == nil || sc.IsSingleton() {
				continue
			}
			if sc.Overview.Enabled && reqPath == sc.OverviewRoute(l) {
				html, err := s.getRenderer().RenderOverview(site, sc, l, true)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write(html)
				return
			}
		}
	}

	entity, ok := site.Routes[reqPath]
	if !ok {
		http.NotFound(w, r)
		return
	}

	htmlBytes, err := s.getRenderer().RenderEntity(site, entity, site.SchemasByName[entity.Type], true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(htmlBytes)
}

func (s *cmsServer) currentUserEmail(r *http.Request) string {
	if s.auth != nil && s.auth.Enabled() {
		if sess, ok := s.auth.CurrentSession(r); ok && sess != nil {
			return sess.Email
		}
	}
	return ""
}

func (s *cmsServer) adminLang(w http.ResponseWriter, r *http.Request) string {
	i18n := s.getRenderer().AdminI18n()
	if qLang := strings.TrimSpace(r.URL.Query().Get("ui_lang")); qLang != "" && i18n.Has(qLang) {
		resolved := i18n.ResolveLang(qLang)
		isSecure := r.TLS != nil ||
			strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") ||
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(os.Getenv("SITE_URL"))), "https://")
		http.SetCookie(w, &http.Cookie{
			Name:     "cms_admin_lang",
			Value:    resolved,
			Path:     "/admin",
			MaxAge:   365 * 24 * 60 * 60,
			SameSite: http.SameSiteLaxMode,
			Secure:   isSecure,
			HttpOnly: false,
		})
		return resolved
	}
	if c, err := r.Cookie("cms_admin_lang"); err == nil && i18n.Has(c.Value) {
		return i18n.ResolveLang(c.Value)
	}
	if al := r.Header.Get("Accept-Language"); al != "" {
		for _, part := range strings.Split(al, ",") {
			tag := strings.TrimSpace(strings.Split(part, ";")[0])
			if idx := strings.IndexAny(tag, "-_"); idx > 0 {
				tag = tag[:idx]
			}
			if i18n.Has(tag) {
				return i18n.ResolveLang(tag)
			}
		}
	}
	return i18n.ResolveLang("nl")
}

func (s *cmsServer) handleAdminI18n(w http.ResponseWriter, r *http.Request) {
	lang := s.adminLang(w, r)
	i18n := s.getRenderer().AdminI18n()
	writeJSON(w, http.StatusOK, map[string]any{
		"lang":      lang,
		"languages": i18n.Languages(),
		"messages":  i18n.Bundle(lang),
	})
}

func (s *cmsServer) handleAdminDashboard(w http.ResponseWriter, r *http.Request) {
	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	html, err := s.getRenderer().RenderAdminDashboard(site, visible, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleAdminContentTypes(w http.ResponseWriter, r *http.Request) {
	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	html, err := s.getRenderer().RenderAdminContentTypes(site, visible, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleAdminSettingsPage(w http.ResponseWriter, r *http.Request) {
	allowed, err := s.checkSchemaAccess(r.Context(), r, "settings", false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !allowed {
		http.Error(w, "403 Forbidden: insufficient OIDC claims for content type settings", http.StatusForbidden)
		return
	}

	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	settingsSchema := content.FindSchema(schemas, "settings")
	if settingsSchema == nil {
		settingsSchema = content.BuiltInSettingsSchema()
	}

	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	html, err := s.getRenderer().RenderAdminEntityEdit(site, settingsSchema, visible, "site", "", s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleAdminEntityList(w http.ResponseWriter, r *http.Request) {
	typeName := r.PathValue("type")
	if strings.EqualFold(typeName, "settings") {
		http.Redirect(w, r, "/admin/settings/", http.StatusFound)
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("limit"))

	allowed, err := s.checkSchemaAccess(r.Context(), r, typeName, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !allowed {
		http.Error(w, "403 Forbidden: insufficient OIDC claims for content type "+typeName, http.StatusForbidden)
		return
	}

	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var currentSchema *content.Schema
	for _, sc := range schemas {
		if sc.Name == typeName {
			currentSchema = sc
			break
		}
	}
	if currentSchema == nil {
		http.NotFound(w, r)
		return
	}
	if currentSchema.IsSingleton() {
		http.Redirect(w, r, "/admin/settings/", http.StatusFound)
		return
	}

	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	rend := s.getRenderer()
	rend.SetSchemas(schemas)
	html, err := rend.RenderAdminEntityList(site, currentSchema, visible, renderer.AdminListOptions{
		Query:    query,
		Page:     page,
		PageSize: pageSize,
	}, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleAdminEntityNew(w http.ResponseWriter, r *http.Request) {
	typeName := r.PathValue("type")
	lang := strings.TrimSpace(r.URL.Query().Get("lang"))

	allowed, err := s.checkSchemaAccess(r.Context(), r, typeName, true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !allowed {
		http.Error(w, "403 Forbidden: insufficient OIDC claims to create "+typeName, http.StatusForbidden)
		return
	}

	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var currentSchema *content.Schema
	for _, sc := range schemas {
		if sc.Name == typeName {
			currentSchema = sc
			break
		}
	}
	if currentSchema == nil {
		http.NotFound(w, r)
		return
	}

	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	html, err := s.getRenderer().RenderAdminEntityEdit(site, currentSchema, visible, "", lang, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleAdminEntityEdit(w http.ResponseWriter, r *http.Request) {
	typeName := r.PathValue("type")
	if strings.EqualFold(typeName, "settings") {
		http.Redirect(w, r, "/admin/settings/", http.StatusFound)
		return
	}
	slug := r.PathValue("slug")
	lang := strings.TrimSpace(r.URL.Query().Get("lang"))

	allowed, err := s.checkSchemaAccess(r.Context(), r, typeName, false)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !allowed {
		http.Error(w, "403 Forbidden: insufficient OIDC claims for content type "+typeName, http.StatusForbidden)
		return
	}

	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var currentSchema *content.Schema
	for _, sc := range schemas {
		if sc.Name == typeName {
			currentSchema = sc
			break
		}
	}
	if currentSchema == nil {
		http.NotFound(w, r)
		return
	}

	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	html, err := s.getRenderer().RenderAdminEntityEdit(site, currentSchema, visible, slug, lang, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleStatic(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/static/")
	cleanRel := path.Clean("/" + rel)
	if strings.Contains(cleanRel, "..") {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")

	// 1. Serve from built frontend/dist (e.g. /static/assets/main-<hash>.js)
	if s.frontendDir != "" {
		localPath := filepath.Join(s.frontendDir, filepath.FromSlash(strings.TrimPrefix(cleanRel, "/")))
		if info, err := os.Stat(localPath); err == nil && !info.IsDir() {
			if s.devReload {
				w.Header().Set("Cache-Control", "no-cache")
			} else if strings.HasPrefix(cleanRel, "/assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			http.ServeFile(w, r, localPath)
			return
		}
	}

	// 2. Serve /static/media_lib/... from site/media_lib/ (Draft Git branch or local disk, with legacy media_lib/ fallback)
	if strings.HasPrefix(cleanRel, "/media_lib/") {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
		w.Header().Set("Cache-Control", "no-cache")
		legacyRepoPath := strings.TrimPrefix(cleanRel, "/")
		siteRepoPath := "site/" + legacyRepoPath
		for _, rp := range []string{siteRepoPath, legacyRepoPath} {
			if fc, err := s.store.GetFile(r.Context(), s.draftBranch, rp); err == nil {
				if ct := mime.TypeByExtension(path.Ext(rp)); ct != "" {
					w.Header().Set("Content-Type", ct)
				}
				_, _ = w.Write(fc.Content)
				return
			}
		}
		siteRoot := siteRootFromTemplatesDir(s.templatesDir)
		for _, localPath := range []string{
			filepath.Join(siteRoot, filepath.FromSlash(legacyRepoPath)),
			filepath.Join(".", filepath.FromSlash(legacyRepoPath)),
		} {
			if info, err := os.Stat(localPath); err == nil && !info.IsDir() {
				http.ServeFile(w, r, localPath)
				return
			}
		}
		http.NotFound(w, r)
		return
	}

	// 3. Serve from Draft Git branch (e.g. /static/favicon.ico -> site/static/favicon.ico)
	for _, repoPath := range []string{"site/static" + cleanRel, "static" + cleanRel} {
		fc, err := s.store.GetFile(r.Context(), s.draftBranch, repoPath)
		if err == nil {
			if ct := mime.TypeByExtension(path.Ext(repoPath)); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			_, _ = w.Write(fc.Content)
			return
		}
		if !errors.Is(err, gitstore.ErrNotFound) {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	http.NotFound(w, r)
}

func (s *cmsServer) handleStyles(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/styles/")
	cleanRel := path.Clean("/" + rel)
	if strings.Contains(cleanRel, "..") || !strings.HasSuffix(strings.ToLower(cleanRel), ".css") {
		http.NotFound(w, r)
		return
	}
	setCSSHeaders := func() {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		if s.devReload {
			w.Header().Set("Cache-Control", "no-cache")
		}
	}

	// Per-component stylesheets (/styles/components/<name>.css):
	// check site/components/<name>/<name>.css in Draft Git first, then resolved renderer path
	// (site/components override > legacy styles/components > built-in frontend/src/components).
	if strings.HasPrefix(cleanRel, "/components/") {
		compFile := path.Base(cleanRel)
		compName := strings.TrimSuffix(compFile, ".css")
		for _, storeDir := range []string{"site/components", "site/widgets"} {
			if paths, err := s.store.ListFiles(r.Context(), s.draftBranch, storeDir); err == nil {
				for _, p := range paths {
					if path.Base(p) == compFile {
						if fc, err := s.store.GetFile(r.Context(), s.draftBranch, p); err == nil {
							setCSSHeaders()
							_, _ = w.Write(fc.Content)
							return
						}
					}
				}
			}
		}
		if resolved := s.getRenderer().ComponentStylePath(compName); resolved != "" {
			if info, err := os.Stat(resolved); err == nil && !info.IsDir() {
				setCSSHeaders()
				http.ServeFile(w, r, resolved)
				return
			}
		}
	}

	for _, repoPath := range []string{"site/styles" + cleanRel, "styles" + cleanRel} {
		if fc, err := s.store.GetFile(r.Context(), s.draftBranch, repoPath); err == nil {
			setCSSHeaders()
			_, _ = w.Write(fc.Content)
			return
		}
	}
	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	for _, localPath := range []string{
		filepath.Join(siteRoot, "styles", filepath.FromSlash(strings.TrimPrefix(cleanRel, "/"))),
		filepath.Join(".", "styles", filepath.FromSlash(strings.TrimPrefix(cleanRel, "/"))),
	} {
		if info, err := os.Stat(localPath); err == nil && !info.IsDir() {
			setCSSHeaders()
			http.ServeFile(w, r, localPath)
			return
		}
	}
	http.NotFound(w, r)
}

func formatBlockOptionLabel(name string) string {
	s := strings.NewReplacer("_", " ", "-", " ").Replace(strings.TrimSpace(name))
	parts := strings.Fields(s)
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	if len(parts) == 0 {
		return name
	}
	return strings.Join(parts, " ")
}

func (s *cmsServer) discoverBlockOptions(ctx context.Context, existing []content.SelectOption) []content.SelectOption {
	discovered := make(map[string]bool)
	addFromFilename := func(name string) {
		if !strings.HasSuffix(strings.ToLower(name), ".html") {
			return
		}
		base := strings.TrimSuffix(path.Base(name), filepath.Ext(name))
		if base != "" {
			discovered[base] = true
		}
	}

	// Discover from Draft Git store first
	for _, prefix := range []string{"site/templates/blocks", "templates/blocks"} {
		if files, err := s.store.ListFiles(ctx, s.draftBranch, prefix); err == nil {
			for _, f := range files {
				addFromFilename(f)
			}
		}
	}
	// Also discover from local templatesDir/blocks
	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	if entries, err := os.ReadDir(filepath.Join(tmplDir, "blocks")); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				addFromFilename(e.Name())
			}
		}
	}

	if len(discovered) == 0 {
		return existing
	}

	// Preserve existing labels/order for blocks that still exist, then append newly discovered blocks alphabetically.
	out := make([]content.SelectOption, 0, len(discovered))
	seen := make(map[string]bool, len(discovered))
	for _, opt := range existing {
		if discovered[opt.Value] && !seen[opt.Value] {
			out = append(out, opt)
			seen[opt.Value] = true
		}
	}
	var extra []string
	for name := range discovered {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		out = append(out, content.SelectOption{
			Label: formatBlockOptionLabel(name),
			Value: name,
		})
	}
	return out
}

func (s *cmsServer) discoverThemeOptions(ctx context.Context, existing []content.SelectOption) []content.SelectOption {
	byVal := make(map[string]content.SelectOption, len(existing))
	for _, opt := range existing {
		byVal[opt.Value] = opt
	}
	found := make(map[string]bool)
	addFromPath := func(p string) {
		if !strings.HasSuffix(strings.ToLower(p), ".css") {
			return
		}
		name := strings.TrimSuffix(path.Base(p), path.Ext(p))
		if name == "" {
			return
		}
		found[name] = true
		if _, ok := byVal[name]; !ok {
			parts := strings.Split(name, "-")
			for i := range parts {
				if len(parts[i]) > 0 {
					parts[i] = strings.ToUpper(parts[i][:1]) + parts[i][1:]
				}
			}
			byVal[name] = content.SelectOption{Label: strings.Join(parts, " "), Value: name}
		}
	}
	for _, dir := range []string{"site/styles/themes", "styles/themes"} {
		if paths, err := s.store.ListFiles(ctx, s.draftBranch, dir); err == nil {
			for _, p := range paths {
				addFromPath(p)
			}
		}
	}
	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	for _, localDir := range []string{filepath.Join(siteRoot, "styles", "themes"), filepath.Join(".", "styles", "themes")} {
		if entries, err := os.ReadDir(localDir); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					addFromPath(e.Name())
				}
			}
		}
	}
	if len(found) == 0 {
		return existing
	}
	var opts []content.SelectOption
	// Preserve order of existing options first, then append any newly discovered themes
	seen := make(map[string]bool)
	for _, opt := range existing {
		if found[opt.Value] {
			opts = append(opts, opt)
			seen[opt.Value] = true
		}
	}
	for name := range found {
		if !seen[name] {
			opts = append(opts, byVal[name])
		}
	}
	return opts
}

func (s *cmsServer) commitContext(r *http.Request) context.Context {
	if s.auth == nil || !s.auth.Enabled() {
		return r.Context()
	}
	sess, ok := s.auth.CurrentSession(r)
	if !ok || sess == nil || sess.Email == "" {
		return r.Context()
	}
	return gitstore.WithAuthor(r.Context(), gitstore.CommitAuthor{
		Name:  sess.Name,
		Email: sess.Email,
	})
}

func (s *cmsServer) userClaims(r *http.Request) map[string]any {
	if s.auth == nil {
		return nil
	}
	sess, ok := s.auth.CurrentSession(r)
	if !ok || sess == nil {
		return nil
	}
	return sess.Claims
}

func (s *cmsServer) checkSchemaAccess(ctx context.Context, r *http.Request, entityType string, requireWrite bool) (bool, error) {
	if s.auth == nil || !s.auth.Enabled() {
		return true, nil
	}
	schemas, err := s.loadDraftSchemas(ctx)
	if err != nil {
		return false, err
	}
	sc := content.FindSchema(schemas, entityType)
	if sc == nil {
		return false, nil
	}
	claims := s.userClaims(r)
	perms, err := s.loadAdminPermissions(ctx)
	if err != nil {
		return false, err
	}
	if !perms.AllowContentType(entityType, claims) {
		return false, nil
	}
	if !requireWrite {
		return sc.CanRead(claims), nil
	}
	return sc.CanWrite(claims), nil
}

func (s *cmsServer) handleGetSchemas(w http.ResponseWriter, r *http.Request) {
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	claims := s.userClaims(r)
	type schemaWithAccess struct {
		*content.Schema
		CanWrite bool `json:"can_write"`
	}

	visibleSchemas := make([]schemaWithAccess, 0, len(schemas))
	for _, sc := range schemas {
		if sc == nil {
			continue
		}
		if s.auth != nil && s.auth.Enabled() && !sc.CanRead(claims) {
			continue
		}
		cloned := *sc
		cloned.Fields = append([]content.SchemaField(nil), sc.Fields...)
		for i := range cloned.Fields {
			if cloned.Fields[i].Relation != "" {
				cloned.Fields[i].Options = site.RelationOptions(cloned.Fields[i].Relation)
			}
			if cloned.IsSingleton() && cloned.Fields[i].Name == "theme" {
				cloned.Fields[i].Options = s.discoverThemeOptions(r.Context(), cloned.Fields[i].Options)
			}
			if cloned.Fields[i].Type == "blocks" {
				cloned.Fields[i].Options = s.discoverBlockOptions(r.Context(), cloned.Fields[i].Options)
			}
		}
		canWrite := true
		if s.auth != nil && s.auth.Enabled() {
			canWrite = cloned.CanWrite(claims)
		}
		visibleSchemas = append(visibleSchemas, schemaWithAccess{
			Schema:   &cloned,
			CanWrite: canWrite,
		})
	}

	entities := make(map[string][]content.SelectOption, len(schemas))
	for _, sc := range schemas {
		if sc == nil {
			continue
		}
		if sc.IsSingleton() {
			entities[sc.Name] = []content.SelectOption{{Label: sc.LabelForLang(site.Settings.DefaultLanguage), Labels: sc.Labels, Value: "site"}}
		} else {
			entities[sc.Name] = site.RelationOptions(sc.Name)
		}
	}

	components, _ := s.loadDraftComponents(r.Context())
	if components == nil {
		components = []*content.Component{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"schemas":             visibleSchemas,
		"components":          components,
		"component_templates": s.getRenderer().ComponentTemplateSources(),
		"entities":            entities,
		"languages":           site.Settings.Languages,
		"default_language":    site.Settings.DefaultLanguage,
		"links":               site.LinkablePages(),
	})
}

func entityFilePath(schemas []*content.Schema, entityType, rawSlug string) (sc *content.Schema, filePath, slug string, isYAML bool, ok bool) {
	sc = content.FindSchema(schemas, entityType)
	if sc == nil {
		return nil, "", "", false, false
	}
	slug = media.Slugify(rawSlug)
	if sc.IsSingleton() {
		return sc, sc.SingletonFile(), "site", true, true
	}
	return sc, path.Join(sc.CleanFolder(), slug+".md"), slug, false, true
}

func (s *cmsServer) handleGetEntity(w http.ResponseWriter, r *http.Request) {
	entityType := r.PathValue("type")
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	_, filePath, slug, isYAML, ok := entityFilePath(schemas, entityType, r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown content type"})
		return
	}
	allowed, err := s.checkSchemaAccess(r.Context(), r, entityType, false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient claims to read this content type"})
		return
	}

	fc, err := s.store.GetFile(r.Context(), s.draftBranch, filePath)
	if err != nil {
		if errors.Is(err, gitstore.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "entity not found"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	var fm map[string]any
	var body string
	if isYAML {
		if err := yaml.Unmarshal(fc.Content, &fm); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	} else {
		fmBytes, mdBody, err := content.SplitFrontmatter(fc.Content)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if err := yaml.Unmarshal(fmBytes, &fm); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		body = mdBody
	}

	var translationLangs []string
	if !isYAML {
		if site, _, siteErr := s.loadDraftSite(r.Context()); siteErr == nil {
			if ent := site.Entities[entityType][slug]; ent != nil && len(ent.Translations) > 0 {
				for l := range ent.Translations {
					translationLangs = append(translationLangs, l)
				}
				sort.Strings(translationLangs)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"slug":         slug,
		"frontmatter":  fm,
		"body":         body,
		"translations": translationLangs,
	})
}

func (s *cmsServer) handleSaveEntity(w http.ResponseWriter, r *http.Request) {
	entityType := r.PathValue("type")
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	sc, filePath, slug, isYAML, ok := entityFilePath(schemas, entityType, r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown content type"})
		return
	}
	allowed, err := s.checkSchemaAccess(r.Context(), r, entityType, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient claims to write this content type"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
	defer r.Body.Close()

	var payload struct {
		Frontmatter map[string]any `json:"frontmatter"`
		Body        string         `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}

	var rawBytes []byte
	if isYAML {
		rawBytes, err = yaml.Marshal(payload.Frontmatter)
	} else {
		rawBytes, err = content.SerializeMarkdown(payload.Frontmatter, payload.Body)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	// Validate referential integrity and settings schema against current Draft state before committing
	_, files, err := s.loadDraftSite(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	files[filePath] = rawBytes
	if _, err := content.LoadFromFilesWithSchemas(files, schemas); err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}

	msg := fmt.Sprintf("cms: save %s", filePath)
	if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, filePath, rawBytes, msg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.patchDraftCacheFile(filePath, rawBytes)

	s.scheduleSearchRebuild(entitySearchScopes(sc, slug, langFromFrontmatter(payload.Frontmatter))...)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"path": filePath,
		"slug": slug,
	})
}

func (s *cmsServer) handlePreviewEntity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	entityType := r.PathValue("type")
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	sc, filePath, slug, isYAML, ok := entityFilePath(schemas, entityType, r.PathValue("slug"))
	if !ok || isYAML {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "preview is only supported for markdown content types"})
		return
	}
	allowed, err := s.checkSchemaAccess(r.Context(), r, entityType, false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "insufficient claims to read this content type"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
	defer r.Body.Close()

	var payload struct {
		Frontmatter map[string]any `json:"frontmatter"`
		Body        string         `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid JSON payload"})
		return
	}

	rawBytes, err := content.SerializeMarkdown(payload.Frontmatter, payload.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	_, files, err := s.loadDraftSite(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	previewFiles := make(map[string][]byte, len(files)+1)
	for k, v := range files {
		previewFiles[k] = v
	}
	previewFiles[filePath] = rawBytes

	previewSite, err := content.LoadFromFilesWithSchemas(previewFiles, schemas)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ent := previewSite.Entities[entityType][slug]
	if ent == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "entity not found in preview graph"})
		return
	}

	htmlBytes, err := s.getRenderer().RenderEntity(previewSite, ent, sc, false)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":    true,
		"html":  string(htmlBytes),
		"route": ent.Route,
		"title": ent.Title,
	})
}

func (s *cmsServer) handleDeleteEntity(w http.ResponseWriter, r *http.Request) {
	entityType := r.PathValue("type")
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	sc, filePath, slug, isYAML, ok := entityFilePath(schemas, entityType, r.PathValue("slug"))
	if !ok || isYAML {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot delete this content type"})
		return
	}
	allowed, err := s.checkSchemaAccess(r.Context(), r, entityType, true)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "insufficient claims to delete this content type"})
		return
	}

	err = s.store.CommitBatch(s.commitContext(r), s.draftBranch, []gitstore.BatchFile{
		{Path: filePath, Delete: true},
	}, fmt.Sprintf("cms: delete %s", filePath))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.deleteDraftCacheFile(filePath)

	s.scheduleSearchRebuild(entitySearchScopes(sc, slug, "")...)

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": filePath})
}

func (s *cmsServer) loadMediaManifest(ctx context.Context) ([]media.MediaItem, error) {
	if !s.devReload {
		s.mediaMu.RLock()
		if s.mediaLoaded {
			cp := make([]media.MediaItem, len(s.mediaItems))
			copy(cp, s.mediaItems)
			s.mediaMu.RUnlock()
			return cp, nil
		}
		s.mediaMu.RUnlock()
	}

	var items []media.MediaItem
	fc, err := s.store.GetFile(ctx, s.draftBranch, "site/content/media.yaml")
	if err != nil && errors.Is(err, gitstore.ErrNotFound) {
		fc, err = s.store.GetFile(ctx, s.draftBranch, "content/media.yaml")
	}
	if err == nil {
		items, err = media.ParseMediaManifest(fc.Content)
		if err != nil {
			return nil, err
		}
	} else if errors.Is(err, gitstore.ErrNotFound) {
		// One-time seed fallback from disk if site/content/media.yaml is not yet in Git
		siteRoot := siteRootFromTemplatesDir(s.templatesDir)
		items, _ = media.LoadOrScanMedia(filepath.Join(siteRoot, "media_lib"), filepath.Join(siteRoot, "content"))
	} else {
		return nil, err
	}

	s.mediaMu.Lock()
	s.mediaItems = items
	s.mediaLoaded = true
	cp := make([]media.MediaItem, len(items))
	copy(cp, items)
	s.mediaMu.Unlock()
	return cp, nil
}

func (s *cmsServer) updateMediaCache(items []media.MediaItem) {
	s.mediaMu.Lock()
	s.mediaItems = items
	s.mediaLoaded = true
	s.mediaMu.Unlock()
}

func (s *cmsServer) invalidateMediaCache() {
	s.mediaMu.Lock()
	s.mediaItems = nil
	s.mediaLoaded = false
	s.mediaMu.Unlock()
}

func (s *cmsServer) handleMediaList(w http.ResponseWriter, r *http.Request) {
	items, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	limit, _ := strconv.Atoi(q.Get("limit"))
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 24
	}

	var allowedBases map[string]bool
	if rawBases := strings.TrimSpace(q.Get("bases")); rawBases != "" {
		allowedBases = make(map[string]bool)
		for _, b := range strings.Split(rawBases, ",") {
			if clean := strings.TrimRight(strings.TrimSpace(b), "/"); clean != "" {
				allowedBases[clean] = true
			}
		}
	}

	paged := media.PaginateMedia(items, q.Get("q"), q.Get("kind"), allowedBases, page, limit)
	writeJSON(w, http.StatusOK, paged)
}

type mediaUsage struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"` // "content" | "template" | "style"
	Label   string `json:"label"`
	EditURL string `json:"edit_url,omitempty"`
}

func (s *cmsServer) findMediaUsages(ctx context.Context, base, mediaURL string) ([]mediaUsage, error) {
	needles := make([]string, 0, 3)
	addNeedle := func(v string) {
		clean := strings.TrimRight(strings.TrimSpace(v), "/")
		if clean == "" {
			return
		}
		for _, existing := range needles {
			if existing == clean {
				return
			}
		}
		needles = append(needles, clean)
	}
	addNeedle(base)
	addNeedle(mediaURL)
	if folderSlug := path.Base(strings.TrimRight(base, "/")); folderSlug != "" && folderSlug != "." && folderSlug != "/" {
		addNeedle(folderSlug)
	}
	if len(needles) == 0 {
		return nil, nil
	}

	needleBytes := make([][]byte, len(needles))
	for i, n := range needles {
		needleBytes[i] = []byte(n)
	}
	containsAny := func(raw []byte) bool {
		for _, n := range needleBytes {
			if bytes.Contains(raw, n) {
				return true
			}
		}
		return false
	}

	schemas, _ := s.loadDraftSchemas(ctx)
	byFolder := make(map[string]*content.Schema, len(schemas))
	for _, sc := range schemas {
		if sc != nil && !sc.IsSingleton() {
			byFolder[sc.CleanFolder()] = sc
		}
	}

	seenPaths := make(map[string]bool)
	var usages []mediaUsage
	addUsage := func(u mediaUsage) {
		if seenPaths[u.Path] {
			return
		}
		seenPaths[u.Path] = true
		usages = append(usages, u)
	}

	checkContentFile := func(p string, raw []byte) {
		if p == "site/content/media.yaml" || p == "content/media.yaml" {
			return
		}
		if !containsAny(raw) {
			return
		}
		label := p
		editURL := ""
		if sc, ok := byFolder[path.Dir(p)]; ok && strings.HasSuffix(p, ".md") {
			slug := strings.TrimSuffix(path.Base(p), ".md")
			label = fmt.Sprintf("%s: %s", sc.LabelForLang(""), slug)
			editURL = fmt.Sprintf("/admin/entities/%s/edit/%s", sc.Name, slug)
		} else if p == "site/content/settings.yaml" || p == "content/settings.yaml" {
			label = fmt.Sprintf("Site Settings (%s)", p)
			editURL = "/admin/settings/"
		}
		addUsage(mediaUsage{Path: p, Kind: "content", Label: label, EditURL: editURL})
	}

	// 1. Scan all site/content/ (and legacy content/) files in Draft (excluding media.yaml itself).
	// For remote Git stores (GitLab/GitHub/Forgejo), scan the in-memory Draft cache instead of
	// making hundreds of sequential HTTP GetFile requests on every click.
	if isRemoteGitStore(s.store) {
		s.draftCacheMu.RLock()
		loaded := s.draftCacheLoaded
		s.draftCacheMu.RUnlock()
		if !loaded {
			_, _, _ = s.loadDraftSite(ctx)
		}
		s.draftCacheMu.RLock()
		for p, raw := range s.draftCacheFiles {
			if strings.HasPrefix(p, "site/content/") || strings.HasPrefix(p, "content/") {
				checkContentFile(p, raw)
			}
		}
		s.draftCacheMu.RUnlock()
	} else {
		for _, contentRoot := range []string{"site/content", "content"} {
			if contentPaths, err := s.store.ListFiles(ctx, s.draftBranch, contentRoot); err == nil {
				for _, p := range contentPaths {
					if p == "site/content/media.yaml" || p == "content/media.yaml" {
						continue
					}
					fc, err := s.store.GetFile(ctx, s.draftBranch, p)
					if err != nil {
						continue
					}
					checkContentFile(p, fc.Content)
				}
			}
		}
	}

	// 2. Scan all site/templates/, site/components/, and site/styles/ files.
	// Remote Git stores already hydrate these directories to local disk at startup and on sync,
	// so scanning local disk avoids sequential remote HTTP calls per file.
	if !isRemoteGitStore(s.store) {
		for _, tmplRoot := range []string{"site/templates", "site/components", "site/widgets", "templates"} {
			if tmplPaths, err := s.store.ListFiles(ctx, s.draftBranch, tmplRoot); err == nil {
				for _, p := range tmplPaths {
					if !strings.HasSuffix(p, ".html") && !strings.HasSuffix(p, ".css") {
						continue
					}
					fc, err := s.store.GetFile(ctx, s.draftBranch, p)
					if err != nil || !containsAny(fc.Content) {
						continue
					}
					kind := "template"
					editURL := "/admin/templates/"
					if strings.HasPrefix(p, "site/components/") || strings.HasPrefix(p, "site/widgets/") {
						editURL = "/admin/components/"
						if strings.HasSuffix(p, ".css") {
							kind = "style"
						}
					}
					addUsage(mediaUsage{Path: p, Kind: kind, Label: p, EditURL: editURL})
				}
			}
		}
		for _, styleRoot := range []string{"site/styles", "styles"} {
			if stylePaths, err := s.store.ListFiles(ctx, s.draftBranch, styleRoot); err == nil {
				for _, p := range stylePaths {
					if !strings.HasSuffix(p, ".css") {
						continue
					}
					fc, err := s.store.GetFile(ctx, s.draftBranch, p)
					if err != nil || !containsAny(fc.Content) {
						continue
					}
					addUsage(mediaUsage{Path: p, Kind: "style", Label: p, EditURL: "/admin/css/"})
				}
			}
		}
	}

	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	siteRoot := siteRootFromTemplatesDir(tmplDir)
	_ = filepath.WalkDir(tmplDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasSuffix(d.Name(), ".html") && !strings.HasSuffix(d.Name(), ".css")) {
			return nil
		}
		rel, err := filepath.Rel(tmplDir, full)
		if err != nil {
			return nil
		}
		repoPath := "site/templates/" + filepath.ToSlash(rel)
		if seenPaths[repoPath] {
			return nil
		}
		if raw, err := os.ReadFile(full); err == nil && containsAny(raw) {
			kind := "template"
			if strings.HasSuffix(repoPath, ".css") {
				kind = "style"
			}
			addUsage(mediaUsage{Path: repoPath, Kind: kind, Label: repoPath, EditURL: "/admin/templates/"})
		}
		return nil
	})

	for _, sub := range []string{"components", "widgets"} {
		bundleDir := filepath.Join(siteRoot, sub)
		repoPrefix := "site/" + sub + "/"
		_ = filepath.WalkDir(bundleDir, func(full string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || (!strings.HasSuffix(d.Name(), ".html") && !strings.HasSuffix(d.Name(), ".css")) {
				return nil
			}
			rel, err := filepath.Rel(bundleDir, full)
			if err != nil {
				return nil
			}
			repoPath := repoPrefix + filepath.ToSlash(rel)
			if seenPaths[repoPath] {
				return nil
			}
			if raw, err := os.ReadFile(full); err == nil && containsAny(raw) {
				kind := "template"
				if strings.HasSuffix(repoPath, ".css") {
					kind = "style"
				}
				addUsage(mediaUsage{Path: repoPath, Kind: kind, Label: repoPath, EditURL: "/admin/components/"})
			}
			return nil
		})
	}

	stylesDir := filepath.Join(siteRoot, "styles")
	_ = filepath.WalkDir(stylesDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".css") {
			return nil
		}
		rel, err := filepath.Rel(stylesDir, full)
		if err != nil {
			return nil
		}
		repoPath := "site/styles/" + filepath.ToSlash(rel)
		if seenPaths[repoPath] {
			return nil
		}
		if raw, err := os.ReadFile(full); err == nil && containsAny(raw) {
			addUsage(mediaUsage{Path: repoPath, Kind: "style", Label: repoPath, EditURL: "/admin/css/"})
		}
		return nil
	})

	sort.Slice(usages, func(i, j int) bool {
		return usages[i].Path < usages[j].Path
	})

	return usages, nil
}

func (s *cmsServer) handleMediaReferences(w http.ResponseWriter, r *http.Request) {
	targetBase := strings.TrimSpace(r.URL.Query().Get("base"))
	if targetBase == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing media base"})
		return
	}
	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	normTarget := strings.TrimRight(targetBase, "/")
	var matched *media.MediaItem
	for i := range existing {
		if strings.TrimRight(existing[i].Base, "/") == normTarget || (existing[i].URL != "" && strings.TrimRight(existing[i].URL, "/") == normTarget) {
			matched = &existing[i]
			break
		}
	}
	if matched == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media item not found"})
		return
	}
	usages, err := s.findMediaUsages(r.Context(), matched.Base, matched.URL)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if usages == nil {
		usages = []mediaUsage{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"base":   matched.Base,
		"usages": usages,
	})
}

func (s *cmsServer) handleMediaUpdate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var payload struct {
		Base        string  `json:"base"`
		Title       *string `json:"title"`
		Description *string `json:"description"`
		Alt         *string `json:"alt"`
		Credit      *string `json:"credit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json payload"})
		return
	}
	targetBase := strings.TrimRight(strings.TrimSpace(payload.Base), "/")
	if targetBase == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing media base"})
		return
	}

	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	updated := make([]media.MediaItem, len(existing))
	copy(updated, existing)
	foundIdx := -1
	for i := range updated {
		if strings.TrimRight(updated[i].Base, "/") == targetBase || (updated[i].URL != "" && strings.TrimRight(updated[i].URL, "/") == targetBase) {
			foundIdx = i
			break
		}
	}
	if foundIdx < 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media item not found"})
		return
	}

	if payload.Title != nil {
		updated[foundIdx].Title = strings.TrimSpace(*payload.Title)
	}
	if payload.Description != nil {
		updated[foundIdx].Description = strings.TrimSpace(*payload.Description)
	}
	if payload.Alt != nil {
		updated[foundIdx].Alt = strings.TrimSpace(*payload.Alt)
	}
	if payload.Credit != nil {
		updated[foundIdx].Credit = strings.TrimSpace(*payload.Credit)
	}

	manifestBytes, err := media.MarshalMediaManifest(updated)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	commitMsg := fmt.Sprintf("media: update metadata for %s", updated[foundIdx].Base)
	if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	s.updateMediaCache(updated)
	s.scheduleSearchRebuild("media")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"item": updated[foundIdx],
	})
}

func (s *cmsServer) handleMediaDelete(w http.ResponseWriter, r *http.Request) {
	targetBase := strings.TrimSpace(r.URL.Query().Get("base"))
	if targetBase == "" && r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		var payload struct {
			Base string `json:"base"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		targetBase = strings.TrimSpace(payload.Base)
	}
	if targetBase == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing media base"})
		return
	}

	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	updated, removed := media.RemoveMediaItem(existing, targetBase)
	if removed == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media item not found"})
		return
	}

	// Refuse deletion if the media item is referenced anywhere in content/, templates/, or styles/
	usages, err := s.findMediaUsages(r.Context(), removed.Base, removed.URL)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if len(usages) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"ok":     false,
			"in_use": true,
			"error":  "media is currently in use",
			"usages": usages,
		})
		return
	}

	folderSlug := path.Base(strings.TrimRight(removed.Base, "/"))
	var filenames []string
	if removed.Filename != "" {
		filenames = append(filenames, removed.Filename)
	}
	for _, width := range removed.Widths {
		filenames = append(filenames, fmt.Sprintf("%dw.webp", width))
	}

	storageMode := "local"
	if s.mediaStore != nil {
		storageMode = s.mediaStore.Mode()
		if err := s.mediaStore.DeleteMedia(r.Context(), folderSlug, filenames); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}

	manifestBytes, err := media.MarshalMediaManifest(updated)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	commitMsg := fmt.Sprintf("media: delete %s (%s)", removed.Base, storageMode)
	if storageMode == "local" || storageMode == "git" {
		batch := make([]gitstore.BatchFile, 0, len(filenames)+1)
		for _, mediaPrefix := range []string{"site/media_lib", "media_lib"} {
			if existingFiles, err := s.store.ListFiles(r.Context(), s.draftBranch, path.Join(mediaPrefix, folderSlug)); err == nil {
				for _, fp := range existingFiles {
					batch = append(batch, gitstore.BatchFile{Path: fp, Delete: true})
				}
			}
		}
		batch = append(batch, gitstore.BatchFile{Path: "site/content/media.yaml", Content: manifestBytes})
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, commitMsg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	} else {
		if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}

	s.updateMediaCache(updated)
	s.scheduleSearchRebuild("media")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"deleted": removed.Base,
	})
}

func (s *cmsServer) handleAdminMedia(w http.ResponseWriter, r *http.Request) {
	site, _, err := s.loadDraftSite(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	html, err := s.getRenderer().RenderAdminMedia(site, visible, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleMediaUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20) // 32 MiB max batch upload
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "upload exceeds limit or invalid multipart form"})
		return
	}

	slug := r.FormValue("slug")
	alt := r.FormValue("alt")

	// 1. Check if client provided pre-converted WebP variants from client-side WebAssembly
	variants, hashSeed := parseMultipartVariants(r)

	if len(variants) > 0 {
		if slug == "" {
			slug = "image"
		}
		item, batchFiles, err := media.PrepareMediaBatch(slug, alt, hashSeed, variants)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		folderSlug := path.Base(item.Base)
		storageMode := "local"
		if s.mediaStore != nil {
			storageMode = s.mediaStore.Mode()
		}

		// Store binaries in configured storage backend (local disk, S3, or SFTP)
		if s.mediaStore != nil {
			publicBase, err := s.mediaStore.StoreVariants(r.Context(), folderSlug, variants)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			item.Base = publicBase
		}

		// Update content/media.yaml metadata manifest on Draft branch
		existing, err := s.loadMediaManifest(r.Context())
		if err != nil {
			existing = nil
		}
		updated := media.UpsertMediaItem(existing, *item)
		manifestBytes, err := media.MarshalMediaManifest(updated)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		commitMsg := fmt.Sprintf("media: upload responsive WebP variants %s (%s)", item.Base, storageMode)
		if storageMode == "local" || storageMode == "git" {
			// Local / Git mode: commit variants + content/media.yaml together to Draft
			batchFiles = append(batchFiles, gitstore.BatchFile{
				Path:    "site/content/media.yaml",
				Content: manifestBytes,
			})
			if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batchFiles, commitMsg); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		} else {
			// S3 / SFTP mode: binaries live off-Git; commit only lightweight content/media.yaml
			if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}

		s.updateMediaCache(updated)
		s.scheduleSearchRebuild("media")

		writeJSON(w, http.StatusOK, map[string]any{
			"base":       item.Base,
			"widths":     item.Widths,
			"alt":        item.Alt,
			"slug":       item.Slug,
			"created_at": item.CreatedAt,
			"storage":    storageMode,
		})
		return
	}

	// 2. Document / non-image file upload (PDF, DOCX, XLSX, CSV, ZIP, SVG, etc.) or raw image fallback
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file or variant files in upload"})
		return
	}
	defer file.Close()

	raw, err := io.ReadAll(io.LimitReader(file, 32<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read uploaded file"})
		return
	}

	if slug == "" {
		slug = strings.TrimSuffix(header.Filename, filepath.Ext(header.Filename))
	}

	// Non-image documents/media files (PDF, DOCX, XLSX, etc.)
	if ok, defaultMIME := media.IsAllowedDocumentFilename(header.Filename); ok {
		item, batchFiles, err := media.PrepareFileBatch(slug, alt, header.Filename, defaultMIME, raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}

		folderSlug := path.Base(item.Base)
		storageMode := "local"
		if s.mediaStore != nil {
			storageMode = s.mediaStore.Mode()
			publicURL, err := s.mediaStore.StoreFile(r.Context(), folderSlug, item.Filename, item.MimeType, raw)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
			item.URL = publicURL
			item.Base = strings.TrimSuffix(publicURL, "/"+item.Filename)
		}

		existing, err := s.loadMediaManifest(r.Context())
		if err != nil {
			existing = nil
		}
		updated := media.UpsertMediaItem(existing, *item)
		manifestBytes, err := media.MarshalMediaManifest(updated)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}

		commitMsg := fmt.Sprintf("media: upload file %s (%s)", item.Filename, storageMode)
		if storageMode == "local" || storageMode == "git" {
			batchFiles = append(batchFiles, gitstore.BatchFile{
				Path:    "site/content/media.yaml",
				Content: manifestBytes,
			})
			if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batchFiles, commitMsg); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		} else {
			if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		}

		s.updateMediaCache(updated)
		s.scheduleSearchRebuild("media")

		writeJSON(w, http.StatusOK, map[string]any{
			"base":       item.Base,
			"url":        item.URL,
			"kind":       item.Kind,
			"filename":   item.Filename,
			"mime_type":  item.MimeType,
			"size":       item.Size,
			"alt":        item.Alt,
			"slug":       item.Slug,
			"created_at": item.CreatedAt,
			"storage":    storageMode,
		})
		return
	}

	res, err := media.ProcessImage(raw, slug, alt)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	folderSlug := path.Base(res.Asset.Base)
	storageMode := "local"
	if s.mediaStore != nil {
		storageMode = s.mediaStore.Mode()
		var procVariants []media.VariantFile
		for _, bf := range res.Files {
			name := path.Base(bf.Path)
			if strings.HasSuffix(name, "w.webp") {
				if wVal, convErr := strconv.Atoi(strings.TrimSuffix(name, "w.webp")); convErr == nil && wVal > 0 {
					procVariants = append(procVariants, media.VariantFile{Width: wVal, Content: bf.Content})
				}
			}
		}
		publicBase, storeErr := s.mediaStore.StoreVariants(r.Context(), folderSlug, procVariants)
		if storeErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": storeErr.Error()})
			return
		}
		res.Asset.Base = publicBase
	}

	mediaItem := media.MediaItem{
		Base:      res.Asset.Base,
		Widths:    res.Asset.Widths,
		Alt:       res.Asset.Alt,
		Slug:      media.Slugify(slug),
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}

	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		existing = nil
	}
	updated := media.UpsertMediaItem(existing, mediaItem)
	manifestBytes, err := media.MarshalMediaManifest(updated)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	commitMsg := fmt.Sprintf("media: upload responsive WebP %s (%s)", res.Asset.Base, storageMode)
	if storageMode == "local" || storageMode == "git" {
		batch := append(res.Files, gitstore.BatchFile{
			Path:    "site/content/media.yaml",
			Content: manifestBytes,
		})
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, commitMsg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	} else {
		if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}

	s.updateMediaCache(updated)
	s.scheduleSearchRebuild("media")

	writeJSON(w, http.StatusOK, res.Asset)
}

func parseMultipartVariants(r *http.Request) ([]media.VariantFile, []byte) {
	if r.MultipartForm == nil {
		return nil, nil
	}
	var variants []media.VariantFile
	var hashSeed []byte
	for key, headers := range r.MultipartForm.File {
		for _, hdr := range headers {
			name := hdr.Filename
			width := 0
			if idx := strings.Index(name, "w.webp"); idx > 0 {
				width, _ = strconv.Atoi(name[:idx])
			} else if idx := strings.Index(key, "variant_"); idx >= 0 {
				wStr := strings.TrimSuffix(strings.TrimPrefix(key, "variant_"), "w")
				width, _ = strconv.Atoi(wStr)
			}
			if width <= 0 {
				continue
			}

			f, err := hdr.Open()
			if err != nil {
				continue
			}
			data, err := io.ReadAll(io.LimitReader(f, 16<<20))
			f.Close()
			if err != nil || len(data) == 0 {
				continue
			}

			if len(hashSeed) == 0 {
				hashSeed = data
			}
			variants = append(variants, media.VariantFile{
				Width:   width,
				Content: data,
			})
		}
	}
	return variants, hashSeed
}

func (s *cmsServer) commitMediaBatch(r *http.Request, updated []media.MediaItem, batchFiles []gitstore.BatchFile, storageMode, commitMsg string) error {
	manifestBytes, err := media.MarshalMediaManifest(updated)
	if err != nil {
		return err
	}
	if storageMode == "local" || storageMode == "git" {
		files := make([]gitstore.BatchFile, 0, len(batchFiles)+1)
		files = append(files, batchFiles...)
		files = append(files, gitstore.BatchFile{
			Path:    "site/content/media.yaml",
			Content: manifestBytes,
		})
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, files, commitMsg); err != nil {
			return err
		}
	} else {
		if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, "site/content/media.yaml", manifestBytes, commitMsg); err != nil {
			return err
		}
	}
	s.updateMediaCache(updated)
	s.scheduleSearchRebuild("media")
	return nil
}

func (s *cmsServer) handleMediaReplace(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<20) // 32 MiB max replace upload
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "upload exceeds limit or invalid multipart form"})
		return
	}

	targetBase := strings.TrimRight(strings.TrimSpace(r.FormValue("base")), "/")
	if targetBase == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing media base"})
		return
	}

	existing, err := s.loadMediaManifest(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var existingItem *media.MediaItem
	for i := range existing {
		if strings.TrimRight(existing[i].Base, "/") == targetBase || (existing[i].URL != "" && strings.TrimRight(existing[i].URL, "/") == targetBase) {
			existingItem = &existing[i]
			break
		}
	}
	if existingItem == nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "media item not found"})
		return
	}

	folderSlug := path.Base(strings.TrimRight(existingItem.Base, "/"))
	variants, _ := parseMultipartVariants(r)
	storageMode := "local"
	if s.mediaStore != nil {
		storageMode = s.mediaStore.Mode()
	}

	if existingItem.EffectiveKind() == "image" {
		var updatedItem *media.MediaItem
		var batchFiles []gitstore.BatchFile

		if len(variants) > 0 {
			updatedItem, batchFiles, err = media.PrepareReplaceMediaBatch(*existingItem, variants)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		} else {
			file, header, fErr := r.FormFile("file")
			if fErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing image file or variant files"})
				return
			}
			defer file.Close()
			if ok, _ := media.IsAllowedDocumentFilename(header.Filename); ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "existing asset is an image; upload a raster image (JPEG, PNG, WebP, GIF) to overwrite it"})
				return
			}
			raw, rErr := io.ReadAll(io.LimitReader(file, 32<<20))
			if rErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read uploaded file"})
				return
			}
			updatedItem, variants, batchFiles, err = media.ProcessImageInFolder(raw, *existingItem)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}

		if s.mediaStore != nil {
			publicBase, storeErr := s.mediaStore.StoreVariants(r.Context(), folderSlug, variants)
			if storeErr != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": storeErr.Error()})
				return
			}
			updatedItem.Base = publicBase
		}

		newWidths := make(map[int]bool, len(updatedItem.Widths))
		for _, wVal := range updatedItem.Widths {
			newWidths[wVal] = true
		}
		var obsoleteFilenames []string
		for _, oldW := range existingItem.Widths {
			if !newWidths[oldW] {
				obsoleteFilenames = append(obsoleteFilenames, fmt.Sprintf("%dw.webp", oldW))
			}
		}

		if storageMode == "local" || storageMode == "git" {
			keepPaths := make(map[string]bool, len(batchFiles))
			for _, bf := range batchFiles {
				keepPaths[bf.Path] = true
			}
			for _, mediaPrefix := range []string{"site/media_lib", "media_lib"} {
				if oldFiles, listErr := s.store.ListFiles(r.Context(), s.draftBranch, path.Join(mediaPrefix, folderSlug)); listErr == nil {
					for _, fp := range oldFiles {
						if !keepPaths[fp] {
							batchFiles = append(batchFiles, gitstore.BatchFile{Path: fp, Delete: true})
						}
					}
				}
			}
			if ls, ok := s.mediaStore.(*media.LocalStorage); ok {
				for _, fn := range obsoleteFilenames {
					_ = os.Remove(filepath.Join(ls.MediaDir, folderSlug, fn))
				}
			}
		} else if s.mediaStore != nil && len(obsoleteFilenames) > 0 {
			if delErr := s.mediaStore.DeleteMedia(r.Context(), folderSlug, obsoleteFilenames); delErr != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": delErr.Error()})
				return
			}
		}

		updated := media.UpsertMediaItem(existing, *updatedItem)
		commitMsg := fmt.Sprintf("media: replace image %s (%s)", updatedItem.Base, storageMode)
		if err := s.commitMediaBatch(r, updated, batchFiles, storageMode, commitMsg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"item":    updatedItem,
			"storage": storageMode,
		})
		return
	}

	// Overwrite existing document / non-image file in place
	if len(variants) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "existing asset is a document; upload a matching document file to overwrite it"})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file in replace upload"})
		return
	}
	defer file.Close()

	raw, err := io.ReadAll(io.LimitReader(file, 32<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read uploaded file"})
		return
	}

	updatedItem, batchFiles, err := media.PrepareReplaceFileBatch(*existingItem, header.Filename, raw)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}

	if s.mediaStore != nil {
		publicURL, storeErr := s.mediaStore.StoreFile(r.Context(), folderSlug, updatedItem.Filename, updatedItem.MimeType, raw)
		if storeErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": storeErr.Error()})
			return
		}
		updatedItem.URL = publicURL
		updatedItem.Base = strings.TrimSuffix(publicURL, "/"+updatedItem.Filename)
	}

	updated := media.UpsertMediaItem(existing, *updatedItem)
	commitMsg := fmt.Sprintf("media: replace file %s (%s)", updatedItem.Filename, storageMode)
	if err := s.commitMediaBatch(r, updated, batchFiles, storageMode, commitMsg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"item":    updatedItem,
		"storage": storageMode,
	})
}

// isCMSManagedPath reports whether a repository path belongs to CMS-editable
// site content/assets (excluding application Go code, frontend build sources,
// admin templates, CI/CD pipelines, and docs).
func isCMSManagedPath(p string) bool {
	clean := strings.TrimPrefix(path.Clean("/"+p), "/")
	for _, prefix := range []string{"site/", "static/", "content/", "schemas/", "templates/", "styles/", "media_lib/"} {
		if strings.HasPrefix(clean, prefix) {
			return true
		}
	}
	return false
}

func (s *cmsServer) handleReviewDiff(w http.ResponseWriter, r *http.Request) {
	diff, err := s.store.CompareBranches(r.Context(), s.liveBranch, s.draftBranch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	filtered := *diff
	filtered.Files = make([]gitstore.DiffFile, 0, len(diff.Files))
	for _, f := range diff.Files {
		if isCMSManagedPath(f.Path) {
			filtered.Files = append(filtered.Files, f)
		}
	}
	if len(filtered.Files) == 0 {
		filtered.AheadBy = 0
	}
	writeJSON(w, http.StatusOK, &filtered)
}

func (s *cmsServer) handleReviewPublish(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	defer r.Body.Close()

	var req struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if strings.TrimSpace(req.Title) == "" {
		req.Title = fmt.Sprintf("CMS Publish: %s -> %s", s.draftBranch, s.liveBranch)
	}

	if email := s.currentUserEmail(r); email != "" {
		attribution := fmt.Sprintf("Published by %s", email)
		if strings.TrimSpace(req.Body) == "" {
			req.Body = attribution
		} else {
			req.Body = strings.TrimSpace(req.Body) + "\n\n" + attribution
		}
	}

	pr, err := s.store.CreateAndMergePR(s.commitContext(r), s.draftBranch, s.liveBranch, req.Title, req.Body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, pr)
}

func isPermissionsFile(cleanPath string) bool {
	low := strings.ToLower(strings.TrimSpace(cleanPath))
	return low == "site/content/permissions.yaml" || low == "content/permissions.yaml"
}

func (s *cmsServer) handleReviewRevert(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	defer r.Body.Close()

	var req struct {
		Paths []string `json:"paths"`
		All   bool     `json:"all"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	if !req.All && len(req.Paths) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "paths or all=true is required"})
		return
	}

	diff, err := s.store.CompareBranches(r.Context(), s.liveBranch, s.draftBranch)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	pendingSet := make(map[string]bool, len(diff.Files))
	pendingOrder := make([]string, 0, len(diff.Files))
	for _, f := range diff.Files {
		clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(f.Path)), "/")
		if clean == "" || clean == "." || !isCMSManagedPath(clean) || isPermissionsFile(clean) {
			continue
		}
		if !pendingSet[clean] {
			pendingSet[clean] = true
			pendingOrder = append(pendingOrder, clean)
		}
	}

	var targetPaths []string
	if req.All {
		targetPaths = pendingOrder
		if len(targetPaths) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":       true,
				"reverted": []string{},
				"count":    0,
			})
			return
		}
	} else {
		seen := make(map[string]bool, len(req.Paths))
		targetPaths = make([]string, 0, len(req.Paths))
		for _, raw := range req.Paths {
			if strings.Contains(raw, "\\") || strings.Contains(raw, "..") {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid file path"})
				return
			}
			clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(raw)), "/")
			if clean == "" || clean == "." || !isCMSManagedPath(clean) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or unmanaged file path"})
				return
			}
			if isPermissionsFile(clean) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "permissions.yaml cannot be reverted via review API"})
				return
			}
			if !pendingSet[clean] {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "path is not in pending Draft changes"})
				return
			}
			if !seen[clean] {
				seen[clean] = true
				targetPaths = append(targetPaths, clean)
			}
		}
	}

	batch := make([]gitstore.BatchFile, 0, len(targetPaths))
	for _, cleanPath := range targetPaths {
		liveFC, err := s.store.GetFile(r.Context(), s.liveBranch, cleanPath)
		if errors.Is(err, gitstore.ErrNotFound) {
			batch = append(batch, gitstore.BatchFile{Path: cleanPath, Delete: true})
			continue
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		batch = append(batch, gitstore.BatchFile{Path: cleanPath, Content: liveFC.Content})
	}

	msg := fmt.Sprintf("revert: %d file(s) to %s", len(targetPaths), s.liveBranch)
	if len(targetPaths) == 1 {
		msg = fmt.Sprintf("revert: %s to %s", targetPaths[0], s.liveBranch)
	}
	if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	s.applyRevertedBatchEffects(r.Context(), batch)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"reverted": targetPaths,
		"count":    len(targetPaths),
	})
}

func (s *cmsServer) applyRevertedBatchEffects(ctx context.Context, batch []gitstore.BatchFile) {
	var needsSearchRebuild, needsRendererReload, needsFrontendRebuild, needsSchemaReload bool

	for _, bf := range batch {
		isAsset := isHydratedAssetPath(bf.Path)
		dir := path.Dir(bf.Path)
		isSchema := (dir == "site/schemas" || dir == "schemas") && (strings.HasSuffix(bf.Path, ".yaml") || strings.HasSuffix(bf.Path, ".yml"))
		isMediaManifest := strings.EqualFold(bf.Path, "site/content/media.yaml") || strings.EqualFold(bf.Path, "content/media.yaml")
		isContent := strings.HasPrefix(bf.Path, "site/content/") || strings.HasPrefix(bf.Path, "content/")
		isComponentTS := (strings.HasPrefix(bf.Path, "site/components/") || strings.HasPrefix(bf.Path, "site/widgets/")) && strings.HasSuffix(strings.ToLower(bf.Path), ".ts")

		if bf.Delete {
			if isAsset {
				if isRemoteGitStore(s.store) {
					_ = os.Remove(filepath.Join(s.assetRootDir(), filepath.FromSlash(bf.Path)))
				}
				needsRendererReload = true
				if isComponentTS {
					needsFrontendRebuild = true
				}
			}
			if isMediaManifest {
				s.invalidateMediaCache()
				needsSearchRebuild = true
			} else if isSchema {
				s.deleteDraftCacheFile(bf.Path)
				needsSchemaReload = true
				needsSearchRebuild = true
			} else if isContent {
				s.deleteDraftCacheFile(bf.Path)
				needsSearchRebuild = true
			}
			continue
		}

		if isAsset {
			s.syncLocalAssetAndReload(ctx, bf.Path, bf.Content)
			if isComponentTS {
				needsFrontendRebuild = true
			}
		}
		if isMediaManifest {
			s.invalidateMediaCache()
			needsSearchRebuild = true
		} else if isSchema {
			s.patchDraftCacheFile(bf.Path, bf.Content)
			needsSchemaReload = true
			needsSearchRebuild = true
		} else if isContent {
			s.patchDraftCacheFile(bf.Path, bf.Content)
			needsSearchRebuild = true
		}
	}

	if needsSchemaReload {
		if schemas, err := s.loadDraftSchemas(ctx); err == nil {
			s.getRenderer().SetSchemas(schemas)
		}
	}
	if needsRendererReload {
		_ = s.reloadRenderer(ctx)
	}
	if needsFrontendRebuild {
		s.triggerFrontendRebuild()
	}
	if needsSearchRebuild {
		s.scheduleSearchRebuild("*")
	}
}

func buildProviderFromEnv(siteDir, liveBranch string) (gitstore.Provider, error) {
	providerName := strings.ToLower(strings.TrimSpace(os.Getenv("GIT_PROVIDER")))
	token := os.Getenv("GIT_TOKEN")
	siteSubDirs := []string{"content", "schemas", "styles", "templates", "components", "widgets", "static"}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("MEDIA_STORAGE")), "git") {
		siteSubDirs = append(siteSubDirs, "media_lib")
	}
	formsMode := strings.ToLower(strings.TrimSpace(os.Getenv("FORMS_STORAGE")))
	if formsMode == "" || formsMode == "local" || formsMode == "git" {
		siteSubDirs = append(siteSubDirs, "forms")
	}
	if providerName == "memory" {
		trackedDirs := make([]string, len(siteSubDirs))
		for i, d := range siteSubDirs {
			trackedDirs[i] = "site/" + d
		}
		log.Println("GIT_PROVIDER=memory; running in in-memory Draft/Live mode seeded from local repo")
		return gitstore.NewMemoryProvider(trackedDirs...)
	}
	if providerName == "" || providerName == "local" || token == "" {
		if strings.TrimSpace(siteDir) == "" {
			siteDir = "./site"
		}
		log.Printf("GIT_PROVIDER or GIT_TOKEN not set; running in local filesystem dev mode rooted at %s (snapshotting %v into initial Live baseline...)", siteDir, siteSubDirs)
		localStore, err := gitstore.NewLocalFSProvider(siteDir, liveBranch, siteSubDirs...)
		if err != nil {
			return nil, err
		}
		return gitstore.NewSitePrefixProvider(localStore, ""), nil
	}
	sitePrefix := strings.TrimSpace(os.Getenv("GIT_SITE_PREFIX"))
	log.Printf("gitstore: initializing remote provider=%s owner=%s repo=%s site_prefix=%q", providerName, os.Getenv("GIT_OWNER"), os.Getenv("GIT_REPO"), sitePrefix)
	remote, err := gitstore.NewProvider(gitstore.Config{
		Provider:    providerName,
		BaseURL:     os.Getenv("GIT_BASE_URL"),
		Token:       token,
		Owner:       os.Getenv("GIT_OWNER"),
		Repo:        os.Getenv("GIT_REPO"),
		AuthorName:  os.Getenv("GIT_AUTHOR_NAME"),
		AuthorEmail: os.Getenv("GIT_AUTHOR_EMAIL"),
	})
	if err != nil {
		return nil, err
	}
	return gitstore.NewSitePrefixProvider(remote, sitePrefix), nil
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func main() {
	siteDir := flag.String("site", envOrDefault("SITE_DIR", "./site"), "Path to site directory (content, schemas, templates, styles, components, media_lib)")
	devMode := flag.Bool("dev", strings.EqualFold(os.Getenv("DEV_RELOAD"), "true"), "Enable live template, Vite manifest, and media manifest reload on change")
	aiBotEnabled := flag.Bool("ai-bot", !strings.EqualFold(strings.TrimSpace(os.Getenv("AI_BOT_ENABLED")), "false"), "Enable AI RAG chatbot widget in live Draft preview")
	clientRouterEnabled := flag.Bool("client-router", strings.EqualFold(strings.TrimSpace(os.Getenv("CLIENT_ROUTER_ENABLED")), "true"), "Enable client-side SPA router (replaces page body on navigation)")
	oidcEnabled := flag.Bool("oidc", strings.EqualFold(os.Getenv("OIDC_ENABLED"), "true"), "Enable OIDC authentication (e.g. Entra ID) and claim-based RBAC for CMS Admin")
	pagefindAuto := flag.Bool("pagefind-auto", !strings.EqualFold(os.Getenv("PAGEFIND_AUTO_REBUILD"), "false"), "Automatically rebuild dirty Pagefind search scopes on Draft saves/uploads")
	pagefindOutDir := flag.String("pagefind-out", envOrDefault("PAGEFIND_OUT_DIR", "./dist"), "Output directory containing pagefind/ indexes for Draft")
	siteAPIURL := flag.String("site-api-url", os.Getenv("SITE_API_URL"), "Base URL of the separate cmd/api service (used by Draft Admin for Draft form submissions and local dev /api/* proxying)")
	botAPIURL := flag.String("bot-api-url", os.Getenv("BOT_API_URL"), "Optional base URL of the separate cmd/bot container (e.g. http://127.0.0.1:8082) for local dev without a reverse proxy")
	liveAPIURL := flag.String("live-api-url", os.Getenv("LIVE_API_URL"), "Base URL of the Live /api service used by Draft Admin to read production form submissions")
	liveAPISecret := flag.String("live-api-secret", envOrDefault("LIVE_API_SECRET", os.Getenv("FORM_RESULTS_SECRET")), "Shared secret header sent by Draft Admin when reading Live /api/form-results")
	draftAPISecret := flag.String("draft-api-secret", envOrDefault("DRAFT_API_SECRET", os.Getenv("FORM_RESULTS_SECRET")), "Shared secret header sent by Draft Admin when reading Draft /api/form-results (defaults to FORM_RESULTS_SECRET)")
	adminHost := flag.String("admin-host", os.Getenv("CMS_ADMIN_HOST"), "Optional hostname for the CMS Admin portal (separates Admin/API origin from Draft preview)")
	previewHost := flag.String("preview-host", os.Getenv("CMS_PREVIEW_HOST"), "Optional hostname for live Draft preview pages (separates Draft preview origin from Admin/API)")
	mediaStorageMode := flag.String("media-storage", envOrDefault("MEDIA_STORAGE", "local"), "Media upload storage backend: local, git, s3, or sftp")
	mediaLocalDir := flag.String("media-local-dir", os.Getenv("MEDIA_LOCAL_DIR"), "Local media directory for uploads (defaults to <site>/media_lib when -media-storage=local)")
	mediaPublicBase := flag.String("media-public-base-url", os.Getenv("MEDIA_PUBLIC_BASE_URL"), "Public base URL prefix for s3/sftp media (e.g. https://cdn.example.com or /static/media_lib)")
	mediaS3Bucket := flag.String("media-s3-bucket", os.Getenv("MEDIA_S3_BUCKET"), "S3 bucket name for media uploads")
	mediaS3Region := flag.String("media-s3-region", envOrDefault("MEDIA_S3_REGION", envOrDefault("AWS_DEFAULT_REGION", "us-east-1")), "S3 region for media uploads")
	mediaS3Endpoint := flag.String("media-s3-endpoint", envOrDefault("MEDIA_S3_ENDPOINT", os.Getenv("S3_ENDPOINT_URL")), "Optional S3-compatible endpoint URL (MinIO, R2, Scaleway)")
	mediaS3Prefix := flag.String("media-s3-prefix", envOrDefault("MEDIA_S3_PREFIX", "media_lib"), "Key prefix inside S3 bucket")
	mediaSFTPHost := flag.String("media-sftp-host", os.Getenv("MEDIA_SFTP_HOST"), "SFTP host for media uploads")
	mediaSFTPPort := flag.String("media-sftp-port", envOrDefault("MEDIA_SFTP_PORT", "22"), "SFTP port for media uploads")
	mediaSFTPUser := flag.String("media-sftp-user", os.Getenv("MEDIA_SFTP_USER"), "SFTP username for media uploads")
	mediaSFTPKey := flag.String("media-sftp-key", os.Getenv("MEDIA_SFTP_KEY"), "Path to SSH private key for SFTP media uploads")
	mediaSFTPRemoteDir := flag.String("media-sftp-remote-dir", envOrDefault("MEDIA_SFTP_REMOTE_DIR", "/media_lib"), "Remote directory for SFTP media uploads")
	mediaSFTPKnownHosts := flag.String("media-sftp-known-hosts", envOrDefault("MEDIA_SFTP_KNOWN_HOSTS", os.Getenv("SFTP_KNOWN_HOSTS")), "Path to OpenSSH known_hosts file for SFTP host key verification")
	mediaSFTPHostKey := flag.String("media-sftp-host-key", envOrDefault("MEDIA_SFTP_HOST_KEY", os.Getenv("SFTP_HOST_KEY")), "Expected SSH host public key for SFTP host key verification")
	mediaSFTPInsecureHostKey := flag.Bool("media-sftp-insecure-ignore-host-key", strings.EqualFold(envOrDefault("MEDIA_SFTP_INSECURE_IGNORE_HOST_KEY", os.Getenv("SFTP_ALLOW_INSECURE_HOST_KEY")), "true"), "Allow unverified SFTP host keys (insecure; dev only)")
	formsStorageMode := flag.String("forms-storage", envOrDefault("FORMS_STORAGE", "local"), "Forms storage backend: local, git, s3, or sftp")
	formsLocalDir := flag.String("forms-dir", os.Getenv("FORMS_DIR"), "Local forms directory (defaults to <site>/forms when -forms-storage=local)")
	formsS3Bucket := flag.String("forms-s3-bucket", envOrDefault("FORMS_S3_BUCKET", os.Getenv("S3_BUCKET")), "S3 bucket name for forms storage")
	formsS3Region := flag.String("forms-s3-region", envOrDefault("FORMS_S3_REGION", envOrDefault("AWS_DEFAULT_REGION", "us-east-1")), "S3 region for forms storage")
	formsS3Endpoint := flag.String("forms-s3-endpoint", envOrDefault("FORMS_S3_ENDPOINT", os.Getenv("S3_ENDPOINT_URL")), "Optional S3-compatible endpoint URL for forms storage")
	formsS3Prefix := flag.String("forms-s3-prefix", envOrDefault("FORMS_S3_PREFIX", "forms"), "Key prefix inside S3 bucket for forms storage")
	formsSFTPHost := flag.String("forms-sftp-host", envOrDefault("FORMS_SFTP_HOST", os.Getenv("SFTP_HOST")), "SFTP host for forms storage")
	formsSFTPPort := flag.String("forms-sftp-port", envOrDefault("FORMS_SFTP_PORT", envOrDefault("SFTP_PORT", "22")), "SFTP port for forms storage")
	formsSFTPUser := flag.String("forms-sftp-user", envOrDefault("FORMS_SFTP_USER", os.Getenv("SFTP_USER")), "SFTP username for forms storage")
	formsSFTPKey := flag.String("forms-sftp-key", envOrDefault("FORMS_SFTP_KEY", os.Getenv("SFTP_SSH_KEY")), "Path to SSH private key for SFTP forms storage")
	formsSFTPRemoteDir := flag.String("forms-sftp-remote-dir", envOrDefault("FORMS_SFTP_REMOTE_DIR", envOrDefault("SFTP_REMOTE_FORMS_DIR", "/forms")), "Remote directory for SFTP forms storage")
	formsSFTPKnownHosts := flag.String("forms-sftp-known-hosts", envOrDefault("FORMS_SFTP_KNOWN_HOSTS", os.Getenv("SFTP_KNOWN_HOSTS")), "Path to OpenSSH known_hosts file for SFTP forms host key verification")
	formsSFTPHostKey := flag.String("forms-sftp-host-key", envOrDefault("FORMS_SFTP_HOST_KEY", os.Getenv("SFTP_HOST_KEY")), "Expected SSH host public key for SFTP forms host key verification")
	formsSFTPInsecureHostKey := flag.Bool("forms-sftp-insecure-ignore-host-key", strings.EqualFold(envOrDefault("FORMS_SFTP_INSECURE_IGNORE_HOST_KEY", os.Getenv("SFTP_ALLOW_INSECURE_HOST_KEY")), "true"), "Allow unverified SFTP host keys for forms storage (insecure; dev only)")
	flag.Parse()
	if strings.TrimSpace(*mediaLocalDir) == "" {
		*mediaLocalDir = filepath.Join(*siteDir, "media_lib")
	}
	if strings.TrimSpace(*formsLocalDir) == "" {
		*formsLocalDir = filepath.Join(*siteDir, "forms")
	}
	siteTemplatesDir := filepath.Join(*siteDir, "templates")

	_ = mime.AddExtensionType(".wasm", "application/wasm")
	_ = mime.AddExtensionType(".js", "application/javascript")
	_ = mime.AddExtensionType(".json", "application/json")

	draftBranch := os.Getenv("GIT_DRAFT_BRANCH")
	if draftBranch == "" {
		draftBranch = "draft"
	}
	liveBranch := os.Getenv("GIT_LIVE_BRANCH")
	if liveBranch == "" {
		liveBranch = "live"
	}

	startupStart := time.Now()
	storeStart := time.Now()
	store, err := buildProviderFromEnv(*siteDir, liveBranch)
	if err != nil {
		log.Fatalf("init gitstore: %v", err)
	}
	log.Printf("startup: gitstore initialized in %s", time.Since(storeStart).Round(time.Millisecond))

	mediaStore, err := media.NewStorage(media.StorageConfig{
		Mode:                      *mediaStorageMode,
		LocalDir:                  *mediaLocalDir,
		PublicBaseURL:             *mediaPublicBase,
		S3Bucket:                  *mediaS3Bucket,
		S3Region:                  *mediaS3Region,
		S3Endpoint:                *mediaS3Endpoint,
		S3AccessKey:               envOrDefault("MEDIA_S3_ACCESS_KEY", os.Getenv("AWS_ACCESS_KEY_ID")),
		S3SecretKey:               envOrDefault("MEDIA_S3_SECRET_KEY", os.Getenv("AWS_SECRET_ACCESS_KEY")),
		S3Prefix:                  *mediaS3Prefix,
		SFTPHost:                  *mediaSFTPHost,
		SFTPPort:                  *mediaSFTPPort,
		SFTPUser:                  *mediaSFTPUser,
		SFTPPassword:              os.Getenv("MEDIA_SFTP_PASSWORD"),
		SFTPKeyPath:               *mediaSFTPKey,
		SFTPRemoteDir:             *mediaSFTPRemoteDir,
		SFTPKnownHostsPath:        *mediaSFTPKnownHosts,
		SFTPHostKey:               *mediaSFTPHostKey,
		SFTPInsecureIgnoreHostKey: *mediaSFTPInsecureHostKey,
	})
	if err != nil {
		log.Fatalf("init media storage: %v", err)
	}

	formsStore, err := forms.NewStorage(forms.StorageConfig{
		Mode:                      *formsStorageMode,
		LocalDir:                  *formsLocalDir,
		GitProvider:               store,
		GitBranch:                 draftBranch,
		GitDir:                    "site/forms",
		S3Bucket:                  *formsS3Bucket,
		S3Region:                  *formsS3Region,
		S3Endpoint:                *formsS3Endpoint,
		S3AccessKey:               envOrDefault("FORMS_S3_ACCESS_KEY", os.Getenv("AWS_ACCESS_KEY_ID")),
		S3SecretKey:               envOrDefault("FORMS_S3_SECRET_KEY", os.Getenv("AWS_SECRET_ACCESS_KEY")),
		S3Prefix:                  *formsS3Prefix,
		SFTPHost:                  *formsSFTPHost,
		SFTPPort:                  *formsSFTPPort,
		SFTPUser:                  *formsSFTPUser,
		SFTPPassword:              envOrDefault("FORMS_SFTP_PASSWORD", os.Getenv("SFTP_PASSWORD")),
		SFTPKeyPath:               *formsSFTPKey,
		SFTPRemoteDir:             *formsSFTPRemoteDir,
		SFTPKnownHostsPath:        *formsSFTPKnownHosts,
		SFTPHostKey:               *formsSFTPHostKey,
		SFTPInsecureIgnoreHostKey: *formsSFTPInsecureHostKey,
	})
	if err != nil {
		log.Fatalf("init forms storage: %v", err)
	}

	if isRemoteGitStore(store) {
		log.Printf("git-sync: hydrating templates/, styles/, static/ from %s...", draftBranch)
		hydrateStart := time.Now()
		hydrateCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		changed, err := hydrateAssetDirsFromGit(hydrateCtx, store, draftBranch, ".", gitHydratedAssetDirs)
		cancel()
		if err != nil {
			log.Fatalf("hydrate templates/styles/static from %s: %v", draftBranch, err)
		}
		log.Printf("git-sync: hydrated %d asset file(s) from %s in %s (templates/, styles/, components/, widgets/, static/)", changed, draftBranch, time.Since(hydrateStart).Round(time.Millisecond))
		if hasSiteTypeScriptComponents(*siteDir) {
			viteStart := time.Now()
			if ran, vErr := runFrontendViteBuild("./frontend/dist"); vErr != nil {
				log.Printf("startup: vite build for hydrated site widgets warning: %v", vErr)
			} else if ran {
				log.Printf("startup: built frontend bundle with hydrated site widgets in %s", time.Since(viteStart).Round(time.Millisecond))
			}
		}
	}

	rendStart := time.Now()
	rend, err := renderer.New(siteTemplatesDir)
	if err != nil {
		log.Fatalf("init renderer: %v", err)
	}
	log.Printf("startup: renderer initialized in %s", time.Since(rendStart).Round(time.Millisecond))
	rend.SetAIBotEnabled(*aiBotEnabled)
	rend.SetClientRouterEnabled(*clientRouterEnabled)
	formsLoadCtx, formsLoadCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if initialForms, formsErr := formsStore.LoadAll(formsLoadCtx); formsErr != nil {
		log.Printf("startup: load forms (%s) warning: %v", formsStore.Mode(), formsErr)
	} else {
		rend.SetForms(initialForms)
	}
	formsLoadCancel()

	var oidcCfg auth.OIDCConfig
	if *oidcEnabled {
		oidcCfg = auth.OIDCConfig{
			Issuer:        os.Getenv("OIDC_ISSUER"),
			ClientID:      os.Getenv("OIDC_CLIENT_ID"),
			ClientSecret:  os.Getenv("OIDC_CLIENT_SECRET"),
			RedirectURL:   os.Getenv("OIDC_REDIRECT_URL"),
			PublicOrigin:  os.Getenv("SITE_URL"),
			Scopes:        os.Getenv("OIDC_SCOPES"),
			SessionSecret: os.Getenv("OIDC_SESSION_SECRET"),
		}
		if strings.TrimSpace(oidcCfg.Issuer) == "" || strings.TrimSpace(oidcCfg.ClientID) == "" {
			log.Fatalf("init oidc auth: -oidc (or OIDC_ENABLED=true) requires OIDC_ISSUER and OIDC_CLIENT_ID")
		}
	}
	authn, err := auth.NewAuthenticator(oidcCfg)
	if err != nil {
		log.Fatalf("init oidc auth: %v", err)
	}
	if !authn.Enabled() {
		log.Println("OIDC disabled (pass -oidc or set OIDC_ENABLED=true to enable Entra ID / OIDC login)")
	}

	srv := &cmsServer{
		store:               store,
		rend:                rend,
		auth:                authn,
		mediaStore:          mediaStore,
		formsStore:          formsStore,
		draftBranch:         draftBranch,
		liveBranch:          liveBranch,
		frontendDir:         "./frontend/dist",
		templatesDir:        siteTemplatesDir,
		pagefindOutDir:      *pagefindOutDir,
		siteAPIURL:          *siteAPIURL,
		botAPIURL:           *botAPIURL,
		liveAPIURL:          *liveAPIURL,
		liveAPISecret:       *liveAPISecret,
		draftAPISecret:      *draftAPISecret,
		adminHost:           *adminHost,
		previewHost:         *previewHost,
		devReload:           *devMode,
		aiBotEnabled:        *aiBotEnabled,
		clientRouterEnabled: *clientRouterEnabled,
		rendModTime:         maxMtimeInPaths(siteTemplatesDir, filepath.Join(*siteDir, "components"), filepath.Join(*siteDir, "widgets"), filepath.Join(*siteDir, "forms"), "./frontend/templates_admin", "./frontend/src/components", "./frontend/dist/.vite/manifest.json"),
	}
	if isRemoteGitStore(store) {
		log.Printf("draft-cache: warming up Draft content & schemas from %s...", draftBranch)
		warmStart := time.Now()
		warmCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		if err := srv.warmDraftCache(warmCtx); err != nil {
			log.Printf("draft-cache: startup warmup warning: %v", err)
		} else {
			log.Printf("draft-cache: startup warmup finished in %s", time.Since(warmStart).Round(time.Millisecond))
		}
		cancel()
	}
	if *pagefindAuto {
		srv.searchSync = newSearchRebuilder(*pagefindOutDir, 500*time.Millisecond, srv.rebuildSearchScopes)
		srv.seedMissingPagefindIndexes()
	}
	if syncInterval := gitSyncIntervalFromEnv(); isRemoteGitStore(store) && syncInterval > 0 {
		srv.startGitSyncLoop(context.Background(), syncInterval)
		log.Printf("git-sync: background sync enabled every %s (set GIT_SYNC_INTERVAL_SEC=0 to disable; POST /api/admin/sync for immediate sync)", syncInterval)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	addr := os.Getenv("HOST") + ":" + port

	log.Printf("cmd/cms listening on %s (ready in %s; Draft=%s, Live=%s, media-storage=%s, forms-storage=%s, dev-reload=%v, pagefind-auto=%v, client-router=%v, oidc=%v, site-api=%q, live-api=%q)", addr, time.Since(startupStart).Round(time.Millisecond), draftBranch, liveBranch, mediaStore.Mode(), formsStore.Mode(), *devMode, *pagefindAuto, *clientRouterEnabled, authn.Enabled(), strings.TrimSpace(*siteAPIURL), strings.TrimSpace(*liveAPIURL))
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	if err := httpSrv.ListenAndServe(); err != nil {
		log.Fatalf("server error: %v", err)
	}
}
