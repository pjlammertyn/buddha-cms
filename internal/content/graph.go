package content

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ImageAsset stores metadata for a responsive WebP image set.
type ImageAsset struct {
	Base   string `yaml:"base" json:"base"`
	Widths []int  `yaml:"widths" json:"widths"`
	Alt    string `yaml:"alt" json:"alt"`
}

// SrcSet returns a responsive srcset attribute value across all generated WebP widths.
func (img *ImageAsset) SrcSet() string {
	if img == nil || img.Base == "" || len(img.Widths) == 0 {
		return ""
	}
	base := strings.TrimRight(img.Base, "/")
	parts := make([]string, 0, len(img.Widths))
	for _, w := range img.Widths {
		parts = append(parts, fmt.Sprintf("%s/%dw.webp %dw", base, w, w))
	}
	return strings.Join(parts, ", ")
}

// DefaultSrc returns a fallback image URL for the src attribute.
func (img *ImageAsset) DefaultSrc() string {
	if img == nil || img.Base == "" || len(img.Widths) == 0 {
		return ""
	}
	base := strings.TrimRight(img.Base, "/")
	for _, w := range img.Widths {
		if w == 800 {
			return fmt.Sprintf("%s/800w.webp", base)
		}
	}
	return fmt.Sprintf("%s/%dw.webp", base, img.Widths[len(img.Widths)-1])
}

// Entity represents any schema-driven Markdown content item (doctor, specialism, page, news, or any custom type).
type Entity struct {
	Type         string
	ID           string
	BaseID       string
	Lang         string
	SourcePath   string
	Route        string
	Translations map[string]string
	Title        string
	Fields       map[string]any
	Images       map[string]*ImageAsset
	RelationIDs  map[string][]string
	Relations    map[string][]*Entity
	Backlinks    map[string][]*Entity
	Markdown     string
	ContentHTML  template.HTML
}

// Field returns the string value of a frontmatter field (or empty string if absent).
func (e *Entity) Field(name string) string {
	if e == nil || e.Fields == nil {
		return ""
	}
	raw, ok := e.Fields[name]
	if !ok || raw == nil {
		return ""
	}
	switch v := raw.(type) {
	case string:
		return strings.TrimSpace(v)
	case fmt.Stringer:
		return strings.TrimSpace(v.String())
	default:
		return strings.TrimSpace(fmt.Sprintf("%v", v))
	}
}

// Image returns the parsed ImageAsset for an image field (or nil if absent/empty).
func (e *Entity) Image(name string) *ImageAsset {
	if e == nil || e.Images == nil {
		return nil
	}
	return e.Images[name]
}

// Related returns forward relations or reverse backlinks by field name, schema name, or folder base name.
func (e *Entity) Related(name string) []*Entity {
	if e == nil {
		return nil
	}
	if rel, ok := e.Relations[name]; ok && len(rel) > 0 {
		return rel
	}
	if back, ok := e.Backlinks[name]; ok && len(back) > 0 {
		return back
	}
	return nil
}

// LinkedEntities returns a deduplicated slice of all entities linked to or from e.
func (e *Entity) LinkedEntities() []*Entity {
	if e == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []*Entity
	add := func(list []*Entity) {
		for _, target := range list {
			if target == nil {
				continue
			}
			key := target.Type + ":" + target.ID
			if !seen[key] {
				seen[key] = true
				out = append(out, target)
			}
		}
	}
	for _, list := range e.Relations {
		add(list)
	}
	for _, list := range e.Backlinks {
		add(list)
	}
	return out
}

// ContentBlock represents a pre-built, reorderable page section authored without HTML.
type ContentBlock struct {
	Type       string        `yaml:"type" json:"type"`
	Heading    string        `yaml:"heading,omitempty" json:"heading,omitempty"`
	Subheading string        `yaml:"subheading,omitempty" json:"subheading,omitempty"`
	Body       string        `yaml:"body,omitempty" json:"body,omitempty"`
	BodyHTML   template.HTML `yaml:"-" json:"-"`
}

