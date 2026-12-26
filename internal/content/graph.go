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
	SiteTitle          string            `yaml:"site_title" json:"site_title"`
	SiteURL            string            `yaml:"site_url,omitempty" json:"site_url,omitempty"`
	SEOMetaTitle       string            `yaml:"seo_meta_title,omitempty" json:"seo_meta_title,omitempty"`
	SEOMetaDescription string            `yaml:"seo_meta_description,omitempty" json:"seo_meta_description,omitempty"`
	SEOKeywords        string            `yaml:"seo_keywords,omitempty" json:"seo_keywords,omitempty"`
	SEOOGImage         string            `yaml:"seo_og_image,omitempty" json:"seo_og_image,omitempty"`
	AccentColor        string            `yaml:"accent_color" json:"accent_color"`
	EntityLayout       string            `yaml:"entity_layout" json:"entity_layout"` // sidebar | centered
	DefaultLanguage    string            `yaml:"default_language" json:"default_language"`
	Languages          []string          `yaml:"languages" json:"languages"`
	SearchRoutes       map[string]string `yaml:"search_routes,omitempty" json:"search_routes,omitempty"`
	ShowContactOnHome  bool              `yaml:"show_contact_on_home" json:"show_contact_on_home"`
	HomeBlocks         []ContentBlock    `yaml:"home_blocks" json:"home_blocks"`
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
		parsed, err := ParseSiteSettings(settingsKey, rawSettings)
		if err != nil {
			return nil, err
		}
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

		entity, err := ParseEntityFile(cleanPath, files[rawPath], sc, data.Settings)
		if err != nil {
			return nil, err
		}

		data.Entities[sc.Name][entity.ID] = entity
		data.EntityLists[sc.Name] = append(data.EntityLists[sc.Name], entity)
	}

	// Sort each entity list according to its schema's sort configuration (default: title asc)
	for _, sc := range data.Schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		list := data.EntityLists[sc.Name]
		sort.SliceStable(list, func(i, j int) bool {
			return compareEntitiesBySchema(list[i], list[j], sc) < 0
		})
	}

	if err := data.LinkEntities(); err != nil {
		return nil, err
	}
	return data, nil
}

// ParseSiteSettings parses and normalizes a settings.yaml file.
func ParseSiteSettings(settingsKey string, raw []byte) (SiteSettings, error) {
	var parsed SiteSettings
	if err := yaml.Unmarshal(raw, &parsed); err != nil {
		return SiteSettings{}, fmt.Errorf("%s: parse settings: %w", settingsKey, err)
	}
	normalizeSettings(&parsed)
	return parsed, nil
}

// ParseEntityFile parses a single Markdown content file into an unlinked Entity
// using the given schema and site settings.
func ParseEntityFile(rawPath string, raw []byte, sc *Schema, settings SiteSettings) (*Entity, error) {
	cleanPath := strings.TrimLeft(filepath.ToSlash(rawPath), "/")
	fmBytes, body, err := SplitFrontmatter(raw)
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
	knownLangs := settings.Languages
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
	baseID, inferredLang := SplitLangSlug(slug, knownLangs, settings.DefaultLanguage)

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
	return entity, nil
}

