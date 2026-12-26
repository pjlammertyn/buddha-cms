package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"

	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
)

func isProtectedContentFile(cleanPath string) bool {
	low := strings.ToLower(strings.TrimSpace(cleanPath))
	switch low {
	case "site/content/permissions.yaml", "content/permissions.yaml",
		"site/content/media.yaml", "content/media.yaml",
		"site/content/publish-schedule.yaml", "content/publish-schedule.yaml":
		return true
	default:
		return false
	}
}

// sanitizeHistoryRepoPath validates and normalizes a repository-relative path for file history/diff/restore
// and returns the corresponding admin RBAC section ("templates", "schemas", "css", or "" for content).
func sanitizeHistoryRepoPath(raw string) (cleanPath string, section string, ok bool) {
	if strings.Contains(raw, "\\") {
		return "", "", false
	}
	clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(raw)), "/")
	if clean == "" || clean == "." || strings.Contains(clean, "..") {
		return "", "", false
	}
	if strings.HasPrefix(clean, "templates_admin") || strings.Contains(clean, "templates_admin") {
		return "", "", false
	}
	switch {
	case strings.HasPrefix(clean, "site/templates/"), strings.HasPrefix(clean, "templates/"):
		if rel, valid := sanitizePublicTemplateRelPath(clean); valid {
			if strings.HasPrefix(clean, "templates/") {
				return "templates/" + rel, "templates", true
			}
			return "site/templates/" + rel, "templates", true
		}
		if rel, valid := sanitizePublicTemplateCSSRelPath(clean); valid {
			if strings.HasPrefix(clean, "templates/") {
				return "templates/" + rel, "templates", true
			}
			return "site/templates/" + rel, "templates", true
		}
		return "", "", false
	case strings.HasPrefix(clean, "site/widgets/"):
		ext := strings.ToLower(path.Ext(clean))
		if ext == ".ts" || ext == ".html" || ext == ".css" || ext == ".yaml" || ext == ".yml" {
			return clean, "widgets", true
		}
		return "", "", false
	case strings.HasPrefix(clean, "site/components/"):
		ext := strings.ToLower(path.Ext(clean))
		if ext == ".ts" {
			return clean, "widgets", true
		}
		if ext == ".html" || ext == ".yaml" || ext == ".yml" {
			return clean, "templates", true
		}
		if ext == ".css" {
			return clean, "css|templates", true
		}
		return "", "", false
	case strings.HasPrefix(clean, "site/schemas/"), strings.HasPrefix(clean, "schemas/"):
		if !strings.HasSuffix(clean, ".yaml") && !strings.HasSuffix(clean, ".yml") {
			return "", "", false
		}
		if base := strings.ToLower(path.Base(clean)); base == "settings.yaml" || base == "settings.yml" {
			return "", "", false
		}
		return clean, "schemas", true
	case (strings.HasPrefix(clean, "site/styles/themes/") || strings.HasPrefix(clean, "styles/themes/")) && strings.HasSuffix(clean, ".css"):
		return clean, "css", true
	case strings.HasPrefix(clean, "site/content/"), strings.HasPrefix(clean, "content/"):
		if strings.EqualFold(clean, "site/content/permissions.yaml") || strings.EqualFold(clean, "content/permissions.yaml") ||
			strings.EqualFold(clean, "site/content/publish-schedule.yaml") || strings.EqualFold(clean, "content/publish-schedule.yaml") {
			return "", "", false
		}
		if !strings.HasSuffix(clean, ".md") && !strings.HasSuffix(clean, ".yaml") && !strings.HasSuffix(clean, ".yml") {
			return "", "", false
		}
		return clean, "", true
	default:
		return "", "", false
	}
}

func resolveContentSchemaForPath(schemas []*content.Schema, cleanPath string) *content.Schema {
	stripSite := func(p string) string {
		return strings.TrimPrefix(strings.TrimLeft(p, "/"), "site/")
	}
	normPath := stripSite(cleanPath)
	normDir := path.Dir(normPath)
	isMD := strings.HasSuffix(strings.ToLower(normPath), ".md")

	for _, sc := range schemas {
		if sc == nil {
			continue
		}
		if sc.IsSingleton() {
			if stripSite(sc.SingletonFile()) == normPath {
				return sc
			}
			continue
		}
		if isMD && stripSite(sc.CleanFolder()) == normDir {
			return sc
		}
	}
	return nil
}

