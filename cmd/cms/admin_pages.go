package main

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/renderer"
	"net/http"
	"os"
	"strconv"
	"strings"
)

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
	listOpts := renderer.AdminListOptions{
		Query:    query,
		Page:     page,
		PageSize: pageSize,
	}
	if s.draftIndex != nil && !currentSchema.IsSingleton() && isRemoteGitStore(s.store) {
		if idxRows, total, idxErr := s.draftIndex.QueryAdminEntityList(r.Context(), currentSchema, site.Settings.DefaultLanguage, query, page, pageSize); idxErr == nil {
			preloaded := make([]renderer.AdminEntityRow, 0, len(idxRows))
			for _, row := range idxRows {
				preloaded = append(preloaded, renderer.AdminEntityRow{
					ID:           row.Entity.ID,
					BaseID:       row.Entity.BaseID,
					Lang:         row.Entity.Lang,
					Title:        row.Entity.Title,
					Route:        row.Entity.Route,
					ExtraInfo:    rend.FormatEntityExtraInfo(currentSchema, row.Entity),
					Translations: row.Translations,
				})
			}
			listOpts.UsePreloaded = true
			listOpts.PreloadedRows = preloaded
			listOpts.PreloadedTotal = total
		}
	}
	html, err := rend.RenderAdminEntityList(site, currentSchema, visible, listOpts, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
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

func (s *cmsServer) handleAdminMedia(w http.ResponseWriter, r *http.Request) {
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

	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	html, err := s.getRenderer().RenderAdminMedia(site, visible, s.currentUserEmail(r), s.adminLang(w, r), s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}
