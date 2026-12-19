package renderer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	meta "github.com/yuin/goldmark-meta"
	"github.com/yuin/goldmark/parser"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"unicode"
	xhtml "golang.org/x/net/html"

	"buddha-cms/internal/content"
	"buddha-cms/internal/forms"
)

var (
	generatorMetaRE       = regexp.MustCompile(`(?i)<meta\b[^>]*\bname\s*=\s*["']?generator["']?[^>]*>`)
	headCloseRE           = regexp.MustCompile(`(?i)</head>`)
	litCustomElementRE    = regexp.MustCompile(`(?:@customElement\(\s*['"]([a-z][a-z0-9-]*)['"]\s*\)|customElements\.define\(\s*['"]([a-z][a-z0-9-]*)['"])`)
	litDecoratorPropRE    = regexp.MustCompile(`@property\(\s*(\{[\s\S]*?\})?\s*\)\s*(?:declare\s+|public\s+|readonly\s+|accessor\s+)*([a-zA-Z_][a-zA-Z0-9_]*)`)
	litExplicitAttrOptRE  = regexp.MustCompile(`\battribute\s*:\s*['"]([a-z][a-z0-9-]*)['"]`)
	litAttrFalseOptRE     = regexp.MustCompile(`\battribute\s*:\s*false\b`)
)

func isSafeCustomElementAttr(name string) bool {
	if !validHTMLAttrNameRegex.MatchString(name) {
		return false
	}
	if strings.HasPrefix(name, "on") || name == "style" || name == "srcdoc" {
		return false
	}
	return true
}

func camelToKebabAttr(name string) string {
	if name == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(name) + 4)
	for i, r := range name {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		if r == '_' {
			b.WriteByte('-')
			continue
		}
		b.WriteRune(r)
	}
	return strings.Trim(b.String(), "-")
}

const buddhaGeneratorMetaTag = `<meta name="generator" content="Buddha CMS">`

func injectGeneratorMeta(doc []byte) []byte {
	if generatorMetaRE.Match(doc) {
		return doc
	}
	loc := headCloseRE.FindIndex(doc)
	if loc == nil {
		return doc
	}
	var out bytes.Buffer
	out.Grow(len(doc) + len(buddhaGeneratorMetaTag) + 1)
	out.Write(doc[:loc[0]])
	out.WriteString(buddhaGeneratorMetaTag)
	out.WriteByte('\n')
	out.Write(doc[loc[0]:])
	return out.Bytes()
}

// Renderer renders Markdown and Go HTML templates for both Draft preview and Live static output.
type Renderer struct {
	md                       goldmark.Markdown
	sanitizer                *bluemonday.Policy
	layout                   *template.Template
	headerTmpl               *template.Template
	footerTmpl               *template.Template
	pages                    map[string]*template.Template
	templateCSS              map[string]string
	blocks                   *template.Template
	componentTemplates       map[string]*template.Template
	componentTemplateSources map[string]string
	litComponentTags         map[string]string
	adminLayout              *template.Template
	adminPages               map[string]*template.Template
	adminI18n                *AdminI18n
	assets                   *AssetManifest
	mergedMainCSSURL         string
	componentStyles          []string
	componentStyleFiles      map[string]string
	componentCSSURLs         map[string]string
	componentInlineCSS       map[string]string
	aiBotDisabled            bool
	clientRouterEnabled      bool

	schemasMu   sync.RWMutex
	schemas     map[string]*content.Schema
	schemaOrder []*content.Schema

	formsMu sync.RWMutex
	forms   map[string]*forms.Form
}

// SetAIBotEnabled controls whether <site-chatbot> is rendered in the public layout.
func (r *Renderer) SetAIBotEnabled(enabled bool) {
	if r == nil {
		return
	}
	r.aiBotDisabled = !enabled
}

// SetClientRouterEnabled controls whether the client-side SPA body-swapping router is enabled in public layouts.
func (r *Renderer) SetClientRouterEnabled(enabled bool) {
	if r == nil {
		return
	}
	r.clientRouterEnabled = enabled
}

// AdminI18n returns the loaded admin UI translation registry.
func (r *Renderer) AdminI18n() *AdminI18n {
	if r == nil {
		return nil
	}
	return r.adminI18n
}

// T translates an admin UI key in lang with optional key/value placeholder pairs.
func (r *Renderer) T(lang, key string, kv ...any) string {
	if r == nil || r.adminI18n == nil {
		return key
	}
	return r.adminI18n.T(lang, key, kv...)
}

// SetSchemas registers content type schemas so templates can resolve translated option labels,
// overview links, and search tabs dynamically without hardcoded content types.
func (r *Renderer) SetSchemas(schemas []*content.Schema) {
	m := make(map[string]*content.Schema, len(schemas))
	ordered := make([]*content.Schema, 0, len(schemas))
	for _, sc := range schemas {
		if sc != nil && sc.Name != "" {
			m[sc.Name] = sc
			ordered = append(ordered, sc)
		}
	}
	r.schemasMu.Lock()
	r.schemas = m
	r.schemaOrder = ordered
	r.schemasMu.Unlock()
}

func (r *Renderer) schemaByName(name string) *content.Schema {
	if r == nil {
		return nil
	}
	r.schemasMu.RLock()
	sc := r.schemas[name]
	r.schemasMu.RUnlock()
	return sc
}

// SetForms registers generic form definitions loaded from site/forms/*.yaml so <cms-public-form>
// can be prerendered into semantic HTML without client-side GET /api/forms/{id} fetches.
func (r *Renderer) SetForms(formMap map[string]*forms.Form) {
	if r == nil {
		return
	}
	copied := make(map[string]*forms.Form, len(formMap))
	for id, f := range formMap {
		if f == nil || id == "" {
			continue
		}
		copied[id] = f
	}
	r.formsMu.Lock()
	r.forms = copied
	r.formsMu.Unlock()
}

func (r *Renderer) lookupForm(id string) *forms.Form {
	if r == nil || id == "" {
		return nil
	}
	r.formsMu.RLock()
	f := r.forms[id]
	r.formsMu.RUnlock()
	return f
}

func (r *Renderer) registeredSchemas() []*content.Schema {
	if r == nil {
		return nil
	}
	r.schemasMu.RLock()
	out := make([]*content.Schema, len(r.schemaOrder))
	copy(out, r.schemaOrder)
	r.schemasMu.RUnlock()
	return out
}

// OptionLabel returns the translated label for a select/radio option value in lang,
// falling back to value when the schema or option is not found.
func (r *Renderer) OptionLabel(schemaName, fieldName, value, lang string) string {
	if r == nil || value == "" {
		return value
	}
	sc := r.schemaByName(schemaName)
	if sc == nil {
		return value
	}
	return sc.OptionLabel(fieldName, value, lang)
}

// Breadcrumb represents a single navigation trail step rendered in public and admin layouts.
type Breadcrumb struct {
	Label   string
	URL     string
	IsHome  bool
	Current bool
}

// NavLink represents a dynamically generated navigation or search-tab link.
type NavLink struct {
	Label  string
	URL    string
	Active bool
}

// LangLink represents a language switcher link in the global header menu.
type LangLink struct {
	Code   string
	Label  string
	URL    string
	Active bool
}

// UILabels provides generic localized UI strings (independent of any specific content type).
type UILabels struct {
	Overview          string
	Contact           string
	ContactAnchor     string
	Status            string
	EventDate         string
	SpecialistsIn     string
	Search            string
	SearchPlaceholder string
	SearchURL         string
	AllResults        string
	ViewDetails       string
	SearchFilter      string
	Filter            string
	ClearFilters      string
	Pagination        string
}

// SearchRoute returns the localized canonical global search route for lang.
func SearchRoute(lang string) string {
	switch lang {
	case "nl":
		return "/zoeken/"
	case "fr":
		return "/fr/recherche/"
	default:
		return "/en/search/"
	}
}

// SearchTranslations returns the language translation map for the global search page.
func SearchTranslations() map[string]string {
	return map[string]string{
		"nl": "/zoeken/",
		"fr": "/fr/recherche/",
		"en": "/en/search/",
	}
}

func labelsForLang(lang string) UILabels {
	switch lang {
	case "nl":
		return UILabels{
			Overview:          "Overzicht",
			Contact:           "Contact",
			ContactAnchor:     "contact",
			Status:            "Status",
			EventDate:         "Datum evenement",
			SpecialistsIn:     "Specialisten in",
			Search:            "Zoeken",
			SearchPlaceholder: "Zoek in alle content...",
			SearchURL:         "/zoeken/",
			AllResults:        "Alle resultaten",
			ViewDetails:       "Bekijk details",
			SearchFilter:      "Zoekfilter",
			Filter:            "Filter",
			ClearFilters:      "Wis filters",
			Pagination:        "Paginatie",
		}
	case "fr":
		return UILabels{
			Overview:          "Aperçu",
			Contact:           "Contact",
			ContactAnchor:     "contact",
			Status:            "Statut",
			EventDate:         "Date de l'événement",
			SpecialistsIn:     "Spécialistes en",
			Search:            "Rechercher",
			SearchPlaceholder: "Rechercher dans tout le site...",
			SearchURL:         "/fr/recherche/",
			AllResults:        "Tous les résultats",
			ViewDetails:       "Voir les détails",
			SearchFilter:      "Filtre de recherche",
			Filter:            "Filtrer",
			ClearFilters:      "Effacer les filtres",
			Pagination:        "Pagination",
		}
	default:
		return UILabels{
			Overview:          "Overview",
			Contact:           "Contact",
			ContactAnchor:     "contact",
			Status:            "Status",
			EventDate:         "Event date",
			SpecialistsIn:     "Specialists in",
			Search:            "Search",
			SearchPlaceholder: "Search all content...",
			SearchURL:         "/en/search/",
			AllResults:        "All results",
			ViewDetails:       "View details",
			SearchFilter:      "Search filter",
			Filter:            "Filter",
			ClearFilters:      "Clear filters",
			Pagination:        "Pagination",
		}
	}
}

var mdHrefPattern = regexp.MustCompile(`href="([^"#?]+\.md(?:#[^"]*)?)"`)

var templateFuncs = template.FuncMap{
	"upper": strings.ToUpper,
	"split": strings.Split,
	"trim":  strings.TrimSpace,
	"dict": func(values ...any) (map[string]any, error) {
		if len(values)%2 != 0 {
			return nil, fmt.Errorf("renderer: dict requires an even number of arguments")
		}
		m := make(map[string]any, len(values)/2)
		for i := 0; i < len(values); i += 2 {
			key, ok := values[i].(string)
			if !ok {
				return nil, fmt.Errorf("renderer: dict keys must be strings")
			}
			m[key] = values[i+1]
		}
		return m, nil
	},
}