func (s *cmsServer) checkHistoryPermission(w http.ResponseWriter, r *http.Request, cleanPath, section string) bool {
	// Viewing history/diff for non-content sections (templates, schemas, widgets, css)
	// is read-only for all signed-in admin users. Content files enforce schema read RBAC.
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if section != "" {
			return true
		}
		if strings.EqualFold(cleanPath, "site/content/media.yaml") || strings.EqualFold(cleanPath, "content/media.yaml") {
			return true
		}
		schemas, err := s.loadDraftSchemas(r.Context())
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return false
		}
		matchedSchema := resolveContentSchemaForPath(schemas, cleanPath)
		if matchedSchema == nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: cannot read unmanaged content file"})
			return false
		}
		allowed, err := s.checkSchemaAccess(r.Context(), r, matchedSchema.Name, false)
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return false
		}
		if !allowed {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: insufficient OIDC claims for content type " + matchedSchema.Name})
			return false
		}
		return true
	}
	if isProtectedContentFile(cleanPath) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: protected CMS system file cannot be restored via history API"})
		return false
	}
	if section == "" {
		schemas, err := s.loadDraftSchemas(r.Context())
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return false
		}
		matchedSchema := resolveContentSchemaForPath(schemas, cleanPath)
		if matchedSchema == nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: cannot restore unmanaged content file"})
			return false
		}
		allowed, err := s.checkSchemaAccess(r.Context(), r, matchedSchema.Name, true)
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return false
		}
		if !allowed {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: insufficient OIDC claims for content type " + matchedSchema.Name})
			return false
		}
		return true
	}
	allowed := false
	for _, sec := range strings.Split(section, "|") {
		sec = strings.TrimSpace(sec)
		if sec == "" {
			continue
		}
		ok, err := s.checkSectionAccess(r.Context(), r, sec)
		if err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return false
		}
		if ok {
			allowed = true
			break
		}
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden: insufficient permissions for section " + strings.ReplaceAll(section, "|", " or ")})
		return false
	}
	return true
}

func (s *cmsServer) handleAdminFileHistory(w http.ResponseWriter, r *http.Request) {
	cleanPath, section, ok := sanitizeHistoryRepoPath(r.URL.Query().Get("path"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or unsupported file path"})
		return
	}
	if !s.checkHistoryPermission(w, r, cleanPath, section) {
		return
	}

	limit := 30
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 && n <= 100 {
			limit = n
		}
	}

	commits, err := s.store.ListFileHistory(r.Context(), s.draftBranch, cleanPath, limit)
	if errors.Is(err, gitstore.ErrHistoryUnsupported) {
		writeJSON(w, http.StatusOK, map[string]any{
			"supported": false,
			"path":      cleanPath,
			"commits":   []gitstore.FileCommit{},
		})
		return
	}
	if err != nil {
		if errors.Is(err, gitstore.ErrNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{
				"supported": true,
				"path":      cleanPath,
				"commits":   []gitstore.FileCommit{},
			})
			return
		}
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	if commits == nil {
		commits = []gitstore.FileCommit{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"supported": true,
		"path":      cleanPath,
		"branch":    s.draftBranch,
		"commits":   commits,
	})
}

func (s *cmsServer) handleAdminFileVersion(w http.ResponseWriter, r *http.Request) {
	cleanPath, section, ok := sanitizeHistoryRepoPath(r.URL.Query().Get("path"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or unsupported file path"})
		return
	}
	if !s.checkHistoryPermission(w, r, cleanPath, section) {
		return
	}
	ref := strings.TrimSpace(r.URL.Query().Get("ref"))
	if ref == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing ref parameter"})
		return
	}

	fc, err := s.store.GetFileAtRef(r.Context(), ref, cleanPath)
	if errors.Is(err, gitstore.ErrHistoryUnsupported) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": err.Error()})
		return
	}
	if errors.Is(err, gitstore.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found at specified version"})
		return
	}
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"path":    cleanPath,
		"ref":     ref,
		"content": string(fc.Content),
	})
}

