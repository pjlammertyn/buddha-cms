package main

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/media"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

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
	if !hasAssignedRoles(claims) {
		return false, nil
	}
	perms, err := s.loadAdminPermissions(ctx)
	if err != nil {
		return false, err
	}
	return content.AllowContentTypeAccess(perms, sc, claims, requireWrite), nil
}

func (s *cmsServer) handleGetSchemas(w http.ResponseWriter, r *http.Request) {
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "load draft schemas", err)
		return
	}
	site, err := s.loadDraftSiteOnly(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "load draft site", err)
		return
	}

	claims := s.userClaims(r)
	var perms *content.AdminPermissions
	authEnabled := s.auth != nil && s.auth.Enabled()
	if authEnabled {
		var permsErr error
		perms, permsErr = s.loadAdminPermissions(r.Context())
		if permsErr != nil {
			writeInternalJSONError(w, r, "load admin permissions", permsErr)
			return
		}
	}
	type schemaWithAccess struct {
		*content.Schema
		CanWrite bool `json:"can_write"`
	}

	visibleRawSchemas := make([]*content.Schema, 0, len(schemas))
	visibleByName := make(map[string]bool, len(schemas))
	for _, sc := range schemas {
		if sc == nil {
			continue
		}
		if authEnabled && (!hasAssignedRoles(claims) || !content.AllowContentTypeAccess(perms, sc, claims, false)) {
			continue
		}
		visibleRawSchemas = append(visibleRawSchemas, sc)
		visibleByName[sc.Name] = true
	}

	visibleSchemas := make([]schemaWithAccess, 0, len(visibleRawSchemas))
	for _, sc := range visibleRawSchemas {
		cloned := *sc
		cloned.Fields = append([]content.SchemaField(nil), sc.Fields...)
		for i := range cloned.Fields {
			if cloned.Fields[i].Relation != "" {
				if authEnabled {
					target := content.FindSchema(schemas, cloned.Fields[i].Relation)
					if target == nil || !visibleByName[target.Name] {
						cloned.Fields[i].Options = nil
						continue
					}
				}
				cloned.Fields[i].Options = site.RelationOptions(cloned.Fields[i].Relation)
			}
			if cloned.Fields[i].Type == "blocks" {
				cloned.Fields[i].Options = s.discoverBlockOptions(r.Context(), cloned.Fields[i].Options)
			}
		}
		canWrite := true
		if authEnabled {
			canWrite = content.AllowContentTypeAccess(perms, sc, claims, true)
		}
		visibleSchemas = append(visibleSchemas, schemaWithAccess{
			Schema:   &cloned,
			CanWrite: canWrite,
		})
	}

	entities := make(map[string][]content.SelectOption, len(visibleRawSchemas))
	for _, sc := range visibleRawSchemas {
		if sc.IsSingleton() {
			entities[sc.Name] = []content.SelectOption{{Label: sc.LabelForLang(site.Settings.DefaultLanguage), Labels: sc.Labels, Value: "site"}}
		} else {
			entities[sc.Name] = site.RelationOptions(sc.Name)
		}
	}

	links := site.LinkablePages()
	if authEnabled {
		links = site.LinkablePagesForSchemas(visibleRawSchemas)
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
		"links":               links,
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

func parseIfMatchSHA(headerVal string) string {
	raw := strings.TrimSpace(headerVal)
	if raw == "" || raw == "*" {
		return ""
	}
	if first, _, ok := strings.Cut(raw, ","); ok {
		raw = strings.TrimSpace(first)
	}
	raw = strings.TrimPrefix(raw, "W/")
	raw = strings.TrimPrefix(raw, "w/")
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) {
		raw = raw[1 : len(raw)-1]
	}
	raw = strings.TrimSpace(raw)
	if raw == "*" {
		return ""
	}
	return raw
}

