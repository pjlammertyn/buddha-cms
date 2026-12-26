package main

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/renderer"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

func sanitizePublicTemplatePathWithExt(raw, ext string) (string, bool) {
	clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(raw)), "/")
	if clean == "" || clean == "." || strings.Contains(clean, "..") {
		return "", false
	}
	if strings.HasPrefix(clean, "templates_admin") || strings.Contains(clean, "templates_admin") {
		return "", false
	}
	clean = strings.TrimPrefix(clean, "site/templates/")
	clean = strings.TrimPrefix(clean, "site/")
	clean = strings.TrimPrefix(clean, "templates/")
	if clean == "admin.html" || strings.HasPrefix(clean, "admin/") {
		return "", false
	}
	if !strings.HasSuffix(clean, ext) {
		return "", false
	}
	return clean, true
}

func sanitizePublicTemplateRelPath(raw string) (string, bool) {
	return sanitizePublicTemplatePathWithExt(raw, ".html")
}

func sanitizePublicTemplateCSSRelPath(raw string) (string, bool) {
	return sanitizePublicTemplatePathWithExt(raw, ".css")
}

func (s *cmsServer) loadPublicTemplateCSS(ctx context.Context, tmplDir, rel string) (string, string, string) {
	cssRel := strings.TrimSuffix(rel, ".html") + ".css"
	cssRepoPath := "site/templates/" + cssRel
	for _, storePath := range []string{cssRepoPath, "templates/" + cssRel} {
		if fc, err := s.store.GetFile(ctx, s.draftBranch, storePath); err == nil {
			return cssRepoPath, string(fc.Content), resolveFileSHA(fc, nil)
		}
	}
	if data, err := os.ReadFile(filepath.Join(tmplDir, filepath.FromSlash(cssRel))); err == nil {
		return cssRepoPath, string(data), gitstore.ContentSHA(data)
	}
	return cssRepoPath, "", ""
}

func (s *cmsServer) handleAdminListTemplates(w http.ResponseWriter, r *http.Request) {
	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	siteRoot := siteRootFromTemplatesDir(tmplDir)

	// Collect public templates from disk / gitstore under site/templates/ only (components live in /admin/components/; admin templates are protected)
	_ = siteRoot
	seen := make(map[string]adminFileItem)

	for _, dir := range []string{"site/templates", "templates"} {
		if paths, err := s.store.ListFiles(r.Context(), s.draftBranch, dir); err == nil {
			for _, p := range paths {
				rel, ok := sanitizePublicTemplateRelPath(p)
				if !ok || strings.HasPrefix(rel, "components/") {
					continue
				}
				fc, err := s.store.GetFile(r.Context(), s.draftBranch, p)
				if err != nil {
					continue
				}
				cssPath, cssContent, cssSHA := s.loadPublicTemplateCSS(r.Context(), tmplDir, rel)
				seen[rel] = adminFileItem{
					Name:       rel,
					Path:       p,
					CSSPath:    cssPath,
					Content:    string(fc.Content),
					CSSContent: cssContent,
					SHA:        resolveFileSHA(fc, nil),
					CSSSHA:     cssSHA,
				}
			}
		}
	}

	// Ensure local site/templates/ files are also visible even if remote store didn't list them
	_ = filepath.WalkDir(tmplDir, func(full string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".html") {
			return nil
		}
		rel, err := filepath.Rel(tmplDir, full)
		if err != nil {
			return nil
		}
		relSlash, ok := sanitizePublicTemplateRelPath(filepath.ToSlash(rel))
		if !ok || strings.HasPrefix(relSlash, "components/") {
			return nil
		}
		if _, exists := seen[relSlash]; exists {
			return nil
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return nil
		}
		cssPath, cssContent, cssSHA := s.loadPublicTemplateCSS(r.Context(), tmplDir, relSlash)
		seen[relSlash] = adminFileItem{
			Name:       relSlash,
			Path:       "site/templates/" + relSlash,
			CSSPath:    cssPath,
			Content:    string(data),
			CSSContent: cssContent,
			SHA:        gitstore.ContentSHA(data),
			CSSSHA:     cssSHA,
		}
		return nil
	})

	items := make([]adminFileItem, 0, len(seen))
	for _, it := range seen {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })

	writeJSON(w, http.StatusOK, map[string]any{"templates": items})
}

