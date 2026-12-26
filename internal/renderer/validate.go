package renderer

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"buddha-cms/internal/content"
)

const (
	maxValidationOutputBytes       = 64 << 10
	maxValidationEntitiesPerSchema = 5
)

var errValidationOutputLimit = errors.New("template output exceeded 64 KiB validation limit")

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, errValidationOutputLimit
	}
	return l.buf.Write(p)
}

// TemplateValidationResult reports whether a Go html/template parses, validates against content schemas, and executes cleanly.
type TemplateValidationResult struct {
	OK      bool                      `json:"ok"`
	Error   string                    `json:"error,omitempty"`
	Line    int                       `json:"line,omitempty"`
	Phase   string                    `json:"phase,omitempty"` // "parse", "schema", or "execute"
	Issues  []TemplateValidationIssue `json:"issues,omitempty"`
	Preview string                    `json:"preview,omitempty"`
}

var templateLineErrRegex = regexp.MustCompile(`template:\s*[^:]+:(\d+)(?::(\d+))?:`)

// ExtractTemplateErrorLine extracts the 1-based line number from a Go html/template error string.
func ExtractTemplateErrorLine(err error) int {
	if err == nil {
		return 0
	}
	m := templateLineErrRegex.FindStringSubmatch(err.Error())
	if len(m) >= 2 {
		if n, convErr := strconv.Atoi(m[1]); convErr == nil && n > 0 {
			return n
		}
	}
	return 0
}

// ValidateTemplate parses and dry-run executes a public template against sample/live data,
// returning structured error details including the exact line number if rendering fails.
func (r *Renderer) ValidateTemplate(templatesDir, relPath, src string, site *content.SiteData) TemplateValidationResult {
	cleanRel := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(relPath), "/"))
	cleanRel = strings.TrimPrefix(cleanRel, "site/templates/")
	cleanRel = strings.TrimPrefix(cleanRel, "site/")
	if cleanRel == "" || strings.Contains(cleanRel, "..") || strings.HasPrefix(cleanRel, "templates_admin") {
		return TemplateValidationResult{
			OK:    false,
			Phase: "parse",
			Error: "invalid template path: only public templates under site/templates/, site/components/, or site/widgets/ may be validated",
		}
	}

	baseName := filepath.Base(cleanRel)
	t := template.New(baseName).Funcs(r.funcMap())

	// Load block partials so page templates like index.html can invoke {{template "block_..."}}
	if templatesDir != "" && !strings.HasPrefix(cleanRel, "blocks/") && !strings.HasPrefix(cleanRel, "components/") && !strings.HasPrefix(cleanRel, "widgets/") {
		if blockPaths, err := filepath.Glob(filepath.Join(templatesDir, "blocks", "*.html")); err == nil && len(blockPaths) > 0 {
			_, _ = t.ParseFiles(blockPaths...)
		}
	}

	// Load header/footer partials when validating layout.html
	if templatesDir != "" && cleanRel == "layout.html" {
		for _, partial := range []string{"header.html", "footer.html"} {
			p := filepath.Join(templatesDir, partial)
			if _, statErr := os.Stat(p); statErr == nil {
				_, _ = t.ParseFiles(p)
			}
		}
	}

	parsed, err := t.Parse(src)
	if err != nil {
		return TemplateValidationResult{
			OK:    false,
			Phase: "parse",
			Line:  ExtractTemplateErrorLine(err),
			Error: err.Error(),
		}
	}

	// Validate content type field, image, relation, and schema helper references against active schemas
	schemas := r.registeredSchemas()
	if site != nil && len(site.Schemas) > 0 {
		schemas = site.Schemas
	}
	if issues := validateTemplateSchemaFields(parsed, baseName, cleanRel, src, schemas); len(issues) > 0 {
		return TemplateValidationResult{
			OK:     false,
			Phase:  "schema",
			Line:   issues[0].Line,
			Error:  issues[0].Message,
			Issues: issues,
		}
	}

	data := r.buildValidationData(cleanRel, site)
	buf := &limitedBuffer{max: maxValidationOutputBytes}

	// Blocks and layout partials (header/footer) use {{define "..."}} so execute the defined template name if present
	execName := baseName
	if strings.HasPrefix(cleanRel, "blocks/") {
		defName := "block_" + strings.TrimSuffix(baseName, ".html")
		if parsed.Lookup(defName) != nil {
			execName = defName
		}
	} else if cleanRel == "header.html" && parsed.Lookup("site_header") != nil {
		execName = "site_header"
	} else if cleanRel == "footer.html" && parsed.Lookup("site_footer") != nil {
		execName = "site_footer"
	}

	if err := parsed.ExecuteTemplate(buf, execName, data); err != nil {
		if errors.Is(err, errValidationOutputLimit) {
			return TemplateValidationResult{
				OK:    false,
				Phase: "execute",
				Error: errValidationOutputLimit.Error(),
			}
		}
		return TemplateValidationResult{
			OK:    false,
			Phase: "execute",
			Line:  ExtractTemplateErrorLine(err),
			Error: err.Error(),
		}
	}

	preview := buf.buf.String()
	if len(preview) > 2000 {
		preview = preview[:2000] + "\n..."
	}

	return TemplateValidationResult{
		OK:      true,
		Preview: preview,
	}
}

