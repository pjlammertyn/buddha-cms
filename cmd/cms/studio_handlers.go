package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/media"
	"buddha-cms/internal/renderer"
)

var yamlLineErrRegex = regexp.MustCompile(`line (\d+):`)

func extractYAMLErrorLine(err error) int {
	if err == nil {
		return 0
	}
	m := yamlLineErrRegex.FindStringSubmatch(err.Error())
	if len(m) >= 2 {
		if n, convErr := strconv.Atoi(m[1]); convErr == nil && n > 0 {
			return n
		}
	}
	return 0
}

func (s *cmsServer) renderAdminStudioPage(w http.ResponseWriter, r *http.Request, section, headingKey, subtitleKey string) {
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
	uiLang := s.adminLang(w, r)
	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	rend := s.getRenderer()
	html, err := rend.RenderAdminStudioSection(site, visible, section, rend.T(uiLang, headingKey), rend.T(uiLang, subtitleKey), s.currentUserEmail(r), uiLang, s.adminAccess(r.Context(), r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

func (s *cmsServer) handleAdminTemplatesPage(w http.ResponseWriter, r *http.Request) {
	s.renderAdminStudioPage(w, r, "templates", "studio.templates_title", "studio.templates_subtitle")
}

func (s *cmsServer) handleAdminComponentsPage(w http.ResponseWriter, r *http.Request) {
	s.renderAdminStudioPage(w, r, "components", "studio.components_title", "studio.components_subtitle")
}

func (s *cmsServer) handleAdminSchemasPage(w http.ResponseWriter, r *http.Request) {
	s.renderAdminStudioPage(w, r, "schemas", "studio.schemas_title", "studio.schemas_subtitle")
}

func (s *cmsServer) handleAdminCSSPage(w http.ResponseWriter, r *http.Request) {
	s.renderAdminStudioPage(w, r, "css", "studio.css_title", "studio.css_subtitle")
}

// --- Schema Editor API ---

type adminFileItem struct {
	Name             string            `json:"name"`
	Path             string            `json:"path"`
	CSSPath          string            `json:"css_path,omitempty"`
	Label            string            `json:"label,omitempty"`
	Labels           map[string]string `json:"labels,omitempty"`
	DetailTemplate   string            `json:"detail_template,omitempty"`
	OverviewTemplate string            `json:"overview_template,omitempty"`
	Content          string            `json:"content"`
	CSSContent       string            `json:"css_content,omitempty"`
	ReadOnly         bool              `json:"read_only,omitempty"`
}

func (s *cmsServer) handleAdminListSchemas(w http.ResponseWriter, r *http.Request) {
	schemaDir := "site/schemas"
	paths, err := s.store.ListFiles(r.Context(), s.draftBranch, schemaDir)
	if (err != nil && errors.Is(err, gitstore.ErrNotFound)) || len(paths) == 0 {
		if legacyPaths, legacyErr := s.store.ListFiles(r.Context(), s.draftBranch, "schemas"); legacyErr == nil && len(legacyPaths) > 0 {
			schemaDir = "schemas"
			paths = legacyPaths
			err = nil
		}
	}
	if err != nil && !errors.Is(err, gitstore.ErrNotFound) {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	sort.Strings(paths)
	items := make([]adminFileItem, 0, len(paths))
	for _, p := range paths {
		if path.Dir(p) != schemaDir {
			continue
		}
		if !strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".yml") {
			continue
		}
		fc, err := s.store.GetFile(r.Context(), s.draftBranch, p)
		if err != nil {
			continue
		}
		name := strings.TrimSuffix(strings.TrimSuffix(path.Base(p), ".yaml"), ".yml")
		if strings.EqualFold(name, "settings") {
			continue
		}
		label := name
		var labelsMap map[string]string
		var detailTmpl, overviewTmpl string
		if sc, err := content.ParseSchema(fc.Content); err == nil {
			if strings.EqualFold(sc.Name, "settings") {
				continue
			}
			if l := sc.LabelForLang(""); l != "" {
				label = l
			}
			labelsMap = sc.Labels
			if !sc.Singleton {
				detailTmpl = sc.DetailTemplate()
				if sc.Overview.Enabled {
					overviewTmpl = sc.OverviewTemplate()
				}
			}
		}
		items = append(items, adminFileItem{
			Name:             name,
			Path:             p,
			Label:            label,
			Labels:           labelsMap,
			DetailTemplate:   detailTmpl,
			OverviewTemplate: overviewTmpl,
			Content:          string(fc.Content),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"schemas": items})
}

func (s *cmsServer) handleAdminSaveSchema(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	name := media.Slugify(r.PathValue("name"))
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid schema name"})
		return
	}
	if strings.EqualFold(name, "settings") {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "settings schema is built-in and cannot be modified in CMS Studio",
		})
		return
	}
	var payload struct {
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	sc, err := content.ParseSchema([]byte(payload.Content))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
			"line":  extractYAMLErrorLine(err),
		})
		return
	}
	if sc.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "schema YAML must define a non-empty 'name' field",
			"line":  1,
		})
		return
	}
	if strings.EqualFold(sc.Name, "settings") {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "settings schema is built-in and cannot be modified in CMS Studio",
		})
		return
	}

	repoPath := fmt.Sprintf("site/schemas/%s.yaml", name)
	msg := fmt.Sprintf("schema: update %s", repoPath)
	if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, repoPath, []byte(payload.Content), msg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.patchDraftCacheFile(repoPath, []byte(payload.Content))

	// Auto-create starter detail (and optional overview) templates for non-singleton schemas if they don't exist yet.
	var createdTemplates []string
	if !sc.IsSingleton() {
		tmplDir := s.templatesDir
		if tmplDir == "" {
			tmplDir = "./site/templates"
		}
		templateExists := func(rel string) bool {
			if rel == "" {
				return true
			}
			if _, err := s.store.GetFile(r.Context(), s.draftBranch, "site/templates/"+rel); err == nil {
				return true
			}
			if _, err := s.store.GetFile(r.Context(), s.draftBranch, "templates/"+rel); err == nil {
				return true
			}
			if _, err := os.Stat(filepath.Join(tmplDir, filepath.FromSlash(rel))); err == nil {
				return true
			}
			return false
		}

		if detailRel, ok := sanitizePublicTemplateRelPath(sc.DetailTemplate()); ok {
			if !templateExists(detailRel) {
				starter := generateDetailTemplateStarter(sc)
				tPath := "site/templates/" + detailRel
				if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, tPath, []byte(starter), fmt.Sprintf("templates: scaffold %s for schema %s", tPath, sc.Name)); err == nil {
					s.syncLocalAssetAndReload(r.Context(), tPath, []byte(starter))
					createdTemplates = append(createdTemplates, tPath)
				}
			}
			cssRel := strings.TrimSuffix(detailRel, ".html") + ".css"
			if !templateExists(cssRel) {
				starterCSS := generateDetailTemplateCSSStarter()
				cPath := "site/templates/" + cssRel
				if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, cPath, []byte(starterCSS), fmt.Sprintf("templates: scaffold %s for schema %s", cPath, sc.Name)); err == nil {
					s.syncLocalAssetAndReload(r.Context(), cPath, []byte(starterCSS))
					createdTemplates = append(createdTemplates, cPath)
				}
			}
		}

		if sc.Overview.Enabled {
			if ovRel, ok := sanitizePublicTemplateRelPath(sc.OverviewTemplate()); ok {
				if !templateExists(ovRel) {
					starter := generateOverviewTemplateStarter(sc)
					tPath := "site/templates/" + ovRel
					if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, tPath, []byte(starter), fmt.Sprintf("templates: scaffold %s for schema %s", tPath, sc.Name)); err == nil {
						s.syncLocalAssetAndReload(r.Context(), tPath, []byte(starter))
						createdTemplates = append(createdTemplates, tPath)
					}
				}
				cssRel := strings.TrimSuffix(ovRel, ".html") + ".css"
				if !templateExists(cssRel) {
					starterCSS := generateOverviewTemplateCSSStarter()
					cPath := "site/templates/" + cssRel
					if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, cPath, []byte(starterCSS), fmt.Sprintf("templates: scaffold %s for schema %s", cPath, sc.Name)); err == nil {
						s.syncLocalAssetAndReload(r.Context(), cPath, []byte(starterCSS))
						createdTemplates = append(createdTemplates, cPath)
					}
				}
			}
		}
	}

	if schemas, err := s.loadDraftSchemas(r.Context()); err == nil {
		s.getRenderer().SetSchemas(schemas)
	}
	s.scheduleSearchRebuild("*")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"path":              repoPath,
		"schema":            sc,
		"created_templates": createdTemplates,
	})
}

