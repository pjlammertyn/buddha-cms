package content

import (
	_ "embed"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	validSchemaNameRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	validFieldNameRegex  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)
)

// SelectOption represents a static option in a select or radio field,
// or a dynamically resolved relation option.
// Optional Labels maps language codes (e.g. "nl", "fr", "en") to localized display labels.
type SelectOption struct {
	Label  string            `yaml:"label,omitempty" json:"label,omitempty"`
	Labels map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"`
	Value  string            `yaml:"value" json:"value"`
	Route  string            `yaml:"route,omitempty" json:"route,omitempty"`
}

// LabelForLang returns the localized label for lang if defined in Labels,
// falling back to Label, another available language in Labels, and finally Value.
func (o SelectOption) LabelForLang(lang string) string {
	if v := localizedMapValue(o.Labels, lang, o.Label); v != "" {
		return v
	}
	return o.Value
}

func localizedMapValue(m map[string]string, lang, fallback string) string {
	code := strings.ToLower(strings.TrimSpace(lang))
	if code != "" && len(m) > 0 {
		if tr := strings.TrimSpace(m[code]); tr != "" {
			return tr
		}
	}
	if strings.TrimSpace(fallback) != "" {
		return fallback
	}
	if len(m) > 0 {
		for _, pref := range []string{"en", "nl", "fr"} {
			if tr := strings.TrimSpace(m[pref]); tr != "" {
				return tr
			}
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if tr := strings.TrimSpace(m[k]); tr != "" {
				return tr
			}
		}
	}
	return ""
}

// ListEditorColumn declares a single column for a structured key/value list editor in the Admin UI.
type ListEditorColumn struct {
	Key          string            `yaml:"key" json:"key"`
	Label        string            `yaml:"label,omitempty" json:"label,omitempty"`
	Labels       map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"`
	Placeholder  string            `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
	Placeholders map[string]string `yaml:"placeholders,omitempty" json:"placeholders,omitempty"`
	Kind         string            `yaml:"kind,omitempty" json:"kind,omitempty"`
	Multiline    bool              `yaml:"multiline,omitempty" json:"multiline,omitempty"`
	Options      []string          `yaml:"options,omitempty" json:"options,omitempty"`
}

// ListEditorConfig configures a declarative multi-column list editor on a component or schema field.
type ListEditorConfig struct {
	RowSep  string             `yaml:"row_sep" json:"row_sep"`
	ColSep  string             `yaml:"col_sep" json:"col_sep"`
	Columns []ListEditorColumn `yaml:"columns" json:"columns"`
}

// SchemaField defines a single field in a CMS content schema.
type SchemaField struct {
	Name         string            `yaml:"name" json:"name"`
	Label        string            `yaml:"label,omitempty" json:"label,omitempty"`
	Labels       map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"`
	Type         string            `yaml:"type" json:"type"` // text, textarea, boolean, radio, select, multiselect, image, file, media, markdown, blocks, component, page_link
	Component    string            `yaml:"component,omitempty" json:"component,omitempty"`
	Components   []string          `yaml:"components,omitempty" json:"components,omitempty"`
	Required     bool              `yaml:"required" json:"required"`
	Placeholder  string            `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
	Placeholders map[string]string `yaml:"placeholders,omitempty" json:"placeholders,omitempty"`
	Relation     string            `yaml:"relation,omitempty" json:"relation,omitempty"`
	Options      []SelectOption    `yaml:"options,omitempty" json:"options,omitempty"`
	ListEditor   *ListEditorConfig `yaml:"list_editor,omitempty" json:"list_editor,omitempty"`
}

// LabelForLang returns the localized field label for lang, falling back to Label,
// another available language in Labels, or Name.
func (f SchemaField) LabelForLang(lang string) string {
	if v := localizedMapValue(f.Labels, lang, f.Label); v != "" {
		return v
	}
	return f.Name
}

// PlaceholderForLang returns the localized placeholder for lang, falling back to Placeholder.
func (f SchemaField) PlaceholderForLang(lang string) string {
	return localizedMapValue(f.Placeholders, lang, f.Placeholder)
}

// Component defines a reusable component schema (e.g. image, phone, person) with fields that can be nested.
type Component struct {
	Name         string            `yaml:"name" json:"name"`
	Label        string            `yaml:"label,omitempty" json:"label,omitempty"`
	Labels       map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"`
	Description  string            `yaml:"description,omitempty" json:"description,omitempty"`
	Descriptions map[string]string `yaml:"descriptions,omitempty" json:"descriptions,omitempty"`
	Fields       []SchemaField     `yaml:"fields" json:"fields"`
}