func sampleEntityForSchema(sc *content.Schema, lang string) *content.Entity {
	name := "item"
	if sc != nil && sc.Name != "" {
		name = sc.Name
	}
	e := &content.Entity{
		Type:        name,
		ID:          "sample-" + name + "-" + lang,
		BaseID:      "sample-" + name,
		Lang:        lang,
		Title:       "Sample " + name,
		Route:       "/" + name + "/sample/",
		Fields:      map[string]any{"title": "Sample " + name, "lang": lang},
		Images:      make(map[string]*content.ImageAsset),
		Relations:   make(map[string][]*content.Entity),
		Backlinks:   make(map[string][]*content.Entity),
		ContentHTML: template.HTML("<p>Sample content</p>"),
	}
	if sc == nil {
		return e
	}
	for _, f := range sc.Fields {
		switch f.Type {
		case "image":
			e.Images[f.Name] = &content.ImageAsset{
				Base:   "/static/uploads/sample-12345678",
				Widths: []int{400, 800},
				Alt:    e.Title,
			}
		case "select", "radio":
			if len(f.Options) > 0 {
				e.Fields[f.Name] = f.Options[0].Value
			}
		case "text":
			if f.Name != "title" && f.Name != "url" {
				e.Fields[f.Name] = "Sample " + f.Name
			}
		}
	}
	return e
}