func safeGoTemplateVar(name string) string {
	return strings.ReplaceAll(name, "-", "_")
}

func generateDetailTemplateCSSStarter() string {
	return `.entity-header {
  display: flex;
  flex-wrap: wrap;
  gap: 1.75rem;
  margin-bottom: 2rem;
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 1.5rem;
}
.layout-centered {
  max-width: 760px;
  margin: 0 auto;
}
.layout-centered .entity-header {
  flex-direction: column;
  align-items: center;
  text-align: center;
}
:global(.entity-featured-image) {
  max-width: 360px;
  border-radius: var(--radius);
  display: block;
}
.entity-content {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius);
  padding: 1.5rem;
  margin-bottom: 2rem;
}
`
}

func generateDetailTemplateStarter(sc *content.Schema) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<article class=\"entity-page %s-page layout-{{.Settings.EntityLayout}}\">\n", sc.Name)
	b.WriteString("  <header class=\"entity-header\">\n")

	// Render first image field (if any) in header media area
	for _, f := range sc.Fields {
		if f.Type == "image" {
			v := safeGoTemplateVar(f.Name)
			fmt.Fprintf(&b, "    {{$img_%s := .Current.Image %q}}\n", v, f.Name)
			fmt.Fprintf(&b, "    {{if and $img_%s (gt (len $img_%s.Widths) 0)}}\n", v, v)
			b.WriteString("    <div class=\"entity-media\">\n")
			fmt.Fprintf(&b, "      {{component \"image\" $img_%s \"class\" \"entity-featured-image\" \"alt_fallback\" .Current.Title}}\n", v)
			b.WriteString("    </div>\n")
			b.WriteString("    {{end}}\n")
		}
	}

	b.WriteString("    <div class=\"entity-meta\">\n")
	b.WriteString("      <h1>{{.Current.Title}}</h1>\n")

	hasMarkdown := false
	for _, f := range sc.Fields {
		v := safeGoTemplateVar(f.Name)
		switch f.Type {
		case "markdown":
			hasMarkdown = true
		case "select", "radio":
			if f.Name == "lang" {
				continue
			}
			fmt.Fprintf(&b, "      {{$val_%s := .Current.Field %q}}\n", v, f.Name)
			fmt.Fprintf(&b, "      {{if $val_%s}}\n", v)
			fmt.Fprintf(&b, "      <p class=\"badge\">{{optionLabel %q %q $val_%s .Current.Lang}}</p>\n", sc.Name, f.Name, v)
			b.WriteString("      {{end}}\n")
		case "text":
			if f.Name == "title" || f.Name == "url" {
				continue
			}
			fmt.Fprintf(&b, "      {{$val_%s := .Current.Field %q}}\n", v, f.Name)
			fmt.Fprintf(&b, "      {{if $val_%s}}\n", v)
			fmt.Fprintf(&b, "      <p>{{$val_%s}}</p>\n", v)
			b.WriteString("      {{end}}\n")
		case "multiselect":
			if strings.TrimSpace(f.Relation) != "" {
				fmt.Fprintf(&b, "      {{$rel_%s := .Current.Related %q}}\n", v, f.Name)
				fmt.Fprintf(&b, "      {{if $rel_%s}}\n", v)
				b.WriteString("      <ul class=\"tag-list\">\n")
				fmt.Fprintf(&b, "        {{range $rel_%s}}\n", v)
				b.WriteString("        <li><a href=\"{{.Route}}\">{{.Title}}</a></li>\n")
				b.WriteString("        {{end}}\n")
				b.WriteString("      </ul>\n")
				b.WriteString("      {{end}}\n")
			}
		}
	}

	b.WriteString("    </div>\n")
	b.WriteString("  </header>\n")

	if hasMarkdown {
		b.WriteString(`
  <section class="entity-content">
    {{if .IsDraft}}
    <cms-markdown-renderer><div class="markdown-body">{{.Current.ContentHTML}}</div></cms-markdown-renderer>
    {{else}}
    <div class="markdown-body">{{.Current.ContentHTML}}</div>
    {{end}}
  </section>
`)
	}

	b.WriteString("</article>\n")
	return b.String()
}