func (r *Renderer) funcMap() template.FuncMap {
	fm := make(template.FuncMap, len(templateFuncs)+7)
	for k, v := range templateFuncs {
		fm[k] = v
	}
	fm["optionLabel"] = func(schemaName, fieldName, value, lang string) string {
		return r.OptionLabel(schemaName, fieldName, value, lang)
	}
	fm["t"] = func(lang, key string, kv ...any) string {
		return r.T(lang, key, kv...)
	}
	fm["component"] = func(name string, data any, extra ...any) template.HTML {
		return r.RenderComponentHTML(name, data, extra...)
	}
	fm["schemaTitle"] = func(schemaName, lang string) string {
		if sc := r.schemaByName(schemaName); sc != nil {
			return sc.OverviewTitle(lang)
		}
		return schemaName
	}
	fm["schemaSearchURL"] = func(schemaName, lang string) string {
		if sc := r.schemaByName(schemaName); sc != nil && sc.Search.ScopedIndex {
			return sc.SearchRoute(lang)
		}
		return ""
	}
	fm["schemaSearchTitle"] = func(schemaName, lang string) string {
		if sc := r.schemaByName(schemaName); sc != nil {
			return sc.SearchTitle(lang)
		}
		return ""
	}
	fm["renderBlock"] = func(blk content.ContentBlock, site *content.SiteData, entities map[string][]*content.Entity, lang string, labels UILabels, isDraft bool) template.HTML {
		if r.blocks == nil || strings.TrimSpace(blk.Type) == "" {
			return ""
		}
		defName := "block_" + blk.Type
		if r.blocks.Lookup(defName) == nil {
			return ""
		}
		var buf bytes.Buffer
		err := r.blocks.ExecuteTemplate(&buf, defName, map[string]any{
			"Block":    blk,
			"Site":     site,
			"Entities": entities,
			"Lang":     lang,
			"Labels":   labels,
			"IsDraft":  isDraft,
		})
		if err != nil {
			return ""
		}
		if strings.TrimSpace(buf.String()) == "" {
			return ""
		}
		blockCSS := ""
		if r.templateCSS != nil {
			blockCSS = r.templateCSS["blocks/"+blk.Type+".html"]
		}
		frag := scopeFragmentWithExternalCSSAndHoistMarker("block_"+blk.Type, buf.String(), blockCSS)
		if isDraft {
			lbl := formatVisualLabel(blk.Type)
			frag = injectCMSAttrs(frag, map[string]string{
				"data-cms-label":        lbl,
				"data-cms-edit":         "/admin/entities/settings/edit/site?tab=content",
				"data-cms-template-url": templateEditURL("blocks/" + blk.Type + ".html"),
			})
		}
		return template.HTML(frag)
	}
	return fm
}