func (s *cmsServer) resolveSavedSHA(ctx context.Context, filePath string, rawBytes []byte) string {
	if isRemoteGitStore(s.store) {
		if fc, err := s.store.GetFile(ctx, s.draftBranch, filePath); err == nil && fc != nil {
			if sha := strings.TrimSpace(fc.SHA); sha != "" {
				return sha
			}
		}
	}
	return gitstore.ContentSHA(rawBytes)
}

func (s *cmsServer) handleGetEntity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	entityType := r.PathValue("type")
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	_, filePath, slug, isYAML, ok := entityFilePath(schemas, entityType, r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown content type"})
		return
	}
	allowed, err := s.checkSchemaAccess(r.Context(), r, entityType, false)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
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
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	var fm map[string]any
	var body string
	if isYAML {
		if err := yaml.Unmarshal(fc.Content, &fm); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
	} else {
		fmBytes, mdBody, err := content.SplitFrontmatter(fc.Content)
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
		if err := yaml.Unmarshal(fmBytes, &fm); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
		body = mdBody
	}

	var translationLangs []string
	if !isYAML {
		if site, siteErr := s.loadDraftSiteOnly(r.Context()); siteErr == nil {
			if ent := site.Entities[entityType][slug]; ent != nil && len(ent.Translations) > 0 {
				for l := range ent.Translations {
					translationLangs = append(translationLangs, l)
				}
				sort.Strings(translationLangs)
			}
		}
	}

	sha := strings.TrimSpace(fc.SHA)
	if sha == "" {
		sha = gitstore.ContentSHA(fc.Content)
	}
	w.Header().Set("ETag", `"`+sha+`"`)

	writeJSON(w, http.StatusOK, map[string]any{
		"slug":         slug,
		"frontmatter":  fm,
		"body":         body,
		"translations": translationLangs,
		"sha":          sha,
	})
}

func (s *cmsServer) handleSaveEntity(w http.ResponseWriter, r *http.Request) {
	entityType := r.PathValue("type")
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	sc, filePath, slug, isYAML, ok := entityFilePath(schemas, entityType, r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown content type"})
		return
	}
	allowed, err := s.checkSchemaAccess(r.Context(), r, entityType, true)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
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
		ExpectedSHA string         `json:"expected_sha"`
		CreateOnly  bool           `json:"create_only"`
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
	if isYAML {
		parsedSettings, err := content.ParseSiteSettings(filePath, rawBytes)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		site, err := s.loadDraftSiteOnly(r.Context())
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
		if site.Settings.DefaultLanguage != parsedSettings.DefaultLanguage ||
			!slices.Equal(site.Settings.Languages, parsedSettings.Languages) {
			_, files, err := s.loadDraftSite(r.Context())
			if err != nil {
				writeInternalJSONError(w, r, "request failed", err)
				return
			}
			putSiteFile(files, filePath, rawBytes)
			if _, err := content.LoadFromFilesWithSchemas(files, schemas); err != nil {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
				return
			}
		}
	} else {
		site, err := s.loadDraftSiteOnly(r.Context())
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
		if s.draftIndex != nil && isRemoteGitStore(s.store) {
			if _, err := s.draftIndex.ValidateEntityUpsert(r.Context(), filePath, rawBytes, sc, schemas); err != nil {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
				return
			}
		} else {
			if _, err := site.ValidateEntityUpsert(filePath, rawBytes, sc); err != nil {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
				return
			}
		}
	}

	expectedSHA := strings.TrimSpace(payload.ExpectedSHA)
	if expectedSHA == "" {
		expectedSHA = parseIfMatchSHA(r.Header.Get("If-Match"))
	}
	createOnly := expectedSHA == "" && (payload.CreateOnly || strings.TrimSpace(r.Header.Get("If-None-Match")) == "*")

	saveCtx := s.commitContext(r)
	if expectedSHA != "" {
		saveCtx = gitstore.WithExpectedSHA(saveCtx, expectedSHA)
	} else if createOnly {
		saveCtx = gitstore.WithCreateOnly(saveCtx)
	}

	msg := fmt.Sprintf("cms: save %s", filePath)
	if err := s.store.SaveFile(saveCtx, s.draftBranch, filePath, rawBytes, msg); err != nil {
		if errors.Is(err, gitstore.ErrConflict) {
			s.writeConflictJSON(w, r, filePath, expectedSHA)
			return
		}
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	s.patchDraftCacheFile(filePath, rawBytes)

	s.scheduleSearchRebuild(entitySearchScopes(sc, slug, langFromFrontmatter(payload.Frontmatter))...)

	newSHA := s.resolveSavedSHA(r.Context(), filePath, rawBytes)
	w.Header().Set("ETag", `"`+newSHA+`"`)
	s.emitResourceUpdate(r, "entity:"+entityType+"/"+slug, newSHA, "ui", false)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"path": filePath,
		"slug": slug,
		"sha":  newSHA,
	})
}

