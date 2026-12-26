package main

import (
	"buddha-cms/internal/auth"
	"buddha-cms/internal/content"
	"buddha-cms/internal/draftindex"
	"buddha-cms/internal/forms"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/media"
	"buddha-cms/internal/proxyip"
	"buddha-cms/internal/renderer"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

type cmsServer struct {
	store                 gitstore.Provider
	rend                  *renderer.Renderer
	auth                  *auth.Authenticator
	mediaStore            media.Storage
	formsStore            forms.Storage
	draftBranch           string
	liveBranch            string
	frontendDir           string
	templatesDir          string
	pagefindOutDir        string
	siteAPIURL            string
	botAPIURL             string
	liveAPIURL            string
	liveAPISecret         string
	draftAPISecret        string
	adminHost             string
	previewHost           string
	allowSingleOriginAuth bool
	devReload             bool
	aiBotEnabled          bool
	clientRouterEnabled   bool
	draftPreviewPublic    bool
	trustedProxies        []*net.IPNet
	widgetBuildDisabled   bool
	widgetBuilderURL      string
	widgetBuilderToken    string
	searchSync            *searchRebuilder

	rendMu      sync.RWMutex
	rendModTime time.Time
	syncMu      sync.Mutex
	viteBuildMu sync.Mutex
	viteBuildFn func(ctx context.Context) error

	bgMu       sync.Mutex
	bgStopping bool
	bgWg       sync.WaitGroup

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
	draftIndex            *draftindex.Index
	lastSyncedSHA         string
	collab                *collabHub

	previewMu        sync.Mutex
	previewSnapshots map[string]previewSnapshot

	publishMu             sync.Mutex
	scheduleCacheMu       sync.RWMutex
	scheduleCache         *PublishSchedule
	scheduleCacheLoaded   bool
	scheduleCacheLoadedAt time.Time
	scheduleWakeCh        chan struct{}
	clockNow              func() time.Time
}

const cmsShutdownTimeout = 30 * time.Second

func (s *cmsServer) startBackgroundTask(fn func()) bool {
	s.bgMu.Lock()
	if s.bgStopping {
		s.bgMu.Unlock()
		return false
	}
	s.bgWg.Add(1)
	s.bgMu.Unlock()
	go func() {
		defer s.bgWg.Done()
		fn()
	}()
	return true
}

// Shutdown gracefully stops accepting new HTTP requests, waits for in-flight saves
// and requests to finish, drains/flushes pending Pagefind rebuilds, and waits for
// background Vite rebuilds and Git sync tasks to exit (bounded by ctx).
func (s *cmsServer) Shutdown(ctx context.Context, httpSrv *http.Server) error {
	var errs []error
	if s.collab != nil {
		s.collab.Close()
	}
	if httpSrv != nil {
		if err := httpSrv.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	s.bgMu.Lock()
	s.bgStopping = true
	s.bgMu.Unlock()

	bgDone := make(chan struct{})
	go func() {
		s.bgWg.Wait()
		close(bgDone)
	}()
	select {
	case <-bgDone:
	case <-ctx.Done():
		errs = append(errs, ctx.Err())
	}
	if batcher := gitstore.FindBatchingProvider(s.store); batcher != nil {
		if err := batcher.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if s.searchSync != nil {
		if err := s.searchSync.Shutdown(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if s.draftIndex != nil {
		if err := s.draftIndex.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
	s.configureRenderer(fresh)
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

func writeInternalJSONError(w http.ResponseWriter, r *http.Request, op string, err error) {
	if r != nil {
		log.Printf("cms: internal error (%s %s) %s: %v", r.Method, r.URL.Path, op, err)
	} else {
		log.Printf("cms: internal error %s: %v", op, err)
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
}

func writeInternalJSONOKError(w http.ResponseWriter, r *http.Request, op string, err error) {
	if r != nil {
		log.Printf("cms: internal error (%s %s) %s: %v", r.Method, r.URL.Path, op, err)
	} else {
		log.Printf("cms: internal error %s: %v", op, err)
	}
	writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "internal server error"})
}

func writeInternalHTTPError(w http.ResponseWriter, r *http.Request, op string, err error) {
	if r != nil {
		log.Printf("cms: internal error (%s %s) %s: %v", r.Method, r.URL.Path, op, err)
	} else {
		log.Printf("cms: internal error %s: %v", op, err)
	}
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

func (s *cmsServer) loadDraftSiteOnly(ctx context.Context) (*content.SiteData, error) {
	if !isRemoteGitStore(s.store) {
		site, _, _, _, err := s.fetchDraftSiteUncached(ctx)
		return site, err
	}
	s.draftCacheMu.RLock()
	if s.draftCacheLoaded {
		site := s.draftCacheSite
		s.draftCacheMu.RUnlock()
		return site, nil
	}
	s.draftCacheMu.RUnlock()

	s.draftLoadMu.Lock()
	defer s.draftLoadMu.Unlock()

	s.draftCacheMu.RLock()
	if s.draftCacheLoaded {
		site := s.draftCacheSite
		s.draftCacheMu.RUnlock()
		return site, nil
	}
	s.draftCacheMu.RUnlock()

	site, _, err := s.refreshDraftCacheSiteLocked(ctx)
	return site, err
}

func (s *cmsServer) loadDraftSite(ctx context.Context) (*content.SiteData, map[string][]byte, error) {
	if !isRemoteGitStore(s.store) {
		site, files, _, _, err := s.fetchDraftSiteUncached(ctx)
		return site, files, err
	}
	s.draftCacheMu.RLock()
	if s.draftCacheLoaded {
		site := s.draftCacheSite
		cachedFiles := s.draftCacheFiles
		idx := s.draftIndex
		s.draftCacheMu.RUnlock()
		if cachedFiles != nil {
			return site, cloneFilesMap(cachedFiles), nil
		}
		if idx != nil {
			files, err := idx.LoadAllRawFiles(ctx)
			if err != nil {
				return nil, nil, err
			}
			return site, files, nil
		}
		return site, map[string][]byte{}, nil
	}
	s.draftCacheMu.RUnlock()

	s.draftLoadMu.Lock()
	defer s.draftLoadMu.Unlock()

	s.draftCacheMu.RLock()
	if s.draftCacheLoaded {
		site := s.draftCacheSite
		cachedFiles := s.draftCacheFiles
		idx := s.draftIndex
		s.draftCacheMu.RUnlock()
		if cachedFiles != nil {
			return site, cloneFilesMap(cachedFiles), nil
		}
		if idx != nil {
			files, err := idx.LoadAllRawFiles(ctx)
			if err != nil {
				return nil, nil, err
			}
			return site, files, nil
		}
		return site, map[string][]byte{}, nil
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

func buildProviderFromEnv(siteDir, liveBranch string, batchCfg gitstore.BatchConfig) (gitstore.Provider, error) {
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
	if batchCfg.Window > 0 {
		if batchCfg.OnFlush == nil {
			batchCfg.OnFlush = func(ev gitstore.FlushEvent) {
				if ev.Err != nil {
					log.Printf("git-batch: flush failed branch=%s files=%d writes=%d bytes=%d duration=%s err=%v", ev.Branch, ev.Files, ev.Writes, ev.Bytes, ev.Duration.Round(time.Millisecond), ev.Err)
					return
				}
				log.Printf("git-batch: flushed branch=%s files=%d writes=%d bytes=%d in %s", ev.Branch, ev.Files, ev.Writes, ev.Bytes, ev.Duration.Round(time.Millisecond))
			}
		}
		remote = gitstore.NewBatchingProvider(remote, batchCfg)
	}
	return gitstore.NewSitePrefixProvider(remote, sitePrefix), nil
}

func defaultDraftIndexDBPath() string {
	if cacheDir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(cacheDir) != "" {
		return filepath.Join(cacheDir, "buddha-cms", "draft-index.db")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("buddha-cms-%d", os.Getuid()), "draft-index.db")
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

type previewSnapshot struct {
	HTML                 []byte
	AllowedInlineScripts []string
	AllowedExternalSrcs  []string
	OwnerSub             string
	ExpiresAt            int64
}

func (s *cmsServer) isDualOrigin() bool {
	if s == nil {
		return false
	}
	a := normalizeConfiguredHost(s.adminHost)
	p := normalizeConfiguredHost(s.previewHost)
	return a != "" && p != "" && !hostMatches(p, a)
}

func (s *cmsServer) configuredScheme(rawHost string, r *http.Request) string {
	if r != nil && proxyip.IsHTTPS(r, s.trustedProxiesOrDefault()) {
		return "https"
	}
	low := strings.ToLower(strings.TrimSpace(rawHost))
	if strings.HasPrefix(low, "https://") {
		return "https"
	}
	if strings.HasPrefix(low, "http://") {
		return "http"
	}
	if s != nil && s.auth != nil && s.auth.IsHTTPSConfigured() {
		return "https"
	}
	if r != nil && r.TLS != nil {
		return "https"
	}
	return "http"
}

func (s *cmsServer) adminOriginURL(r *http.Request) string {
	if !s.isDualOrigin() {
		return ""
	}
	host := normalizeConfiguredHost(s.adminHost)
	return s.configuredScheme(s.adminHost, r) + "://" + host
}

func (s *cmsServer) previewOriginURL(r *http.Request) string {
	if !s.isDualOrigin() {
		return ""
	}
	host := normalizeConfiguredHost(s.previewHost)
	return s.configuredScheme(s.previewHost, r) + "://" + host
}

func (s *cmsServer) configuredAdminOrigin() string {
	return s.adminOriginURL(nil)
}

func (s *cmsServer) configureRenderer(r *renderer.Renderer) {
	if r == nil {
		return
	}
	r.SetAIBotEnabled(s.aiBotEnabled)
	r.SetClientRouterEnabled(s.clientRouterEnabled)
	r.SetAdminOrigin(s.configuredAdminOrigin())
}

type cmsStartupSecurityConfig struct {
	OIDCEnabled                 bool
	RemoteGitProvider           bool
	AllowInsecureDevAuth        bool
	AllowSingleOriginAuth       bool
	WidgetsHasNonPublisherGrant bool
	AdminHost                   string
	PreviewHost                 string
	OIDCIssuer                  string
	OIDCClientID                string
	OIDCSessionSecret           string
	PublicOrigin                string
	RedirectURL                 string
}

func hasValidHTTPOrigin(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return (scheme == "http" || scheme == "https") && parsed.Host != "" && parsed.User == nil
}

// validateCMSStartupSecurity enforces production OIDC startup invariants so a remote
// Git-backed CMS cannot accidentally start unauthenticated or with weak/ambiguous auth config.
func validateCMSStartupSecurity(cfg cmsStartupSecurityConfig) error {
	if !cfg.OIDCEnabled {
		if cfg.RemoteGitProvider && !cfg.AllowInsecureDevAuth {
			return errors.New("refusing to start cmd/cms without OIDC when a remote Git provider is configured; enable OIDC_ENABLED=true or set CMS_ALLOW_INSECURE_DEV_AUTH=true only for isolated non-production testing")
		}
		return nil
	}
	if strings.TrimSpace(cfg.OIDCIssuer) == "" || strings.TrimSpace(cfg.OIDCClientID) == "" {
		return errors.New("-oidc (or OIDC_ENABLED=true) requires OIDC_ISSUER and OIDC_CLIENT_ID")
	}
	if len(strings.TrimSpace(cfg.OIDCSessionSecret)) < 32 {
		return fmt.Errorf("-oidc (or OIDC_ENABLED=true) requires OIDC_SESSION_SECRET of at least 32 characters (got %d)", len(strings.TrimSpace(cfg.OIDCSessionSecret)))
	}
	if !hasValidHTTPOrigin(cfg.PublicOrigin) && !hasValidHTTPOrigin(cfg.RedirectURL) {
		return errors.New("-oidc (or OIDC_ENABLED=true) requires a valid http(s) SITE_URL or OIDC_REDIRECT_URL so canonical origins never fall back to untrusted Host headers")
	}
	adminHost := normalizeConfiguredHost(cfg.AdminHost)
	previewHost := normalizeConfiguredHost(cfg.PreviewHost)
	if (adminHost != "") != (previewHost != "") || (adminHost != "" && hostMatches(previewHost, adminHost)) {
		return errors.New("CMS_ADMIN_HOST and CMS_PREVIEW_HOST must both be set to distinct hostnames for dual-origin mode, or both left unset for single-origin mode")
	}
	if adminHost == "" && previewHost == "" && cfg.WidgetsHasNonPublisherGrant && !cfg.AllowSingleOriginAuth {
		return errors.New("refusing to start cmd/cms with OIDC in single-origin mode while permissions.yaml grants widgets to non-publisher roles: set distinct CMS_ADMIN_HOST and CMS_PREVIEW_HOST (recommended), restrict widgets to publishers in permissions.yaml, or set CMS_ALLOW_SINGLE_ORIGIN_AUTH=true")
	}
	return nil
}

func main() {
	siteDir := flag.String("site", envOrDefault("SITE_DIR", "./site"), "Path to site directory (content, schemas, templates, styles, components, media_lib)")
	devMode := flag.Bool("dev", strings.EqualFold(os.Getenv("DEV_RELOAD"), "true"), "Enable live template, Vite manifest, and media manifest reload on change")
	aiBotEnabled := flag.Bool("ai-bot", !strings.EqualFold(strings.TrimSpace(os.Getenv("AI_BOT_ENABLED")), "false"), "Enable AI RAG chatbot widget in live Draft preview")
	clientRouterEnabled := flag.Bool("client-router", strings.EqualFold(strings.TrimSpace(os.Getenv("CLIENT_ROUTER_ENABLED")), "true"), "Enable client-side SPA router (replaces page body on navigation)")
	draftPreviewPublic := flag.Bool("draft-preview-public", strings.EqualFold(strings.TrimSpace(os.Getenv("DRAFT_PREVIEW_PUBLIC")), "true"), "Allow unauthenticated access to Draft preview routes (/, /pagefind/, /static/, /styles/, /sitemap.xml) when OIDC is enabled; only use when access is enforced at the reverse proxy")
	widgetBuildEnabled := flag.Bool("widget-build", !strings.EqualFold(strings.TrimSpace(os.Getenv("WIDGET_BUILD_ENABLED")), "false"), "Enable in-process Vite rebuilds for custom site TypeScript widgets")
	widgetBuilderURL := flag.String("widget-builder-url", os.Getenv("WIDGET_BUILDER_URL"), "Optional isolated widget-builder sidecar URL (e.g. unix:///run/cms-builder/builder.sock or http://widget-builder:8083); disables local node Vite execution")
	widgetBuilderToken := flag.String("widget-builder-token", os.Getenv("WIDGET_BUILDER_TOKEN"), "Optional Bearer token sent to WIDGET_BUILDER_URL")
	oidcEnabled := flag.Bool("oidc", strings.EqualFold(os.Getenv("OIDC_ENABLED"), "true"), "Enable OIDC authentication (e.g. Entra ID) and claim-based RBAC for CMS Admin")
	allowInsecureDevAuth := flag.Bool("allow-insecure-dev-auth", strings.EqualFold(os.Getenv("CMS_ALLOW_INSECURE_DEV_AUTH"), "true"), "Explicitly allow running cmd/cms without OIDC against a remote Git provider (dev/test only)")
	allowSingleOriginAuth := flag.Bool("allow-single-origin-auth", strings.EqualFold(os.Getenv("CMS_ALLOW_SINGLE_ORIGIN_AUTH"), "true"), "Explicitly allow single-origin Draft preview + Admin when OIDC is enabled (templates/widgets editors share session origin with /api/review/publish)")
	draftIndexDB := flag.String("draft-index-db", envOrDefault("DRAFT_INDEX_DB", defaultDraftIndexDBPath()), "Path to local SQLite WAL+FTS5 Draft metadata/body index (set 'off' to disable)")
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
	gitBatchWindow := flag.Duration("git-commit-batch-window", gitCommitBatchWindowFromEnv(), "Debounce window for batching remote Git commits (0 disables)")
	gitBatchMaxDelay := flag.Duration("git-commit-batch-max-delay", gitCommitBatchMaxDelayFromEnv(), "Maximum delay before flushing pending batched Git commits")
	gitBatchMaxFiles := flag.Int("git-commit-batch-max-files", gitCommitBatchMaxFilesFromEnv(), "Pending file count threshold triggering an immediate batched Git commit")
	gitBatchMaxBytes := flag.Int("git-commit-batch-max-bytes", gitCommitBatchMaxBytesFromEnv(), "Pending payload byte threshold triggering an immediate batched Git commit")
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
	batchCfg := gitstore.BatchConfig{
		Window:   *gitBatchWindow,
		MaxDelay: *gitBatchMaxDelay,
		MaxFiles: *gitBatchMaxFiles,
		MaxBytes: *gitBatchMaxBytes,
	}
	store, err := buildProviderFromEnv(*siteDir, liveBranch, batchCfg)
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
			if !*widgetBuildEnabled {
				log.Printf("startup: skipping Vite widget build (WIDGET_BUILD_ENABLED=false)")
			} else if strings.TrimSpace(*widgetBuilderURL) != "" {
				viteStart := time.Now()
				buildCtx, buildCancel := context.WithTimeout(context.Background(), 2*time.Minute)
				if vErr := callRemoteWidgetBuildWithRetry(buildCtx, *widgetBuilderURL, *widgetBuilderToken, 10*time.Second); vErr != nil {
					log.Printf("startup: remote widget build for hydrated site widgets warning: %v", vErr)
				} else {
					log.Printf("startup: built frontend bundle via remote widget-builder in %s", time.Since(viteStart).Round(time.Millisecond))
				}
				buildCancel()
			} else if *oidcEnabled {
				log.Printf("startup: refusing in-process Vite widget build while OIDC is enabled without WIDGET_BUILDER_URL; configure the isolated widget-builder sidecar (WIDGET_BUILDER_URL) or set WIDGET_BUILD_ENABLED=false")
			} else {
				viteStart := time.Now()
				if ran, vErr := runFrontendViteBuild("./frontend/dist", *siteDir); vErr != nil {
					log.Printf("startup: vite build for hydrated site widgets warning: %v", vErr)
				} else if ran {
					log.Printf("startup: built frontend bundle with hydrated site widgets in %s", time.Since(viteStart).Round(time.Millisecond))
				}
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

	trustedProxies := proxyip.ParseTrustedProxies(os.Getenv("TRUSTED_PROXIES"))
	widgetsHasNonPublisherGrant := false
	if *oidcEnabled {
		permsCtx, permsCancel := context.WithTimeout(context.Background(), 15*time.Second)
		fc, permsErr := store.GetFile(permsCtx, draftBranch, "site/content/permissions.yaml")
		if permsErr != nil && errors.Is(permsErr, gitstore.ErrNotFound) {
			fc, permsErr = store.GetFile(permsCtx, draftBranch, "content/permissions.yaml")
		}
		permsCancel()
		if permsErr == nil && fc != nil {
			if perms, parseErr := content.ParseAdminPermissions(fc.Content); parseErr != nil {
				log.Printf("security warning: failed to parse permissions.yaml for startup widgets check: %v", parseErr)
				widgetsHasNonPublisherGrant = true
			} else {
				widgetsHasNonPublisherGrant = perms.WidgetsHasNonPublisherGrant()
			}
		} else if permsErr != nil && !errors.Is(permsErr, gitstore.ErrNotFound) {
			log.Printf("security warning: failed to load permissions.yaml for startup widgets check: %v", permsErr)
			widgetsHasNonPublisherGrant = true
		}
	}
	if err := validateCMSStartupSecurity(cmsStartupSecurityConfig{
		OIDCEnabled:                 *oidcEnabled,
		RemoteGitProvider:           isRemoteGitStore(store),
		AllowInsecureDevAuth:        *allowInsecureDevAuth,
		AllowSingleOriginAuth:       *allowSingleOriginAuth,
		WidgetsHasNonPublisherGrant: widgetsHasNonPublisherGrant,
		AdminHost:                   *adminHost,
		PreviewHost:                 *previewHost,
		OIDCIssuer:                  os.Getenv("OIDC_ISSUER"),
		OIDCClientID:                os.Getenv("OIDC_CLIENT_ID"),
		OIDCSessionSecret:           os.Getenv("OIDC_SESSION_SECRET"),
		PublicOrigin:                os.Getenv("SITE_URL"),
		RedirectURL:                 os.Getenv("OIDC_REDIRECT_URL"),
	}); err != nil {
		log.Fatalf("init oidc auth: %v", err)
	}

	var oidcCfg auth.OIDCConfig
	if *oidcEnabled {
		allowedClaims := strings.FieldsFunc(os.Getenv("OIDC_ALLOWED_CLAIMS"), func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
		})
		oidcCfg = auth.OIDCConfig{
			Issuer:           os.Getenv("OIDC_ISSUER"),
			ClientID:         os.Getenv("OIDC_CLIENT_ID"),
			ClientSecret:     os.Getenv("OIDC_CLIENT_SECRET"),
			RedirectURL:      os.Getenv("OIDC_REDIRECT_URL"),
			PublicOrigin:     os.Getenv("SITE_URL"),
			Scopes:           os.Getenv("OIDC_SCOPES"),
			MCPAudience:      os.Getenv("OIDC_MCP_AUDIENCE"),
			MCPRequiredScope: os.Getenv("OIDC_MCP_REQUIRED_SCOPE"),
			MCPScopes:        os.Getenv("OIDC_MCP_SCOPES"),
			AllowedClaims:    allowedClaims,
			SessionSecret:    os.Getenv("OIDC_SESSION_SECRET"),
			TrustedProxies:   trustedProxies,
		}
	}
	authn, err := auth.NewAuthenticator(oidcCfg)
	if err != nil {
		log.Fatalf("init oidc auth: %v", err)
	}
	if !authn.Enabled() {
		log.Println("OIDC disabled (pass -oidc or set OIDC_ENABLED=true to enable Entra ID / OIDC login)")
	} else if normalizeConfiguredHost(*adminHost) != "" && normalizeConfiguredHost(*previewHost) != "" && !hostMatches(*previewHost, *adminHost) {
		previewAuthMode := "in-app-handoff"
		if *draftPreviewPublic {
			previewAuthMode = "proxy/public"
		}
		log.Printf("auth: dual-origin OIDC enabled (admin=%s, preview=%s, preview_auth=%s)", normalizeConfiguredHost(*adminHost), normalizeConfiguredHost(*previewHost), previewAuthMode)
	} else if widgetsHasNonPublisherGrant {
		log.Printf("security warning: OIDC is enabled in single-origin mode (CMS_ALLOW_SINGLE_ORIGIN_AUTH=true) while permissions.yaml grants widgets to non-publisher roles; restrict widgets to publishers or configure distinct CMS_ADMIN_HOST and CMS_PREVIEW_HOST")
	} else {
		log.Printf("auth: single-origin OIDC enabled; Draft preview enforces strict per-request nonce CSP and widgets is restricted to publishers")
	}
	if authn.Enabled() && *widgetBuildEnabled && strings.TrimSpace(*widgetBuilderURL) == "" {
		log.Printf("security: OIDC is enabled without WIDGET_BUILDER_URL; in-process Vite widget builds are refused (configure the isolated secret-less widget-builder sidecar via WIDGET_BUILDER_URL or set WIDGET_BUILD_ENABLED=false)")
	}

	var draftIdx *draftindex.Index
	if isRemoteGitStore(store) {
		dbFlag := strings.TrimSpace(*draftIndexDB)
		lowerDB := strings.ToLower(dbFlag)
		if dbFlag != "" && lowerDB != "off" && lowerDB != "none" && lowerDB != "false" {
			opened, idxErr := draftindex.Open(dbFlag)
			if idxErr != nil {
				log.Printf("draft-index: open %s warning (continuing with in-memory cache): %v", dbFlag, idxErr)
			} else {
				draftIdx = opened
				log.Printf("draft-index: opened SQLite WAL+FTS5 index at %s", dbFlag)
			}
		}
	}

	srv := &cmsServer{
		store:                 store,
		draftIndex:            draftIdx,
		collab:                newCollabHub(),
		rend:                  rend,
		auth:                  authn,
		mediaStore:            mediaStore,
		formsStore:            formsStore,
		draftBranch:           draftBranch,
		liveBranch:            liveBranch,
		frontendDir:           "./frontend/dist",
		templatesDir:          siteTemplatesDir,
		pagefindOutDir:        *pagefindOutDir,
		siteAPIURL:            *siteAPIURL,
		botAPIURL:             *botAPIURL,
		liveAPIURL:            *liveAPIURL,
		liveAPISecret:         *liveAPISecret,
		draftAPISecret:        *draftAPISecret,
		adminHost:             *adminHost,
		previewHost:           *previewHost,
		allowSingleOriginAuth: *allowSingleOriginAuth,
		devReload:             *devMode,
		aiBotEnabled:          *aiBotEnabled,
		clientRouterEnabled:   *clientRouterEnabled,
		draftPreviewPublic:    *draftPreviewPublic,
		trustedProxies:        trustedProxies,
		widgetBuildDisabled:   !*widgetBuildEnabled,
		widgetBuilderURL:      strings.TrimSpace(*widgetBuilderURL),
		widgetBuilderToken:    strings.TrimSpace(*widgetBuilderToken),
		rendModTime:           maxMtimeInPaths(siteTemplatesDir, filepath.Join(*siteDir, "components"), filepath.Join(*siteDir, "widgets"), filepath.Join(*siteDir, "forms"), "./frontend/templates_admin", "./frontend/src/components", "./frontend/dist/.vite/manifest.json"),
	}
	srv.configureRenderer(rend)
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
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	if syncInterval := gitSyncIntervalFromEnv(); isRemoteGitStore(store) && syncInterval > 0 {
		srv.startGitSyncLoop(sigCtx, syncInterval)
		log.Printf("git-sync: background sync enabled every %s (set GIT_SYNC_INTERVAL_SEC=0 to disable; POST /api/admin/sync for immediate sync)", syncInterval)
	}
	srv.startPublishSchedulerLoop(sigCtx, defaultPublishSchedulePollInterval)
	log.Printf("publish-scheduler: background scheduler enabled every %s", defaultPublishSchedulePollInterval)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	addr := os.Getenv("HOST") + ":" + port

	log.Printf("cmd/cms listening on %s (ready in %s; Draft=%s, Live=%s, media-storage=%s, forms-storage=%s, git-batch=%s, dev-reload=%v, pagefind-auto=%v, client-router=%v, oidc=%v, site-api=%q, live-api=%q)", addr, time.Since(startupStart).Round(time.Millisecond), draftBranch, liveBranch, mediaStore.Mode(), formsStore.Mode(), *gitBatchWindow, *devMode, *pagefindAuto, *clientRouterEnabled, authn.Enabled(), strings.TrimSpace(*siteAPIURL), strings.TrimSpace(*liveAPIURL))
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		log.Fatalf("server error: %v", err)
	case <-sigCtx.Done():
		stopSignals()
		log.Printf("cmd/cms shutting down gracefully (timeout=%s)...", cmsShutdownTimeout)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cmsShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx, httpSrv); err != nil {
			log.Printf("cmd/cms graceful shutdown completed with error: %v", err)
		} else {
			log.Printf("cmd/cms graceful shutdown complete")
		}
	}
}
