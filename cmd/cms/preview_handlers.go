package main

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
	"context"
	"errors"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

func (s *cmsServer) handleRobotsTxt(w http.ResponseWriter, r *http.Request) {
	site, err := s.loadDraftSiteOnly(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base := s.requestOrigin(r, site.Settings.SiteURL)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(renderer.BuildRobotsTxt(base, true))
}

func (s *cmsServer) handleWebManifest(w http.ResponseWriter, r *http.Request) {
	site, err := s.loadDraftSiteOnly(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	_, _ = w.Write(renderer.BuildWebManifest(site.Settings))
}

func (s *cmsServer) handleSitemapXML(w http.ResponseWriter, r *http.Request) {
	site, err := s.loadDraftSiteOnly(r.Context())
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

func (s *cmsServer) hydrateEntityBody(ctx context.Context, entity *content.Entity) *content.Entity {
	if entity == nil || s.draftIndex == nil || entity.Markdown != "" {
		return entity
	}
	if md, ok, err := s.draftIndex.GetMarkdownBody(ctx, entity.Type, entity.ID); err == nil && ok {
		cp := *entity
		cp.Markdown = md
		return &cp
	}
	if s.store != nil && entity.SourcePath != "" {
		if fc, err := s.store.GetFile(ctx, s.draftBranch, entity.SourcePath); err == nil {
			if _, body, parseErr := content.SplitFrontmatter(fc.Content); parseErr == nil {
				cp := *entity
				cp.Markdown = body
				return &cp
			}
		}
	}
	return entity
}

func (s *cmsServer) handleRoute(w http.ResponseWriter, r *http.Request) {
	site, err := s.loadDraftSiteOnly(r.Context())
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

	renderEnt := s.hydrateEntityBody(r.Context(), entity)
	htmlBytes, err := s.getRenderer().RenderEntity(site, renderEnt, site.SchemasByName[renderEnt.Type], true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(htmlBytes)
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
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "no-cache")
		}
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
