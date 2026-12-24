package renderer

import (
	"buddha-cms/internal/content"
	"bytes"
	"fmt"
	"sort"
	"strings"
)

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

func (r *Renderer) buildSearchTabs(settings content.SiteSettings, lang, activeScope string) []NavLink {
	labels := r.labelsForLang(settings, lang)
	tabs := []NavLink{
		{Label: labels.AllResults, URL: r.searchRoute(settings, lang), Active: activeScope == "" || activeScope == "global"},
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
