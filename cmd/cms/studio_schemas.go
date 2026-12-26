package main

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/gitstore"
	"buddha-cms/internal/media"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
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
	site, err := s.loadDraftSiteOnly(r.Context())
	if err != nil {
		writeInternalHTTPError(w, r, "request failed", err)
		return
	}
	schemas, err := s.loadDraftSchemas(r.Context())
	if err != nil {
		writeInternalHTTPError(w, r, "request failed", err)
		return
	}
	uiLang := s.adminLang(w, r)
	visible := s.filterVisibleSchemas(r.Context(), r, schemas)
	rend := s.getRenderer()
	html, err := rend.RenderAdminStudioSection(site, visible, section, rend.T(uiLang, headingKey), rend.T(uiLang, subtitleKey), s.currentUserEmail(r), uiLang, s.adminAccess(r.Context(), r))
	if err != nil {
		writeInternalHTTPError(w, r, "request failed", err)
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
	SHA              string            `json:"sha,omitempty"`
	CSSSHA           string            `json:"css_sha,omitempty"`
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
		writeInternalJSONError(w, r, "request failed", err)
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
			SHA:              resolveFileSHA(fc, nil),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"schemas": items})
}

func normalizeSchemaTargetPath(p string) string {
	clean := strings.Trim(filepath.ToSlash(filepath.Clean(strings.TrimSpace(p))), "/")
	clean = strings.TrimPrefix(clean, "site/")
	return strings.ToLower(clean)
}

func (s *cmsServer) schemaTargetHasExistingFiles(ctx context.Context, sc *content.Schema) bool {
	if s.store == nil || sc == nil {
		return false
	}
	branches := []string{s.draftBranch}
	if s.liveBranch != "" && s.liveBranch != s.draftBranch {
		branches = append(branches, s.liveBranch)
	}
	if sc.IsSingleton() {
		rel := normalizeSchemaTargetPath(sc.SingletonFile())
		if rel == "" {
			return false
		}
		for _, br := range branches {
			for _, candidate := range []string{"site/" + rel, rel} {
				if fc, err := s.store.GetFile(ctx, br, candidate); err == nil && fc != nil {
					return true
				}
			}
		}
		return false
	}
	relDir := normalizeSchemaTargetPath(sc.CleanFolder())
	if relDir == "" {
		return false
	}
	for _, br := range branches {
		for _, candidate := range []string{"site/" + relDir, relDir} {
			if files, err := s.store.ListFiles(ctx, br, candidate); err == nil && len(files) > 0 {
				return true
			}
		}
	}
	return false
}