// New creates a Renderer by dynamically discovering all templates from templatesDir
// (top-level *.html, blocks/*.html, search/*.html, components/*.html) and admin templates from templates_admin/.
func New(templatesDir string, adminTemplatesDir ...string) (*Renderer, error) {
	sanitizer := bluemonday.UGCPolicy()
	sanitizer.RequireNoFollowOnLinks(false)
	sanitizer.RequireNoFollowOnFullyQualifiedLinks(true)
	sanitizer.AllowURLSchemes("http", "https", "mailto", "tel")
	sanitizer.AllowElements("figure", "figcaption", "time", "nav", "search", "form", "fieldset", "legend", "label", "input", "textarea", "cms-search", "cms-search-results", "cms-pagination", "cms-map", "cms-video", "cms-podcast", "cms-public-form", "cms-accordion", "cms-share-bar", "cms-lightbox", "cms-font-size-toggle", "cms-content-list", "select", "option", "button")
	sanitizer.AllowAttrs("class", "aria-label", "aria-current").Globally()
	sanitizer.AllowAttrs("datetime").OnElements("time")
	sanitizer.AllowAttrs("alt", "loading", "fetchpriority", "decoding", "srcset", "sizes").OnElements("img")
	sanitizer.AllowAttrs("method").Matching(regexp.MustCompile("(?i)^(get|post)$")).OnElements("form")
	sanitizer.AllowAttrs("action").Matching(regexp.MustCompile("^/[a-zA-Z0-9/_-]*$")).OnElements("form")
	sanitizer.AllowAttrs("aria-labelledby").Matching(regexp.MustCompile("^[a-zA-Z0-9_-]+$")).OnElements("form")
	sanitizer.AllowAttrs("for").Matching(regexp.MustCompile("^[a-zA-Z0-9_-]+$")).OnElements("label")
	sanitizer.AllowAttrs("id").Matching(regexp.MustCompile("^[a-zA-Z0-9_-]+$")).OnElements("input", "section", "h2", "span", "div", "textarea", "select", "fieldset")
	sanitizer.AllowAttrs("type").Matching(regexp.MustCompile("^(search|text|email|tel|number|date|radio|checkbox)$")).OnElements("input")
	sanitizer.AllowAttrs("name").Matching(regexp.MustCompile("^[a-zA-Z0-9_-]+$")).OnElements("input", "textarea", "select")
	sanitizer.AllowAttrs("placeholder").OnElements("input", "textarea")
	sanitizer.AllowAttrs("autocomplete").Matching(regexp.MustCompile("^[a-zA-Z0-9 _-]+$")).OnElements("input", "textarea", "select")
	sanitizer.AllowAttrs("inputmode").Matching(regexp.MustCompile("^(text|email|tel|decimal|numeric|url|search)$")).OnElements("input")
	sanitizer.AllowAttrs("autocorrect").Matching(regexp.MustCompile("^(on|off)$")).OnElements("input")
	sanitizer.AllowAttrs("autocapitalize").Matching(regexp.MustCompile("^(none|off|sentences|words|characters)$")).OnElements("input")
	sanitizer.AllowAttrs("spellcheck").Matching(regexp.MustCompile("^(true|false)$")).OnElements("input")
	sanitizer.AllowAttrs("maxlength").Matching(regexp.MustCompile("^[0-9]+$")).OnElements("input", "textarea")
	sanitizer.AllowAttrs("rows").Matching(regexp.MustCompile("^[0-9]+$")).OnElements("textarea")
	sanitizer.AllowAttrs("required").Matching(regexp.MustCompile("^(|required|true)$")).OnElements("input", "textarea", "select")
	sanitizer.AllowAttrs("tabindex").Matching(regexp.MustCompile("^-?1$")).OnElements("input")
	sanitizer.AllowAttrs("aria-describedby").Matching(regexp.MustCompile("^[a-zA-Z0-9_ -]+$")).OnElements("input", "textarea", "select", "fieldset")
	sanitizer.AllowAttrs("aria-invalid").Matching(regexp.MustCompile("^(true|false)$")).OnElements("input", "textarea", "select")
	sanitizer.AllowAttrs("class").OnElements("fieldset", "legend")
	sanitizer.AllowAttrs("mode", "type", "scope", "lang", "action", "placeholder").OnElements("cms-search")
	sanitizer.AllowAttrs("type", "page-size", "lang", "badge", "view-details-label").OnElements("cms-search-results")
	sanitizer.AllowAttrs("page", "total-pages", "lang", "label").OnElements("cms-pagination")
	sanitizer.AllowAttrs("link", "title", "height").OnElements("cms-map", "cms-podcast")
	sanitizer.AllowAttrs("link", "title", "description", "type").OnElements("cms-video")
	sanitizer.AllowAttrs("heading", "items").OnElements("cms-accordion")
	sanitizer.AllowAttrs("form-id", "heading", "lang").OnElements("cms-public-form")
	sanitizer.AllowAttrs("title", "url").OnElements("cms-share-bar")
	sanitizer.AllowAttrs("scope", "lang", "page-size").OnElements("cms-content-list")
	sanitizer.AllowAttrs("value").OnElements("option", "input")
	sanitizer.AllowAttrs("type").Matching(regexp.MustCompile("^(button|submit)$")).OnElements("button")
	sanitizer.AllowAttrs("hidden").OnElements("button", "div", "p", "nav")
	sanitizer.AllowAttrs("aria-hidden").Matching(regexp.MustCompile("^true$")).OnElements("div", "span")
	sanitizer.AllowAttrs("role").Matching(regexp.MustCompile("^status$")).OnElements("p", "div")
	sanitizer.AllowAttrs("aria-live").Matching(regexp.MustCompile("^polite$")).OnElements("p", "div")
	sanitizer.AllowDataAttributes()

	r := &Renderer{
		md: goldmark.New(
			goldmark.WithExtensions(meta.Meta),
			goldmark.WithRendererOptions(gmhtml.WithUnsafe()),
		),
		sanitizer:                sanitizer,
		pages:                    make(map[string]*template.Template),
		templateCSS:              make(map[string]string),
		componentTemplates:       make(map[string]*template.Template),
		componentTemplateSources: make(map[string]string),
		litComponentTags:         make(map[string]string),
		adminPages:               make(map[string]*template.Template),
	}
	loadTemplateCSS := func(htmlPath, key string) {
		cssPath := strings.TrimSuffix(htmlPath, ".html") + ".css"
		if data, cssErr := os.ReadFile(cssPath); cssErr == nil {
			if trimmed := strings.TrimSpace(string(data)); trimmed != "" {
				r.templateCSS[key] = trimmed
			}
		}
	}
	funcs := r.funcMap()

	layoutPath := filepath.Join(templatesDir, "layout.html")
	loadTemplateCSS(layoutPath, "layout.html")
	layoutTmpl, err := template.New("layout.html").Funcs(funcs).ParseFiles(layoutPath)
	if err != nil {
		return nil, fmt.Errorf("renderer: parse layout.html: %w", err)
	}
	for _, partial := range []struct {
		file    string
		defName string
		field   string
		dest    **template.Template
	}{
		{file: "header.html", defName: "site_header", field: "HeaderHTML", dest: &r.headerTmpl},
		{file: "footer.html", defName: "site_footer", field: "FooterHTML", dest: &r.footerTmpl},
	} {
		p := filepath.Join(templatesDir, partial.file)
		if _, err := os.Stat(p); err != nil {
			continue
		}
		loadTemplateCSS(p, partial.file)
		pt, pErr := template.New(partial.file).Funcs(funcs).ParseFiles(p)
		if pErr != nil {
			return nil, fmt.Errorf("renderer: parse %s: %w", partial.file, pErr)
		}
		if pt.Lookup(partial.defName) != nil {
			*partial.dest = pt
			wrapper := fmt.Sprintf(`{{define %q}}{{.%s}}{{end}}`, partial.defName, partial.field)
			if _, wErr := layoutTmpl.Parse(wrapper); wErr != nil {
				return nil, fmt.Errorf("renderer: parse %s wrapper: %w", partial.file, wErr)
			}
		} else if _, lErr := layoutTmpl.ParseFiles(p); lErr != nil {
			return nil, fmt.Errorf("renderer: parse %s into layout: %w", partial.file, lErr)
		}
	}
	r.layout = layoutTmpl

	blockPaths, err := filepath.Glob(filepath.Join(templatesDir, "blocks", "*.html"))
	if err != nil {
		return nil, fmt.Errorf("renderer: glob blocks: %w", err)
	}
	for _, bp := range blockPaths {
		loadTemplateCSS(bp, "blocks/"+filepath.Base(bp))
	}
	if len(blockPaths) > 0 {
		bt, err := template.New("blocks").Funcs(funcs).ParseFiles(blockPaths...)
		if err != nil {
			return nil, fmt.Errorf("renderer: parse blocks: %w", err)
		}
		r.blocks = bt
	}

	// Dynamically discover ALL top-level public templates (*.html except layout.html)
	topPaths, err := filepath.Glob(filepath.Join(templatesDir, "*.html"))
	if err != nil {
		return nil, fmt.Errorf("renderer: glob templates: %w", err)
	}
	for _, pageFile := range topPaths {
		name := filepath.Base(pageFile)
		if name == "layout.html" || name == "header.html" || name == "footer.html" {
			continue
		}
		loadTemplateCSS(pageFile, name)
		files := append([]string{pageFile}, blockPaths...)
		t, err := template.New(name).Funcs(funcs).ParseFiles(files...)
		if err != nil {
			return nil, fmt.Errorf("renderer: parse %s: %w", name, err)
		}
		r.pages[name] = t
	}

	// Dynamically discover ALL search templates under templates/search/*.html
	searchPaths, err := filepath.Glob(filepath.Join(templatesDir, "search", "*.html"))
	if err == nil {
		for _, sp := range searchPaths {
			baseName := filepath.Base(sp)
			name := "search/" + baseName
			loadTemplateCSS(sp, name)
			files := append([]string{sp}, blockPaths...)
			t, err := template.New(baseName).Funcs(funcs).ParseFiles(files...)
			if err != nil {
				return nil, fmt.Errorf("renderer: parse search template %s: %w", name, err)
			}
			r.pages[name] = t
		}
	}

	// Resolve siteRoot (e.g. ./site) and repoRoot (e.g. .) cleanly whether templatesDir
	// is site/templates (subpath layout) or /workspace/templates (standalone site repo layout).
	cleanTemplatesDir := filepath.Clean(templatesDir)
	siteRoot := filepath.Dir(cleanTemplatesDir)
	repoRoot := siteRoot
	if filepath.Base(siteRoot) == "site" {
		repoRoot = filepath.Dir(siteRoot)
	}
	frontendRoot := resolveFrontendRoot(repoRoot)

	// Dynamically discover ALL admin templates in frontend/templates_admin/*.html
	adminDir := filepath.Join(frontendRoot, "templates_admin")
	if _, err := os.Stat(filepath.Join(adminDir, "layout.html")); err != nil {
		for _, alt := range []string{
			filepath.Join(repoRoot, "templates_admin"),
			filepath.Join(siteRoot, "templates_admin"),
		} {
			if _, altErr := os.Stat(filepath.Join(alt, "layout.html")); altErr == nil {
				adminDir = alt
				break
			}
		}
	}
	if len(adminTemplatesDir) > 0 && adminTemplatesDir[0] != "" {
		adminDir = adminTemplatesDir[0]
	}

	adminLayoutPath := filepath.Join(adminDir, "layout.html")
	if _, err := os.Stat(adminLayoutPath); err == nil {
		al, err := template.New("layout.html").Funcs(funcs).ParseFiles(adminLayoutPath)
		if err != nil {
			return nil, fmt.Errorf("renderer: parse admin layout.html: %w", err)
		}
		r.adminLayout = al

		adminPaths, _ := filepath.Glob(filepath.Join(adminDir, "*.html"))
		for _, p := range adminPaths {
			name := filepath.Base(p)
			if name == "layout.html" {
				continue
			}
			t, err := template.New(name).Funcs(funcs).ParseFiles(p)
			if err != nil {
				return nil, fmt.Errorf("renderer: parse admin template %s: %w", name, err)
			}
			r.adminPages[name] = t
		}
	}

	// Component templates: load built-in frontend/src/components/*/*.html defaults first,
	// then legacy templates/components/*.html, then co-located site/components/*/*.html overrides.
	loadComponentTemplate := func(cp string) {
		baseName := filepath.Base(cp)
		compName := strings.TrimSuffix(baseName, ".html")
		contentBytes, err := os.ReadFile(cp)
		t, parseErr := template.New(baseName).Funcs(funcs).ParseFiles(cp)

		registerAlias := func(key string) {
			if err == nil {
				r.componentTemplateSources[key] = string(contentBytes)
			}
			if parseErr == nil {
				r.componentTemplates[key] = t
			}
		}

		registerAlias(compName)
		if snake := strings.ReplaceAll(compName, "-", "_"); snake != compName {
			registerAlias(snake)
		}
		if short := strings.TrimPrefix(compName, "cms-"); short != compName && short != "" {
			registerAlias(short)
			if snakeShort := strings.ReplaceAll(short, "-", "_"); snakeShort != short {
				registerAlias(snakeShort)
			}
		}
	}
	if compPaths, err := filepath.Glob(filepath.Join(frontendRoot, "src", "components", "*", "*.html")); err == nil {
		for _, cp := range compPaths {
			loadComponentTemplate(cp)
		}
	}
	if compPaths, err := filepath.Glob(filepath.Join(templatesDir, "components", "*.html")); err == nil {
		for _, cp := range compPaths {
			loadComponentTemplate(cp)
		}
	}
	if compPaths, err := filepath.Glob(filepath.Join(siteRoot, "components", "*", "*.html")); err == nil {
		for _, cp := range compPaths {
			loadComponentTemplate(cp)
		}
	}
	if compPaths, err := filepath.Glob(filepath.Join(siteRoot, "widgets", "*", "*.html")); err == nil {
		for _, cp := range compPaths {
			loadComponentTemplate(cp)
		}
	}

	// Auto-discover @customElement('<tag>') or customElements.define('<tag>', ...) from built-in
	// frontend/src/components/*/*.ts and site/{components,widgets}/*/*.ts so custom Lit widgets work
	// cleanly with bluemonday sanitization and Markdown auto-rendering without hardcoding any /site tags.
	registerLitComponentTS := func(tsPath string) {
		raw, err := os.ReadFile(tsPath)
		if err != nil {
			return
		}
		m := litCustomElementRE.FindSubmatch(raw)
		if len(m) < 3 {
			return
		}
		tagName := string(m[1])
		if tagName == "" {
			tagName = string(m[2])
		}
		if !strings.Contains(tagName, "-") {
			return
		}
		registerTagAlias := func(key string) {
			key = strings.TrimSpace(key)
			if key == "" {
				return
			}
			r.litComponentTags[key] = tagName
			if kebab := strings.ReplaceAll(key, "_", "-"); kebab != key {
				r.litComponentTags[kebab] = tagName
			}
			if snake := strings.ReplaceAll(key, "-", "_"); snake != key {
				r.litComponentTags[snake] = tagName
			}
		}
		compDir := filepath.Dir(tsPath)
		compDirName := filepath.Base(compDir)
		registerTagAlias(tagName)
		registerTagAlias(compDirName)
		if short := strings.TrimPrefix(tagName, "cms-"); short != tagName && short != "" {
			registerTagAlias(short)
		}

		sanitizer.AllowElements(tagName)
		attrSet := map[string]struct{}{
			"heading": {},
			"lang":    {},
			"id":      {},
		}
		addAllowedAttr := func(attr string) {
			clean := strings.TrimSpace(attr)
			if isSafeCustomElementAttr(clean) {
				attrSet[clean] = struct{}{}
			}
		}
		yamlFiles, _ := filepath.Glob(filepath.Join(compDir, "*.y*ml"))
		for _, yf := range yamlFiles {
			ext := strings.ToLower(filepath.Ext(yf))
			if ext != ".yaml" && ext != ".yml" {
				continue
			}
			yBytes, yErr := os.ReadFile(yf)
			if yErr != nil {
				continue
			}
			compSchema, pErr := content.ParseComponent(yBytes)
			if pErr != nil || compSchema == nil {
				continue
			}
			registerTagAlias(compSchema.Name)
			for _, f := range compSchema.Fields {
				if f.Name == "" {
					continue
				}
				lowerName := strings.ToLower(f.Name)
				addAllowedAttr(lowerName)
				if kebabAttr := strings.ReplaceAll(lowerName, "_", "-"); kebabAttr != lowerName {
					addAllowedAttr(kebabAttr)
				}
			}
		}
		for _, pm := range litDecoratorPropRE.FindAllStringSubmatch(string(raw), -1) {
			if len(pm) < 3 {
				continue
			}
			opts, propName := pm[1], pm[2]
			if litAttrFalseOptRE.MatchString(opts) {
				continue
			}
			if am := litExplicitAttrOptRE.FindStringSubmatch(opts); len(am) == 2 {
				addAllowedAttr(am[1])
				continue
			}
			addAllowedAttr(strings.ToLower(propName))
			addAllowedAttr(camelToKebabAttr(propName))
		}
		attrs := make([]string, 0, len(attrSet))
		for a := range attrSet {
			attrs = append(attrs, a)
		}
		sort.Strings(attrs)
		sanitizer.AllowAttrs(attrs...).OnElements(tagName)
	}
	if tsPaths, err := filepath.Glob(filepath.Join(frontendRoot, "src", "components", "*", "*.ts")); err == nil {
		for _, tp := range tsPaths {
			registerLitComponentTS(tp)
		}
	}
	if tsPaths, err := filepath.Glob(filepath.Join(siteRoot, "components", "*", "*.ts")); err == nil {
		for _, tp := range tsPaths {
			registerLitComponentTS(tp)
		}
	}
	if tsPaths, err := filepath.Glob(filepath.Join(siteRoot, "widgets", "*", "*.ts")); err == nil {
		for _, tp := range tsPaths {
			registerLitComponentTS(tp)
		}
	}

	// Load admin UI translations from templates_admin/locales/*.json
	if adminI18n, err := LoadAdminI18n(filepath.Join(adminDir, "locales")); err == nil {
		r.adminI18n = adminI18n
	}

	// Best-effort initial schema load from sibling schemas/ directory (overridable via SetSchemas)
	if schemas, err := content.LoadSchemas(filepath.Join(siteRoot, "schemas")); err == nil {
		r.SetSchemas(schemas)
	}
	// Best-effort initial form load from sibling forms/ directory (overridable via SetForms)
	if loadedForms, err := forms.LoadDir(filepath.Join(siteRoot, "forms")); err == nil && len(loadedForms) > 0 {
		r.SetForms(loadedForms)
	}
	// Discover component stylesheets in priority order: built-in engine defaults < legacy styles/components < site/components < site/widgets
	r.SetComponentStyleDirs(
		filepath.Join(frontendRoot, "src", "components"),
		filepath.Join(siteRoot, "styles", "components"),
		filepath.Join(siteRoot, "components"),
		filepath.Join(siteRoot, "widgets"),
	)
	if err := r.SetAssetManifest(filepath.Join(frontendRoot, "dist")); err != nil || r.assets == nil {
		_ = r.SetAssetManifest(filepath.Join(siteRoot, "frontend", "dist"))
	}
	return r, nil
}

// resolveFrontendRoot locates the Buddha-CMS engine's frontend/ directory (containing
// templates_admin/, src/components/, and dist/) even when templatesDir points to a
// standalone site repository mounted outside the engine repo root.
func resolveFrontendRoot(repoRoot string) string {
	hasEngineFrontend := func(dir string) bool {
		if strings.TrimSpace(dir) == "" {
			return false
		}
		for _, marker := range []string{
			filepath.Join(dir, "src", "components"),
			filepath.Join(dir, "templates_admin", "layout.html"),
		} {
			if _, err := os.Stat(marker); err == nil {
				return true
			}
		}
		return false
	}
	hasDistManifest := func(dir string) bool {
		if strings.TrimSpace(dir) == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(dir, "dist", ".vite", "manifest.json"))
		return err == nil
	}

	var candidates []string
	if envDir := strings.TrimSpace(os.Getenv("FRONTEND_DIR")); envDir != "" {
		cleanEnv := filepath.Clean(envDir)
		candidates = append(candidates, cleanEnv)
		if filepath.Base(cleanEnv) == "dist" {
			candidates = append(candidates, filepath.Dir(cleanEnv))
		}
	}
	candidates = append(candidates, filepath.Join(repoRoot, "frontend"))
	if cwd, err := os.Getwd(); err == nil {
		cur := cwd
		for i := 0; i < 4; i++ {
			candidates = append(candidates, filepath.Join(cur, "frontend"))
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "frontend"))
	}
	for _, cand := range candidates {
		if hasEngineFrontend(cand) {
			return cand
		}
	}
	for _, cand := range candidates {
		if hasDistManifest(cand) {
			return cand
		}
	}
	return filepath.Join(repoRoot, "frontend")
}

