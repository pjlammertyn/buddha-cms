package renderer

import (
	"buddha-cms/internal/content"
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"sort"
	"strings"
)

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

// renderOptions controls Draft visual-edit injection and CSP handling for public page renders.
type renderOptions struct {
	isDraft         bool
	cspNonce        string
	skipVisualEdit  bool
	skipMetaCSPHash bool
}

// PreviewRenderResult holds rendered HTML plus the exact engine-generated inline scripts and
// external script URLs allowed when stamping a per-request CSP nonce.
type PreviewRenderResult struct {
	HTML                 []byte
	AllowedInlineScripts []string
	AllowedExternalSrcs  []string
}

func (r *Renderer) renderWithLayout(pageName, pageTitle string, data any, settings content.SiteSettings, currentLang string, translations map[string]string, breadcrumbs []Breadcrumb, isDraft bool, seoEntity ...*content.Entity) ([]byte, error) {
	res, err := r.renderWithLayoutOpts(pageName, pageTitle, data, settings, currentLang, translations, breadcrumbs, renderOptions{
		isDraft:         isDraft,
		skipMetaCSPHash: isDraft,
	}, seoEntity...)
	if err != nil {
		return nil, err
	}
	return res.HTML, nil
}

func (r *Renderer) renderWithLayoutOpts(pageName, pageTitle string, data any, settings content.SiteSettings, currentLang string, translations map[string]string, breadcrumbs []Breadcrumb, opts renderOptions, seoEntity ...*content.Entity) (*PreviewRenderResult, error) {
	isDraft := opts.isDraft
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
	var importMapJSON string
	if mainJS != "" || len(extraJS) > 0 {
		roots := []string{"src/main.ts", "cms-search", "cms-font-size-toggle", "cms-share-bar", "cms-lightbox", "site-chatbot"}
		if pageName == "admin.html" {
			roots = append(roots, "src/admin.ts")
		}
		importMapJSON = r.assets.ImportMapJSON(roots...)
		importMapHTML = r.assets.ImportMapTag(roots...)
	} else if lazySearchScript != "" {
		roots := []string{"cms-search", "cms-font-size-toggle", "cms-share-bar", "cms-lightbox", "site-chatbot"}
		importMapJSON = r.assets.ImportMapJSON(roots...)
		importMapHTML = r.assets.ImportMapTag(roots...)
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
	if isDraft && !opts.skipVisualEdit && pageName != "admin.html" && targetEntity != nil {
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
				"data-cms-edit":         r.adminURL(editBase + sep + "tab=content"),
				"data-cms-meta-url":     r.adminURL(editBase + sep + "tab=metadata"),
				"data-cms-seo-url":      r.adminURL(editBase + sep + "tab=seo"),
				"data-cms-template-url": r.adminURL(templateEditURL(pageName)),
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
		Labels:              r.labelsForLang(settings, currentLang),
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

	var allowedInline []string
	for _, s := range []string{string(ld.LangScript), string(ld.LazySearchScript), importMapJSON} {
		if strings.TrimSpace(s) != "" {
			allowedInline = append(allowedInline, s)
		}
	}
	var allowedExternal []string
	if strings.TrimSpace(mainJS) != "" {
		allowedExternal = append(allowedExternal, mainJS)
	}
	for _, s := range extraJS {
		if strings.TrimSpace(s) != "" {
			allowedExternal = append(allowedExternal, s)
		}
	}

	if opts.isDraft || opts.skipMetaCSPHash {
		if opts.cspNonce != "" && pageName != "admin.html" {
			res = StampDraftTrustedScriptNonces(res, opts.cspNonce, allowedInline, allowedExternal)
		}
		if opts.isDraft && !opts.skipVisualEdit && pageName != "admin.html" {
			snippet := visualEditOverlaySnippet(r.adminI18n, currentLang, r.adminOrigin, opts.cspNonce)
			if idx := bytes.LastIndex(res, []byte("</body>")); idx >= 0 {
				var withOverlay bytes.Buffer
				withOverlay.Grow(len(res) + len(snippet))
				withOverlay.Write(res[:idx])
				withOverlay.WriteString(snippet)
				withOverlay.Write(res[idx:])
				res = withOverlay.Bytes()
			}
		}
	} else if pageName != "admin.html" {
		res = InjectStrictScriptCSPMeta(res)
	}
	return &PreviewRenderResult{
		HTML:                 res,
		AllowedInlineScripts: allowedInline,
		AllowedExternalSrcs:  allowedExternal,
	}, nil
}

// RenderEntity renders any schema-driven entity detail page using schema.DetailTemplate().
func (r *Renderer) RenderEntity(site *content.SiteData, entity *content.Entity, schema *content.Schema, isDraft bool) ([]byte, error) {
	res, err := r.renderEntityWithOpts(site, entity, schema, renderOptions{
		isDraft:         isDraft,
		skipMetaCSPHash: isDraft,
	})
	if err != nil {
		return nil, err
	}
	return res.HTML, nil
}

// RenderDraftEntity renders an entity detail page for Draft preview with strict per-request nonce CSP.
func (r *Renderer) RenderDraftEntity(site *content.SiteData, entity *content.Entity, schema *content.Schema, cspNonce string) ([]byte, error) {
	res, err := r.renderEntityWithOpts(site, entity, schema, renderOptions{
		isDraft:         true,
		cspNonce:        cspNonce,
		skipMetaCSPHash: true,
	})
	if err != nil {
		return nil, err
	}
	return res.HTML, nil
}

// RenderPreviewEntity renders an entity detail page for the admin inline preview snapshot
// (no visual-edit overlay, no SHA-256 CSP meta), returning the trusted script lists for nonce stamping.
func (r *Renderer) RenderPreviewEntity(site *content.SiteData, entity *content.Entity, schema *content.Schema) (*PreviewRenderResult, error) {
	return r.renderEntityWithOpts(site, entity, schema, renderOptions{
		isDraft:         false,
		skipVisualEdit:  true,
		skipMetaCSPHash: true,
	})
}

func (r *Renderer) renderEntityWithOpts(site *content.SiteData, entity *content.Entity, schema *content.Schema, opts renderOptions) (*PreviewRenderResult, error) {
	isDraft := opts.isDraft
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
	if isDraft && !opts.skipVisualEdit {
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
	renderEntity := *entity
	renderEntity.ContentHTML = htmlContent

	settings := content.DefaultSettings()
	if site != nil {
		settings = site.Settings
	}
	labels := r.labelsForLang(settings, renderEntity.Lang)
	crumbs := buildEntityBreadcrumbs(site, &renderEntity, schema, settings, labels)
	pageTitle := renderEntity.Title
	if isHomeRoute(&renderEntity) {
		pageTitle = ""
	}

	return r.renderWithLayoutOpts(tmplName, pageTitle, struct {
		Current  *content.Entity
		Schema   *content.Schema
		Settings content.SiteSettings
		Labels   UILabels
		IsDraft  bool
	}{
		Current:  &renderEntity,
		Schema:   schema,
		Settings: settings,
		Labels:   labels,
		IsDraft:  isDraft,
	}, settings, renderEntity.Lang, renderEntity.Translations, crumbs, opts, &renderEntity)
}

// RenderOverview renders the localized overview page for any schema with overview.enabled: true.
func (r *Renderer) RenderOverview(site *content.SiteData, schema *content.Schema, lang string, isDraft bool) ([]byte, error) {
	return r.renderOverviewWithOpts(site, schema, lang, renderOptions{
		isDraft:         isDraft,
		skipMetaCSPHash: isDraft,
	})
}

// RenderDraftOverview renders a localized overview page for Draft preview with strict per-request nonce CSP.
func (r *Renderer) RenderDraftOverview(site *content.SiteData, schema *content.Schema, lang, cspNonce string) ([]byte, error) {
	return r.renderOverviewWithOpts(site, schema, lang, renderOptions{
		isDraft:         true,
		cspNonce:        cspNonce,
		skipMetaCSPHash: true,
	})
}

func (r *Renderer) renderOverviewWithOpts(site *content.SiteData, schema *content.Schema, lang string, opts renderOptions) ([]byte, error) {
	isDraft := opts.isDraft
	if schema == nil {
		return nil, fmt.Errorf("renderer: nil schema for overview")
	}
	if lang == "" {
		lang = site.Settings.DefaultLanguage
	}
	labels := r.labelsForLang(site.Settings, lang)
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
	res, err := r.renderWithLayoutOpts(
		schema.OverviewTemplate(),
		title,
		view,
		site.Settings,
		lang,
		schema.OverviewTranslations(site.Settings.Languages),
		crumbs,
		opts,
	)
	if err != nil {
		return nil, err
	}
	return res.HTML, nil
}

// RenderIndex renders the home directory page for the default language.
func (r *Renderer) RenderIndex(site *content.SiteData, isDraft bool) ([]byte, error) {
	return r.RenderIndexForLang(site, site.Settings.DefaultLanguage, isDraft)
}

// RenderDraftIndex renders the default-language home page for Draft preview with strict per-request nonce CSP.
func (r *Renderer) RenderDraftIndex(site *content.SiteData, cspNonce string) ([]byte, error) {
	return r.RenderDraftIndexForLang(site, site.Settings.DefaultLanguage, cspNonce)
}

// RenderIndexForLang renders the home page from a matching Page entity (e.g. home-nl.md at "/")
// when present, falling back to legacy index.html + SiteSettings.HomeBlocks.
func (r *Renderer) RenderIndexForLang(site *content.SiteData, lang string, isDraft bool) ([]byte, error) {
	return r.renderIndexForLangWithOpts(site, lang, renderOptions{
		isDraft:         isDraft,
		skipMetaCSPHash: isDraft,
	})
}

// RenderDraftIndexForLang renders the localized home page for Draft preview with strict per-request nonce CSP.
func (r *Renderer) RenderDraftIndexForLang(site *content.SiteData, lang, cspNonce string) ([]byte, error) {
	return r.renderIndexForLangWithOpts(site, lang, renderOptions{
		isDraft:         true,
		cspNonce:        cspNonce,
		skipMetaCSPHash: true,
	})
}

func (r *Renderer) renderIndexForLangWithOpts(site *content.SiteData, lang string, opts renderOptions) ([]byte, error) {
	isDraft := opts.isDraft
	if lang == "" {
		lang = site.Settings.DefaultLanguage
	}
	if homePage := findHomePageEntity(site, lang); homePage != nil {
		res, err := r.renderEntityWithOpts(site, homePage, site.SchemasByName[homePage.Type], opts)
		if err != nil {
			return nil, err
		}
		return res.HTML, nil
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
		Labels:   r.labelsForLang(site.Settings, lang),
		IsDraft:  isDraft,
	}

	res, err := r.renderWithLayoutOpts("index.html", "", view, site.Settings, lang, nil, nil, opts)
	if err != nil {
		return nil, err
	}
	return res.HTML, nil
}

// RenderSearch renders the global search page for lang using templates/search/global.html.
func (r *Renderer) RenderSearch(settings content.SiteSettings, lang string, isDraft bool) ([]byte, error) {
	if lang == "" {
		lang = settings.DefaultLanguage
	}
	labels := r.labelsForLang(settings, lang)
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
		SearchTabs:  r.buildSearchTabs(settings, lang, "global"),
	}
	tmplName := "search/global.html"
	if _, ok := r.pages[tmplName]; !ok {
		tmplName = "search.html"
	}
	return r.renderWithLayout(tmplName, labels.Search, view, settings, lang, r.searchTranslations(settings), crumbs, isDraft)
}

// RenderScopedSearch renders a scoped search page for any schema with search.scoped_index: true.
func (r *Renderer) RenderScopedSearch(settings content.SiteSettings, schema *content.Schema, lang string, isDraft bool) ([]byte, error) {
	if schema == nil {
		return nil, fmt.Errorf("renderer: nil schema for scoped search")
	}
	if lang == "" {
		lang = settings.DefaultLanguage
	}
	labels := r.labelsForLang(settings, lang)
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
		SearchTabs:  r.buildSearchTabs(settings, lang, schema.Name),
	}
	return r.renderWithLayout(tmplName, heading, view, settings, lang, schema.SearchTranslations(settings.Languages), crumbs, isDraft)
}