// validateSchemaSaveOrRestore validates schema YAML syntax, reserved names, filename/name binding,
// duplicate folder/singleton ownership, and content-type RBAC for both save and history restore.
func (s *cmsServer) validateSchemaSaveOrRestore(ctx context.Context, r *http.Request, fileSlug string, raw []byte) (*content.Schema, int, string, int) {
	slugNorm := media.Slugify(fileSlug)
	if slugNorm == "" {
		return nil, http.StatusBadRequest, "invalid schema name", 0
	}
	if strings.EqualFold(slugNorm, "settings") {
		return nil, http.StatusForbidden, "settings schema is built-in and cannot be modified in CMS Studio", 0
	}
	sc, err := content.ParseSchema(raw)
	if err != nil {
		return nil, http.StatusBadRequest, err.Error(), extractYAMLErrorLine(err)
	}
	if sc.Name == "" {
		return nil, http.StatusBadRequest, "schema YAML must define a non-empty 'name' field", 1
	}
	if strings.EqualFold(sc.Name, "settings") {
		return nil, http.StatusForbidden, "settings schema is built-in and cannot be modified in CMS Studio", 0
	}
	if !strings.EqualFold(media.Slugify(sc.Name), slugNorm) {
		return nil, http.StatusBadRequest, fmt.Sprintf("schema YAML name %q must match filename %q", sc.Name, fileSlug), 1
	}

	existingSchemas, loadErr := s.loadDraftSchemas(ctx)
	if loadErr != nil {
		return nil, http.StatusInternalServerError, "request failed", 0
	}

	var existingMatch *content.Schema
	for _, existing := range existingSchemas {
		if existing == nil {
			continue
		}
		if strings.EqualFold(media.Slugify(existing.Name), slugNorm) {
			existingMatch = existing
			continue
		}
		if sc.IsSingleton() && existing.IsSingleton() &&
			normalizeSchemaTargetPath(sc.SingletonFile()) == normalizeSchemaTargetPath(existing.SingletonFile()) {
			return nil, http.StatusForbidden, fmt.Sprintf("singleton file %q is already owned by schema %q", sc.SingletonFile(), existing.Name), 0
		}
		if !sc.IsSingleton() && !existing.IsSingleton() &&
			normalizeSchemaTargetPath(sc.CleanFolder()) == normalizeSchemaTargetPath(existing.CleanFolder()) {
			return nil, http.StatusForbidden, fmt.Sprintf("content folder %q is already owned by schema %q", sc.CleanFolder(), existing.Name), 0
		}
	}

	if s.auth != nil && s.auth.Enabled() {
		perms, permErr := s.loadAdminPermissions(ctx)
		if permErr != nil {
			return nil, http.StatusInternalServerError, "request failed", 0
		}
		claims := s.userClaims(r)
		if existingMatch != nil && !content.AllowContentTypeAccess(perms, existingMatch, claims, true) {
			return nil, http.StatusForbidden, fmt.Sprintf("forbidden: insufficient permissions to modify schema %q", existingMatch.Name), 0
		}
		if !perms.AllowContentType(sc.Name, claims) {
			return nil, http.StatusForbidden, fmt.Sprintf("forbidden: insufficient permissions for content type %q", sc.Name), 0
		}
		targetChanged := existingMatch == nil || existingMatch.IsSingleton() != sc.IsSingleton()
		if !targetChanged {
			if sc.IsSingleton() {
				targetChanged = normalizeSchemaTargetPath(sc.SingletonFile()) != normalizeSchemaTargetPath(existingMatch.SingletonFile())
			} else {
				targetChanged = normalizeSchemaTargetPath(sc.CleanFolder()) != normalizeSchemaTargetPath(existingMatch.CleanFolder())
			}
		}
		if targetChanged && s.schemaTargetHasExistingFiles(ctx, sc) && !perms.AllowSection("publish", claims) {
			return nil, http.StatusForbidden, "forbidden: pointing a schema to existing content files requires publish permission", 0
		}
	}
	return sc, 0, "", 0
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
		Content     string `json:"content"`
		ExpectedSHA string `json:"expected_sha"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON payload"})
		return
	}
	sc, errStatus, errMsg, errLine := s.validateSchemaSaveOrRestore(r.Context(), r, name, []byte(payload.Content))
	if errStatus != 0 {
		resp := map[string]any{
			"ok":    false,
			"error": errMsg,
		}
		if errLine > 0 {
			resp["line"] = errLine
		}
		writeJSON(w, errStatus, resp)
		return
	}

	repoPath := fmt.Sprintf("site/schemas/%s.yaml", name)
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
	batch := []gitstore.BatchFile{{
		Path:    repoPath,
		Content: []byte(payload.Content),
	}}

	// Auto-create starter detail (and optional overview) templates for non-singleton schemas if permitted and missing.
	var createdTemplates []string
	var createdAssets []gitstore.BatchFile
	canCreateTemplates := true
	if s.auth != nil && s.auth.Enabled() {
		ok, permErr := s.checkSectionAccess(r.Context(), r, "templates")
		if permErr != nil {
			writeInternalJSONError(w, r, "request failed", permErr)
			return
		}
		canCreateTemplates = ok
	}
	if canCreateTemplates && !sc.IsSingleton() {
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
		queueTemplate := func(tPath, contentStr string) {
			bf := gitstore.BatchFile{
				Path:    tPath,
				Content: []byte(contentStr),
			}
			batch = append(batch, bf)
			createdAssets = append(createdAssets, bf)
			createdTemplates = append(createdTemplates, tPath)
		}

		if detailRel, ok := sanitizePublicTemplateRelPath(sc.DetailTemplate()); ok {
			if !templateExists(detailRel) {
				queueTemplate("site/templates/"+detailRel, generateDetailTemplateStarter(sc))
			}
			cssRel := strings.TrimSuffix(detailRel, ".html") + ".css"
			if !templateExists(cssRel) {
				queueTemplate("site/templates/"+cssRel, generateDetailTemplateCSSStarter())
			}
		}

		if sc.Overview.Enabled {
			if ovRel, ok := sanitizePublicTemplateRelPath(sc.OverviewTemplate()); ok {
				if !templateExists(ovRel) {
					queueTemplate("site/templates/"+ovRel, generateOverviewTemplateStarter(sc))
				}
				cssRel := strings.TrimSuffix(ovRel, ".html") + ".css"
				if !templateExists(cssRel) {
					queueTemplate("site/templates/"+cssRel, generateOverviewTemplateCSSStarter())
				}
			}
		}
	}

	msg := fmt.Sprintf("schema: update %s", repoPath)
	if len(createdTemplates) > 0 {
		msg = fmt.Sprintf("schema: update %s (+%d starter template(s))", repoPath, len(createdTemplates))
	}
	if err := s.store.CommitBatch(s.commitContext(r), s.draftBranch, batch, msg); err != nil {
		writeInternalJSONError(w, r, "request failed", err)
		return
	}
	s.patchDraftCacheFile(repoPath, []byte(payload.Content))
	newSHA := s.resolveSavedSHA(r.Context(), repoPath, []byte(payload.Content))
	w.Header().Set("ETag", `"`+newSHA+`"`)
	s.emitResourceUpdate(r, "studio:schema/"+name, newSHA, "ui", false)

	if len(createdAssets) > 0 {
		if isRemoteGitStore(s.store) {
			for _, bf := range createdAssets {
				localPath := filepath.Join(s.assetRootDir(), filepath.FromSlash(bf.Path))
				if err := os.MkdirAll(filepath.Dir(localPath), 0o755); err != nil {
					log.Printf("git-sync: mkdir %s failed: %v", filepath.Dir(localPath), err)
				} else if err := writeFileAtomic(localPath, bf.Content); err != nil {
					log.Printf("git-sync: write %s failed: %v", localPath, err)
				}
			}
		}
		if err := s.reloadRenderer(r.Context()); err != nil {
			log.Printf("schema: reload renderer after %s failed: %v", repoPath, err)
		}
	} else if schemas, err := s.loadDraftSchemas(r.Context()); err == nil {
		s.getRenderer().SetSchemas(schemas)
	}
	s.scheduleSearchRebuild("*")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"path":              repoPath,
		"sha":               newSHA,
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