// RenderMarkdown converts Markdown to sanitized HTML safe for template embedding.
func (r *Renderer) RenderMarkdown(src string) (template.HTML, error) {
	return r.RenderMarkdownForSite(nil, "", src)
}

// RenderMarkdownForSite converts Markdown to sanitized HTML and resolves any internal .md links
// (e.g. "doctors/dr-jan-peeters.md") to the localized URL for lang.
func (r *Renderer) RenderMarkdownForSite(site *content.SiteData, lang, src string) (template.HTML, error) {
	return r.RenderMarkdownForSiteWithEdit(site, lang, src, "")
}

// RenderMarkdownForSiteWithEdit converts Markdown to sanitized HTML and, when editURL is non-empty
// (Draft preview only), annotates embedded component blocks with hover-edit metadata.
func (r *Renderer) RenderMarkdownForSiteWithEdit(site *content.SiteData, lang, src, editURL string) (template.HTML, error) {
	// Extract component HTML and trusted scoped CSS out-of-band so untrusted Markdown
	// cannot smuggle <style data-scoped-hoist> past bluemonday sanitization.
	src, hoistedStyles, veSlots, veNonce := r.renderComponentsInMarkdownWithEditMeta(site, lang, src, editURL)
	var buf bytes.Buffer
	ctx := parser.NewContext()
	if err := r.md.Convert([]byte(src), &buf, parser.WithContext(ctx)); err != nil {
		return "", fmt.Errorf("renderer: convert markdown: %w", err)
	}
	clean := string(r.sanitizer.SanitizeBytes(buf.Bytes()))
	clean = finalizeSanitizedMarkdownHTML(clean, veSlots, veNonce)
	if site != nil {
		clean = mdHrefPattern.ReplaceAllStringFunc(clean, func(match string) string {
			sub := mdHrefPattern.FindStringSubmatch(match)
			if len(sub) < 2 {
				return match
			}
			resolved := site.ResolveMarkdownLink(lang, html.UnescapeString(sub[1]))
			return `href="` + html.EscapeString(resolved) + `"`
		})
	}
	if len(hoistedStyles) > 0 {
		clean += "<style data-scoped-hoist>" + sanitizeScopedCSS(strings.Join(hoistedStyles, "\n")) + "</style>"
	}
	return template.HTML(clean), nil
}

// finalizeSanitizedMarkdownHTML strips any author-supplied data-cms-* attributes from sanitized
// Markdown HTML and restores trusted server-generated visual-edit attributes only on component
// roots matching the per-render nonce slot.
func finalizeSanitizedMarkdownHTML(sanitized string, veSlots map[string]map[string]string, veNonce string) string {
	if !strings.Contains(strings.ToLower(sanitized), "data-cms-") && len(veSlots) == 0 {
		return sanitized
	}
	z := xhtml.NewTokenizer(strings.NewReader(sanitized))
	var out strings.Builder
	out.Grow(len(sanitized))
	for {
		tt := z.Next()
		switch tt {
		case xhtml.ErrorToken:
			return out.String()
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			tok := z.Token()
			var matchedSlot string
			filtered := tok.Attr[:0]
			for _, attr := range tok.Attr {
				keyLower := strings.ToLower(attr.Key)
				if keyLower == "data-cms-ve-slot" && veNonce != "" && strings.HasPrefix(attr.Val, veNonce+"-") {
					matchedSlot = attr.Val
					continue
				}
				if strings.HasPrefix(keyLower, "data-cms-") {
					continue
				}
				filtered = append(filtered, attr)
			}
			tok.Attr = filtered
			if matchedSlot != "" {
				if attrs, ok := veSlots[matchedSlot]; ok {
					keys := make([]string, 0, len(attrs))
					for k := range attrs {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						tok.Attr = append(tok.Attr, xhtml.Attribute{Key: k, Val: attrs[k]})
					}
				}
			}
			out.WriteString(tok.String())
		default:
			out.Write(z.Raw())
		}
	}
}

// SEOAlternateLink represents a single <link rel="alternate" hreflang="..." href="..."> tag.
type SEOAlternateLink struct {
	Hreflang string
	Href     string
}

// SEOMeta holds resolved <head> SEO, Open Graph, Twitter Card, canonical, hreflang alternates, and robots metadata.
type SEOMeta struct {
	Title       string
	Description string
	Keywords    string
	OGImage     string
	Canonical   string
	Alternates  []SEOAlternateLink
	Robots      string // e.g. "index, follow", "noindex, follow", "index, nofollow", "noindex, nofollow"
}

func resolveAbsoluteAssetURL(siteURL, raw string) string {
	val := strings.TrimSpace(raw)
	if val == "" {
		return ""
	}
	if strings.HasPrefix(val, "http://") || strings.HasPrefix(val, "https://") {
		return val
	}
	base := strings.TrimRight(strings.TrimSpace(siteURL), "/")
	if base == "" {
		return val
	}
	if !strings.HasPrefix(val, "/") {
		val = "/" + val
	}
	return base + val
}

func buildSEOMeta(settings content.SiteSettings, pageTitle, currentLang string, translations map[string]string, entity *content.Entity) SEOMeta {
	var eSEO content.SEOData
	if entity != nil {
		eSEO = entity.SEO()
	}

	title := strings.TrimSpace(eSEO.MetaTitle)
	if title == "" {
		if strings.TrimSpace(pageTitle) != "" {
			title = fmt.Sprintf("%s — %s", strings.TrimSpace(pageTitle), settings.SiteTitle)
		} else if strings.TrimSpace(settings.SEOMetaTitle) != "" {
			title = strings.TrimSpace(settings.SEOMetaTitle)
		} else {
			title = settings.SiteTitle
		}
	}

	desc := strings.TrimSpace(eSEO.MetaDescription)
	if desc == "" && entity != nil {
		desc = strings.TrimSpace(entity.Field("summary"))
	}
	if desc == "" {
		desc = strings.TrimSpace(settings.SEOMetaDescription)
	}

	keywords := strings.TrimSpace(eSEO.Keywords)
	if keywords == "" {
		keywords = strings.TrimSpace(settings.SEOKeywords)
	}

	ogImage := strings.TrimSpace(eSEO.OGImage)
	if ogImage == "" {
		ogImage = strings.TrimSpace(settings.SEOOGImage)
	}
	ogImage = resolveAbsoluteAssetURL(settings.SiteURL, ogImage)

	baseURL := strings.TrimRight(strings.TrimSpace(settings.SiteURL), "/")
	canonical := strings.TrimSpace(eSEO.CanonicalURL)
	if canonical != "" {
		canonical = resolveAbsoluteAssetURL(baseURL, canonical)
	} else if entity != nil && strings.TrimSpace(entity.Route) != "" && baseURL != "" {
		canonical = baseURL + content.NormalizeRoute(entity.Route)
	} else if route, ok := translations[currentLang]; ok && strings.TrimSpace(route) != "" && baseURL != "" {
		canonical = baseURL + content.NormalizeRoute(route)
	} else if baseURL != "" {
		canonical = baseURL + homeURLForLang(settings, currentLang)
	}

	var alternates []SEOAlternateLink
	if len(translations) > 0 && baseURL != "" {
		langs := make([]string, 0, len(translations))
		for l := range translations {
			if strings.TrimSpace(translations[l]) != "" {
				langs = append(langs, l)
			}
		}
		sort.Strings(langs)
		for _, l := range langs {
			alternates = append(alternates, SEOAlternateLink{
				Hreflang: l,
				Href:     baseURL + content.NormalizeRoute(translations[l]),
			})
		}
	}

	indexDir := "index"
	if eSEO.NoIndex {
		indexDir = "noindex"
	}
	followDir := "follow"
	if eSEO.NoFollow {
		followDir = "nofollow"
	}

	return SEOMeta{
		Title:       title,
		Description: desc,
		Keywords:    keywords,
		OGImage:     ogImage,
		Canonical:   canonical,
		Alternates:  alternates,
		Robots:      indexDir + ", " + followDir,
	}
}

// ImagePreloadLink represents a responsive <link rel="preload" as="image" imagesrcset="..." media="..." fetchpriority="high"> tag.
type ImagePreloadLink struct {
	ImageSrcSet string
	Media       string
}

var imagePreloadBreakpoints = []struct {
	TargetWidth int
	Media       string
}{
	{TargetWidth: 2560, Media: "(min-width: 1920px)"},
	{TargetWidth: 1920, Media: "(min-width: 1000px) and (max-width: 1919px)"},
	{TargetWidth: 1000, Media: "(min-width: 769px) and (max-width: 999px)"},
	{TargetWidth: 768, Media: "(min-width: 64px) and (max-width: 768px)"},
	{TargetWidth: 64, Media: "(max-width: 64px)"},
}

func pickWidthForTarget(widths []int, target int) int {
	if len(widths) == 0 {
		return 0
	}
	sorted := make([]int, len(widths))
	copy(sorted, widths)
	sort.Ints(sorted)
	for _, w := range sorted {
		if w == target {
			return w
		}
	}
	// Prefer the smallest available width >= target; otherwise fall back to the largest available width.
	for _, w := range sorted {
		if w >= target {
			return w
		}
	}
	return sorted[len(sorted)-1]
}

// buildEntityImagePreloads builds responsive <link rel="preload" as="image"> tags for every
// schema-defined image field populated on entity.
func buildEntityImagePreloads(entity *content.Entity, schema *content.Schema) []ImagePreloadLink {
	if entity == nil || len(entity.Images) == 0 {
		return nil
	}
	var fieldNames []string
	if schema != nil {
		for _, f := range schema.Fields {
			if f.Type == "image" {
				fieldNames = append(fieldNames, f.Name)
			}
		}
	} else {
		for name := range entity.Images {
			fieldNames = append(fieldNames, name)
		}
		sort.Strings(fieldNames)
	}

	var out []ImagePreloadLink
	for _, name := range fieldNames {
		img := entity.Image(name)
		if img == nil || strings.TrimSpace(img.Base) == "" || len(img.Widths) == 0 {
			continue
		}
		base := strings.TrimRight(strings.TrimSpace(img.Base), "/")
		for _, bp := range imagePreloadBreakpoints {
			w := pickWidthForTarget(img.Widths, bp.TargetWidth)
			if w <= 0 {
				continue
			}
			out = append(out, ImagePreloadLink{
				ImageSrcSet: fmt.Sprintf("%s/%dw.webp", base, w),
				Media:       bp.Media,
			})
		}
	}
	return out
}

