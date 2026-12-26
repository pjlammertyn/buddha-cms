package renderer

import (
	"buddha-cms/internal/content"
	"buddha-cms/internal/forms"
	"bytes"
	"fmt"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	meta "github.com/yuin/goldmark-meta"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"html/template"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
)

var (
	generatorMetaRE      = regexp.MustCompile(`(?i)<meta\b[^>]*\bname\s*=\s*["']?generator["']?[^>]*>`)
	headCloseRE          = regexp.MustCompile(`(?i)</head>`)
	litCustomElementRE   = regexp.MustCompile(`(?:@customElement\(\s*['"]([a-z][a-z0-9-]*)['"]\s*\)|customElements\.define\(\s*['"]([a-z][a-z0-9-]*)['"])`)
	litDecoratorPropRE   = regexp.MustCompile(`@property\(\s*(\{[\s\S]*?\})?\s*\)\s*(?:declare\s+|public\s+|readonly\s+|accessor\s+)*([a-zA-Z_][a-zA-Z0-9_]*)`)
	litExplicitAttrOptRE = regexp.MustCompile(`\battribute\s*:\s*['"]([a-z][a-z0-9-]*)['"]`)
	litAttrFalseOptRE    = regexp.MustCompile(`\battribute\s*:\s*false\b`)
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
	adminOrigin              string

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

// SetAdminOrigin configures the Admin portal origin (e.g. "https://admin-draft.example.com")
// used for cross-origin Visual Edit links in dual-origin Draft preview mode.
func (r *Renderer) SetAdminOrigin(raw string) {
	if r == nil {
		return
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		r.adminOrigin = ""
		return
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" || parsed.User != nil {
		return
	}
	r.adminOrigin = scheme + "://" + parsed.Host
}

func (r *Renderer) adminURL(relPath string) string {
	if r != nil && r.adminOrigin != "" && strings.HasPrefix(relPath, "/") && !strings.HasPrefix(relPath, "//") {
		return r.adminOrigin + relPath
	}
	return relPath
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

// SearchRoute returns the generic localized global search route for lang.
// Site-specific overrides belong in SiteSettings.SearchRoutes or locale JSON key "site.search_route".
func SearchRoute(lang string) string {
	code := normalizeLangCode(lang)
	if code == "" {
		return "/search/"
	}
	return content.NormalizeRoute("/" + code + "/search/")
}

// SearchRouteForSettings returns the configured search route for lang from settings.SearchRoutes,
// falling back to SearchRoute(lang).
func SearchRouteForSettings(settings content.SiteSettings, lang string) string {
	code := normalizeLangCode(lang)
	if code == "" {
		code = normalizeLangCode(settings.DefaultLanguage)
	}
	if r := strings.TrimSpace(settings.SearchRoutes[code]); r != "" {
		return content.NormalizeRoute(r)
	}
	return SearchRoute(code)
}

// SearchTranslations returns the language translation map for the global search page
// over the provided language codes (defaulting to "en" if none are provided).
func SearchTranslations(langs ...string) map[string]string {
	if len(langs) == 0 {
		return map[string]string{"en": SearchRoute("en")}
	}
	out := make(map[string]string, len(langs))
	for _, lang := range langs {
		code := normalizeLangCode(lang)
		if code == "" {
			continue
		}
		out[code] = SearchRoute(code)
	}
	return out
}

// SearchTranslationsForSettings returns the global search route map across settings.Languages.
func SearchTranslationsForSettings(settings content.SiteSettings) map[string]string {
	langs := settings.Languages
	if len(langs) == 0 {
		if code := normalizeLangCode(settings.DefaultLanguage); code != "" {
			langs = []string{code}
		} else {
			langs = []string{"en"}
		}
	}
	out := make(map[string]string, len(langs))
	for _, lang := range langs {
		code := normalizeLangCode(lang)
		if code == "" {
			continue
		}
		out[code] = SearchRouteForSettings(settings, code)
	}
	return out
}

func defaultUILabels() UILabels {
	return UILabels{
		Overview:          "Overview",
		Contact:           "Contact",
		ContactAnchor:     "contact",
		Status:            "Status",
		EventDate:         "Event date",
		SpecialistsIn:     "Specialists in",
		Search:            "Search",
		SearchPlaceholder: "Search all content...",
		SearchURL:         "/search/",
		AllResults:        "All results",
		ViewDetails:       "View details",
		SearchFilter:      "Search filter",
		Filter:            "Filter",
		ClearFilters:      "Clear filters",
		Pagination:        "Pagination",
	}
}

func (r *Renderer) searchRoute(settings content.SiteSettings, lang string) string {
	code := normalizeLangCode(lang)
	if code == "" {
		code = normalizeLangCode(settings.DefaultLanguage)
	}
	if sr := strings.TrimSpace(settings.SearchRoutes[code]); sr != "" {
		return content.NormalizeRoute(sr)
	}
	if r != nil && r.adminI18n != nil {
		if lr, ok := r.adminI18n.LookupExact(code, "site.search_route"); ok {
			return content.NormalizeRoute(lr)
		}
	}
	return SearchRoute(code)
}

func (r *Renderer) searchTranslations(settings content.SiteSettings) map[string]string {
	langs := settings.Languages
	if len(langs) == 0 {
		if code := normalizeLangCode(settings.DefaultLanguage); code != "" {
			langs = []string{code}
		} else {
			langs = []string{"en"}
		}
	}
	out := make(map[string]string, len(langs))
	for _, lang := range langs {
		code := normalizeLangCode(lang)
		if code == "" {
			continue
		}
		out[code] = r.searchRoute(settings, code)
	}
	return out
}

func (r *Renderer) labelsForLang(settings content.SiteSettings, lang string) UILabels {
	l := defaultUILabels()
	if r != nil && r.adminI18n != nil {
		pick := func(key, fallback string) string {
			if v, ok := r.adminI18n.Lookup(lang, key); ok {
				return v
			}
			return fallback
		}
		l.Overview = pick("site.overview", l.Overview)
		l.Contact = pick("site.contact", l.Contact)
		l.ContactAnchor = pick("site.contact_anchor", l.ContactAnchor)
		l.Status = pick("site.status", l.Status)
		l.EventDate = pick("site.event_date", l.EventDate)
		l.SpecialistsIn = pick("site.specialists_in", l.SpecialistsIn)
		l.Search = pick("site.search", l.Search)
		l.SearchPlaceholder = pick("site.search_placeholder", l.SearchPlaceholder)
		l.AllResults = pick("site.all_results", l.AllResults)
		l.ViewDetails = pick("site.view_details", l.ViewDetails)
		l.SearchFilter = pick("site.search_filter", l.SearchFilter)
		l.Filter = pick("site.filter", l.Filter)
		l.ClearFilters = pick("site.clear_filters", l.ClearFilters)
		l.Pagination = pick("site.pagination", l.Pagination)
	}
	l.SearchURL = r.searchRoute(settings, lang)
	return l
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
				"data-cms-edit":         r.adminURL("/admin/entities/settings/edit/site?tab=content"),
				"data-cms-template-url": r.adminURL(templateEditURL("blocks/" + blk.Type + ".html")),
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

	// Load admin UI & site translations from templates_admin/locales/*.json,
	// then merge optional site-level overrides/languages from <site>/locales/*.json.
	if adminI18n, err := LoadAdminI18n(filepath.Join(adminDir, "locales")); err == nil {
		r.adminI18n = adminI18n
	} else {
		r.adminI18n = &AdminI18n{bundles: make(map[string]map[string]string)}
	}
	_ = r.adminI18n.MergeDir(filepath.Join(siteRoot, "locales"))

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