func generateOverviewTemplateCSSStarter() string {
	return `.directory-section {
  margin-bottom: 2.5rem;
}
.section-heading-row {
  display: flex;
  justify-content: space-between;
  align-items: baseline;
  flex-wrap: wrap;
  gap: 0.5rem;
  margin-bottom: 0.75rem;
}
.section-search-link {
  color: var(--primary);
  font-weight: 600;
  font-size: 0.95rem;
  text-decoration: none;
}
.section-search-link:hover {
  text-decoration: underline;
}
`
}

func generateOverviewTemplateStarter(sc *content.Schema) string {
	var b strings.Builder
	b.WriteString(`<section class="directory-section">
  <div class="section-heading-row">
    <h1>{{.Title}}</h1>
    {{if .SearchURL}}
    <a class="section-search-link" href="{{.SearchURL}}">{{.SearchTitle}} &rarr;</a>
    {{end}}
  </div>
  <ul class="card-grid">
    {{range .Items}}
    <li class="card">
      <h2><a href="{{.Route}}">{{.Title}}</a></h2>
`)
	for _, f := range sc.Fields {
		if f.Name == "summary" && f.Type == "text" {
			b.WriteString("      {{$summary := .Field \"summary\"}}\n")
			b.WriteString("      {{if $summary}}<p>{{$summary}}</p>{{end}}\n")
			break
		}
	}
	b.WriteString(`    </li>
    {{end}}
  </ul>
</section>
`)
	return b.String()
}

// --- Public Template Editor & Validator API (templates/ ONLY, never templates_admin/) ---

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