type layoutData struct {
	PageTitle           string
	SEO                 SEOMeta
	HeaderHTML          template.HTML
	BodyHTML            template.HTML
	FooterHTML          template.HTML
	IsDraft             bool
	Settings            content.SiteSettings
	CurrentLang         string
	HomeURL             string
	NavLinks            []NavLink
	LangLinks           []LangLink
	Breadcrumbs         []Breadcrumb
	Labels              UILabels
	LangScript          template.JS
	LazySearchScript    template.JS
	MainCSS             string
	DarkCSS             string
	ScopedCSS           template.CSS
	MainJS              string
	ImportMapHTML       template.HTML
	PreloadJS           []string
	PreloadImages       []ImagePreloadLink
	ExtraCSS            []string
	ExtraJS             []string
	ChatbotCSS          string
	AIBotEnabled        bool
	ClientRouterEnabled bool
}

func buildLazySearchScript(siteSearchURL, fontToggleURL, shareBarURL, lightboxURL, lightboxCSSURL, chatbotURL string) template.JS {
	sURL, err := json.Marshal(siteSearchURL)
	if err != nil {
		return ""
	}
	fURL, _ := json.Marshal(fontToggleURL)
	shURL, _ := json.Marshal(shareBarURL)
	lbURL, _ := json.Marshal(lightboxURL)
	lbCSS, _ := json.Marshal(lightboxCSSURL)
	cbURL, _ := json.Marshal(chatbotURL)
	return template.JS(fmt.Sprintf(
		`(()=>{try{const sc=localStorage.getItem("cms_font_scale");if(sc==="large"||sc==="xlarge")document.documentElement.dataset.fontScale=sc}catch{}const bind=(sel,u)=>{const el=document.querySelector(sel);if(!el)return;const l=()=>import(u);for(const e of["focusin","pointerdown","input","click"])el.addEventListener(e,l,{once:true})};bind('cms-search[mode="header"]',%s);bind("cms-font-size-toggle",%s);bind("cms-share-bar",%s);bind("site-chatbot",%s);const lb=document.querySelector("cms-lightbox");if(lb){const loadLb=e=>{if(e.target?.closest?.(".entity-media img,.markdown-body img,img[data-lightbox]")){document.removeEventListener("click",loadLb);const c=%s;if(c&&!document.querySelector('link[href="'+c+'"]')){const k=document.createElement("link");k.rel="stylesheet";k.href=c;document.head.appendChild(k)}void import(%s)}};document.addEventListener("click",loadLb)}})();`,
		sURL, fURL, shURL, cbURL, lbCSS, lbURL,
	))
}

func buildLangScript(languages []string) template.JS {
	langsJSON, err := json.Marshal(languages)
	if err != nil {
		langsJSON = []byte("[]")
	}
	return template.JS(fmt.Sprintf(
		`try{const k="cms_preferred_lang",c=document.documentElement.lang,s=localStorage.getItem(k),a=%s;location.pathname==="/"&&s&&s!==c&&a.includes(s)&&location.replace("/"+s+"/");document.addEventListener("click",e=>{const l=e.target?.closest?.(".lang-link[data-lang]");l&&localStorage.setItem(k,l.getAttribute("data-lang"))})}catch{}`,
		langsJSON,
	))
}

func buildLangLinks(settings content.SiteSettings, currentLang string, translations map[string]string) []LangLink {
	seen := make(map[string]bool, len(settings.Languages)+len(translations))
	links := make([]LangLink, 0, len(settings.Languages)+len(translations))
	for _, code := range settings.Languages {
		seen[code] = true
		u := fmt.Sprintf("/%s/", code)
		if code == settings.DefaultLanguage && translations == nil {
			u = "/"
		}
		if translations != nil {
			if trURL, ok := translations[code]; ok && trURL != "" {
				u = trURL
			}
		}
		links = append(links, LangLink{
			Code:   code,
			Label:  strings.ToUpper(code),
			URL:    u,
			Active: code == currentLang,
		})
	}
	if len(translations) > 0 {
		var extra []string
		for code, trURL := range translations {
			if trURL != "" && !seen[code] {
				extra = append(extra, code)
			}
		}
		sort.Strings(extra)
		for _, code := range extra {
			links = append(links, LangLink{
				Code:   code,
				Label:  strings.ToUpper(code),
				URL:    translations[code],
				Active: code == currentLang,
			})
		}
	}
	return links
}

func (r *Renderer) buildNavLinks(lang string) []NavLink {
	var links []NavLink
	for _, sc := range r.registeredSchemas() {
		if sc == nil || sc.IsSingleton() || !sc.Overview.Enabled {
			continue
		}
		links = append(links, NavLink{
			Label: sc.OverviewTitle(lang),
			URL:   sc.OverviewRoute(lang),
		})
	}
	return links
}

func (r *Renderer) buildSearchTabs(lang, activeScope string) []NavLink {
	labels := labelsForLang(lang)
	tabs := []NavLink{
		{Label: labels.AllResults, URL: SearchRoute(lang), Active: activeScope == "" || activeScope == "global"},
	}
	for _, sc := range r.registeredSchemas() {
		if sc == nil || sc.IsSingleton() || !sc.Search.ScopedIndex {
			continue
		}
		tabs = append(tabs, NavLink{
			Label:  sc.OverviewTitle(lang),
			URL:    sc.SearchRoute(lang),
			Active: activeScope == sc.Name,
		})
	}
	return tabs
}

func homeURLForLang(settings content.SiteSettings, lang string) string {
	if lang == "" || lang == settings.DefaultLanguage {
		return "/"
	}
	return fmt.Sprintf("/%s/", lang)
}

func isHomeRoute(entity *content.Entity) bool {
	if entity == nil {
		return false
	}
	norm := content.NormalizeRoute(entity.Route)
	return norm == "/" || (entity.Lang != "" && norm == "/"+entity.Lang+"/")
}

func findHomePageEntity(site *content.SiteData, lang string) *content.Entity {
	if site == nil || len(site.Routes) == 0 {
		return nil
	}
	resolvedLang := strings.TrimSpace(lang)
	if resolvedLang == "" {
		resolvedLang = site.Settings.DefaultLanguage
	}
	var candidates []string
	if resolvedLang == "" || resolvedLang == site.Settings.DefaultLanguage {
		candidates = append(candidates, "/")
		if resolvedLang != "" {
			candidates = append(candidates, "/"+resolvedLang+"/")
		}
	} else {
		candidates = append(candidates, "/"+resolvedLang+"/")
	}
	for _, c := range candidates {
		if e := site.Routes[c]; e != nil && e.Type == "page" {
			return e
		}
	}
	return nil
}

// buildEntityBreadcrumbs constructs the navigation trail for any entity.
// When the entity's schema has an overview route (e.g. doctors, specialisms, news), it links
// to that overview; otherwise it walks URL path prefixes to resolve ancestor pages in site.
func buildEntityBreadcrumbs(site *content.SiteData, entity *content.Entity, schema *content.Schema, settings content.SiteSettings, labels UILabels) []Breadcrumb {
	if isHomeRoute(entity) {
		return nil
	}
	crumbs := []Breadcrumb{
		{Label: labels.Overview, URL: homeURLForLang(settings, entity.Lang), IsHome: true},
	}
	if schema != nil && schema.Overview.Enabled {
		crumbs = append(crumbs, Breadcrumb{
			Label: schema.OverviewTitle(entity.Lang),
			URL:   schema.OverviewRoute(entity.Lang),
		})
	} else if site != nil && entity != nil {
		// Index same-language entities by normalized route for ancestor lookup
		byRoute := make(map[string]*content.Entity)
		var topLevel []*content.Entity
		for _, list := range site.EntityLists {
			for _, e := range list {
				if e == nil || e.Lang != entity.Lang {
					continue
				}
				norm := content.NormalizeRoute(e.Route)
				byRoute[norm] = e
				if trimmed := strings.Trim(norm, "/"); trimmed != "" && !strings.Contains(trimmed, "/") {
					topLevel = append(topLevel, e)
				}
			}
		}

		trimmed := strings.Trim(content.NormalizeRoute(entity.Route), "/")
		parts := strings.Split(trimmed, "/")
		// Skip language prefix segment if present (e.g. /fr/...)
		startIdx := 0
		prefix := ""
		if len(parts) > 1 && entity.Lang != "" && entity.Lang != settings.DefaultLanguage && parts[0] == entity.Lang {
			prefix = "/" + parts[0]
			startIdx = 1
		}
		for i := startIdx; i < len(parts)-1; i++ {
			prefix += "/" + parts[i]
			candidate := prefix + "/"
			parent := byRoute[candidate]
			// If a first-level prefix like /bezoeker/ has no direct page, match a single-segment landing page ending in -bezoeker/ (e.g. /ik-ben-bezoeker/)
			if parent == nil && i == startIdx {
				suffix := "-" + parts[i] + "/"
				for _, tl := range topLevel {
					if strings.HasSuffix(content.NormalizeRoute(tl.Route), suffix) {
						parent = tl
						break
					}
				}
			}
			if parent != nil && parent.Route != entity.Route {
				crumbs = append(crumbs, Breadcrumb{
					Label: parent.Title,
					URL:   parent.Route,
				})
			}
		}
	}
	crumbs = append(crumbs, Breadcrumb{Label: entity.Title, Current: true})
	return crumbs
}