func (s *cmsServer) handleAdminFileDiff(w http.ResponseWriter, r *http.Request) {
	cleanPath, section, ok := sanitizeHistoryRepoPath(r.URL.Query().Get("path"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or unsupported file path"})
		return
	}
	if !s.checkHistoryPermission(w, r, cleanPath, section) {
		return
	}
	fromRef := strings.TrimSpace(r.URL.Query().Get("from"))
	toRef := strings.TrimSpace(r.URL.Query().Get("to"))
	if fromRef == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing 'from' ref parameter"})
		return
	}

	fromFC, err := s.store.GetFileAtRef(r.Context(), fromRef, cleanPath)
	if errors.Is(err, gitstore.ErrHistoryUnsupported) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": err.Error()})
		return
	}
	if err != nil && !errors.Is(err, gitstore.ErrNotFound) {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	var fromContent string
	if fromFC != nil {
		fromContent = string(fromFC.Content)
	}

	var toFC *gitstore.FileContent
	toLabel := toRef
	if toRef == "" || toRef == s.draftBranch || strings.EqualFold(toRef, "current") {
		toLabel = s.draftBranch
		toFC, err = s.store.GetFile(r.Context(), s.draftBranch, cleanPath)
	} else {
		toFC, err = s.store.GetFileAtRef(r.Context(), toRef, cleanPath)
	}
	if err != nil && !errors.Is(err, gitstore.ErrNotFound) {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	var toContent string
	if toFC != nil {
		toContent = string(toFC.Content)
	}

	lines, adds, dels := gitstore.BuildLineDiff(fromContent, toContent)
	writeJSON(w, http.StatusOK, gitstore.FileDiffResult{
		Path:      cleanPath,
		FromRef:   fromRef,
		ToRef:     toLabel,
		Additions: adds,
		Deletions: dels,
		Lines:     lines,
	})
}

func (s *cmsServer) handleAdminFileRestore(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var payload struct {
		Path string `json:"path"`
		Ref  string `json:"ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	cleanPath, section, ok := sanitizeHistoryRepoPath(payload.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid or unsupported file path"})
		return
	}
	if !s.checkHistoryPermission(w, r, cleanPath, section) {
		return
	}
	ref := strings.TrimSpace(payload.Ref)
	if ref == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing ref"})
		return
	}

	oldFC, err := s.store.GetFileAtRef(r.Context(), ref, cleanPath)
	if errors.Is(err, gitstore.ErrHistoryUnsupported) {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": err.Error()})
		return
	}
	if errors.Is(err, gitstore.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "file not found at specified version"})
		return
	}
	if err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	// Validate structured files before committing the restore
	switch {
	case (path.Dir(cleanPath) == "site/schemas" || path.Dir(cleanPath) == "schemas") && (strings.HasSuffix(cleanPath, ".yaml") || strings.HasSuffix(cleanPath, ".yml")):
		fileSlug := strings.TrimSuffix(strings.TrimSuffix(path.Base(cleanPath), ".yaml"), ".yml")
		if _, errStatus, errMsg, errLine := s.validateSchemaSaveOrRestore(r.Context(), r, fileSlug, oldFC.Content); errStatus != 0 {
			resp := map[string]any{"ok": false, "error": "cannot restore invalid schema YAML: " + errMsg}
			if errLine > 0 {
				resp["line"] = errLine
			}
			writeJSON(w, errStatus, resp)
			return
		}
	case (strings.HasPrefix(cleanPath, "site/components/") || strings.HasPrefix(cleanPath, "site/widgets/")) && strings.HasSuffix(strings.ToLower(cleanPath), ".ts"):
		if err := validateWidgetTypeScript(string(oldFC.Content)); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "cannot restore disallowed widget TypeScript: " + err.Error()})
			return
		}
	case (strings.HasPrefix(cleanPath, "site/components/") || strings.HasPrefix(cleanPath, "site/widgets/")) && (strings.HasSuffix(cleanPath, ".yaml") || strings.HasSuffix(cleanPath, ".yml")):
		if _, err := content.ParseComponent(oldFC.Content); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "cannot restore invalid component YAML: " + err.Error()})
			return
		}
	case strings.HasPrefix(cleanPath, "site/styles/themes/") || strings.HasPrefix(cleanPath, "styles/themes/") || ((strings.HasPrefix(cleanPath, "site/templates/") || strings.HasPrefix(cleanPath, "templates/") || strings.HasPrefix(cleanPath, "site/components/") || strings.HasPrefix(cleanPath, "site/widgets/")) && strings.HasSuffix(strings.ToLower(cleanPath), ".css")):
		if ok, errMsg, line := renderer.ValidateCSS(string(oldFC.Content)); !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": errMsg, "line": line})
			return
		}
	case (strings.HasPrefix(cleanPath, "site/templates/") || strings.HasPrefix(cleanPath, "templates/") || strings.HasPrefix(cleanPath, "site/components/") || strings.HasPrefix(cleanPath, "site/widgets/")) && strings.HasSuffix(strings.ToLower(cleanPath), ".html"):
		tmplDir := s.templatesDir
		if tmplDir == "" {
			tmplDir = "./site/templates"
		}
		tmplRel := strings.TrimPrefix(strings.TrimPrefix(cleanPath, "site/templates/"), "templates/")
		tmplRel = strings.TrimPrefix(tmplRel, "site/")
		site, _ := s.loadDraftSiteOnly(r.Context())
		if valRes := s.getRenderer().ValidateTemplate(tmplDir, tmplRel, string(oldFC.Content), site); !valRes.OK {
			writeJSON(w, http.StatusBadRequest, valRes)
			return
		}
	}

	shortRef := ref
	if len(shortRef) > 7 {
		shortRef = shortRef[:7]
	}
	msg := fmt.Sprintf("restore: %s to %s", cleanPath, shortRef)
	if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, cleanPath, oldFC.Content, msg); err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	// Apply live side effects matching normal save handlers
	switch {
	case strings.HasPrefix(cleanPath, "site/templates/"), strings.HasPrefix(cleanPath, "site/styles/"), strings.HasPrefix(cleanPath, "site/components/"), strings.HasPrefix(cleanPath, "site/widgets/"),
		strings.HasPrefix(cleanPath, "templates/"), strings.HasPrefix(cleanPath, "styles/"), strings.HasPrefix(cleanPath, "static/"):
		s.syncLocalAssetAndReload(r.Context(), cleanPath, oldFC.Content)
		if (strings.HasPrefix(cleanPath, "site/components/") || strings.HasPrefix(cleanPath, "site/widgets/")) && strings.HasSuffix(strings.ToLower(cleanPath), ".ts") {
			s.triggerFrontendRebuild()
		}
	case strings.HasPrefix(cleanPath, "site/schemas/"), strings.HasPrefix(cleanPath, "schemas/"):
		s.patchDraftCacheFile(cleanPath, oldFC.Content)
		if schemas, err := s.loadDraftSchemas(r.Context()); err == nil {
			s.getRenderer().SetSchemas(schemas)
		}
		s.scheduleSearchRebuild("*")
	case strings.HasPrefix(cleanPath, "site/content/"), strings.HasPrefix(cleanPath, "content/"):
		s.patchDraftCacheFile(cleanPath, oldFC.Content)
		s.scheduleSearchRebuild("*")
	}

	if schemas, err := s.loadDraftSchemas(r.Context()); err == nil {
		if resKey := resourceKeyForRepoPath(schemas, cleanPath); resKey != "" {
			newSHA := s.resolveSavedSHA(r.Context(), cleanPath, oldFC.Content)
			s.emitResourceUpdate(r, resKey, newSHA, "restore", false)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"path":          cleanPath,
		"restored_from": ref,
		"content":       string(oldFC.Content),
	})
}
