package renderer

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"sort"
	"strings"
	"time"

	"buddha-cms/internal/content"
)

// SitemapEntry represents a single <url> entry in sitemap.xml with optional hreflang alternates.
type SitemapEntry struct {
	Route        string
	LastMod      string
	Translations map[string]string
}

type xmlSitemapURLSet struct {
	XMLName xml.Name        `xml:"urlset"`
	Xmlns   string          `xml:"xmlns,attr"`
	XhtmlNS string          `xml:"xmlns:xhtml,attr,omitempty"`
	URLs    []xmlSitemapURL `xml:"url"`
}

type xmlSitemapURL struct {
	Loc        string              `xml:"loc"`
	LastMod    string              `xml:"lastmod,omitempty"`
	Alternates []xmlSitemapAltLink `xml:"xhtml:link,omitempty"`
}

type xmlSitemapAltLink struct {
	Rel      string `xml:"rel,attr"`
	Hreflang string `xml:"hreflang,attr"`
	Href     string `xml:"href,attr"`
}

type parsedSitemap struct {
	URLs []struct {
		Loc     string `xml:"loc"`
		LastMod string `xml:"lastmod"`
	} `xml:"url"`
}

// ParseSitemapLastMods extracts existing loc -> lastmod mappings from a previously generated sitemap.xml
// so incremental builds can preserve historical <lastmod> values for unchanged routes.
func ParseSitemapLastMods(raw []byte) map[string]string {
	out := make(map[string]string)
	if len(raw) == 0 {
		return out
	}
	var parsed parsedSitemap
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		return out
	}
	for _, u := range parsed.URLs {
		loc := strings.TrimSpace(u.Loc)
		lm := strings.TrimSpace(u.LastMod)
		if loc != "" && lm != "" {
			out[loc] = lm
		}
	}
	return out
}

// BuildRobotsTxt generates robots.txt pointing to <baseURL>/sitemap.xml.
// When isDraft is true, crawlers are disallowed on Draft preview while still exposing the sitemap URL.
func BuildRobotsTxt(baseURL string, isDraft bool) []byte {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "https://example.com"
	}
	var buf bytes.Buffer
	buf.WriteString("User-agent: *\n")
	if isDraft {
		buf.WriteString("Disallow: /\n")
	} else {
		buf.WriteString("Allow: /\n")
		buf.WriteString("Disallow: /admin/\n")
		buf.WriteString("Disallow: /api/\n")
	}
	buf.WriteString("\nSitemap: ")
	buf.WriteString(base)
	buf.WriteString("/sitemap.xml\n")
	return buf.Bytes()
}

// BuildWebManifest generates a dynamic /manifest.webmanifest JSON payload from SiteSettings.
func BuildWebManifest(settings content.SiteSettings) []byte {
	name := strings.TrimSpace(settings.SiteTitle)
	if name == "" {
		name = "Buddha CMS"
	}
	themeColor := strings.TrimSpace(settings.AccentColor)
	if themeColor == "" {
		themeColor = "#0f766e"
	}
	bgColor := "#ffffff"
	if strings.EqualFold(strings.TrimSpace(settings.Theme), "dark") {
		bgColor = "#0f172a"
	}

	type manifestIcon struct {
		Src   string `json:"src"`
		Sizes string `json:"sizes"`
		Type  string `json:"type"`
	}
	var icons []manifestIcon
	if iconSrc := strings.TrimSpace(settings.SEOOGImage); iconSrc != "" {
		lower := strings.ToLower(iconSrc)
		mimeType := "image/png"
		sizes := "512x512"
		switch {
		case strings.HasSuffix(lower, ".svg"):
			mimeType = "image/svg+xml"
			sizes = "any"
		case strings.HasSuffix(lower, ".webp"):
			mimeType = "image/webp"
		case strings.HasSuffix(lower, ".jpg"), strings.HasSuffix(lower, ".jpeg"):
			mimeType = "image/jpeg"
		}
		icons = append(icons, manifestIcon{
			Src:   iconSrc,
			Sizes: sizes,
			Type:  mimeType,
		})
	}
	icons = append(icons, manifestIcon{
		Src:   "/static/favicon.ico",
		Sizes: "48x48",
		Type:  "image/x-icon",
	})

	manifest := struct {
		Name            string         `json:"name"`
		ShortName       string         `json:"short_name"`
		Description     string         `json:"description,omitempty"`
		StartURL        string         `json:"start_url"`
		Display         string         `json:"display"`
		BackgroundColor string         `json:"background_color"`
		ThemeColor      string         `json:"theme_color"`
		Icons           []manifestIcon `json:"icons"`
	}{
		Name:            name,
		ShortName:       name,
		Description:     strings.TrimSpace(settings.SEOMetaDescription),
		StartURL:        "/",
		Display:         "standalone",
		BackgroundColor: bgColor,
		ThemeColor:      themeColor,
		Icons:           icons,
	}

	out, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return []byte("{}\n")
	}
	return append(out, '\n')
}