func (r *Renderer) renderWithLayout(pageName, pageTitle string, data any, settings content.SiteSettings, currentLang string, translations map[string]string, breadcrumbs []Breadcrumb, isDraft bool, seoEntity ...*content.Entity) ([]byte, error) {
	pageTmpl, ok := r.pages[pageName]
	if !ok {
		return nil, fmt.Errorf("renderer: unknown template %q", pageName)
	}

	var bodyBuf bytes.Buffer
	if err := pageTmpl.Execute(&bodyBuf, data); err != nil {
		return nil, fmt.Errorf("renderer: execute %s: %w", pageName, err)
	}

	if currentLang == "" {
		currentLang = settings.DefaultLanguage
	}

	bodyStr, scopedCSS := collectScopedStyles(pageName, bodyBuf.String(), r.templateCSS[pageName])

	mainCSS := r.mergedMainCSSURL
	darkCSS := ""
	if mainCSS == "" {
		mainCSS = "/styles/themes/light.css"
		darkCSS = "/styles/themes/dark.css"
	}

	// Detect whether this page requires any eager client-side islands on initial load.
	// Pure static pages without islands ship 0 KB of external JS until the user interacts with header search.
	var eagerIslandKeys []string
	seenEager := make(map[string]bool)
	addEagerIsland := func(tag string) {
		if tag == "" || seenEager[tag] {
			return
		}
		seenEager[tag] = true
		eagerIslandKeys = append(eagerIslandKeys, tag)
	}
	if strings.Contains(bodyStr, `<cms-search`) && strings.Contains(bodyStr, `mode="page"`) {
		addEagerIsland("cms-search")
	}
	for _, tag := range []string{
		"cms-public-form",
		"cms-search-results",
		"cms-pagination",
		"cms-markdown-renderer",
		"cms-map",
		"cms-video",
		"cms-podcast",
		"cms-accordion",
		"cms-content-list",
	} {
		if strings.Contains(bodyStr, "<"+tag) {
			addEagerIsland(tag)
		}
	}
	if len(r.litComponentTags) > 0 {
		discoveredTags := make([]string, 0, len(r.litComponentTags))
		seenTag := make(map[string]bool, len(r.litComponentTags))
		for _, tagName := range r.litComponentTags {
			switch tagName {
			case "", "cms-search", "site-chatbot", "cms-font-size-toggle", "cms-share-bar", "cms-lightbox":
				continue
			}
			if !seenTag[tagName] {
				seenTag[tagName] = true
				discoveredTags = append(discoveredTags, tagName)
			}
		}
		sort.Strings(discoveredTags)
		for _, tagName := range discoveredTags {
			if strings.Contains(bodyStr, "<"+tagName) {
				addEagerIsland(tagName)
			}
		}
	}

	var mainJS string
	var preloadJS []string
	var lazySearchScript template.JS
	if len(eagerIslandKeys) > 0 || pageName == "admin.html" || r.clientRouterEnabled {
		mainJS = r.assets.EntryJS("src/main.ts", "/static/assets/main.js")
		preloadKeys := append([]string{"src/main.ts"}, eagerIslandKeys...)
		preloadJS = r.assets.ModulePreloads([]string{mainJS}, preloadKeys...)
	} else {
		siteSearchJS := r.assets.EntryJS("cms-search", "/static/assets/cms-search.js")
		fontToggleJS := r.assets.EntryJS("cms-font-size-toggle", "/static/assets/cms-font-size-toggle.js")
		shareBarJS := r.assets.EntryJS("cms-share-bar", "/static/assets/cms-share-bar.js")
		lightboxJS := r.assets.EntryJS("cms-lightbox", "/static/assets/cms-lightbox.js")
		lightboxCSS := ""
		if r.hasComponentStyle("cms-lightbox") {
			lightboxCSS = r.componentCSSURL("cms-lightbox")
		}
		chatbotJS := r.assets.EntryJS("site-chatbot", "/static/assets/site-chatbot.js")
		lazySearchScript = buildLazySearchScript(siteSearchJS, fontToggleJS, shareBarJS, lightboxJS, lightboxCSS, chatbotJS)
	}

	var extraCSS, extraJS []string
	if pageName == "admin.html" {
		extraCSS = []string{r.assets.EntryCSS("src/admin.ts", "/static/assets/admin.css")}
		extraJS = []string{r.assets.EntryJS("src/admin.ts", "/static/assets/admin.js")}
	}

	var importMapHTML template.HTML
	if mainJS != "" || len(extraJS) > 0 {
		roots := []string{"src/main.ts", "cms-search", "cms-font-size-toggle", "cms-share-bar", "cms-lightbox", "site-chatbot"}
		if pageName == "admin.html" {
			roots = append(roots, "src/admin.ts")
		}
		importMapHTML = r.assets.ImportMapTag(roots...)
	} else if lazySearchScript != "" {
		importMapHTML = r.assets.ImportMapTag("cms-search", "cms-font-size-toggle", "cms-share-bar", "cms-lightbox", "site-chatbot")
	}

	// Dynamically include per-component stylesheets from styles/components/<name>.css
	// ONLY when that component tag or class appears in the rendered page body.
	// On pure static pages, cms-lightbox CSS is lazy-loaded on image click alongside cms-lightbox.js.
	// Small component stylesheets registered via SetComponentInlineCSS are inlined into <style data-scoped>
	// on Live renders to eliminate extra render-blocking requests while keeping router.ts swaps working.
	var inlineCompCSS []string
	for _, compName := range r.componentStyles {
		if compName == "cms-lightbox" && lazySearchScript != "" {
			continue
		}
		if bodyUsesComponentStyle(bodyStr, compName) {
			if !isDraft && r.componentInlineCSS != nil {
				if cssText := strings.TrimSpace(r.componentInlineCSS[compName]); cssText != "" {
					inlineCompCSS = append(inlineCompCSS, sanitizeScopedCSS(cssText))
					continue
				}
			}
			extraCSS = append(extraCSS, r.componentCSSURL(compName))
		}
	}

	chatbotCSS := ""
	if r.hasComponentStyle("site-chatbot") {
		chatbotCSS = r.componentCSSURL("site-chatbot")
	}



	var targetEntity *content.Entity
	var targetSchema *content.Schema
	if len(seoEntity) > 0 && seoEntity[0] != nil {
		targetEntity = seoEntity[0]
		targetSchema = r.schemaByName(targetEntity.Type)
	}

	// In Draft live preview, annotate the entity root element with Primo-style hover-edit metadata.
	if isDraft && pageName != "admin.html" && targetEntity != nil {
		if editBase := entityEditBaseURL(targetEntity); editBase != "" {
			lbl := formatVisualLabel(targetEntity.Type)
			if targetSchema != nil {
				if sl := strings.TrimSpace(targetSchema.LabelForLang(currentLang)); sl != "" {
					lbl = sl
				}
			}
			sep := "?"
			if strings.Contains(editBase, "?") {
				sep = "&"
			}
			bodyStr = injectCMSAttrs(bodyStr, map[string]string{
				"data-cms-label":        lbl,
				"data-cms-edit":         editBase + sep + "tab=content",
				"data-cms-meta-url":     editBase + sep + "tab=metadata",
				"data-cms-seo-url":      editBase + sep + "tab=seo",
				"data-cms-template-url": templateEditURL(pageName),
			})
		}
	}

	ld := layoutData{
		PageTitle:           pageTitle,
		SEO:                 buildSEOMeta(settings, pageTitle, currentLang, translations, targetEntity),
		BodyHTML:            template.HTML(bodyStr),
		IsDraft:             isDraft,
		Settings:            settings,
		CurrentLang:         currentLang,
		HomeURL:             homeURLForLang(settings, currentLang),
		NavLinks:            r.buildNavLinks(currentLang),
		LangLinks:           buildLangLinks(settings, currentLang, translations),
		Breadcrumbs:         breadcrumbs,
		Labels:              labelsForLang(currentLang),
		LangScript:          buildLangScript(settings.Languages),
		LazySearchScript:    lazySearchScript,
		MainCSS:             mainCSS,
		DarkCSS:             darkCSS,
		MainJS:              mainJS,
		ImportMapHTML:       importMapHTML,
		PreloadJS:           preloadJS,
		PreloadImages:       buildEntityImagePreloads(targetEntity, targetSchema),
		ExtraCSS:            extraCSS,
		ExtraJS:             extraJS,
		ChatbotCSS:          chatbotCSS,
		AIBotEnabled:        !r.aiBotDisabled,
		ClientRouterEnabled: r.clientRouterEnabled && pageName != "admin.html",
	}

	var allScoped []string
	if layoutCSS := strings.TrimSpace(r.templateCSS["layout.html"]); layoutCSS != "" {
		allScoped = append(allScoped, sanitizeScopedCSS(layoutCSS))
	}
	if r.headerTmpl != nil {
		var hBuf bytes.Buffer
		if err := r.headerTmpl.ExecuteTemplate(&hBuf, "site_header", ld); err != nil {
			return nil, fmt.Errorf("renderer: execute header.html for %s: %w", pageName, err)
		}
		hHTML, hCSS := scopeFragmentWithExternalCSS("header.html", hBuf.String(), r.templateCSS["header.html"])
		ld.HeaderHTML = template.HTML(hHTML)
		if hCSS != "" {
			allScoped = append(allScoped, hCSS)
		}
	}
	if r.footerTmpl != nil {
		var fBuf bytes.Buffer
		if err := r.footerTmpl.ExecuteTemplate(&fBuf, "site_footer", ld); err != nil {
			return nil, fmt.Errorf("renderer: execute footer.html for %s: %w", pageName, err)
		}
		fHTML, fCSS := scopeFragmentWithExternalCSS("footer.html", fBuf.String(), r.templateCSS["footer.html"])
		ld.FooterHTML = template.HTML(fHTML)
		if fCSS != "" {
			allScoped = append(allScoped, fCSS)
		}
	}
	if strings.TrimSpace(scopedCSS) != "" {
		allScoped = append(allScoped, scopedCSS)
	}
	if len(inlineCompCSS) > 0 {
		allScoped = append(allScoped, inlineCompCSS...)
	}
	ld.ScopedCSS = template.CSS(sanitizeScopedCSS(strings.Join(allScoped, "\n")))

	var out bytes.Buffer
	err := r.layout.Execute(&out, ld)
	if err != nil {
		return nil, fmt.Errorf("renderer: execute layout for %s: %w", pageName, err)
	}
	res := injectGeneratorMeta(out.Bytes())
	if isDraft && pageName != "admin.html" {
		snippet := visualEditOverlaySnippet(currentLang)
		if idx := bytes.LastIndex(res, []byte("</body>")); idx >= 0 {
			var withOverlay bytes.Buffer
			withOverlay.Grow(len(res) + len(snippet))
			withOverlay.Write(res[:idx])
			withOverlay.WriteString(snippet)
			withOverlay.Write(res[idx:])
			res = withOverlay.Bytes()
		}
	}
	return res, nil
}

// RenderEntity renders any schema-driven entity detail page using schema.DetailTemplate().
func (r *Renderer) RenderEntity(site *content.SiteData, entity *content.Entity, schema *content.Schema, isDraft bool) ([]byte, error) {
	if schema == nil && site != nil {
		schema = site.SchemasByName[entity.Type]
	}
	if schema == nil {
		schema = r.schemaByName(entity.Type)
	}
	tmplName := entity.Type + ".html"
	if schema != nil {
		tmplName = schema.DetailTemplate()
	}

	compEditURL := ""
	if isDraft {
		if editBase := entityEditBaseURL(entity); editBase != "" {
			sep := "?"
			if strings.Contains(editBase, "?") {
				sep = "&"
			}
			compEditURL = editBase + sep + "tab=content"
		}
	}
	htmlContent, err := r.RenderMarkdownForSiteWithEdit(site, entity.Lang, entity.Markdown, compEditURL)
	if err != nil {
		return nil, err
	}
	entity.ContentHTML = htmlContent

	settings := content.DefaultSettings()
	if site != nil {
		settings = site.Settings
	}
	labels := labelsForLang(entity.Lang)
	crumbs := buildEntityBreadcrumbs(site, entity, schema, settings, labels)
	pageTitle := entity.Title
	if isHomeRoute(entity) {
		pageTitle = ""
	}

	return r.renderWithLayout(tmplName, pageTitle, struct {
		Current  *content.Entity
		Schema   *content.Schema
		Settings content.SiteSettings
		Labels   UILabels
		IsDraft  bool
	}{
		Current:  entity,
		Schema:   schema,
		Settings: settings,
		Labels:   labels,
		IsDraft:  isDraft,
	}, settings, entity.Lang, entity.Translations, crumbs, isDraft, entity)
}

// RenderOverview renders the localized overview page for any schema with overview.enabled: true.
func (r *Renderer) RenderOverview(site *content.SiteData, schema *content.Schema, lang string, isDraft bool) ([]byte, error) {
	if schema == nil {
		return nil, fmt.Errorf("renderer: nil schema for overview")
	}
	if lang == "" {
		lang = site.Settings.DefaultLanguage
	}
	labels := labelsForLang(lang)
	title := schema.OverviewTitle(lang)
	crumbs := []Breadcrumb{
		{Label: labels.Overview, URL: homeURLForLang(site.Settings, lang), IsHome: true},
		{Label: title, Current: true},
	}
	var searchURL, searchTitle string
	if schema.Search.ScopedIndex {
		searchURL = schema.SearchRoute(lang)
		searchTitle = schema.SearchTitle(lang)
	}
	view := struct {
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
		Site:        site,
		Schema:      schema,
		Items:       site.EntitiesByTypeAndLang(schema.Name, lang),
		Title:       title,
		SearchURL:   searchURL,
		SearchTitle: searchTitle,
		Lang:        lang,
		Labels:      labels,
		IsDraft:     isDraft,
	}
	return r.renderWithLayout(
		schema.OverviewTemplate(),
		title,
		view,
		site.Settings,
		lang,
		schema.OverviewTranslations(site.Settings.Languages),
		crumbs,
		isDraft,
	)
}