func compareEntitiesBySchema(a, b *Entity, sc *Schema) int {
	sortField := ""
	desc := false
	if sc != nil {
		sortField = strings.TrimSpace(sc.Sort.Field)
		desc = strings.EqualFold(strings.TrimSpace(sc.Sort.Order), "desc")
	}
	if sortField != "" && sortField != "title" {
		va := a.Field(sortField)
		vb := b.Field(sortField)
		if va != vb {
			if desc {
				if va > vb {
					return -1
				}
				return 1
			}
			if va < vb {
				return -1
			}
			return 1
		}
	}
	if a.Title != b.Title {
		if desc && sortField == "title" {
			if a.Title > b.Title {
				return -1
			}
			return 1
		}
		if a.Title < b.Title {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

func insertEntitySorted(list []*Entity, ent *Entity, sc *Schema) []*Entity {
	idx := sort.Search(len(list), func(i int) bool {
		return compareEntitiesBySchema(list[i], ent, sc) > 0
	})
	out := make([]*Entity, len(list)+1)
	copy(out, list[:idx])
	out[idx] = ent
	copy(out[idx+1:], list[idx:])
	return out
}

func removeEntityAll(list []*Entity, targets ...*Entity) ([]*Entity, bool) {
	if len(list) == 0 {
		return list, false
	}
	match := func(e *Entity) bool {
		for _, t := range targets {
			if e == t {
				return true
			}
		}
		return false
	}
	removed := false
	for _, e := range list {
		if match(e) {
			removed = true
			break
		}
	}
	if !removed {
		return list, false
	}
	out := make([]*Entity, 0, len(list)-1)
	for _, e := range list {
		if !match(e) {
			out = append(out, e)
		}
	}
	return out, true
}

func removeEntityOnce(list []*Entity, targets ...*Entity) ([]*Entity, bool) {
	idx := -1
	for i, e := range list {
		for _, t := range targets {
			if e == t {
				idx = i
				break
			}
		}
		if idx >= 0 {
			break
		}
	}
	if idx < 0 {
		return list, false
	}
	out := make([]*Entity, len(list)-1)
	copy(out, list[:idx])
	copy(out[idx:], list[idx+1:])
	return out, true
}

func cloneRelationsMap(src map[string][]*Entity) map[string][]*Entity {
	out := make(map[string][]*Entity, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// WithUpdatedSettings returns a shallow copy of s with Settings replaced (CoW-safe).
func (s *SiteData) WithUpdatedSettings(settings SiteSettings) *SiteData {
	if s == nil {
		return nil
	}
	next := *s
	next.Settings = settings
	return &next
}

// ValidateEntityUpsert performs read-only O(deg(entity)) validation for adding or
// replacing a single Markdown entity without cloning or re-parsing the rest of the site.
func (s *SiteData) ValidateEntityUpsert(rawPath string, raw []byte, sc *Schema) (*Entity, error) {
	if s == nil {
		return nil, fmt.Errorf("content: site data is nil")
	}
	if sc == nil || sc.IsSingleton() {
		return nil, fmt.Errorf("content: invalid schema for entity upsert")
	}
	ent, err := ParseEntityFile(rawPath, raw, sc, s.Settings)
	if err != nil {
		return nil, err
	}
	if err := s.validateParsedEntityUpsert(ent, sc); err != nil {
		return nil, err
	}
	return ent, nil
}

func (s *SiteData) validateParsedEntityUpsert(ent *Entity, sc *Schema) error {
	if existing, dup := s.Routes[ent.Route]; dup && (existing.Type != ent.Type || existing.ID != ent.ID) {
		return fmt.Errorf("content: duplicate route %q between %s (%s) and %s", ent.Route, existing.Type, existing.SourcePath, ent.SourcePath)
	}
	for _, f := range sc.Fields {
		if f.Relation == "" {
			continue
		}
		refIDs := ent.RelationIDs[f.Name]
		if len(refIDs) == 0 {
			continue
		}
		targetSchema := FindSchema(s.Schemas, f.Relation)
		if targetSchema == nil {
			continue
		}
		targetMap := s.Entities[targetSchema.Name]
		for _, refID := range refIDs {
			if targetSchema.Name == ent.Type && (refID+"-"+ent.Lang == ent.ID || refID == ent.ID) {
				continue
			}
			target, ok := targetMap[refID+"-"+ent.Lang]
			if !ok {
				target, ok = targetMap[refID]
			}
			if !ok || target == nil {
				return fmt.Errorf("content: broken relation in %s: %s %q references missing %s %q", ent.SourcePath, sc.Name, ent.ID, targetSchema.Name, refID)
			}
		}
	}
	return nil
}

type siteDataMutator struct {
	base           *SiteData
	next           *SiteData
	clonedEntities map[*Entity]*Entity
	clonedTypes    map[string]bool
	routesCloned   bool
}

func newSiteDataMutator(base *SiteData) *siteDataMutator {
	next := *base
	next.Entities = make(map[string]map[string]*Entity, len(base.Entities))
	for k, v := range base.Entities {
		next.Entities[k] = v
	}
	next.EntityLists = make(map[string][]*Entity, len(base.EntityLists))
	for k, v := range base.EntityLists {
		next.EntityLists[k] = v
	}
	return &siteDataMutator{
		base:           base,
		next:           &next,
		clonedEntities: make(map[*Entity]*Entity),
		clonedTypes:    make(map[string]bool),
	}
}

func (m *siteDataMutator) ensureRoutes() map[string]*Entity {
	if !m.routesCloned {
		routes := make(map[string]*Entity, len(m.base.Routes)+1)
		for k, v := range m.base.Routes {
			routes[k] = v
		}
		m.next.Routes = routes
		m.routesCloned = true
	}
	return m.next.Routes
}

func (m *siteDataMutator) ensureEntities(typeName string) map[string]*Entity {
	if !m.clonedTypes[typeName] {
		src := m.base.Entities[typeName]
		dst := make(map[string]*Entity, len(src)+1)
		for k, v := range src {
			dst[k] = v
		}
		m.next.Entities[typeName] = dst
		m.clonedTypes[typeName] = true
	}
	return m.next.Entities[typeName]
}

func (m *siteDataMutator) cloneEntity(orig *Entity) *Entity {
	if orig == nil {
		return nil
	}
	if cp, ok := m.clonedEntities[orig]; ok {
		return cp
	}
	cpVal := *orig
	cpVal.Relations = cloneRelationsMap(orig.Relations)
	cpVal.Backlinks = cloneRelationsMap(orig.Backlinks)
	cp := &cpVal
	m.clonedEntities[orig] = cp
	m.clonedEntities[cp] = cp

	m.ensureEntities(orig.Type)[orig.ID] = cp
	routes := m.ensureRoutes()
	if routes[orig.Route] == orig {
		routes[orig.Route] = cp
	}
	return cp
}

func (m *siteDataMutator) addBacklink(target *Entity, key string, ref *Entity, refSchema *Schema) {
	target.Backlinks[key] = insertEntitySorted(target.Backlinks[key], ref, refSchema)
}

func (m *siteDataMutator) finalize() {
	// Update EntityLists for every touched type so list entries match cloned pointers.
	for typeName := range m.clonedTypes {
		src := m.next.EntityLists[typeName]
		if len(src) == 0 {
			continue
		}
		var out []*Entity
		for i, e := range src {
			if cp, ok := m.clonedEntities[e]; ok && cp != e {
				if out == nil {
					out = make([]*Entity, len(src))
					copy(out, src)
				}
				out[i] = cp
			}
		}
		if out != nil {
			m.next.EntityLists[typeName] = out
		}
	}
	// Ensure direct relations/backlinks inside cloned entities reference canonical clones.
	visited := make(map[*Entity]bool, len(m.clonedEntities))
	for _, cp := range m.clonedEntities {
		if visited[cp] {
			continue
		}
		visited[cp] = true
		for field, list := range cp.Relations {
			var replaced []*Entity
			for i, e := range list {
				if mapped, ok := m.clonedEntities[e]; ok && mapped != e {
					if replaced == nil {
						replaced = make([]*Entity, len(list))
						copy(replaced, list)
					}
					replaced[i] = mapped
				}
			}
			if replaced != nil {
				cp.Relations[field] = replaced
			}
		}
		for key, list := range cp.Backlinks {
			var replaced []*Entity
			for i, e := range list {
				if mapped, ok := m.clonedEntities[e]; ok && mapped != e {
					if replaced == nil {
						replaced = make([]*Entity, len(list))
						copy(replaced, list)
					}
					replaced[i] = mapped
				}
			}
			if replaced != nil {
				cp.Backlinks[key] = replaced
			}
		}
	}
}

func (m *siteDataMutator) rebuildTranslations(sc *Schema, baseID string, newEnt *Entity) {
	if baseID == "" {
		return
	}
	var siblings []*Entity
	for _, e := range m.next.EntityLists[sc.Name] {
		if e.BaseID == baseID {
			siblings = append(siblings, e)
		}
	}
	if len(siblings) == 0 {
		return
	}
	trans := make(map[string]string, len(siblings))
	for _, sib := range siblings {
		trans[sib.Lang] = sib.Route
	}
	for _, sib := range siblings {
		if sib == newEnt {
			newEnt.Translations = trans
		} else {
			m.cloneEntity(sib).Translations = trans
		}
	}
}

func uniqueEntitiesFromBacklinks(backlinks map[string][]*Entity, skip *Entity) []*Entity {
	seen := make(map[*Entity]bool)
	var out []*Entity
	for _, list := range backlinks {
		for _, e := range list {
			if e == nil || e == skip || seen[e] {
				continue
			}
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

func uniqueEntitiesFromRelations(relations map[string][]*Entity, skip *Entity) []*Entity {
	seen := make(map[*Entity]bool)
	var out []*Entity
	for _, list := range relations {
		for _, e := range list {
			if e == nil || e == skip || seen[e] {
				continue
			}
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

// WithUpsertedEntity returns a new SiteData snapshot with ent inserted or replaced,
// updating only affected index entries, relations, backlinks, and translations
// without mutating s or re-parsing any other file.
func (s *SiteData) WithUpsertedEntity(ent *Entity, sc *Schema) (*SiteData, error) {
	if s == nil {
		return nil, fmt.Errorf("content: site data is nil")
	}
	if ent == nil || sc == nil || sc.IsSingleton() {
		return nil, fmt.Errorf("content: invalid entity or schema for upsert")
	}
	if err := s.validateParsedEntityUpsert(ent, sc); err != nil {
		return nil, err
	}

	m := newSiteDataMutator(s)
	newEntVal := *ent
	newEntVal.Type = sc.Name
	newEntVal.Relations = make(map[string][]*Entity)
	newEntVal.Backlinks = make(map[string][]*Entity)
	newEntVal.Translations = nil
	newEnt := &newEntVal
	m.clonedEntities[newEnt] = newEnt

	old := s.Entities[sc.Name][newEnt.ID]
	routes := m.ensureRoutes()
	if old != nil && old.Route != newEnt.Route && routes[old.Route] == old {
		delete(routes, old.Route)
	}
	routes[newEnt.Route] = newEnt
	m.ensureEntities(sc.Name)[newEnt.ID] = newEnt

	// Update sorted EntityLists[sc.Name]
	list := m.next.EntityLists[sc.Name]
	if old != nil {
		list, _ = removeEntityAll(list, old)
	}
	m.next.EntityLists[sc.Name] = insertEntitySorted(list, newEnt, sc)

	fb := sc.FolderBase()

	// Remove old entity from its previous outgoing targets' Backlinks
	if old != nil {
		for _, oldTarget := range uniqueEntitiesFromRelations(old.Relations, old) {
			tc := m.cloneEntity(oldTarget)
			tc.Backlinks[sc.Name], _ = removeEntityAll(tc.Backlinks[sc.Name], old)
			if fb != "" && fb != sc.Name {
				tc.Backlinks[fb], _ = removeEntityAll(tc.Backlinks[fb], old)
			}
		}
	}

	// Resolve newEnt's forward RelationIDs and populate targets' Backlinks
	for _, f := range sc.Fields {
		if f.Relation == "" {
			continue
		}
		refIDs := newEnt.RelationIDs[f.Name]
		if len(refIDs) == 0 {
			continue
		}
		targetSchema := FindSchema(m.next.Schemas, f.Relation)
		if targetSchema == nil {
			continue
		}
		targetMap := m.next.Entities[targetSchema.Name]
		resolved := make([]*Entity, 0, len(refIDs))
		for _, refID := range refIDs {
			target, ok := targetMap[refID+"-"+newEnt.Lang]
			if !ok {
				target, ok = targetMap[refID]
			}
			if !ok || target == nil {
				return nil, fmt.Errorf("content: broken relation in %s: %s %q references missing %s %q", newEnt.SourcePath, sc.Name, newEnt.ID, targetSchema.Name, refID)
			}
			var targetCopy *Entity
			if target == newEnt {
				targetCopy = newEnt
			} else {
				targetCopy = m.cloneEntity(target)
			}
			resolved = append(resolved, targetCopy)
			m.addBacklink(targetCopy, sc.Name, newEnt, sc)
			if fb != "" && fb != sc.Name {
				m.addBacklink(targetCopy, fb, newEnt, sc)
			}
		}
		newEnt.Relations[f.Name] = resolved
	}

	// Preserve incoming references when replacing an existing entity
	if old != nil {
		for _, ref := range uniqueEntitiesFromBacklinks(old.Backlinks, old) {
			refSchema := m.next.SchemasByName[ref.Type]
			if refSchema == nil {
				continue
			}
			refCopy := m.cloneEntity(ref)
			refFB := refSchema.FolderBase()
			for field, rlist := range refCopy.Relations {
				var updated []*Entity
				replacedCount := 0
				for i, target := range rlist {
					if target == old {
						if updated == nil {
							updated = make([]*Entity, len(rlist))
							copy(updated, rlist)
						}
						updated[i] = newEnt
						replacedCount++
					}
				}
				if replacedCount > 0 {
					refCopy.Relations[field] = updated
					for i := 0; i < replacedCount; i++ {
						m.addBacklink(newEnt, refCopy.Type, refCopy, refSchema)
						if refFB != "" && refFB != refCopy.Type {
							m.addBacklink(newEnt, refFB, refCopy, refSchema)
						}
					}
				}
			}
		}
	} else if newEnt.BaseID != newEnt.ID {
		// If inserting a localized entity (e.g. "foo-nl") that shadows a base fallback ("foo"),
		// re-point matching same-language references from fallback to newEnt.
		if fallback := s.Entities[sc.Name][newEnt.BaseID]; fallback != nil && len(fallback.Backlinks) > 0 {
			for _, ref := range uniqueEntitiesFromBacklinks(fallback.Backlinks, fallback) {
				if ref.Lang != newEnt.Lang {
					continue
				}
				refSchema := m.next.SchemasByName[ref.Type]
				if refSchema == nil {
					continue
				}
				refFB := refSchema.FolderBase()
				for _, f := range refSchema.Fields {
					if f.Relation == "" {
						continue
					}
					ts := FindSchema(m.next.Schemas, f.Relation)
					if ts == nil || ts.Name != sc.Name {
						continue
					}
					refIDs := ref.RelationIDs[f.Name]
					rlist := ref.Relations[f.Name]
					var updated []*Entity
					moved := 0
					for i := 0; i < len(refIDs) && i < len(rlist); i++ {
						if rlist[i] == fallback && refIDs[i]+"-"+ref.Lang == newEnt.ID {
							if updated == nil {
								updated = make([]*Entity, len(rlist))
								copy(updated, rlist)
							}
							updated[i] = newEnt
							moved++
						}
					}
					if moved > 0 {
						refCopy := m.cloneEntity(ref)
						fbCopy := m.cloneEntity(fallback)
						refCopy.Relations[f.Name] = updated
						for i := 0; i < moved; i++ {
							fbCopy.Backlinks[refCopy.Type], _ = removeEntityOnce(fbCopy.Backlinks[refCopy.Type], ref, refCopy)
							m.addBacklink(newEnt, refCopy.Type, refCopy, refSchema)
							if refFB != "" && refFB != refCopy.Type {
								fbCopy.Backlinks[refFB], _ = removeEntityOnce(fbCopy.Backlinks[refFB], ref, refCopy)
								m.addBacklink(newEnt, refFB, refCopy, refSchema)
							}
						}
					}
				}
			}
		}
	}

	// Rebuild translation maps for newEnt.BaseID (and old.BaseID if changed)
	m.rebuildTranslations(sc, newEnt.BaseID, newEnt)
	if old != nil && old.BaseID != newEnt.BaseID {
		m.rebuildTranslations(sc, old.BaseID, newEnt)
	}

	m.finalize()
	return m.next, nil
}

// WithDeletedEntity returns a new SiteData snapshot with the entity at rawPath removed,
// updating only affected index entries, relations, backlinks, and translations.
// Returns (nil, false, err) if deleting the entity would leave a broken relation.
func (s *SiteData) WithDeletedEntity(rawPath string) (*SiteData, bool, error) {
	if s == nil {
		return s, false, nil
	}
	cleanPath := strings.TrimLeft(filepath.ToSlash(rawPath), "/")
	sc := s.SchemasByFolder[path.Dir(cleanPath)]
	if sc == nil || sc.IsSingleton() {
		return s, false, nil
	}
	slug := strings.TrimSuffix(path.Base(cleanPath), path.Ext(cleanPath))
	old := s.Entities[sc.Name][slug]
	if old == nil {
		return s, false, nil
	}

	fallback := s.Entities[sc.Name][old.BaseID]
	if old.BaseID == old.ID || fallback == old {
		fallback = nil
	}

	referrers := uniqueEntitiesFromBacklinks(old.Backlinks, old)
	for _, ref := range referrers {
		refSchema := s.SchemasByName[ref.Type]
		if refSchema == nil {
			continue
		}
		for _, f := range refSchema.Fields {
			if f.Relation == "" {
				continue
			}
			ts := FindSchema(s.Schemas, f.Relation)
			if ts == nil || ts.Name != sc.Name {
				continue
			}
			refIDs := ref.RelationIDs[f.Name]
			rlist := ref.Relations[f.Name]
			for i := 0; i < len(refIDs) && i < len(rlist); i++ {
				if rlist[i] != old {
					continue
				}
				canFallback := fallback != nil && refIDs[i] == old.BaseID && ref.Lang == old.Lang
				if !canFallback {
					return nil, false, fmt.Errorf("content: broken relation in %s: %s %q references missing %s %q", ref.SourcePath, ref.Type, ref.ID, sc.Name, refIDs[i])
				}
			}
		}
	}

	m := newSiteDataMutator(s)
	delete(m.ensureEntities(sc.Name), old.ID)
	m.next.EntityLists[sc.Name], _ = removeEntityAll(m.next.EntityLists[sc.Name], old)
	if len(m.next.EntityLists[sc.Name]) == 0 {
		delete(m.next.EntityLists, sc.Name)
	}
	routes := m.ensureRoutes()
	if routes[old.Route] == old {
		delete(routes, old.Route)
	}

	fb := sc.FolderBase()
	for _, oldTarget := range uniqueEntitiesFromRelations(old.Relations, old) {
		tc := m.cloneEntity(oldTarget)
		tc.Backlinks[sc.Name], _ = removeEntityAll(tc.Backlinks[sc.Name], old)
		if fb != "" && fb != sc.Name {
			tc.Backlinks[fb], _ = removeEntityAll(tc.Backlinks[fb], old)
		}
	}

	if fallback != nil {
		for _, ref := range referrers {
			refSchema := m.next.SchemasByName[ref.Type]
			if refSchema == nil {
				continue
			}
			refFB := refSchema.FolderBase()
			for _, f := range refSchema.Fields {
				if f.Relation == "" {
					continue
				}
				ts := FindSchema(m.next.Schemas, f.Relation)
				if ts == nil || ts.Name != sc.Name {
					continue
				}
				refIDs := ref.RelationIDs[f.Name]
				rlist := ref.Relations[f.Name]
				var updated []*Entity
				moved := 0
				for i := 0; i < len(refIDs) && i < len(rlist); i++ {
					if rlist[i] == old && refIDs[i] == old.BaseID && ref.Lang == old.Lang {
						if updated == nil {
							updated = make([]*Entity, len(rlist))
							copy(updated, rlist)
						}
						updated[i] = fallback
						moved++
					}
				}
				if moved > 0 {
					refCopy := m.cloneEntity(ref)
					fbCopy := m.cloneEntity(fallback)
					for i := range updated {
						if updated[i] == fallback {
							updated[i] = fbCopy
						}
					}
					refCopy.Relations[f.Name] = updated
					for i := 0; i < moved; i++ {
						m.addBacklink(fbCopy, refCopy.Type, refCopy, refSchema)
						if refFB != "" && refFB != refCopy.Type {
							m.addBacklink(fbCopy, refFB, refCopy, refSchema)
						}
					}
				}
			}
		}
	}

	m.rebuildTranslations(sc, old.BaseID, nil)
	m.finalize()
	return m.next, true, nil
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
	return s.LinkablePagesForSchemas(s.Schemas)
}

// LinkablePagesForSchemas returns unique language-agnostic .md paths restricted to the provided schemas.
func (s *SiteData) LinkablePagesForSchemas(schemas []*Schema) []SelectOption {
	seen := make(map[string]bool)
	var opts []SelectOption
	defaultLang := s.Settings.DefaultLanguage
	if defaultLang == "" {
		defaultLang = "nl"
	}
	for _, sc := range schemas {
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