func (s *cmsServer) filterSiteForRequest(ctx context.Context, r *http.Request, site *content.SiteData) *content.SiteData {
	if site == nil || s.auth == nil || !s.auth.Enabled() {
		return site
	}
	visible := s.filterVisibleSchemas(ctx, r, site.Schemas)
	visibleNames := make(map[string]bool, len(visible))
	filtered := &content.SiteData{
		Settings:        site.Settings,
		Schemas:         visible,
		SchemasByName:   make(map[string]*content.Schema, len(visible)),
		SchemasByFolder: make(map[string]*content.Schema, len(visible)*2),
		Entities:        make(map[string]map[string]*content.Entity, len(visible)),
		EntityLists:     make(map[string][]*content.Entity, len(visible)),
		Routes:          make(map[string]*content.Entity),
	}
	for _, sc := range visible {
		if sc == nil {
			continue
		}
		visibleNames[sc.Name] = true
		filtered.SchemasByName[sc.Name] = sc
		if !sc.IsSingleton() {
			folder := sc.CleanFolder()
			if folder != "" {
				filtered.SchemasByFolder[folder] = sc
				if strings.HasPrefix(folder, "site/") {
					filtered.SchemasByFolder[strings.TrimPrefix(folder, "site/")] = sc
				} else {
					filtered.SchemasByFolder["site/"+folder] = sc
				}
			}
			if m, ok := site.Entities[sc.Name]; ok {
				filtered.Entities[sc.Name] = m
			}
			if list, ok := site.EntityLists[sc.Name]; ok {
				filtered.EntityLists[sc.Name] = list
			}
		}
	}
	for route, ent := range site.Routes {
		if ent != nil && visibleNames[ent.Type] {
			filtered.Routes[route] = ent
		}
	}
	return filtered
}

func (s *cmsServer) handleAdminValidateTemplate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var payload struct {
		Path       string `json:"path"`
		Content    string `json:"content"`
		CSSContent string `json:"css_content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	rel, ok := sanitizePublicTemplateRelPath(payload.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, renderer.TemplateValidationResult{
			OK:    false,
			Phase: "parse",
			Error: "invalid template path: only public .html files under site/templates/, site/components/, or site/widgets/ are allowed",
		})
		return
	}
	requiredSection := "templates"
	if strings.HasPrefix(rel, "widgets/") {
		requiredSection = "widgets"
	}
	if !s.requireComponentSection(w, r, requiredSection) {
		return
	}

	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	site, _ := s.loadDraftSiteOnly(r.Context())
	filteredSite := s.filterSiteForRequest(r.Context(), r, site)
	res := s.getRenderer().ValidateTemplate(tmplDir, rel, payload.Content, filteredSite)
	if !res.OK {
		writeJSON(w, http.StatusOK, res)
		return
	}
	if strings.TrimSpace(payload.CSSContent) != "" {
		if cssOK, errMsg, line := renderer.ValidateCSS(payload.CSSContent); !cssOK {
			writeJSON(w, http.StatusOK, renderer.TemplateValidationResult{
				OK:    false,
				Phase: "css",
				Line:  line,
				Error: errMsg,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *cmsServer) handleAdminSaveTemplate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var payload struct {
		Path           string  `json:"path"`
		Content        string  `json:"content"`
		CSSContent     *string `json:"css_content,omitempty"`
		ExpectedSHA    string  `json:"expected_sha"`
		ExpectedCSSSHA string  `json:"expected_css_sha"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	rel, ok := sanitizePublicTemplateRelPath(payload.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "invalid template path: editing admin templates is forbidden",
		})
		return
	}

	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	site, _ := s.loadDraftSiteOnly(r.Context())
	valRes := s.getRenderer().ValidateTemplate(tmplDir, rel, payload.Content, site)
	if !valRes.OK {
		writeJSON(w, http.StatusBadRequest, valRes)
		return
	}
	if payload.CSSContent != nil && strings.TrimSpace(*payload.CSSContent) != "" {
		if cssOK, errMsg, line := renderer.ValidateCSS(*payload.CSSContent); !cssOK {
			writeJSON(w, http.StatusBadRequest, renderer.TemplateValidationResult{
				OK:    false,
				Phase: "css",
				Line:  line,
				Error: errMsg,
			})
			return
		}
	}

	repoPath := "site/templates/" + rel
	if strings.HasPrefix(rel, "components/") {
		repoPath = "site/" + rel
	}
	cssRepoPath := strings.TrimSuffix(repoPath, ".html") + ".css"
	expectedSHA := strings.TrimSpace(payload.ExpectedSHA)
	if expectedSHA == "" {
		expectedSHA = parseIfMatchSHA(r.Header.Get("If-Match"))
	}
	if expectedSHA != "" {
		conflict, chkErr := s.checkFileExpectedSHA(r.Context(), repoPath, expectedSHA)
		if chkErr != nil {
			writeInternalJSONError(w, r, "request failed", chkErr)
			return
		}
		if conflict {
			s.writeConflictJSON(w, r, repoPath, expectedSHA)
			return
		}
	}
	if payload.CSSContent != nil && strings.TrimSpace(payload.ExpectedCSSSHA) != "" {
		conflict, chkErr := s.checkFileExpectedSHA(r.Context(), cssRepoPath, payload.ExpectedCSSSHA)
		if chkErr != nil {
			writeInternalJSONError(w, r, "request failed", chkErr)
			return
		}
		if conflict {
			s.writeConflictJSON(w, r, cssRepoPath, payload.ExpectedCSSSHA)
			return
		}
	}
	batch := []gitstore.BatchFile{{
		Path:    repoPath,
		Content: []byte(payload.Content),
	}}
	deleteLocalCSS := false
	if payload.CSSContent != nil {
		if strings.TrimSpace(*payload.CSSContent) != "" {
			batch = append(batch, gitstore.BatchFile{
				Path:    cssRepoPath,
				Content: []byte(*payload.CSSContent),
			})
		} else {
			deleteLocalCSS = true
			if _, err := s.store.GetFile(r.Context(), s.draftBranch, cssRepoPath); err == nil {
				batch = append(batch, gitstore.BatchFile{
					Path:   cssRepoPath,
					Delete: true,
				})
			}
		}
	}

	msg := fmt.Sprintf("templates: update %s", repoPath)
	if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}

	// Mirror written assets (for remote Git providers) and remove deleted CSS file locally, then reload live renderer once.
	if isRemoteGitStore(s.store) {
		for _, bf := range batch {
			if bf.Delete || !isHydratedAssetPath(bf.Path) {
				continue
			}
			localPath := filepath.Join(s.assetRootDir(), filepath.FromSlash(bf.Path))
			if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err == nil {
				_ = writeFileAtomic(localPath, bf.Content)
			}
		}
	}
	if deleteLocalCSS {
		localCSS := filepath.Join(s.assetRootDir(), filepath.FromSlash(cssRepoPath))
		_ = os.Remove(localCSS)
	}
	if err := s.reloadRenderer(r.Context()); err != nil {
		log.Printf("templates: reload renderer after save %s failed: %v", repoPath, err)
	}
	newSHA := s.resolveSavedSHA(r.Context(), repoPath, []byte(payload.Content))
	var newCSSSHA string
	if payload.CSSContent != nil && strings.TrimSpace(*payload.CSSContent) != "" {
		newCSSSHA = s.resolveSavedSHA(r.Context(), cssRepoPath, []byte(*payload.CSSContent))
	}
	w.Header().Set("ETag", `"`+newSHA+`"`)
	s.emitResourceUpdate(r, "studio:template/"+repoPath, newSHA, "ui", false)

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": repoPath, "css_path": cssRepoPath, "sha": newSHA, "css_sha": newCSSSHA})
}