func (s *cmsServer) loadPublicTemplateCSS(ctx context.Context, tmplDir, rel string) (string, string) {
	cssRel := strings.TrimSuffix(rel, ".html") + ".css"
	cssRepoPath := "site/templates/" + cssRel
	for _, storePath := range []string{cssRepoPath, "templates/" + cssRel} {
		if fc, err := s.store.GetFile(ctx, s.draftBranch, storePath); err == nil {
			return cssRepoPath, string(fc.Content)
		}
	}
	if data, err := os.ReadFile(filepath.Join(tmplDir, filepath.FromSlash(cssRel))); err == nil {
		return cssRepoPath, string(data)
	}
	return cssRepoPath, ""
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
				cssPath, cssContent := s.loadPublicTemplateCSS(r.Context(), tmplDir, rel)
				seen[rel] = adminFileItem{
					Name:       rel,
					Path:       p,
					CSSPath:    cssPath,
					Content:    string(fc.Content),
					CSSContent: cssContent,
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
		cssPath, cssContent := s.loadPublicTemplateCSS(r.Context(), tmplDir, relSlash)
		seen[relSlash] = adminFileItem{
			Name:       relSlash,
			Path:       "site/templates/" + relSlash,
			CSSPath:    cssPath,
			Content:    string(data),
			CSSContent: cssContent,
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

	tmplDir := s.templatesDir
	if tmplDir == "" {
		tmplDir = "./site/templates"
	}
	site, _, _ := s.loadDraftSite(r.Context())
	res := s.getRenderer().ValidateTemplate(tmplDir, rel, payload.Content, site)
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
		Path       string  `json:"path"`
		Content    string  `json:"content"`
		CSSContent *string `json:"css_content,omitempty"`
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
	site, _, _ := s.loadDraftSite(r.Context())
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
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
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

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": repoPath, "css_path": cssRepoPath})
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
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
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

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"deleted": rel,
	})
}

// --- Components & Widgets Studio API (site/components/<name>/*, site/widgets/<name>/*, built-in frontend/src/components/<name>/*) ---

type adminComponentBundle struct {
	Name        string          `json:"name"`
	Scope       string          `json:"scope"` // "site", "widget", or "builtin"
	RootDir     string          `json:"root_dir,omitempty"`
	HasOverride bool            `json:"has_override,omitempty"`
	Files       []adminFileItem `json:"files"`
}

var validComponentDirRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func sanitizeSiteComponentFilePath(raw string) (compName, fileName, repoPath string, ok bool) {
	clean := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(raw)), "/")
	if clean == "" || strings.Contains(clean, "..") {
		return "", "", "", false
	}
	var rest string
	switch {
	case strings.HasPrefix(clean, "site/components/"):
		rest = strings.TrimPrefix(clean, "site/components/")
	case strings.HasPrefix(clean, "site/widgets/"):
		rest = strings.TrimPrefix(clean, "site/widgets/")
	default:
		return "", "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	if !validComponentDirRegex.MatchString(parts[0]) {
		return "", "", "", false
	}
	ext := strings.ToLower(path.Ext(parts[1]))
	if ext != ".html" && ext != ".css" && ext != ".yaml" && ext != ".yml" && ext != ".ts" {
		return "", "", "", false
	}
	return parts[0], parts[1], clean, true
}

// runFrontendViteBuild runs Vite build synchronously if Vite is installed locally.
// Used at startup when remote Git hydration populates site/components/*/*.ts or site/widgets/*/*.ts.
func runFrontendViteBuild(frontendDistDir string) (bool, error) {
	if strings.TrimSpace(frontendDistDir) == "" {
		return false, nil
	}
	frontendRoot := filepath.Dir(filepath.Clean(frontendDistDir))
	viteBin := filepath.Join(frontendRoot, "node_modules", "vite", "bin", "vite.js")
	if _, err := os.Stat(viteBin); err != nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", viteBin, "build")
	cmd.Dir = frontendRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		return true, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return true, nil
}

// triggerFrontendRebuild runs Vite build in the background when site/components/*.ts changes
// and Vite is installed locally (skipped safely in minimal containers without Vite).
func (s *cmsServer) triggerFrontendRebuild() bool {
	if strings.TrimSpace(s.frontendDir) == "" {
		return false
	}
	frontendRoot := filepath.Dir(filepath.Clean(s.frontendDir))
	viteBin := filepath.Join(frontendRoot, "node_modules", "vite", "bin", "vite.js")
	if _, err := os.Stat(viteBin); err != nil {
		return false
	}
	go func() {
		s.viteBuildMu.Lock()
		defer s.viteBuildMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "node", viteBin, "build")
		cmd.Dir = frontendRoot
		if out, err := cmd.CombinedOutput(); err != nil {
			log.Printf("studio: vite rebuild failed: %v\n%s", err, strings.TrimSpace(string(out)))
			return
		}
		if err := s.reloadRenderer(context.Background()); err != nil {
			log.Printf("studio: reload renderer after vite rebuild failed: %v", err)
		} else {
			log.Printf("studio: vite rebuild complete and asset manifest reloaded")
		}
	}()
	return true
}