// RenderIndex renders the home directory page for the default language.
func (r *Renderer) RenderIndex(site *content.SiteData, isDraft bool) ([]byte, error) {
	return r.RenderIndexForLang(site, site.Settings.DefaultLanguage, isDraft)
}

// RenderIndexForLang renders the home page from a matching Page entity (e.g. home-nl.md at "/")
// when present, falling back to legacy index.html + SiteSettings.HomeBlocks.
func (r *Renderer) RenderIndexForLang(site *content.SiteData, lang string, isDraft bool) ([]byte, error) {
	if lang == "" {
		lang = site.Settings.DefaultLanguage
	}
	if homePage := findHomePageEntity(site, lang); homePage != nil {
		return r.RenderEntity(site, homePage, site.SchemasByName[homePage.Type], isDraft)
	}
	for i := range site.Settings.HomeBlocks {
		if strings.TrimSpace(site.Settings.HomeBlocks[i].Body) != "" {
			rendered, err := r.RenderMarkdownForSite(site, lang, site.Settings.HomeBlocks[i].Body)
			if err != nil {
				return nil, err
			}
			site.Settings.HomeBlocks[i].BodyHTML = rendered
		}
	}

	view := struct {
		Site     *content.SiteData
		Entities map[string][]*content.Entity
		Lang     string
		Labels   UILabels
		IsDraft  bool
	}{
		Site:     site,
		Entities: site.EntitiesByLangMap(lang),
		Lang:     lang,
		Labels:   labelsForLang(lang),
		IsDraft:  isDraft,
	}

	return r.renderWithLayout("index.html", "", view, site.Settings, lang, nil, nil, isDraft)
}

// RenderSearch renders the global search page for lang using templates/search/global.html.
func (r *Renderer) RenderSearch(settings content.SiteSettings, lang string, isDraft bool) ([]byte, error) {
	if lang == "" {
		lang = settings.DefaultLanguage
	}
	labels := labelsForLang(lang)
	crumbs := []Breadcrumb{
		{Label: labels.Overview, URL: homeURLForLang(settings, lang), IsHome: true},
		{Label: labels.Search, Current: true},
	}
	view := struct {
		Settings    content.SiteSettings
		CurrentLang string
		Labels      UILabels
		SearchTabs  []NavLink
	}{
		Settings:    settings,
		CurrentLang: lang,
		Labels:      labels,
		SearchTabs:  r.buildSearchTabs(lang, "global"),
	}
	tmplName := "search/global.html"
	if _, ok := r.pages[tmplName]; !ok {
		tmplName = "search.html"
	}
	return r.renderWithLayout(tmplName, labels.Search, view, settings, lang, SearchTranslations(), crumbs, isDraft)
}

// RenderScopedSearch renders a scoped search page for any schema with search.scoped_index: true.
func (r *Renderer) RenderScopedSearch(settings content.SiteSettings, schema *content.Schema, lang string, isDraft bool) ([]byte, error) {
	if schema == nil {
		return nil, fmt.Errorf("renderer: nil schema for scoped search")
	}
	if lang == "" {
		lang = settings.DefaultLanguage
	}
	labels := labelsForLang(lang)
	heading := schema.SearchTitle(lang)
	placeholder := schema.SearchPlaceholder(lang)
	if placeholder == "" {
		placeholder = labels.SearchPlaceholder
	}

	crumbs := []Breadcrumb{
		{Label: labels.Overview, URL: homeURLForLang(settings, lang), IsHome: true},
	}
	if schema.Overview.Enabled {
		crumbs = append(crumbs, Breadcrumb{
			Label: schema.OverviewTitle(lang),
			URL:   schema.OverviewRoute(lang),
		})
	}
	crumbs = append(crumbs, Breadcrumb{Label: heading, Current: true})

	tmplName := "search/" + schema.Name + ".html"
	if _, ok := r.pages[tmplName]; !ok {
		if _, hasScoped := r.pages["search/scoped.html"]; hasScoped {
			tmplName = "search/scoped.html"
		} else {
			tmplName = "search/global.html"
		}
	}

	view := struct {
		Settings    content.SiteSettings
		Schema      *content.Schema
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
		Schema:      schema,
		CurrentLang: lang,
		Scope:       schema.Name,
		Heading:     heading,
		Placeholder: placeholder,
		ActionURL:   schema.SearchRoute(lang),
		Badge:       schema.SearchBadge(lang),
		Labels:      labels,
		SearchTabs:  r.buildSearchTabs(lang, schema.Name),
	}
	return r.renderWithLayout(tmplName, heading, view, settings, lang, schema.SearchTranslations(settings.Languages), crumbs, isDraft)
}

// ContentTypeCard represents a content type summary card on the CMS Studio landing page.
type ContentTypeCard struct {
	Name        string
	Label       string
	Description string
	Count       int
}

// AdminAccess controls which CMS Studio sections are visible to the signed-in user.
type AdminAccess struct {
	Media           bool
	Forms           bool
	Templates       bool
	Schemas         bool
	CSS             bool
	Publish         bool
	Settings        bool
	NoRolesAssigned bool
}

// DefaultAdminAccess grants access to all admin sections (used when OIDC is disabled).
func DefaultAdminAccess() AdminAccess {
	return AdminAccess{
		Media:     true,
		Forms:     true,
		Templates: true,
		Schemas:   true,
		CSS:       true,
		Publish:   true,
		Settings:  true,
	}
}

func resolveAdminAccess(access []AdminAccess) AdminAccess {
	if len(access) > 0 {
		return access[0]
	}
	return DefaultAdminAccess()
}

// AdminLayoutData holds parameters passed to templates_admin/layout.html.
type AdminLayoutData struct {
	PageTitle     string
	BodyHTML      template.HTML
	Settings      content.SiteSettings
	Schemas       []*content.Schema
	UserEmail     string
	AdminLang     string
	AdminLangs    []AdminLangOption
	AdminI18nJSON template.JS
	Access        AdminAccess
	Breadcrumbs   []Breadcrumb
	MainCSS       string
	AdminCSS      string
	AdminJS       string
	ImportMapHTML template.HTML
	PreloadJS     []string
}

func (r *Renderer) resolveAdminLang(settings content.SiteSettings, adminLang string) string {
	pref := strings.TrimSpace(adminLang)
	if pref == "" {
		if settings.DefaultLanguage != "" {
			pref = settings.DefaultLanguage
		} else {
			pref = "nl"
		}
	}
	return r.adminI18n.ResolveLang(pref)
}

func (r *Renderer) renderAdminPage(pageName, title string, data any, settings content.SiteSettings, schemas []*content.Schema, userEmail, adminLang string, access AdminAccess, breadcrumbs []Breadcrumb) ([]byte, error) {
	if r.adminLayout == nil {
		return nil, fmt.Errorf("renderer: admin layout not loaded from templates_admin/layout.html")
	}
	pageTmpl, ok := r.adminPages[pageName]
	if !ok {
		return nil, fmt.Errorf("renderer: unknown admin template %q in templates_admin/", pageName)
	}

	var bodyBuf bytes.Buffer
	if err := pageTmpl.Execute(&bodyBuf, data); err != nil {
		return nil, fmt.Errorf("renderer: execute admin page %s: %w", pageName, err)
	}

	resolvedLang := r.adminI18n.ResolveLang(adminLang)
	adminJS := r.assets.EntryJS("src/admin.ts", "/static/assets/admin.js")
	navSchemas := make([]*content.Schema, 0, len(schemas))
	for _, sc := range schemas {
		if sc != nil && !sc.IsSingleton() {
			navSchemas = append(navSchemas, sc)
		}
	}
	var out bytes.Buffer
	err := r.adminLayout.ExecuteTemplate(&out, "layout.html", AdminLayoutData{
		PageTitle:     title,
		BodyHTML:      template.HTML(bodyBuf.String()),
		Settings:      settings,
		Schemas:       navSchemas,
		UserEmail:     userEmail,
		AdminLang:     resolvedLang,
		AdminLangs:    r.adminI18n.Languages(),
		AdminI18nJSON: r.adminI18n.BundleJSON(resolvedLang),
		Access:        access,
		Breadcrumbs:   breadcrumbs,
		MainCSS:       "/styles/themes/light.css",
		AdminCSS:      r.assets.EntryCSS("src/admin.ts", "/static/assets/admin.css"),
		AdminJS:       adminJS,
		ImportMapHTML: r.assets.ImportMapTag("src/admin.ts"),
		PreloadJS:     r.assets.ModulePreloads([]string{adminJS}, "src/admin.ts"),
	})
	if err != nil {
		return nil, fmt.Errorf("renderer: execute admin layout for %s: %w", pageName, err)
	}
	return injectGeneratorMeta(out.Bytes()), nil
}

func countUniqueEntities(list []*content.Entity) int {
	seen := make(map[string]struct{}, len(list))
	for _, e := range list {
		key := e.BaseID
		if key == "" {
			key = e.ID
		}
		seen[key] = struct{}{}
	}
	return len(seen)
}

func (r *Renderer) buildContentTypeCards(site *content.SiteData, schemas []*content.Schema, adminLang string) []ContentTypeCard {
	cards := make([]ContentTypeCard, 0, len(schemas))
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		count := countUniqueEntities(site.EntityLists[sc.Name])

		schemaLabel := sc.LabelForLang(adminLang)
		desc := strings.TrimSpace(sc.DescriptionForLang(adminLang))
		if desc == "" {
			i18nKey := "content_types.desc_" + sc.Name
			if tr := r.T(adminLang, i18nKey); tr != i18nKey {
				desc = tr
			} else {
				desc = r.T(adminLang, "content_types.desc_default", "label", schemaLabel)
			}
		}

		cards = append(cards, ContentTypeCard{
			Name:        sc.Name,
			Label:       schemaLabel,
			Description: desc,
			Count:       count,
		})
	}
	return cards
}

// RenderAdminDashboard renders the CMS Studio landing page with a combined Content Types tile and review panel.
func (r *Renderer) RenderAdminDashboard(site *content.SiteData, schemas []*content.Schema, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	cards := r.buildContentTypeCards(site, schemas, lang)
	labels := make([]string, 0, len(cards))
	for _, c := range cards {
		labels = append(labels, c.Label)
	}

	data := struct {
		Settings         content.SiteSettings
		Schemas          []*content.Schema
		ContentCards     []ContentTypeCard
		ContentTypeCount int
		ContentTypeList  string
		UserEmail        string
		AdminLang        string
		Access           AdminAccess
	}{
		Settings:         site.Settings,
		Schemas:          schemas,
		ContentCards:     cards,
		ContentTypeCount: len(cards),
		ContentTypeList:  strings.Join(labels, ", "),
		UserEmail:        userEmail,
		AdminLang:        lang,
		Access:           acc,
	}

	return r.renderAdminPage("index.html", r.T(lang, "dashboard.title"), data, site.Settings, schemas, userEmail, lang, acc, nil)
}