// SEOData holds per-entity SEO metadata parsed from the frontmatter `seo` component block.
type SEOData struct {
	MetaTitle       string
	MetaDescription string
	Keywords        string
	NoIndex         bool
	NoFollow        bool
	CanonicalURL    string
	ShortURLs       []string
	OGImage         string
}

// SEO extracts the structured SEO metadata block from e.Fields["seo"] (supporting both snake_case and Strapi camelCase keys).
func (e *Entity) SEO() SEOData {
	var out SEOData
	if e == nil || e.Fields == nil {
		return out
	}
	raw, ok := e.Fields["seo"]
	if !ok || raw == nil {
		return out
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return out
	}
	strVal := func(keys ...string) string {
		for _, k := range keys {
			if v, exists := m[k]; exists && v != nil {
				if s := strings.TrimSpace(fmt.Sprintf("%v", v)); s != "" {
					return s
				}
			}
		}
		return ""
	}
	boolVal := func(keys ...string) bool {
		for _, k := range keys {
			if v, exists := m[k]; exists && v != nil {
				switch b := v.(type) {
				case bool:
					return b
				case string:
					return strings.EqualFold(strings.TrimSpace(b), "true")
				}
			}
		}
		return false
	}

	out.MetaTitle = strVal("meta_title", "metaTitle")
	out.MetaDescription = strVal("meta_description", "metaDescription")
	out.Keywords = strVal("keywords")
	out.NoIndex = boolVal("noindex", "hideFromSearchEngineNoindex")
	out.NoFollow = boolVal("nofollow", "excludeFromSearchRankingNofollow")
	out.CanonicalURL = strVal("canonical_url", "url")
	out.OGImage = strVal("og_image", "ogImage")

	for _, k := range []string{"short_urls", "shortUrls"} {
		if v, exists := m[k]; exists && v != nil {
			switch s := v.(type) {
			case string:
				for _, part := range strings.Split(s, ",") {
					if p := strings.TrimSpace(part); p != "" {
						out.ShortURLs = append(out.ShortURLs, p)
					}
				}
			case []any:
				for _, item := range s {
					if p := strings.TrimSpace(fmt.Sprintf("%v", item)); p != "" {
						out.ShortURLs = append(out.ShortURLs, p)
					}
				}
			}
			break
		}
	}
	return out
}

// SiteSettings holds theme tokens, layout presets, languages, SEO defaults, and composable home blocks from content/settings.yaml.
type SiteSettings struct {
	SiteTitle          string         `yaml:"site_title" json:"site_title"`
	SiteURL            string         `yaml:"site_url,omitempty" json:"site_url,omitempty"`
	SEOMetaTitle       string         `yaml:"seo_meta_title,omitempty" json:"seo_meta_title,omitempty"`
	SEOMetaDescription string         `yaml:"seo_meta_description,omitempty" json:"seo_meta_description,omitempty"`
	SEOKeywords        string         `yaml:"seo_keywords,omitempty" json:"seo_keywords,omitempty"`
	SEOOGImage         string         `yaml:"seo_og_image,omitempty" json:"seo_og_image,omitempty"`
	Theme              string         `yaml:"theme,omitempty" json:"theme,omitempty"` // light | dark
	AccentColor        string         `yaml:"accent_color" json:"accent_color"`
	EntityLayout       string         `yaml:"entity_layout" json:"entity_layout"` // sidebar | centered
	DefaultLanguage    string         `yaml:"default_language" json:"default_language"`
	Languages          []string       `yaml:"languages" json:"languages"`
	ShowContactOnHome  bool           `yaml:"show_contact_on_home" json:"show_contact_on_home"`
	HomeBlocks         []ContentBlock `yaml:"home_blocks" json:"home_blocks"`
}