func (s *cmsServer) handlePreviewEntity(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	entityType := r.PathValue("type")
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeInternalJSONOKError(w, r, "request failed", err)
		return
	}
	sc, filePath, slug, isYAML, ok := entityFilePath(schemas, entityType, r.PathValue("slug"))
	if !ok || isYAML {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "preview is only supported for markdown content types"})
		return
	}
	allowed, err := s.checkSchemaAccess(r.Context(), r, entityType, false)
	if err != nil {
		writeInternalJSONOKError(w, r, "request failed", err)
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

	site, err := s.loadDraftSiteOnly(r.Context())
	if err != nil {
		writeInternalJSONOKError(w, r, "request failed", err)
		return
	}
	candidateEnt, err := site.ValidateEntityUpsert(filePath, rawBytes, sc)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	previewSite, err := site.WithUpsertedEntity(candidateEnt, sc)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	ent := previewSite.Entities[entityType][slug]
	if ent == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "entity not found in preview graph"})
		return
	}

	res, err := s.getRenderer().RenderPreviewEntity(previewSite, ent, sc)
	if err != nil {
		writeInternalJSONOKError(w, r, "request failed", err)
		return
	}

	ownerSub := ""
	if s.auth != nil && s.auth.Enabled() {
		if sess, ok := s.auth.CurrentSession(r); ok && sess != nil {
			ownerSub = sess.Sub
		}
	}
	token, err := s.savePreviewSnapshot(res, ownerSub)
	if err != nil {
		writeInternalJSONOKError(w, r, "save preview snapshot", err)
		return
	}

	rel := "/_cms/preview/" + token
	previewURL := rel
	previewFrameURL := rel
	if s.isDualOrigin() {
		previewOrigin := s.previewOriginURL(r)
		previewURL = previewOrigin + rel
		previewFrameURL = previewURL
		if s.auth != nil && s.auth.Enabled() && !s.draftPreviewPublic {
			if sess, ok := s.auth.CurrentSession(r); ok && sess != nil {
				if code, codeErr := s.auth.IssuePreviewHandoff(*sess, rel); codeErr == nil {
					previewFrameURL = previewOrigin + "/auth/preview-callback?code=" + url.QueryEscape(code)
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"html":              string(res.HTML),
		"route":             ent.Route,
		"title":             ent.Title,
		"preview_url":       previewURL,
		"preview_frame_url": previewFrameURL,
	})
}

func (s *cmsServer) handleDeleteEntity(w http.ResponseWriter, r *http.Request) {
	entityType := r.PathValue("type")
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	sc, filePath, slug, isYAML, ok := entityFilePath(schemas, entityType, r.PathValue("slug"))
	if !ok || isYAML {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot delete this content type"})
		return
	}
	allowed, err := s.checkSchemaAccess(r.Context(), r, entityType, true)
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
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
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	s.deleteDraftCacheFile(filePath)

	s.scheduleSearchRebuild(entitySearchScopes(sc, slug, "")...)
	s.emitResourceUpdate(r, "entity:"+entityType+"/"+slug, "", "ui", true)

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": filePath})
}