// RenderAdminContentTypes renders the dedicated Content Types overview page listing all schemas and their item counts.
func (r *Renderer) RenderAdminContentTypes(site *content.SiteData, schemas []*content.Schema, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	cards := r.buildContentTypeCards(site, schemas, lang)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(lang, "content_types.title"), Current: true},
	}

	data := struct {
		Settings     content.SiteSettings
		Schemas      []*content.Schema
		ContentCards []ContentTypeCard
		UserEmail    string
		AdminLang    string
	}{
		Settings:     site.Settings,
		Schemas:      schemas,
		ContentCards: cards,
		UserEmail:    userEmail,
		AdminLang:    lang,
	}

	return r.renderAdminPage("content_types.html", r.T(lang, "content_types.title"), data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// AdminEntityRow represents an item in the admin entity list table.
type AdminEntityRow struct {
	ID           string
	BaseID       string
	Lang         string
	Title        string
	Route        string
	ExtraInfo    string
	Translations map[string]string
}

func dedupeAdminRowsByBaseID(rows []AdminEntityRow, defaultLang string) []AdminEntityRow {
	order := make([]string, 0, len(rows))
	byKey := make(map[string]AdminEntityRow, len(rows))
	for _, row := range rows {
		key := row.BaseID
		if key == "" {
			key = row.ID
		}
		existing, exists := byKey[key]
		if !exists {
			order = append(order, key)
			byKey[key] = row
			continue
		}
		if row.Lang == defaultLang && existing.Lang != defaultLang {
			byKey[key] = row
		}
	}
	out := make([]AdminEntityRow, 0, len(order))
	for _, key := range order {
		out = append(out, byKey[key])
	}
	return out
}

// AdminListOptions configures server-side filtering and pagination for RenderAdminEntityList.
type AdminListOptions struct {
	Query    string
	Page     int
	PageSize int
}

func (r *Renderer) formatEntityExtraInfo(schema *content.Schema, e *content.Entity) string {
	if schema == nil || e == nil {
		return ""
	}
	fields := schema.ListSummary
	if len(fields) == 0 {
		// Fall back to the first select/radio field that isn't lang
		for _, f := range schema.Fields {
			if (f.Type == "select" || f.Type == "radio") && f.Name != "lang" {
				fields = []string{f.Name}
				break
			}
		}
	}
	var parts []string
	for _, fname := range fields {
		val := e.Field(fname)
		if val == "" {
			continue
		}
		if f := schema.FieldByName(fname); f != nil && (f.Type == "select" || f.Type == "radio") {
			val = r.OptionLabel(schema.Name, fname, val, e.Lang)
		}
		parts = append(parts, val)
	}
	return strings.Join(parts, " · ")
}

// RenderAdminEntityList renders a filtered, paginated list of unique items for any content type.
func (r *Renderer) RenderAdminEntityList(site *content.SiteData, schema *content.Schema, schemas []*content.Schema, opts AdminListOptions, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	var rows []AdminEntityRow
	if schema.IsSingleton() {
		extraInfo := fmt.Sprintf("Layout: %s", site.Settings.EntityLayout)
		if len(site.Settings.HomeBlocks) > 0 {
			extraInfo = fmt.Sprintf("%d home blocks", len(site.Settings.HomeBlocks))
		}
		rows = append(rows, AdminEntityRow{
			ID:        schema.Name,
			BaseID:    schema.Name,
			Lang:      site.Settings.DefaultLanguage,
			Title:     site.Settings.SiteTitle,
			Route:     "/",
			ExtraInfo: extraInfo,
		})
	} else {
		for _, e := range site.EntityLists[schema.Name] {
			rows = append(rows, AdminEntityRow{
				ID:           e.ID,
				BaseID:       e.BaseID,
				Lang:         e.Lang,
				Title:        e.Title,
				Route:        e.Route,
				ExtraInfo:    r.formatEntityExtraInfo(schema, e),
				Translations: e.Translations,
			})
		}
		rows = dedupeAdminRowsByBaseID(rows, site.Settings.DefaultLanguage)
	}

	query := strings.TrimSpace(opts.Query)
	if query != "" {
		qLower := strings.ToLower(query)
		filtered := make([]AdminEntityRow, 0, len(rows))
		for _, row := range rows {
			if strings.Contains(strings.ToLower(row.Title), qLower) ||
				strings.Contains(strings.ToLower(row.BaseID), qLower) ||
				strings.Contains(strings.ToLower(row.ID), qLower) {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}

	pageSize := opts.PageSize
	if pageSize <= 0 {
		pageSize = 20
	}
	totalItems := len(rows)
	totalPages := 1
	if totalItems > 0 {
		totalPages = (totalItems + pageSize - 1) / pageSize
	}
	page := opts.Page
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}

	startIdx := (page - 1) * pageSize
	if startIdx > totalItems {
		startIdx = totalItems
	}
	endIdx := startIdx + pageSize
	if endIdx > totalItems {
		endIdx = totalItems
	}
	pagedRows := rows[startIdx:endIdx]

	startItem := 0
	if totalItems > 0 {
		startItem = startIdx + 1
	}
	pageNumbers := make([]int, 0, totalPages)
	for p := 1; p <= totalPages; p++ {
		pageNumbers = append(pageNumbers, p)
	}

	data := struct {
		Settings    content.SiteSettings
		Schema      *content.Schema
		Schemas     []*content.Schema
		Items       []AdminEntityRow
		Query       string
		Page        int
		PageSize    int
		TotalItems  int
		TotalPages  int
		StartItem   int
		EndItem     int
		HasPrev     bool
		HasNext     bool
		PrevPage    int
		NextPage    int
		PageNumbers []int
		UserEmail   string
		AdminLang   string
	}{
		Settings:    site.Settings,
		Schema:      schema,
		Schemas:     schemas,
		Items:       pagedRows,
		Query:       query,
		Page:        page,
		PageSize:    pageSize,
		TotalItems:  totalItems,
		TotalPages:  totalPages,
		StartItem:   startItem,
		EndItem:     endIdx,
		HasPrev:     page > 1,
		HasNext:     page < totalPages,
		PrevPage:    page - 1,
		NextPage:    page + 1,
		PageNumbers: pageNumbers,
		UserEmail:   userEmail,
		AdminLang:   lang,
	}

	schemaLabel := schema.LabelForLang(lang)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(lang, "nav.content_types"), URL: "/admin/content-types/"},
		{Label: schemaLabel, Current: true},
	}

	return r.renderAdminPage("list.html", r.T(lang, "list.title", "label", schemaLabel), data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// RenderAdminEntityEdit renders the dedicated edit or create page for a content type.
func (r *Renderer) RenderAdminEntityEdit(site *content.SiteData, schema *content.Schema, schemas []*content.Schema, slug, lang, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	uiLang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	if lang == "" {
		lang = site.Settings.DefaultLanguage
	}
	isNew := slug == "" || slug == "new"
	if isNew {
		slug = ""
	}
	if schema.IsSingleton() {
		isNew = false
		if slug == "" {
			slug = "site"
		}
	}

	schemaLabel := schema.LabelForLang(uiLang)
	title := r.T(uiLang, "edit.title_existing", "label", schemaLabel, "slug", slug)
	leafLabel := slug
	if isNew {
		title = r.T(uiLang, "edit.title_new", "label", schemaLabel)
		leafLabel = strings.TrimPrefix(r.T(uiLang, "common.new"), "+ ")
	}
	crumbs := []Breadcrumb{
		{Label: r.T(uiLang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(uiLang, "nav.content_types"), URL: "/admin/content-types/"},
		{Label: schemaLabel, URL: "/admin/entities/" + schema.Name + "/"},
		{Label: leafLabel, Current: true},
	}
	if schema.IsSingleton() {
		title = schemaLabel
		crumbs = []Breadcrumb{
			{Label: r.T(uiLang, "nav.dashboard"), URL: "/admin/", IsHome: true},
			{Label: schemaLabel, Current: true},
		}
	}

	data := struct {
		Settings  content.SiteSettings
		Schema    *content.Schema
		Schemas   []*content.Schema
		Slug      string
		Lang      string
		IsNew     bool
		UserEmail string
		AdminLang string
	}{
		Settings:  site.Settings,
		Schema:    schema,
		Schemas:   schemas,
		Slug:      slug,
		Lang:      lang,
		IsNew:     isNew,
		UserEmail: userEmail,
		AdminLang: uiLang,
	}

	return r.renderAdminPage("edit.html", title, data, site.Settings, schemas, userEmail, uiLang, acc, crumbs)
}

// RenderAdminMedia renders the dedicated Media Library admin page.
func (r *Renderer) RenderAdminMedia(site *content.SiteData, schemas []*content.Schema, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(lang, "media.title"), Current: true},
	}
	data := struct {
		Site      *content.SiteData
		Schemas   []*content.Schema
		UserEmail string
		AdminLang string
	}{
		Site:      site,
		Schemas:   schemas,
		UserEmail: userEmail,
		AdminLang: lang,
	}
	return r.renderAdminPage("media.html", r.T(lang, "media.title"), data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// RenderAdminForms renders the dedicated Form Builder & Live Results admin page.
func (r *Renderer) RenderAdminForms(site *content.SiteData, schemas []*content.Schema, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: r.T(lang, "forms.title"), Current: true},
	}
	data := struct {
		Site      *content.SiteData
		Schemas   []*content.Schema
		UserEmail string
		AdminLang string
	}{
		Site:      site,
		Schemas:   schemas,
		UserEmail: userEmail,
		AdminLang: lang,
	}
	return r.renderAdminPage("forms.html", r.T(lang, "forms.title"), data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// RenderAdminStudioSection renders a dedicated Templates, Schema's, or Site CSS admin page.
func (r *Renderer) RenderAdminStudioSection(site *content.SiteData, schemas []*content.Schema, section, heading, subtitle, userEmail, adminLang string, access ...AdminAccess) ([]byte, error) {
	lang := r.resolveAdminLang(site.Settings, adminLang)
	acc := resolveAdminAccess(access)
	crumbs := []Breadcrumb{
		{Label: r.T(lang, "nav.dashboard"), URL: "/admin/", IsHome: true},
		{Label: heading, Current: true},
	}
	data := struct {
		Site      *content.SiteData
		Schemas   []*content.Schema
		Section   string
		Heading   string
		Subtitle  string
		UserEmail string
		AdminLang string
	}{
		Site:      site,
		Schemas:   schemas,
		Section:   section,
		Heading:   heading,
		Subtitle:  subtitle,
		UserEmail: userEmail,
		AdminLang: lang,
	}
	return r.renderAdminPage("studio.html", heading, data, site.Settings, schemas, userEmail, lang, acc, crumbs)
}

// ComponentTemplateSources returns a copy of the raw component template HTML strings.
func (r *Renderer) ComponentTemplateSources() map[string]string {
	if r.componentTemplateSources == nil {
		return map[string]string{}
	}
	res := make(map[string]string, len(r.componentTemplateSources))
	for k, v := range r.componentTemplateSources {
		res[k] = v
	}
	return res
}

// RenderAdmin renders the CMS Studio workspace (legacy fallback).
func (r *Renderer) RenderAdmin(settings content.SiteSettings) ([]byte, error) {
	return r.renderWithLayout("admin.html", "CMS Studio", nil, settings, settings.DefaultLanguage, nil, nil, true)
}

// Ensure sort import is used if needed in future.
var _ = sort.Strings