func (s *cmsServer) handleAdminListComponents(w http.ResponseWriter, r *http.Request) {
	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	repoRoot := repoRootFromTemplatesDir(s.templatesDir)

	scanBundleDir := func(repoDir, localDir, scope string) (map[string]map[string]adminFileItem, []adminComponentBundle) {
		byComp := make(map[string]map[string]adminFileItem)
		addFile := func(comp, fileName, repoPath, contentStr string) {
			ext := strings.ToLower(path.Ext(fileName))
			if ext != ".html" && ext != ".css" && ext != ".yaml" && ext != ".yml" && ext != ".ts" {
				return
			}
			if byComp[comp] == nil {
				byComp[comp] = make(map[string]adminFileItem)
			}
			byComp[comp][fileName] = adminFileItem{
				Name:     fileName,
				Path:     repoPath,
				Content:  contentStr,
				ReadOnly: false,
			}
		}

		if paths, err := s.store.ListFiles(r.Context(), s.draftBranch, repoDir); err == nil {
			for _, p := range paths {
				rest := strings.TrimPrefix(p, repoDir+"/")
				parts := strings.Split(rest, "/")
				if len(parts) != 2 {
					continue
				}
				fc, err := s.store.GetFile(r.Context(), s.draftBranch, p)
				if err != nil {
					continue
				}
				addFile(parts[0], parts[1], p, string(fc.Content))
			}
		}

		if entries, err := os.ReadDir(localDir); err == nil {
			for _, e := range entries {
				if !e.IsDir() {
					continue
				}
				comp := e.Name()
				subEntries, err := os.ReadDir(filepath.Join(localDir, comp))
				if err != nil {
					continue
				}
				for _, se := range subEntries {
					if se.IsDir() {
						continue
					}
					if byComp[comp] != nil {
						if _, exists := byComp[comp][se.Name()]; exists {
							continue
						}
					}
					data, err := os.ReadFile(filepath.Join(localDir, comp, se.Name()))
					if err != nil {
						continue
					}
					addFile(comp, se.Name(), fmt.Sprintf("%s/%s/%s", repoDir, comp, se.Name()), string(data))
				}
			}
		}

		names := make([]string, 0, len(byComp))
		for k := range byComp {
			names = append(names, k)
		}
		sort.Strings(names)

		bundles := make([]adminComponentBundle, 0, len(names))
		for _, name := range names {
			files := make([]adminFileItem, 0, len(byComp[name]))
			for _, f := range byComp[name] {
				files = append(files, f)
			}
			sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
			bundles = append(bundles, adminComponentBundle{
				Name:    name,
				Scope:   scope,
				RootDir: repoDir,
				Files:   files,
			})
		}
		return byComp, bundles
	}

	siteMap, siteBundles := scanBundleDir("site/components", filepath.Join(siteRoot, "components"), "site")
	widgetMap, widgetBundles := scanBundleDir("site/widgets", filepath.Join(siteRoot, "widgets"), "widget")

	// Built-in engine widgets (frontend/src/components/<name>/*) — read-only reference
	builtinDir := filepath.Join(resolveFrontendDir(repoRoot), "src", "components")
	builtinBundles := make([]adminComponentBundle, 0)
	if entries, err := os.ReadDir(builtinDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			comp := e.Name()
			subEntries, err := os.ReadDir(filepath.Join(builtinDir, comp))
			if err != nil {
				continue
			}
			var files []adminFileItem
			for _, se := range subEntries {
				if se.IsDir() {
					continue
				}
				ext := strings.ToLower(path.Ext(se.Name()))
				if ext != ".html" && ext != ".css" && ext != ".yaml" && ext != ".yml" && ext != ".ts" {
					continue
				}
				data, err := os.ReadFile(filepath.Join(builtinDir, comp, se.Name()))
				if err != nil {
					continue
				}
				files = append(files, adminFileItem{
					Name:     se.Name(),
					Path:     fmt.Sprintf("frontend/src/components/%s/%s", comp, se.Name()),
					Content:  string(data),
					ReadOnly: true,
				})
			}
			if len(files) == 0 {
				continue
			}
			sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
			hasOverride := false
			if siteMap[comp] != nil {
				_, hasOverride = siteMap[comp][comp+".css"]
			}
			if !hasOverride && widgetMap[comp] != nil {
				_, hasOverride = widgetMap[comp][comp+".css"]
			}
			builtinBundles = append(builtinBundles, adminComponentBundle{
				Name:        comp,
				Scope:       "builtin",
				HasOverride: hasOverride,
				Files:       files,
			})
		}
	}
	sort.Slice(builtinBundles, func(i, j int) bool { return builtinBundles[i].Name < builtinBundles[j].Name })

	writeJSON(w, http.StatusOK, map[string]any{
		"site":    siteBundles,
		"widgets": widgetBundles,
		"builtin": builtinBundles,
	})
}

func normalizeComponentKebabName(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	s = strings.Trim(s, "-")
	if s == "" || !validComponentDirRegex.MatchString(s) {
		return "", false
	}
	return s, true
}