// LabelForLang returns the localized component label for lang, falling back to Label,
// another available language in Labels, or Name.
func (c *Component) LabelForLang(lang string) string {
	if c == nil {
		return ""
	}
	if v := localizedMapValue(c.Labels, lang, c.Label); v != "" {
		return v
	}
	return c.Name
}

// DescriptionForLang returns the localized component description for lang, falling back to Description.
func (c *Component) DescriptionForLang(lang string) string {
	if c == nil {
		return ""
	}
	return localizedMapValue(c.Descriptions, lang, c.Description)
}

// SchemaPermissions configures OIDC claim requirements for reading and writing a content type.
// Each map key is a JWT claim name (e.g. "roles", "groups", "email") and the value is a list of allowed/denied values.
type SchemaPermissions struct {
	Read  map[string][]string `yaml:"read,omitempty" json:"read,omitempty"`
	Write map[string][]string `yaml:"write,omitempty" json:"write,omitempty"`
	Deny  map[string][]string `yaml:"deny,omitempty" json:"deny,omitempty"`
}

// SchemaOverviewConfig configures an optional localized overview/listing page for a content type.
type SchemaOverviewConfig struct {
	Enabled  bool              `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Template string            `yaml:"template,omitempty" json:"template,omitempty"`
	Routes   map[string]string `yaml:"routes,omitempty" json:"routes,omitempty"`
	Titles   map[string]string `yaml:"titles,omitempty" json:"titles,omitempty"`
}

// SchemaSortConfig configures default sorting for a content type's entity list.
type SchemaSortConfig struct {
	Field string `yaml:"field,omitempty" json:"field,omitempty"`
	Order string `yaml:"order,omitempty" json:"order,omitempty"` // "asc" (default) | "desc"
}

// SchemaSearchConfig configures Pagefind indexing and optional scoped search pages for a content type.
type SchemaSearchConfig struct {
	ScopedIndex       bool              `yaml:"scoped_index,omitempty" json:"scoped_index,omitempty"`
	ExcludeFromGlobal bool              `yaml:"exclude_from_global,omitempty" json:"exclude_from_global,omitempty"`
	Routes            map[string]string `yaml:"routes,omitempty" json:"routes,omitempty"`
	Titles            map[string]string `yaml:"titles,omitempty" json:"titles,omitempty"`
	Placeholders      map[string]string `yaml:"placeholders,omitempty" json:"placeholders,omitempty"`
	Badges            map[string]string `yaml:"badges,omitempty" json:"badges,omitempty"`
}

// Schema defines a content type form, storage mapping, templates, overview/search routing, and OIDC claim permissions.
type Schema struct {
	Name         string               `yaml:"name" json:"name"`
	Label        string               `yaml:"label,omitempty" json:"label,omitempty"`
	Labels       map[string]string    `yaml:"labels,omitempty" json:"labels,omitempty"`
	Description  string               `yaml:"description,omitempty" json:"description,omitempty"`
	Descriptions map[string]string    `yaml:"descriptions,omitempty" json:"descriptions,omitempty"`
	Folder       string               `yaml:"folder" json:"folder"`
	Singleton    bool                 `yaml:"singleton,omitempty" json:"singleton,omitempty"`
	File         string               `yaml:"file,omitempty" json:"file,omitempty"`
	Template     string               `yaml:"template,omitempty" json:"template,omitempty"`
	Overview     SchemaOverviewConfig `yaml:"overview,omitempty" json:"overview,omitempty"`
	Sort         SchemaSortConfig     `yaml:"sort,omitempty" json:"sort,omitempty"`
	ListSummary  []string             `yaml:"list_summary,omitempty" json:"list_summary,omitempty"`
	Search       SchemaSearchConfig   `yaml:"search,omitempty" json:"search,omitempty"`
	Permissions  SchemaPermissions    `yaml:"permissions,omitempty" json:"permissions,omitempty"`
	Components   []string             `yaml:"components,omitempty" json:"components,omitempty"`
	Fields       []SchemaField        `yaml:"fields" json:"fields"`
}

// LabelForLang returns the localized schema label for lang, falling back to Label,
// another available language in Labels, or Name.
func (s *Schema) LabelForLang(lang string) string {
	if s == nil {
		return ""
	}
	if v := localizedMapValue(s.Labels, lang, s.Label); v != "" {
		return v
	}
	return s.Name
}

// DescriptionForLang returns the localized schema description for lang, falling back to Description.
func (s *Schema) DescriptionForLang(lang string) string {
	if s == nil {
		return ""
	}
	return localizedMapValue(s.Descriptions, lang, s.Description)
}

// IsSingleton reports whether this schema edits a single YAML file (such as content/settings.yaml)
// rather than a folder of Markdown entities.
func (s *Schema) IsSingleton() bool {
	if s == nil {
		return false
	}
	clean := strings.TrimRight(filepath.ToSlash(strings.TrimSpace(s.Folder)), "/")
	return s.Singleton || s.File != "" || clean == "content" || clean == "site/content"
}

// SingletonFile returns the repository-relative path for a singleton schema.
func (s *Schema) SingletonFile() string {
	if s == nil {
		return ""
	}
	if s.File != "" {
		return strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(strings.TrimSpace(s.File))), "/")
	}
	return s.CleanFolder() + "/" + s.Name + ".yaml"
}

// CleanFolder returns the normalized folder path without leading/trailing slashes (e.g. "content/doctors").
func (s *Schema) CleanFolder() string {
	if s == nil {
		return ""
	}
	clean := strings.Trim(path.Clean("/"+filepath.ToSlash(strings.TrimSpace(s.Folder))), "/")
	if clean == "." {
		return ""
	}
	return clean
}

// FolderBase returns the final directory name of Folder (e.g. "doctors" for "content/doctors").
func (s *Schema) FolderBase() string {
	clean := s.CleanFolder()
	if clean == "" {
		return s.Name
	}
	idx := strings.LastIndex(clean, "/")
	if idx >= 0 {
		return clean[idx+1:]
	}
	return clean
}

// DetailTemplate returns the template filename used to render a single entity of this schema.
func (s *Schema) DetailTemplate() string {
	if s == nil {
		return ""
	}
	if strings.TrimSpace(s.Template) != "" {
		return strings.TrimSpace(s.Template)
	}
	return s.Name + ".html"
}

// OverviewTemplate returns the template filename used to render this schema's overview page.
func (s *Schema) OverviewTemplate() string {
	if s == nil {
		return ""
	}
	if strings.TrimSpace(s.Overview.Template) != "" {
		return strings.TrimSpace(s.Overview.Template)
	}
	return s.FolderBase() + ".html"
}

// OverviewRoute returns the normalized localized overview URL for lang.
func (s *Schema) OverviewRoute(lang string) string {
	if s == nil || !s.Overview.Enabled {
		return ""
	}
	code := strings.ToLower(strings.TrimSpace(lang))
	if r := strings.TrimSpace(s.Overview.Routes[code]); r != "" {
		return NormalizeRoute(r)
	}
	if code == "" {
		return NormalizeRoute("/" + s.FolderBase() + "/")
	}
	return NormalizeRoute(fmt.Sprintf("/%s/%s/", code, s.FolderBase()))
}

// OverviewTranslations returns a map of lang -> normalized overview route for all langs.
func (s *Schema) OverviewTranslations(langs []string) map[string]string {
	if s == nil || !s.Overview.Enabled {
		return nil
	}
	out := make(map[string]string, len(langs))
	for _, l := range langs {
		out[l] = s.OverviewRoute(l)
	}
	return out
}

// OverviewTitle returns the localized overview heading for lang.
func (s *Schema) OverviewTitle(lang string) string {
	if s == nil {
		return ""
	}
	code := strings.ToLower(strings.TrimSpace(lang))
	if t := strings.TrimSpace(s.Overview.Titles[code]); t != "" {
		return t
	}
	return s.LabelForLang(lang)
}

// SearchRoute returns the normalized localized scoped search URL for lang.
func (s *Schema) SearchRoute(lang string) string {
	if s == nil {
		return ""
	}
	code := strings.ToLower(strings.TrimSpace(lang))
	if r := strings.TrimSpace(s.Search.Routes[code]); r != "" {
		return NormalizeRoute(r)
	}
	if code == "" {
		return NormalizeRoute("/" + s.FolderBase() + "/search/")
	}
	return NormalizeRoute(fmt.Sprintf("/%s/%s/search/", code, s.Name))
}

// SearchTranslations returns a map of lang -> normalized scoped search route for all langs.
func (s *Schema) SearchTranslations(langs []string) map[string]string {
	if s == nil {
		return nil
	}
	out := make(map[string]string, len(langs))
	for _, l := range langs {
		out[l] = s.SearchRoute(l)
	}
	return out
}

// SearchTitle returns the localized scoped search heading for lang.
func (s *Schema) SearchTitle(lang string) string {
	if s == nil {
		return ""
	}
	code := strings.ToLower(strings.TrimSpace(lang))
	if t := strings.TrimSpace(s.Search.Titles[code]); t != "" {
		return t
	}
	return s.OverviewTitle(lang)
}

// SearchPlaceholder returns the localized scoped search placeholder for lang.
func (s *Schema) SearchPlaceholder(lang string) string {
	if s == nil {
		return ""
	}
	code := strings.ToLower(strings.TrimSpace(lang))
	if p := strings.TrimSpace(s.Search.Placeholders[code]); p != "" {
		return p
	}
	return ""
}

// SearchBadge returns the localized result badge for lang.
func (s *Schema) SearchBadge(lang string) string {
	if s == nil {
		return ""
	}
	code := strings.ToLower(strings.TrimSpace(lang))
	if b := strings.TrimSpace(s.Search.Badges[code]); b != "" {
		return b
	}
	return s.LabelForLang(lang)
}

// FieldByName returns the SchemaField with name, or nil if not found.
func (s *Schema) FieldByName(name string) *SchemaField {
	if s == nil {
		return nil
	}
	for i := range s.Fields {
		if s.Fields[i].Name == name {
			return &s.Fields[i]
		}
	}
	return nil
}

// FindSchema matches a schema by exact Name or FolderBase (case-insensitive).
func FindSchema(schemas []*Schema, nameOrFolder string) *Schema {
	needle := strings.ToLower(strings.TrimSpace(nameOrFolder))
	if needle == "" {
		return nil
	}
	for _, sc := range schemas {
		if sc == nil {
			continue
		}
		if strings.ToLower(sc.Name) == needle || strings.ToLower(sc.FolderBase()) == needle {
			return sc
		}
	}
	return nil
}

// HasPermissionRule reports whether the schema explicitly declares read or write claim rules.
func (s *Schema) HasPermissionRule() bool {
	return s != nil && (len(s.Permissions.Read) > 0 || len(s.Permissions.Write) > 0)
}

// CanRead reports whether the provided OIDC claims grant read access to this schema.
// Deny rules always take precedence. Write permissions also imply read access.
func (s *Schema) CanRead(claims map[string]any) bool {
	if s == nil {
		return false
	}
	if len(s.Permissions.Deny) > 0 && matchesAnyClaim(s.Permissions.Deny, claims) {
		return false
	}
	if len(s.Permissions.Read) == 0 && len(s.Permissions.Write) == 0 {
		return true
	}
	if len(s.Permissions.Read) == 0 {
		return matchesAnyClaim(s.Permissions.Write, claims)
	}
	return matchesAnyClaim(s.Permissions.Read, claims) || matchesAnyClaim(s.Permissions.Write, claims)
}

// CanWrite reports whether the provided OIDC claims grant write access to this schema.
// Deny rules always take precedence, and writes fail closed when permissions.write is omitted or empty.
func (s *Schema) CanWrite(claims map[string]any) bool {
	if s == nil {
		return false
	}
	if len(s.Permissions.Deny) > 0 && matchesAnyClaim(s.Permissions.Deny, claims) {
		return false
	}
	if len(s.Permissions.Write) == 0 {
		return false
	}
	return matchesAnyClaim(s.Permissions.Write, claims)
}

// OptionLabel resolves the translated display label for a select/radio option value
// on fieldName in the given language, falling back to value if no matching option exists.
func (s *Schema) OptionLabel(fieldName, value, lang string) string {
	if s == nil || value == "" {
		return value
	}
	for _, f := range s.Fields {
		if f.Name != fieldName {
			continue
		}
		for _, opt := range f.Options {
			if opt.Value == value {
				return opt.LabelForLang(lang)
			}
		}
		break
	}
	return value
}

// OptionLabel resolves a translated option label across a slice of schemas.
func OptionLabel(schemas []*Schema, schemaName, fieldName, value, lang string) string {
	for _, sc := range schemas {
		if sc != nil && sc.Name == schemaName {
			return sc.OptionLabel(fieldName, value, lang)
		}
	}
	return value
}

func matchesAnyClaim(rules map[string][]string, claims map[string]any) bool {
	if len(claims) == 0 {
		return false
	}
	for claimName, allowedValues := range rules {
		rawVal, ok := claims[claimName]
		if !ok || rawVal == nil {
			continue
		}
		for _, actual := range claimValues(rawVal) {
			for _, allowed := range allowedValues {
				if actual == allowed {
					return true
				}
			}
		}
	}
	return false
}

func claimValues(raw any) []string {
	switch v := raw.(type) {
	case string:
		return []string{v}
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// ValidateSchema checks that schema identifiers and repository paths stay within content/ or site/content/
// and never target protected CMS system files such as permissions.yaml or media.yaml.
func ValidateSchema(s *Schema) error {
	if s == nil {
		return fmt.Errorf("content: nil schema")
	}
	if !validSchemaNameRegex.MatchString(s.Name) {
		return fmt.Errorf("content: invalid schema name %q (must match ^[a-z0-9][a-z0-9_-]*$)", s.Name)
	}
	for _, f := range s.Fields {
		if f.Name != "" && !validFieldNameRegex.MatchString(f.Name) {
			return fmt.Errorf("content: invalid field name %q in schema %q", f.Name, s.Name)
		}
	}
	rawFolder := strings.TrimSpace(s.Folder)
	if strings.Contains(rawFolder, "..") || strings.Contains(rawFolder, "\\") {
		return fmt.Errorf("content: invalid schema folder %q", s.Folder)
	}
	cleanFolder := strings.Trim(path.Clean("/"+rawFolder), "/")
	if cleanFolder != "content" && cleanFolder != "site/content" &&
		!strings.HasPrefix(cleanFolder, "content/") && !strings.HasPrefix(cleanFolder, "site/content/") {
		return fmt.Errorf("content: schema folder %q must reside under content/ or site/content/", s.Folder)
	}
	if rawFile := strings.TrimSpace(s.File); rawFile != "" {
		if strings.Contains(rawFile, "..") || strings.Contains(rawFile, "\\") {
			return fmt.Errorf("content: invalid schema file %q", s.File)
		}
		cleanFile := strings.TrimPrefix(path.Clean("/"+rawFile), "/")
		if !strings.HasPrefix(cleanFile, "content/") && !strings.HasPrefix(cleanFile, "site/content/") {
			return fmt.Errorf("content: schema file %q must reside under content/ or site/content/", s.File)
		}
		lowFile := strings.ToLower(cleanFile)
		if !strings.HasSuffix(lowFile, ".yaml") && !strings.HasSuffix(lowFile, ".yml") {
			return fmt.Errorf("content: schema file %q must end with .yaml or .yml", s.File)
		}
	}
	if s.IsSingleton() {
		lowSingle := strings.ToLower(s.SingletonFile())
		switch lowSingle {
		case "site/content/permissions.yaml", "content/permissions.yaml",
			"site/content/permissions.yml", "content/permissions.yml",
			"site/content/media.yaml", "content/media.yaml",
			"site/content/media.yml", "content/media.yml",
			"site/content/publish-schedule.yaml", "content/publish-schedule.yaml",
			"site/content/publish-schedule.yml", "content/publish-schedule.yml":
			return fmt.Errorf("content: schema cannot target protected system file %q", s.SingletonFile())
		}
		if !strings.EqualFold(s.Name, "settings") {
			switch lowSingle {
			case "site/content/settings.yaml", "content/settings.yaml",
				"site/content/settings.yml", "content/settings.yml":
				return fmt.Errorf("content: schema cannot target built-in settings file %q", s.SingletonFile())
			}
		}
	}
	return nil
}

// ParseSchema decodes a YAML schema file.
func ParseSchema(data []byte) (*Schema, error) {
	var s Schema
	if err := yaml.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("content: parse schema: %w", err)
	}
	if s.Name == "" || s.Folder == "" {
		return nil, fmt.Errorf("content: schema missing required name or folder")
	}
	if err := ValidateSchema(&s); err != nil {
		return nil, err
	}
	return &s, nil
}

// LoadSchemas reads all *.yaml / *.yml schema files from dir, sorted by Name.
func LoadSchemas(dir string) ([]*Schema, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("content: read schemas dir %s: %w", dir, err)
	}

	var schemas []*Schema
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("content: read schema %s: %w", entry.Name(), err)
		}
		s, err := ParseSchema(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		schemas = append(schemas, s)
	}

	sort.Slice(schemas, func(i, j int) bool {
		return schemas[i].Name < schemas[j].Name
	})
	schemas = EnsureBuiltInSchemas(schemas)
	return schemas, nil
}

//go:embed settings_schema.yaml
var embeddedSettingsSchemaYAML []byte

// BuiltInSettingsSchema returns a fresh copy of the engine's built-in singleton
// settings schema (describing site/content/settings.yaml).
func BuiltInSettingsSchema() *Schema {
	sc, err := ParseSchema(embeddedSettingsSchemaYAML)
	if err != nil {
		panic(fmt.Sprintf("content: invalid embedded settings_schema.yaml: %v", err))
	}
	return sc
}

// EnsureBuiltInSchemas appends the engine's built-in settings schema when not
// already present and keeps the slice sorted by Name.
func EnsureBuiltInSchemas(schemas []*Schema) []*Schema {
	for _, sc := range schemas {
		if sc != nil && strings.EqualFold(sc.Name, "settings") {
			return schemas
		}
	}
	out := make([]*Schema, len(schemas), len(schemas)+1)
	copy(out, schemas)
	out = append(out, BuiltInSettingsSchema())
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name
	})
	return out
}

// ParseComponent decodes a YAML component definition.
func ParseComponent(data []byte) (*Component, error) {
	var c Component
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("content: parse component: %w", err)
	}
	if c.Name == "" {
		return nil, fmt.Errorf("content: component missing required name")
	}
	if c.Label == "" && len(c.Labels) == 0 {
		c.Label = c.Name
	}
	return &c, nil
}

// LoadComponents reads all *.yaml / *.yml component files from dir (supporting both
// co-located dir/<name>/<name>.yaml and legacy flat dir/*.yaml), keyed by component Name.
func LoadComponents(dir string) (map[string]*Component, error) {
	out := make(map[string]*Component)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, fmt.Errorf("content: read components dir %s: %w", dir, err)
	}

	loadFile := func(fullPath, displayName string) error {
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			return fmt.Errorf("content: read component %s: %w", displayName, err)
		}
		c, err := ParseComponent(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", displayName, err)
		}
		out[c.Name] = c
		return nil
	}

	for _, entry := range entries {
		if entry.IsDir() {
			subDir := filepath.Join(dir, entry.Name())
			subEntries, subErr := os.ReadDir(subDir)
			if subErr != nil {
				continue
			}
			for _, se := range subEntries {
				if se.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(se.Name()))
				if ext != ".yaml" && ext != ".yml" {
					continue
				}
				if err := loadFile(filepath.Join(subDir, se.Name()), entry.Name()+"/"+se.Name()); err != nil {
					return nil, err
				}
			}
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		if err := loadFile(filepath.Join(dir, entry.Name()), entry.Name()); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// LoadComponentsFromDirs loads component schemas from multiple directories in priority order
// (later directories override earlier ones, e.g. site/components overrides built-in frontend/src/components).
func LoadComponentsFromDirs(dirs ...string) (map[string]*Component, error) {
	out := make(map[string]*Component)
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		comps, err := LoadComponents(dir)
		if err != nil {
			return nil, err
		}
		for k, v := range comps {
			out[k] = v
		}
	}
	return out, nil
}