var (
	hexColorPattern    = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)
	nonURLSlugChars    = regexp.MustCompile(`[^a-z0-9-]+`)
	validLangCodeRegex = regexp.MustCompile(`^[a-z]{2,5}(?:-[a-z0-9]{2,4})?$`)
)

// DefaultSettings returns safe fallback site settings and default home blocks.
func DefaultSettings() SiteSettings {
	return SiteSettings{
		SiteTitle:          "Buddha CMS Site",
		SiteURL:            "https://example.com",
		SEOMetaTitle:       "Buddha CMS Site",
		SEOMetaDescription: "Static site built with Buddha CMS.",
		SEOKeywords:        "",
		SEOOGImage:         "",
		Theme:              "light",
		AccentColor:        "#0f766e",
		EntityLayout:       "sidebar",
		DefaultLanguage:    "nl",
		Languages:          []string{"nl", "fr", "en"},
		ShowContactOnHome:  false,
		HomeBlocks: []ContentBlock{
			{Type: "hero", Heading: "Welcome", Subheading: "Manage your content with Buddha CMS."},
		},
	}
}

func normalizeSettings(s *SiteSettings) {
	def := DefaultSettings()
	if strings.TrimSpace(s.SiteTitle) == "" {
		s.SiteTitle = def.SiteTitle
	}
	s.SiteURL = strings.TrimRight(strings.TrimSpace(s.SiteURL), "/")
	if s.SiteURL == "" {
		s.SiteURL = def.SiteURL
	}
	if strings.TrimSpace(s.SEOMetaTitle) == "" {
		s.SEOMetaTitle = s.SiteTitle
	}
	if strings.TrimSpace(s.SEOMetaDescription) == "" {
		s.SEOMetaDescription = def.SEOMetaDescription
	}
	if strings.TrimSpace(s.SEOKeywords) == "" {
		s.SEOKeywords = def.SEOKeywords
	}
	if strings.TrimSpace(s.SEOOGImage) == "" {
		s.SEOOGImage = def.SEOOGImage
	}
	s.Theme = strings.ToLower(strings.TrimSpace(s.Theme))
	s.Theme = nonURLSlugChars.ReplaceAllString(s.Theme, "-")
	s.Theme = strings.Trim(s.Theme, "-")
	if s.Theme == "" {
		s.Theme = def.Theme
	}
	if !hexColorPattern.MatchString(strings.TrimSpace(s.AccentColor)) {
		s.AccentColor = def.AccentColor
	}
	if s.EntityLayout != "sidebar" && s.EntityLayout != "centered" {
		s.EntityLayout = def.EntityLayout
	}
	cleanLangs := make([]string, 0, len(s.Languages))
	seenLang := make(map[string]bool, len(s.Languages))
	for _, rawLang := range s.Languages {
		code := strings.ToLower(strings.TrimSpace(rawLang))
		if validLangCodeRegex.MatchString(code) && !seenLang[code] {
			seenLang[code] = true
			cleanLangs = append(cleanLangs, code)
		}
	}
	if len(cleanLangs) == 0 {
		cleanLangs = append([]string(nil), def.Languages...)
	}
	s.Languages = cleanLangs

	defLang := strings.ToLower(strings.TrimSpace(s.DefaultLanguage))
	if !validLangCodeRegex.MatchString(defLang) {
		defLang = s.Languages[0]
	}
	s.DefaultLanguage = defLang
}

// NormalizeRoute converts a raw frontmatter URL (e.g. "/dokters/sofie claes") into a clean
// trailing-slash URL ("/dokters/sofie-claes/").
func NormalizeRoute(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "/"
	}
	parts := strings.Split(trimmed, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		seg := strings.ToLower(strings.TrimSpace(p))
		seg = strings.ReplaceAll(seg, "_", "-")
		seg = strings.ReplaceAll(seg, " ", "-")
		seg = nonURLSlugChars.ReplaceAllString(seg, "-")
		seg = strings.Trim(seg, "-")
		if seg != "" {
			cleanParts = append(cleanParts, seg)
		}
	}
	if len(cleanParts) == 0 {
		return "/"
	}
	return "/" + strings.Join(cleanParts, "/") + "/"
}