func componentDefaultLabel(kebab string) string {
	parts := strings.Split(kebab, "-")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func componentClassName(tagName string) string {
	parts := strings.Split(tagName, "-")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, "") + "Element"
}

func (s *cmsServer) handleAdminCreateComponent(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var payload struct {
		Name        string `json:"name"`
		Label       string `json:"label"`
		Description string `json:"description"`
		IncludeCSS  bool   `json:"include_css"`
		IncludeTS   bool   `json:"include_ts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	kebab, ok := normalizeComponentKebabName(payload.Name)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "invalid component name: use lowercase letters, numbers, and hyphens",
		})
		return
	}

	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	for _, checkDir := range []string{"site/components", "site/widgets"} {
		prefix := checkDir + "/" + kebab
		if existing, err := s.store.ListFiles(r.Context(), s.draftBranch, prefix); err == nil && len(existing) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("component %q already exists", kebab),
			})
			return
		}
		localCheckDir := filepath.Join(siteRoot, strings.TrimPrefix(checkDir, "site/"), kebab)
		if entries, err := os.ReadDir(localCheckDir); err == nil && len(entries) > 0 {
			writeJSON(w, http.StatusConflict, map[string]any{
				"ok":    false,
				"error": fmt.Sprintf("component %q already exists", kebab),
			})
			return
		}
	}

	rootDir := "site/components"
	scope := "site"
	localSubDir := "components"
	if payload.IncludeTS {
		rootDir = "site/widgets"
		scope = "widget"
		localSubDir = "widgets"
	}
	prefix := rootDir + "/" + kebab
	localCompDir := filepath.Join(siteRoot, localSubDir, kebab)

	yamlName := strings.ReplaceAll(kebab, "-", "_")
	label := strings.TrimSpace(strings.ReplaceAll(payload.Label, "\n", " "))
	if label == "" {
		label = componentDefaultLabel(kebab)
	}
	desc := strings.TrimSpace(strings.ReplaceAll(payload.Description, "\n", " "))
	if desc == "" {
		desc = fmt.Sprintf("Custom %s component", label)
	}
	tagName := kebab
	if !strings.Contains(tagName, "-") {
		tagName = "site-" + tagName
	}

	yamlContent := fmt.Sprintf("name: %s\nlabels:\n  nl: %s\n  fr: %s\n  en: %s\ndescription: %s\nfields:\n  - name: title\n    labels:\n      nl: \"Titel\"\n      fr: \"Titre\"\n      en: \"Title\"\n    type: text\n    required: true\n    placeholders:\n      nl: \"Voer titel in...\"\n      fr: \"Entrez le titre...\"\n      en: \"Enter title...\"\n  - name: body\n    labels:\n      nl: \"Inhoud\"\n      fr: \"Contenu\"\n      en: \"Body\"\n    type: text\n",
		yamlName, strconv.Quote(label), strconv.Quote(label), strconv.Quote(label), strconv.Quote(desc))

	batch := []gitstore.BatchFile{
		{Path: fmt.Sprintf("%s/%s.yaml", prefix, kebab), Content: []byte(yamlContent)},
	}
	if !payload.IncludeTS {
		htmlContent := fmt.Sprintf("<div class=\"cms-component cms-component-%s\">\n  <div class=\"%s-card\">\n    {{ with .title }}<h3>{{ . }}</h3>{{ end }}\n    {{ with .body }}<p>{{ . }}</p>{{ end }}\n  </div>\n</div>\n", kebab, kebab)
		batch = append(batch, gitstore.BatchFile{
			Path:    fmt.Sprintf("%s/%s.html", prefix, kebab),
			Content: []byte(htmlContent),
		})
	}
	if payload.IncludeCSS {
		cssContent := fmt.Sprintf(".cms-component-%s {\n  margin: 1.5rem 0;\n  padding: 1.25rem;\n  border: 1px solid var(--border, #e2e8f0);\n  border-radius: var(--radius, 0.5rem);\n  background: var(--surface, #ffffff);\n}\n", kebab)
		batch = append(batch, gitstore.BatchFile{
			Path:    fmt.Sprintf("%s/%s.css", prefix, kebab),
			Content: []byte(cssContent),
		})
	}
	if payload.IncludeTS {
		tsContent := fmt.Sprintf("import { LitElement, html } from 'lit';\nimport { customElement, property } from 'lit/decorators.js';\n\n@customElement('%s')\nexport class %s extends LitElement {\n  @property({ type: String }) title = '';\n  @property({ type: String }) body = '';\n\n  override createRenderRoot() {\n    return this;\n  }\n\n  override render() {\n    return html`\n      <div class=\"%s-inner\">\n        ${this.title ? html`<h3>${this.title}</h3>` : null}\n        ${this.body ? html`<p>${this.body}</p>` : null}\n      </div>\n    `;\n  }\n}\n",
			tagName, componentClassName(tagName), kebab)
		batch = append(batch, gitstore.BatchFile{
			Path:    fmt.Sprintf("%s/%s.ts", prefix, kebab),
			Content: []byte(tsContent),
		})
	}

	msg := fmt.Sprintf("components: create %s", prefix)
	if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	createdFiles := make([]string, 0, len(batch))
	if err := os.MkdirAll(localCompDir, 0o755); err == nil {
		for _, bf := range batch {
			createdFiles = append(createdFiles, bf.Path)
			_ = os.WriteFile(filepath.Join(localCompDir, filepath.Base(bf.Path)), bf.Content, 0o644)
		}
	} else {
		for _, bf := range batch {
			createdFiles = append(createdFiles, bf.Path)
		}
	}

	if err := s.reloadRenderer(r.Context()); err != nil {
		log.Printf("components: reload renderer after create %s failed: %v", kebab, err)
	}
	viteTriggered := false
	if payload.IncludeTS {
		viteTriggered = s.triggerFrontendRebuild()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"name":         kebab,
		"scope":        scope,
		"root_dir":     rootDir,
		"files":        createdFiles,
		"vite_rebuild": viteTriggered,
	})
}

