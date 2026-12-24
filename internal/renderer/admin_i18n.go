package renderer

import (
	"encoding/json"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// AdminLangOption describes an available admin UI language discovered from locales/admin/*.json.
type AdminLangOption struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// AdminI18n holds all loaded admin translation bundles discovered from locales/admin/*.json.
// Adding a new admin language requires only adding locales/admin/<code>.json.
type AdminI18n struct {
	bundles   map[string]map[string]string
	languages []AdminLangOption
}

// LoadAdminI18n scans dir for *.json translation files and builds an AdminI18n registry.
func LoadAdminI18n(dir string) (*AdminI18n, error) {
	reg := &AdminI18n{
		bundles: make(map[string]map[string]string),
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return reg, nil
		}
		return nil, fmt.Errorf("renderer: read admin locales dir %s: %w", dir, err)
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		code := strings.ToLower(strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())))
		if code == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, fmt.Errorf("renderer: read admin locale %s: %w", entry.Name(), err)
		}
		var dict map[string]string
		if err := json.Unmarshal(raw, &dict); err != nil {
			return nil, fmt.Errorf("renderer: parse admin locale %s: %w", entry.Name(), err)
		}
		label := strings.TrimSpace(dict["_label"])
		if label == "" {
			label = strings.ToUpper(code)
		}
		reg.bundles[code] = dict
		reg.languages = append(reg.languages, AdminLangOption{
			Code:  code,
			Label: label,
		})
	}

	sort.Slice(reg.languages, func(i, j int) bool {
		return reg.languages[i].Code < reg.languages[j].Code
	})
	return reg, nil
}

// Languages returns all discovered admin UI languages sorted by code.
func (a *AdminI18n) Languages() []AdminLangOption {
	if a == nil {
		return nil
	}
	out := make([]AdminLangOption, len(a.languages))
	copy(out, a.languages)
	return out
}

func normalizeLangCode(lang string) string {
	code := strings.ToLower(strings.TrimSpace(lang))
	if idx := strings.IndexAny(code, "-_"); idx > 0 {
		code = code[:idx]
	}
	return code
}

// MergeDir reads *.json translation files from dir and merges them into a,
// allowing site repositories (<site>/locales/*.json) to override keys or add new languages.
// Missing directories are ignored cleanly.
func (a *AdminI18n) MergeDir(dir string) error {
	if a == nil {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("renderer: read locales dir %s: %w", dir, err)
	}
	if a.bundles == nil {
		a.bundles = make(map[string]map[string]string)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		code := normalizeLangCode(strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name())))
		if code == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return fmt.Errorf("renderer: read locale %s: %w", entry.Name(), err)
		}
		var dict map[string]string
		if err := json.Unmarshal(raw, &dict); err != nil {
			return fmt.Errorf("renderer: parse locale %s: %w", entry.Name(), err)
		}
		target, exists := a.bundles[code]
		if !exists || target == nil {
			target = make(map[string]string, len(dict))
			a.bundles[code] = target
		}
		for k, v := range dict {
			target[k] = v
		}
		label := strings.TrimSpace(target["_label"])
		if label == "" {
			label = strings.ToUpper(code)
		}
		found := false
		for i := range a.languages {
			if a.languages[i].Code == code {
				a.languages[i].Label = label
				found = true
				break
			}
		}
		if !found {
			a.languages = append(a.languages, AdminLangOption{Code: code, Label: label})
		}
	}
	sort.Slice(a.languages, func(i, j int) bool {
		return a.languages[i].Code < a.languages[j].Code
	})
	return nil
}

// Has reports whether code is a loaded admin UI language.
func (a *AdminI18n) Has(code string) bool {
	if a == nil {
		return false
	}
	_, ok := a.bundles[normalizeLangCode(code)]
	return ok
}

// LookupExact looks up key only in the bundle for lang without cross-language fallback.
func (a *AdminI18n) LookupExact(lang, key string) (string, bool) {
	if a == nil || len(a.bundles) == 0 {
		return "", false
	}
	code := normalizeLangCode(lang)
	if b, ok := a.bundles[code]; ok {
		if v := strings.TrimSpace(b[key]); v != "" {
			return b[key], true
		}
	}
	return "", false
}

// Lookup looks up key in lang and falls back to English ("en") if missing.
func (a *AdminI18n) Lookup(lang, key string) (string, bool) {
	if v, ok := a.LookupExact(lang, key); ok {
		return v, true
	}
	return a.LookupExact("en", key)
}

// ResolveLang normalizes preferred to an available language code, falling back to nl -> en -> first loaded.
func (a *AdminI18n) ResolveLang(preferred string) string {
	code := normalizeLangCode(preferred)
	if a == nil || len(a.bundles) == 0 {
		if code != "" {
			return code
		}
		return "nl"
	}
	if _, ok := a.bundles[code]; ok {
		return code
	}
	for _, fallback := range []string{"nl", "en"} {
		if _, ok := a.bundles[fallback]; ok {
			return fallback
		}
	}
	return a.languages[0].Code
}

// Bundle returns the merged translation map for lang (with "en" as fallback for missing keys).
func (a *AdminI18n) Bundle(lang string) map[string]string {
	merged := make(map[string]string)
	if a == nil {
		return merged
	}
	if en, ok := a.bundles["en"]; ok {
		for k, v := range en {
			if !strings.HasPrefix(k, "_") {
				merged[k] = v
			}
		}
	}
	resolved := a.ResolveLang(lang)
	if b, ok := a.bundles[resolved]; ok {
		for k, v := range b {
			if !strings.HasPrefix(k, "_") {
				merged[k] = v
			}
		}
	}
	return merged
}

// BundleJSON returns the JSON-encoded translation map for embedding in admin HTML.
func (a *AdminI18n) BundleJSON(lang string) template.JS {
	raw, err := json.Marshal(a.Bundle(lang))
	if err != nil {
		return template.JS("{}")
	}
	// Escape </script> sequences defensively
	safe := strings.ReplaceAll(string(raw), "</", `<\/`)
	return template.JS(safe)
}

// T translates key in lang and replaces optional key/value placeholders (e.g. T("nl", "list.title", "label", "Doctor")).
func (a *AdminI18n) T(lang, key string, kv ...any) string {
	var msg string
	if a != nil {
		resolved := a.ResolveLang(lang)
		if b, ok := a.bundles[resolved]; ok && b[key] != "" {
			msg = b[key]
		} else if en, ok := a.bundles["en"]; ok && en[key] != "" {
			msg = en[key]
		}
	}
	if msg == "" {
		msg = key
	}
	for i := 0; i+1 < len(kv); i += 2 {
		placeholder := fmt.Sprintf("{%v}", kv[i])
		msg = strings.ReplaceAll(msg, placeholder, fmt.Sprint(kv[i+1]))
	}
	return msg
}