func (s *cmsServer) handleAdminDeleteTemplate(w http.ResponseWriter, r *http.Request) {
	rawPath := strings.TrimSpace(r.URL.Query().Get("path"))
	rel, ok := sanitizePublicTemplateRelPath(rawPath)
	if !ok || !strings.HasPrefix(rel, "blocks/") {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "only section block templates under blocks/*.html can be deleted",
		})
		return
	}

	repoPath := "site/templates/" + rel
	cssRel := strings.TrimSuffix(rel, ".html") + ".css"
	cssRepoPath := "site/templates/" + cssRel
	var batch []gitstore.BatchFile
	if _, err := s.store.GetFile(r.Context(), s.draftBranch, repoPath); err == nil {
		batch = append(batch, gitstore.BatchFile{Path: repoPath, Delete: true})
	}
	if _, err := s.store.GetFile(r.Context(), s.draftBranch, cssRepoPath); err == nil {
		batch = append(batch, gitstore.BatchFile{Path: cssRepoPath, Delete: true})
	}

	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	localFile := filepath.Join(tmplDir, filepath.FromSlash(rel))
	localCSS := filepath.Join(tmplDir, filepath.FromSlash(cssRel))
	localExists := false
	if info, err := os.Stat(localFile); err == nil && !info.IsDir() {
		localExists = true
	}
	localCSSExists := false
	if info, err := os.Stat(localCSS); err == nil && !info.IsDir() {
		localCSSExists = true
	}

	if len(batch) == 0 && !localExists && !localCSSExists {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "section block template not found"})
		return
	}

	if len(batch) > 0 {
		msg := fmt.Sprintf("templates: delete %s", repoPath)
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
			writeInternalJSONError(w, r, "request failed", err)
			return
		}
	}
	if localExists {
		_ = os.Remove(localFile)
	}
	if localCSSExists {
		_ = os.Remove(localCSS)
	}
	if err := s.reloadRenderer(r.Context()); err != nil {
		log.Printf("templates: reload renderer after delete %s failed: %v", rel, err)
	}
	s.emitResourceUpdate(r, "studio:template/"+repoPath, "", "ui", true)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"deleted": rel,
	})
}