// SplitLangSlug separates an optional "-<lang>" suffix from a filename slug.
func SplitLangSlug(filenameSlug string, knownLangs []string, fallbackLang string) (baseID, lang string) {
	for _, l := range knownLangs {
		suffix := "-" + l
		if strings.HasSuffix(filenameSlug, suffix) && len(filenameSlug) > len(suffix) {
			return strings.TrimSuffix(filenameSlug, suffix), l
		}
	}
	return filenameSlug, fallbackLang
}

// SiteData holds all parsed and bidirectionally linked schema-driven entities.
type SiteData struct {
	Settings        SiteSettings
	Schemas         []*Schema
	SchemasByName   map[string]*Schema
	SchemasByFolder map[string]*Schema
	Entities        map[string]map[string]*Entity // schema.Name -> slug -> *Entity
	EntityLists     map[string][]*Entity          // schema.Name -> sorted []*Entity
	Routes          map[string]*Entity            // normalized route -> *Entity
}

// SplitFrontmatter separates YAML frontmatter (delimited by ---) from the Markdown body.
func SplitFrontmatter(raw []byte) (frontmatter []byte, body string, err error) {
	text := strings.TrimPrefix(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\uFEFF")
	if !strings.HasPrefix(text, "---\n") {
		return nil, text, nil
	}
	rest := text[len("---\n"):]
	idx := strings.Index(rest, "\n---\n")
	if idx == -1 {
		if strings.HasSuffix(rest, "\n---") {
			idx = len(rest) - len("\n---")
			return []byte(rest[:idx]), "", nil
		}
		return nil, "", fmt.Errorf("content: unclosed YAML frontmatter")
	}
	fm := rest[:idx]
	md := strings.TrimPrefix(rest[idx+len("\n---\n"):], "\n")
	return []byte(fm), md, nil
}

// SerializeMarkdown combines YAML frontmatter and a Markdown body into a single .md file.
func SerializeMarkdown(frontmatter any, body string) ([]byte, error) {
	fmBytes, err := yaml.Marshal(frontmatter)
	if err != nil {
		return nil, fmt.Errorf("content: marshal frontmatter: %w", err)
	}
	var buf bytes.Buffer
	buf.WriteString("---\n")
	buf.Write(fmBytes)
	if !bytes.HasSuffix(fmBytes, []byte("\n")) {
		buf.WriteByte('\n')
	}
	buf.WriteString("---\n\n")
	buf.WriteString(strings.TrimLeft(body, "\r\n"))
	if !strings.HasSuffix(body, "\n") {
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

// LoadAll reads all Markdown files from contentDir, auto-discovers schemas from a sibling
// schemas/ directory when present, parses entities, and links bidirectional references.
func LoadAll(contentDir string) (*SiteData, error) {
	var schemas []*Schema
	siblingSchemasDir := filepath.Join(filepath.Dir(filepath.Clean(contentDir)), "schemas")
	if loaded, err := LoadSchemas(siblingSchemasDir); err == nil {
		schemas = loaded
	}
	return LoadAllWithSchemas(contentDir, schemas)
}

// LoadAllWithSchemas reads all Markdown files and settings.yaml from contentDir using the provided schemas.
func LoadAllWithSchemas(contentDir string, schemas []*Schema) (*SiteData, error) {
	files := make(map[string][]byte)
	err := filepath.WalkDir(contentDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".md" && !(filepath.ToSlash(p) == filepath.ToSlash(filepath.Join(contentDir, "settings.yaml"))) {
			return nil
		}
		rel, err := filepath.Rel(contentDir, p)
		if err != nil {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files["content/"+filepath.ToSlash(rel)] = raw
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("content: walk %s: %w", contentDir, err)
	}
	return LoadFromFilesWithSchemas(files, schemas)
}

// LoadFromFiles parses an in-memory map of repository-relative paths into SiteData,
// synthesizing minimal folder-based schemas if none are supplied.
func LoadFromFiles(files map[string][]byte) (*SiteData, error) {
	return LoadFromFilesWithSchemas(files, nil)
}

// synthesizeSchemas infers minimal schemas from content/<folder>/*.md paths when
// LoadFromFiles is called without explicit schema definitions (e.g. in unit tests).
func synthesizeSchemas(files map[string][]byte) []*Schema {
	folders := make(map[string]bool)
	for rawPath := range files {
		clean := strings.TrimLeft(filepath.ToSlash(rawPath), "/")
		if !strings.HasSuffix(strings.ToLower(clean), ".md") {
			continue
		}
		dir := path.Dir(clean)
		if strings.HasPrefix(dir, "content/") && dir != "content" {
			folders[dir] = true
		}
	}
	sortedFolders := make([]string, 0, len(folders))
	for f := range folders {
		sortedFolders = append(sortedFolders, f)
	}
	sort.Strings(sortedFolders)

	folderBases := make(map[string]bool, len(sortedFolders))
	for _, f := range sortedFolders {
		folderBases[path.Base(f)] = true
	}

	schemas := make([]*Schema, 0, len(sortedFolders))
	for _, f := range sortedFolders {
		base := path.Base(f)
		name := strings.TrimSuffix(base, "s")
		if name == "" || base == "news" {
			name = base
		}
		var fields []SchemaField
		for otherBase := range folderBases {
			if otherBase != base {
				fields = append(fields, SchemaField{
					Name:     otherBase,
					Type:     "multiselect",
					Relation: otherBase,
				})
			}
		}
		schemas = append(schemas, &Schema{
			Name:   name,
			Label:  strings.ToUpper(name[:1]) + name[1:],
			Folder: f,
			Fields: fields,
		})
	}
	return schemas
}

func parseImageAsset(raw any) *ImageAsset {
	if raw == nil {
		return nil
	}
	if img, ok := raw.(*ImageAsset); ok {
		return img
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	b, err := yaml.Marshal(m)
	if err != nil {
		return nil
	}
	var img ImageAsset
	if err := yaml.Unmarshal(b, &img); err != nil {
		return nil
	}
	if img.Base == "" && len(img.Widths) == 0 {
		return nil
	}
	return &img
}

func parseStringSlice(raw any) []string {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, s := range v {
			if clean := strings.TrimSpace(s); clean != "" {
				out = append(out, clean)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(fmt.Sprintf("%v", item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if clean := strings.TrimSpace(v); clean != "" {
			return []string{clean}
		}
	}
	return nil
}

// LoadFromFilesWithSchemas parses an in-memory map of repository-relative paths into SiteData
// using the provided schemas and resolves all bidirectional graph links.
func LoadFromFilesWithSchemas(files map[string][]byte, schemas []*Schema) (*SiteData, error) {
	if len(schemas) == 0 {
		schemas = synthesizeSchemas(files)
	}

	data := &SiteData{
		Settings:        DefaultSettings(),
		Schemas:         schemas,
		SchemasByName:   make(map[string]*Schema, len(schemas)),
		SchemasByFolder: make(map[string]*Schema, len(schemas)),
		Entities:        make(map[string]map[string]*Entity, len(schemas)),
		EntityLists:     make(map[string][]*Entity, len(schemas)),
		Routes:          make(map[string]*Entity),
	}

	for _, sc := range schemas {
		if sc == nil || sc.Name == "" {
			continue
		}
		data.SchemasByName[sc.Name] = sc
		if !sc.IsSingleton() {
			folder := sc.CleanFolder()
			if folder != "" {
				data.SchemasByFolder[folder] = sc
				if strings.HasPrefix(folder, "site/") {
					data.SchemasByFolder[strings.TrimPrefix(folder, "site/")] = sc
				} else {
					data.SchemasByFolder["site/"+folder] = sc
				}
			}
			data.Entities[sc.Name] = make(map[string]*Entity)
		}
	}

	settingsKey := "site/content/settings.yaml"
	rawSettings, ok := files[settingsKey]
	if !ok {
		settingsKey = "content/settings.yaml"
		rawSettings, ok = files[settingsKey]
	}
	if ok {
		var parsed SiteSettings
		if err := yaml.Unmarshal(rawSettings, &parsed); err != nil {
			return nil, fmt.Errorf("%s: parse settings: %w", settingsKey, err)
		}
		normalizeSettings(&parsed)
		data.Settings = parsed
	}

	// Deterministic iteration over file paths
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	for _, rawPath := range paths {
		cleanPath := strings.TrimLeft(filepath.ToSlash(rawPath), "/")
		if !strings.HasSuffix(strings.ToLower(cleanPath), ".md") {
			continue
		}

		dir := path.Dir(cleanPath)
		sc, ok := data.SchemasByFolder[dir]
		if !ok {
			continue
		}

		fmBytes, body, err := SplitFrontmatter(files[rawPath])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", cleanPath, err)
		}

		var fm map[string]any
		if len(bytes.TrimSpace(fmBytes)) > 0 {
			if err := yaml.Unmarshal(fmBytes, &fm); err != nil {
				return nil, fmt.Errorf("%s: parse frontmatter: %w", cleanPath, err)
			}
		}
		if fm == nil {
			fm = make(map[string]any)
		}

		slug := strings.TrimSuffix(path.Base(cleanPath), path.Ext(cleanPath))
		knownLangs := data.Settings.Languages
		if rawLang, ok := fm["lang"]; ok {
			if fmLang := strings.ToLower(strings.TrimSpace(fmt.Sprint(rawLang))); validLangCodeRegex.MatchString(fmLang) {
				found := false
				for _, l := range knownLangs {
					if l == fmLang {
						found = true
						break
					}
				}
				if !found {
					knownLangs = append(append([]string(nil), knownLangs...), fmLang)
				}
			}
		}
		baseID, inferredLang := SplitLangSlug(slug, knownLangs, data.Settings.DefaultLanguage)

		entity := &Entity{
			Type:        sc.Name,
			ID:          slug,
			BaseID:      baseID,
			SourcePath:  cleanPath,
			Fields:      fm,
			Images:      make(map[string]*ImageAsset),
			RelationIDs: make(map[string][]string),
			Relations:   make(map[string][]*Entity),
			Backlinks:   make(map[string][]*Entity),
			Markdown:    body,
		}

		lang := entity.Field("lang")
		if lang == "" {
			lang = inferredLang
		}
		entity.Lang = lang
		entity.Title = entity.Field("title")
		if entity.Title == "" {
			entity.Title = baseID
		}

		rawURL := entity.Field("url")
		route := NormalizeRoute(rawURL)
		if route == "/" && rawURL != "/" {
			route = fmt.Sprintf("/%s/%s/%s/", lang, sc.FolderBase(), baseID)
		}
		entity.Route = route

		// Parse typed image fields and relation fields declared in the schema
		for _, f := range sc.Fields {
			rawVal, exists := fm[f.Name]
			if !exists || rawVal == nil {
				continue
			}
			if f.Type == "image" {
				if img := parseImageAsset(rawVal); img != nil {
					entity.Images[f.Name] = img
				}
			}
			if f.Relation != "" {
				if ids := parseStringSlice(rawVal); len(ids) > 0 {
					entity.RelationIDs[f.Name] = ids
				}
			}
		}
		// Fallback: detect any image-shaped maps even if schema was synthesized
		for k, v := range fm {
			if _, already := entity.Images[k]; already {
				continue
			}
			if m, ok := v.(map[string]any); ok {
				if _, hasBase := m["base"]; hasBase {
					if img := parseImageAsset(m); img != nil {
						entity.Images[k] = img
					}
				}
			}
		}

		data.Entities[sc.Name][slug] = entity
		data.EntityLists[sc.Name] = append(data.EntityLists[sc.Name], entity)
	}

	// Sort each entity list according to its schema's sort configuration (default: title asc)
	for _, sc := range data.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		list := data.EntityLists[sc.Name]
		sortField := strings.TrimSpace(sc.Sort.Field)
		desc := strings.EqualFold(strings.TrimSpace(sc.Sort.Order), "desc")
		sort.Slice(list, func(i, j int) bool {
			if sortField != "" && sortField != "title" {
				vi := list[i].Field(sortField)
				vj := list[j].Field(sortField)
				if vi != vj {
					if desc {
						return vi > vj
					}
					return vi < vj
				}
			}
			if desc && sortField == "title" {
				return list[i].Title > list[j].Title
			}
			return list[i].Title < list[j].Title
		})
	}

	if err := data.LinkEntities(); err != nil {
		return nil, err
	}
	return data, nil
}

// LinkEntities resolves all schema-declared forward foreign-key references (preferring same language),
// populates reverse Backlinks, builds translation maps, and registers URL routes.
func (s *SiteData) LinkEntities() error {
	s.Routes = make(map[string]*Entity)
	translations := make(map[string]map[string]map[string]string) // type -> baseID -> lang -> route

	for _, sc := range s.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		if translations[sc.Name] == nil {
			translations[sc.Name] = make(map[string]map[string]string)
		}
		for _, entity := range s.EntityLists[sc.Name] {
			entity.Relations = make(map[string][]*Entity)
			entity.Backlinks = make(map[string][]*Entity)
			if existing, dup := s.Routes[entity.Route]; dup {
				return fmt.Errorf("content: duplicate route %q between %s (%s) and %s", entity.Route, existing.Type, existing.SourcePath, entity.SourcePath)
			}
			s.Routes[entity.Route] = entity
			if translations[sc.Name][entity.BaseID] == nil {
				translations[sc.Name][entity.BaseID] = make(map[string]string)
			}
			translations[sc.Name][entity.BaseID][entity.Lang] = entity.Route
		}
	}

	for _, sc := range s.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		for _, entity := range s.EntityLists[sc.Name] {
			entity.Translations = translations[sc.Name][entity.BaseID]
			for _, f := range sc.Fields {
				if f.Relation == "" {
					continue
				}
				refIDs := entity.RelationIDs[f.Name]
				if len(refIDs) == 0 {
					continue
				}
				targetSchema := FindSchema(s.Schemas, f.Relation)
				if targetSchema == nil {
					continue
				}
				targetMap := s.Entities[targetSchema.Name]
				resolved := make([]*Entity, 0, len(refIDs))
				for _, refID := range refIDs {
					target, ok := targetMap[refID+"-"+entity.Lang]
					if !ok {
						target, ok = targetMap[refID]
					}
					if !ok {
						return fmt.Errorf("content: broken relation in %s: %s %q references missing %s %q", entity.SourcePath, sc.Name, entity.ID, targetSchema.Name, refID)
					}
					resolved = append(resolved, target)
					target.Backlinks[sc.Name] = append(target.Backlinks[sc.Name], entity)
					if fb := sc.FolderBase(); fb != "" && fb != sc.Name {
						target.Backlinks[fb] = append(target.Backlinks[fb], entity)
					}
				}
				entity.Relations[f.Name] = resolved
			}
		}
	}

	return nil
}

// ResolveMarkdownLink translates a language-agnostic file reference (e.g. "doctors/dr-jan-peeters.md")
// into the localized Route for currentLang across all registered schemas.
func (s *SiteData) ResolveMarkdownLink(currentLang, target string) string {
	baseTarget, fragment, hasFrag := strings.Cut(target, "#")
	clean := strings.TrimPrefix(strings.TrimLeft(baseTarget, "/"), "site/content/")
	clean = strings.TrimPrefix(clean, "content/")
	if !strings.HasSuffix(strings.ToLower(clean), ".md") {
		return target
	}
	cleanNoExt := strings.TrimSuffix(clean, ".md")
	parts := strings.SplitN(cleanNoExt, "/", 2)
	if len(parts) != 2 {
		return target
	}
	folder, rawID := parts[0], parts[1]
	baseID, _ := SplitLangSlug(rawID, s.Settings.Languages, currentLang)

	sc := FindSchema(s.Schemas, folder)
	if sc == nil {
		return target
	}
	entityMap := s.Entities[sc.Name]
	var resolved string
	if e, ok := entityMap[baseID+"-"+currentLang]; ok {
		resolved = e.Route
	} else if e, ok := entityMap[rawID]; ok {
		resolved = e.Route
	} else if e, ok := entityMap[baseID]; ok {
		resolved = e.Route
	}

	if resolved == "" {
		return target
	}
	if hasFrag {
		return resolved + "#" + fragment
	}
	return resolved
}

// EntitiesByTypeAndLang returns all entities of typeName matching lang (or all if lang is empty).
func (s *SiteData) EntitiesByTypeAndLang(typeName, lang string) []*Entity {
	if s == nil {
		return nil
	}
	list := s.EntityLists[typeName]
	if lang == "" {
		return list
	}
	var out []*Entity
	for _, e := range list {
		if e.Lang == lang {
			out = append(out, e)
		}
	}
	return out
}

// EntitiesByLangMap returns a map of schemaName -> []*Entity filtered by lang for all non-singleton schemas.
func (s *SiteData) EntitiesByLangMap(lang string) map[string][]*Entity {
	out := make(map[string][]*Entity, len(s.Schemas))
	for _, sc := range s.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		out[sc.Name] = s.EntitiesByTypeAndLang(sc.Name, lang)
	}
	return out
}

// LinkablePages returns unique language-agnostic .md paths (e.g. "doctors/dr-jan-peeters.md")
// across all non-singleton schemas for inserting cross-page links in the CMS Markdown editor.
func (s *SiteData) LinkablePages() []SelectOption {
	seen := make(map[string]bool)
	var opts []SelectOption
	defaultLang := s.Settings.DefaultLanguage
	if defaultLang == "" {
		defaultLang = "nl"
	}
	for _, sc := range s.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		if sc.Overview.Enabled {
			ovRoute := NormalizeRoute(sc.OverviewRoute(defaultLang))
			if ovRoute != "" && !seen[ovRoute] {
				seen[ovRoute] = true
				opts = append(opts, SelectOption{
					Label: fmt.Sprintf("%s (%s)", sc.OverviewTitle(defaultLang), ovRoute),
					Value: ovRoute,
					Route: ovRoute,
				})
			}
		}
		folderBase := sc.FolderBase()
		for _, e := range s.EntityLists[sc.Name] {
			p := fmt.Sprintf("%s/%s.md", folderBase, e.BaseID)
			if !seen[p] {
				seen[p] = true
				opts = append(opts, SelectOption{
					Label: fmt.Sprintf("%s (%s)", e.Title, p),
					Value: p,
					Route: NormalizeRoute(e.Route),
				})
			}
		}
	}
	sort.Slice(opts, func(i, j int) bool { return opts[i].Value < opts[j].Value })
	return opts
}

// RelationOptions returns deduplicated {Label, Value} options using BaseID for a schema name or folder base.
func (s *SiteData) RelationOptions(relation string) []SelectOption {
	sc := FindSchema(s.Schemas, relation)
	if sc == nil || sc.IsSingleton() {
		return nil
	}
	seen := make(map[string]bool)
	var opts []SelectOption
	for _, e := range s.EntityLists[sc.Name] {
		if !seen[e.BaseID] {
			seen[e.BaseID] = true
			opts = append(opts, SelectOption{Label: e.Title, Value: e.BaseID})
		}
	}
	return opts
}