// BuildSitemapXML generates sitemap.xml dynamically for all public routes declared by schemas and site entities.
// For unchanged routes (where dirtyRoutes[route] is false and existingLastMods[loc] exists),
// the previous <lastmod> timestamp is preserved; dirty or new routes receive `now`.
func BuildSitemapXML(
	site *content.SiteData,
	schemas []*content.Schema,
	baseURL string,
	dirtyRoutes map[string]bool,
	fullRebuild bool,
	existingLastMods map[string]string,
	now time.Time,
) ([]byte, error) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(site.Settings.SiteURL), "/")
	}
	if base == "" {
		base = "https://example.com"
	}
	nowStr := now.UTC().Format(time.RFC3339)

	byRoute := make(map[string]SitemapEntry)
	addEntry := func(route string, translations map[string]string) {
		norm := content.NormalizeRoute(route)
		if _, exists := byRoute[norm]; exists {
			return
		}
		loc := base + norm
		lastMod := nowStr
		if !fullRebuild && !dirtyRoutes[norm] {
			if prev, ok := existingLastMods[loc]; ok && prev != "" {
				lastMod = prev
			}
		}
		byRoute[norm] = SitemapEntry{
			Route:        norm,
			LastMod:      lastMod,
			Translations: translations,
		}
	}

	languages := site.Settings.Languages
	if len(languages) == 0 {
		languages = []string{site.Settings.DefaultLanguage}
	}

	// Home pages (default root + per-language roots)
	homeTrans := make(map[string]string, len(languages))
	for _, lang := range languages {
		if lang == site.Settings.DefaultLanguage {
			homeTrans[lang] = "/"
		} else {
			homeTrans[lang] = "/" + lang + "/"
		}
	}
	addEntry("/", homeTrans)
	for _, lang := range languages {
		addEntry("/"+lang+"/", homeTrans)
	}

	// Schema-driven overview pages, entity detail pages, and scoped search pages
	activeSchemas := schemas
	if len(activeSchemas) == 0 {
		activeSchemas = site.Schemas
	}
	for _, sc := range activeSchemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		if sc.Overview.Enabled {
			ovTrans := sc.OverviewTranslations(languages)
			for _, lang := range languages {
				addEntry(sc.OverviewRoute(lang), ovTrans)
			}
		}
		for _, entity := range site.EntityLists[sc.Name] {
			if entity.SEO().NoIndex {
				continue
			}
			addEntry(entity.Route, entity.Translations)
		}
	}

	routes := make([]string, 0, len(byRoute))
	for r := range byRoute {
		routes = append(routes, r)
	}
	sort.Strings(routes)

	urlSet := xmlSitemapURLSet{
		Xmlns:   "http://www.sitemaps.org/schemas/sitemap/0.9",
		XhtmlNS: "http://www.w3.org/1999/xhtml",
		URLs:    make([]xmlSitemapURL, 0, len(routes)),
	}

	for _, r := range routes {
		entry := byRoute[r]
		u := xmlSitemapURL{
			Loc:     base + entry.Route,
			LastMod: entry.LastMod,
		}
		if len(entry.Translations) > 1 {
			langs := make([]string, 0, len(entry.Translations))
			for l := range entry.Translations {
				langs = append(langs, l)
			}
			sort.Strings(langs)
			for _, l := range langs {
				href := content.NormalizeRoute(entry.Translations[l])
				u.Alternates = append(u.Alternates, xmlSitemapAltLink{
					Rel:      "alternate",
					Hreflang: l,
					Href:     base + href,
				})
			}
		}
		urlSet.URLs = append(urlSet.URLs, u)
	}

	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(&buf)
	enc.Indent("", "  ")
	if err := enc.Encode(urlSet); err != nil {
		return nil, fmt.Errorf("renderer: encode sitemap.xml: %w", err)
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}