func (s *cmsServer) handleAdminSaveComponentFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	var payload struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	_, fileName, repoPath, ok := sanitizeSiteComponentFilePath(payload.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "invalid component path: only .html, .css, .yaml, and .ts files under site/components/<name>/ or site/widgets/<name>/ may be edited",
		})
		return
	}

	ext := strings.ToLower(path.Ext(fileName))
	switch ext {
	case ".html":
		tmplDir := s.templatesDir
		if tmplDir == "" {
			tmplDir = "./site/templates"
		}
		site, _, _ := s.loadDraftSite(r.Context())
		valRes := s.getRenderer().ValidateTemplate(tmplDir, strings.TrimPrefix(repoPath, "site/"), payload.Content, site)
		if !valRes.OK {
			writeJSON(w, http.StatusBadRequest, valRes)
			return
		}
	case ".css":
		if cssOK, errMsg, line := renderer.ValidateCSS(payload.Content); !cssOK {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": errMsg, "line": line})
			return
		}
	case ".yaml", ".yml":
		if _, err := content.ParseComponent([]byte(payload.Content)); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": err.Error(),
				"line":  extractYAMLErrorLine(err),
			})
			return
		}
	}

	msg := fmt.Sprintf("components: update %s", repoPath)
	if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, repoPath, []byte(payload.Content), msg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.syncLocalAssetAndReload(r.Context(), repoPath, []byte(payload.Content))
	viteTriggered := false
	if ext == ".ts" {
		viteTriggered = s.triggerFrontendRebuild()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"path":         repoPath,
		"vite_rebuild": viteTriggered,
	})
}

func (s *cmsServer) handleAdminDeleteComponent(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if !validComponentDirRegex.MatchString(name) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid component name"})
		return
	}

	targetDirs := []string{"site/components", "site/widgets"}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope"))) {
	case "widget":
		targetDirs = []string{"site/widgets"}
	case "site":
		targetDirs = []string{"site/components"}
	}

	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	var batch []gitstore.BatchFile
	var deletedPaths []string
	var localDirs []string
	hasTS := false

	for _, dir := range targetDirs {
		prefix := dir + "/" + name
		if paths, err := s.store.ListFiles(r.Context(), s.draftBranch, prefix); err == nil {
			for _, p := range paths {
				if !strings.HasPrefix(p, prefix+"/") {
					continue
				}
				batch = append(batch, gitstore.BatchFile{Path: p, Delete: true})
				deletedPaths = append(deletedPaths, p)
				if strings.HasSuffix(strings.ToLower(p), ".ts") {
					hasTS = true
				}
			}
		}
		localCompDir := filepath.Join(siteRoot, strings.TrimPrefix(dir, "site/"), name)
		if info, err := os.Stat(localCompDir); err == nil && info.IsDir() {
			localDirs = append(localDirs, localCompDir)
			if entries, err := os.ReadDir(localCompDir); err == nil {
				for _, e := range entries {
					if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".ts") {
						hasTS = true
					}
				}
			}
		}
	}

	if len(batch) == 0 && len(localDirs) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "component not found"})
		return
	}

	if len(batch) > 0 {
		msg := fmt.Sprintf("components: delete %s", name)
		if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	for _, localCompDir := range localDirs {
		_ = os.RemoveAll(localCompDir)
	}
	if err := s.reloadRenderer(r.Context()); err != nil {
		log.Printf("components: reload renderer after delete %s failed: %v", name, err)
	}
	viteTriggered := false
	if hasTS {
		viteTriggered = s.triggerFrontendRebuild()
	}

	sort.Strings(deletedPaths)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"deleted":      name,
		"files":        deletedPaths,
		"vite_rebuild": viteTriggered,
	})
}

// --- Site CSS Editor API (site/styles/themes/*.css + site/components/*/*.css editable) ---