func (r *Renderer) buildValidationData(relPath string, site *content.SiteData) any {
	settings := content.DefaultSettings()
	if site != nil && site.Settings.SiteTitle != "" {
		settings = site.Settings
	}
	lang := settings.DefaultLanguage
	if lang == "" {
		lang = "en"
	}
	labels := r.labelsForLang(settings, lang)
	schemas := r.registeredSchemas()
	if site != nil && len(site.Schemas) > 0 {
		schemas = site.Schemas
	}

	entitiesByType := make(map[string][]*content.Entity, len(schemas))
	cappedEntities := make(map[string]map[string]*content.Entity, len(schemas))
	cappedLists := make(map[string][]*content.Entity, len(schemas))
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		var list []*content.Entity
		if site != nil && len(site.EntityLists[sc.Name]) > 0 {
			list = site.EntitiesByTypeAndLang(sc.Name, lang)
			if len(list) == 0 {
				list = site.EntityLists[sc.Name]
			}
			if len(list) > maxValidationEntitiesPerSchema {
				list = list[:maxValidationEntitiesPerSchema]
			}
		} else {
			list = []*content.Entity{sampleEntityForSchema(sc, lang)}
		}
		entitiesByType[sc.Name] = list
		cappedLists[sc.Name] = list
		entMap := make(map[string]*content.Entity, len(list))
		for _, e := range list {
			if e != nil {
				entMap[e.ID] = e
			}
		}
		cappedEntities[sc.Name] = entMap
	}
	cappedSite := &content.SiteData{
		Settings:    settings,
		Schemas:     schemas,
		Entities:    cappedEntities,
		EntityLists: cappedLists,
	}
	if site != nil {
		cappedSite.SchemasByName = site.SchemasByName
		cappedSite.SchemasByFolder = site.SchemasByFolder
	}

	if relPath == "layout.html" || relPath == "header.html" || relPath == "footer.html" {
		return layoutData{
			PageTitle:   "Preview",
			SEO:         buildSEOMeta(settings, "Preview", lang, nil, nil),
			BodyHTML:    template.HTML("<p>Body preview</p>"),
			IsDraft:     true,
			Settings:    settings,
			CurrentLang: lang,
			HomeURL:     "/",
			NavLinks:    r.buildNavLinks(lang),
			LangLinks:   buildLangLinks(settings, lang, nil),
			Labels:      labels,
			LangScript:  buildLangScript(settings.Languages),
			MainCSS:     "/static/assets/main.css",
			MainJS:      "/static/assets/main.js",
			PreloadJS:   []string{"/static/assets/main.js"},
		}
	}

	if relPath == "index.html" {
		return struct {
			Site     *content.SiteData
			Entities map[string][]*content.Entity
			Lang     string
			Labels   UILabels
			IsDraft  bool
		}{
			Site:     cappedSite,
			Entities: entitiesByType,
			Lang:     lang,
			Labels:   labels,
			IsDraft:  true,
		}
	}

	// Match any schema's detail or overview template dynamically
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		if relPath == sc.DetailTemplate() {
			sample := sampleEntityForSchema(sc, lang)
			if list := entitiesByType[sc.Name]; len(list) > 0 {
				sample = list[0]
			}
			return struct {
				Current  *content.Entity
				Schema   *content.Schema
				Settings content.SiteSettings
				Labels   UILabels
				IsDraft  bool
			}{
				Current:  sample,
				Schema:   sc,
				Settings: settings,
				Labels:   labels,
				IsDraft:  true,
			}
		}
		if sc.Overview.Enabled && relPath == sc.OverviewTemplate() {
			return struct {
				Site        *content.SiteData
				Schema      *content.Schema
				Items       []*content.Entity
				Title       string
				SearchURL   string
				SearchTitle string
				Lang        string
				Labels      UILabels
				IsDraft     bool
			}{
				Site:        cappedSite,
				Schema:      sc,
				Items:       entitiesByType[sc.Name],
				Title:       sc.OverviewTitle(lang),
				SearchURL:   sc.SearchRoute(lang),
				SearchTitle: sc.SearchTitle(lang),
				Lang:        lang,
				Labels:      labels,
				IsDraft:     true,
			}
		}
	}

	if strings.HasPrefix(relPath, "search/") {
		scope := strings.TrimSuffix(filepath.Base(relPath), ".html")
		actionURL := r.searchRoute(settings, lang)
		heading := labels.Search
		placeholder := labels.SearchPlaceholder
		badge := scope
		if sc := content.FindSchema(schemas, scope); sc != nil {
			actionURL = sc.SearchRoute(lang)
			heading = sc.SearchTitle(lang)
			if p := sc.SearchPlaceholder(lang); p != "" {
				placeholder = p
			}
			badge = sc.SearchBadge(lang)
		}
		return struct {
			Settings    content.SiteSettings
			CurrentLang string
			Scope       string
			Heading     string
			Placeholder string
			ActionURL   string
			Badge       string
			Labels      UILabels
			SearchTabs  []NavLink
		}{
			Settings:    settings,
			CurrentLang: lang,
			Scope:       scope,
			Heading:     heading,
			Placeholder: placeholder,
			ActionURL:   actionURL,
			Badge:       badge,
			Labels:      labels,
			SearchTabs:  r.buildSearchTabs(settings, lang, scope),
		}
	}

	if strings.HasPrefix(relPath, "blocks/") {
		blk := content.ContentBlock{
			Type:       strings.TrimSuffix(filepath.Base(relPath), ".html"),
			Heading:    "Sample Heading",
			Subheading: "Sample Subheading",
			BodyHTML:   template.HTML("<p>Sample body</p>"),
		}
		return map[string]any{
			"Block":    blk,
			"Site":     cappedSite,
			"Entities": entitiesByType,
			"Lang":     lang,
			"Labels":   labels,
			"IsDraft":  true,
		}
	}

	if strings.HasPrefix(relPath, "components/") || strings.HasPrefix(relPath, "widgets/") {
		var sampleSchema *content.Schema
		var sampleItems []*content.Entity
		for _, sc := range schemas {
			if sc == nil || sc.IsSingleton() {
				continue
			}
			sampleSchema = sc
			sampleItems = entitiesByType[sc.Name]
			break
		}
		if len(sampleItems) == 0 {
			sampleItems = []*content.Entity{sampleEntityForSchema(sampleSchema, lang)}
		}
		schemaName := "item"
		if sampleSchema != nil {
			schemaName = sampleSchema.Name
		}
		return map[string]any{
			"name":               "Sample Person",
			"role":               "Member",
			"email":              "sample@example.com",
			"number":             "+32 2 123 45 67",
			"label":              "Direct",
			"url":                "/static/media_lib/sample.webp",
			"alt":                "Sample alt",
			"caption":            "Sample caption",
			"link":               "https://www.youtube.com/watch?v=EQ_9EocVQco",
			"title":              "Sample Title",
			"heading":            "Sample Heading",
			"subheading":         "Sample Subheading",
			"search_placeholder": labels.SearchPlaceholder,
			"all_label":          "All items",
			"all_url":            "/items/",
			"AllURL":             "/items/",
			"BodyHTML":           template.HTML("<p>Sample body</p>"),
			"description":        "Sample description",
			"type":               "card",
			"height":             "352",
			"image":              map[string]any{"url": "/static/media_lib/sample.webp", "alt": "Sample"},
			"phone":              map[string]any{"number": "+32 2 123 45 67", "label": "Direct"},
			"schema":             schemaName,
			"SchemaName":         schemaName,
			"Schema":             sampleSchema,
			"Items":              sampleItems,
			"CurrentLang":        lang,
			"Labels":             labels,
			"Scope":              "global",
			"Placeholder":        labels.SearchPlaceholder,
			"FacetLabel":         labels.Filter,
			"PageSize":           "5",
			"Badge":              "",
			"ActionURL":          r.searchRoute(settings, lang),
			"SearchTabs": []NavLink{
				{Label: labels.AllResults, URL: r.searchRoute(settings, lang), Active: true},
			},
			"placeholder":   "Filter items...",
			"facet_label":   "Filter",
			"page_size":     "12",
			"summary_field": "summary",
		}
	}

	return map[string]any{
		"Current":     sampleEntityForSchema(nil, lang),
		"Settings":    settings,
		"Entities":    entitiesByType,
		"Labels":      labels,
		"CurrentLang": lang,
		"IsDraft":     true,
	}
}

// ValidateCSS performs a lightweight brace-balance check on CSS and reports the offending line number if unbalanced.
func ValidateCSS(src string) (ok bool, errMsg string, line int) {
	depth := 0
	lastOpenLine := 0
	inComment := false
	lines := strings.Split(src, "\n")
	for idx, l := range lines {
		lineNum := idx + 1
		for i := 0; i < len(l); i++ {
			if !inComment && i+1 < len(l) && l[i] == '/' && l[i+1] == '*' {
				inComment = true
				i++
				continue
			}
			if inComment {
				if i+1 < len(l) && l[i] == '*' && l[i+1] == '/' {
					inComment = false
					i++
				}
				continue
			}
			switch l[i] {
			case '{':
				if depth == 0 {
					lastOpenLine = lineNum
				}
				depth++
			case '}':
				depth--
				if depth < 0 {
					return false, fmt.Sprintf("unexpected closing '}' on line %d", lineNum), lineNum
				}
			}
		}
	}
	if inComment {
		return false, "unclosed CSS comment '/*'", len(lines)
	}
	if depth > 0 {
		return false, fmt.Sprintf("unclosed '{' opened on line %d", lastOpenLine), lastOpenLine
	}
	return true, "", 0
}