var editableCSSFiles = []struct {
	Path  string
	Label string
}{
	{Path: "site/styles/themes/light.css", Label: "Light Theme CSS (shared layout + light palette)"},
	{Path: "site/styles/themes/dark.css", Label: "Dark Theme CSS (applied via browser/OS prefers-color-scheme: dark)"},
}

func cleanEditableCSSPath(p string) (string, bool) {
	raw := strings.TrimSpace(p)
	if raw == "" || strings.Contains(raw, "\\") {
		return "", false
	}
	clean := strings.TrimPrefix(path.Clean("/"+raw), "/")
	if strings.Contains(clean, "..") {
		return "", false
	}
	for _, dirPrefix := range []string{"site/styles/themes/", "styles/themes/"} {
		if strings.HasPrefix(clean, dirPrefix) && strings.HasSuffix(strings.ToLower(clean), ".css") {
			rest := strings.TrimPrefix(clean, dirPrefix)
			if rest != "" && rest != "." && !strings.Contains(rest, "/") {
				return clean, true
			}
		}
	}
	for _, dirPrefix := range []string{"site/components/", "site/widgets/"} {
		if strings.HasPrefix(clean, dirPrefix) && strings.HasSuffix(strings.ToLower(clean), ".css") {
			rest := strings.TrimPrefix(clean, dirPrefix)
			parts := strings.Split(rest, "/")
			if len(parts) == 2 && parts[0] != "" && parts[0] != "." && parts[1] != "" && parts[1] != "." {
				return clean, true
			}
		}
	}
	return "", false
}

func isEditableCSSPath(p string) bool {
	_, ok := cleanEditableCSSPath(p)
	return ok
}

func (s *cmsServer) handleAdminListCSS(w http.ResponseWriter, r *http.Request) {
	siteRoot := siteRootFromTemplatesDir(s.templatesDir)
	items := make([]adminFileItem, 0, 8)
	seenBase := make(map[string]bool)

	// 1. Primary editable theme stylesheets (light.css, dark.css)
	for _, f := range editableCSSFiles {
		base := path.Base(f.Path)
		seenBase[strings.ToLower(base)] = true
		var contentStr string
		if fc, err := s.store.GetFile(r.Context(), s.draftBranch, f.Path); err == nil {
			contentStr = string(fc.Content)
		} else if fc, err := s.store.GetFile(r.Context(), s.draftBranch, "styles/themes/"+base); err == nil {
			contentStr = string(fc.Content)
		} else if data, err := os.ReadFile(filepath.Join(siteRoot, "styles", "themes", base)); err == nil {
			contentStr = string(data)
		}
		items = append(items, adminFileItem{
			Name:     "themes/" + base,
			Path:     f.Path,
			Label:    f.Label,
			Content:  contentStr,
			ReadOnly: false,
		})
	}

	// 2. Any additional site theme stylesheets under styles/themes/ (also editable)
	extraThemes := make(map[string]string)
	for _, dir := range []string{"site/styles/themes", "styles/themes"} {
		if paths, err := s.store.ListFiles(r.Context(), s.draftBranch, dir); err == nil {
			for _, p := range paths {
				if !strings.HasSuffix(strings.ToLower(p), ".css") {
					continue
				}
				base := strings.ToLower(path.Base(p))
				if seenBase[base] {
					continue
				}
				if fc, err := s.store.GetFile(r.Context(), s.draftBranch, p); err == nil {
					extraThemes[p] = string(fc.Content)
					seenBase[base] = true
				}
			}
		}
	}
	if entries, err := os.ReadDir(filepath.Join(siteRoot, "styles", "themes")); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".css") {
				continue
			}
			base := strings.ToLower(e.Name())
			if seenBase[base] {
				continue
			}
			p := "site/styles/themes/" + e.Name()
			if data, err := os.ReadFile(filepath.Join(siteRoot, "styles", "themes", e.Name())); err == nil {
				extraThemes[p] = string(data)
				seenBase[base] = true
			}
		}
	}
	extraPaths := make([]string, 0, len(extraThemes))
	for p := range extraThemes {
		extraPaths = append(extraPaths, p)
	}
	sort.Strings(extraPaths)
	for _, p := range extraPaths {
		items = append(items, adminFileItem{
			Name:     "themes/" + path.Base(p),
			Path:     p,
			Label:    "Theme stylesheet",
			Content:  extraThemes[p],
			ReadOnly: false,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"files": items})
}

func (s *cmsServer) handleAdminSaveCSS(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var payload struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	cleanPath, ok := cleanEditableCSSPath(payload.Path)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "unsupported CSS path",
		})
		return
	}
	if ok, errMsg, line := renderer.ValidateCSS(payload.Content); !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": errMsg,
			"line":  line,
		})
		return
	}

	msg := fmt.Sprintf("styles: update %s", cleanPath)
	if err := s.store.SaveFile(s.commitContext(r), s.draftBranch, cleanPath, []byte(payload.Content), msg); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.syncLocalAssetAndReload(r.Context(), cleanPath, []byte(payload.Content))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": cleanPath})
}
