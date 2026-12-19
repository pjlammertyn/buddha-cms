package forms

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

var (
	validFormIDRegex    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,63}$`)
	validFieldNameRegex = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)
)

// AllowedFieldTypes lists the supported generic form field types.
var AllowedFieldTypes = map[string]bool{
	"text":     true,
	"email":    true,
	"tel":      true,
	"number":   true,
	"date":     true,
	"textarea": true,
	"select":   true,
	"radio":    true,
	"checkbox": true,
}

// Option represents a selectable choice for select, radio, or multi-checkbox fields.
type Option struct {
	Value string `yaml:"value" json:"value"`
	Label string `yaml:"label" json:"label"`
}

// Field describes a single field inside a Form definition.
type Field struct {
	Name        string   `yaml:"name" json:"name"`
	Label       string   `yaml:"label" json:"label"`
	Type        string   `yaml:"type" json:"type"`
	Required    bool     `yaml:"required,omitempty" json:"required,omitempty"`
	Placeholder string   `yaml:"placeholder,omitempty" json:"placeholder,omitempty"`
	HelpText    string   `yaml:"help_text,omitempty" json:"help_text,omitempty"`
	MaxLength   int      `yaml:"max_length,omitempty" json:"max_length,omitempty"`
	Options     []Option `yaml:"options,omitempty" json:"options,omitempty"`
}

// Form represents a generic form configuration stored in site/forms/<id>.yaml.
type Form struct {
	ID             string  `yaml:"id" json:"id"`
	Title          string  `yaml:"title" json:"title"`
	Description    string  `yaml:"description,omitempty" json:"description,omitempty"`
	SubmitLabel    string  `yaml:"submit_label,omitempty" json:"submit_label,omitempty"`
	SuccessMessage string  `yaml:"success_message,omitempty" json:"success_message,omitempty"`
	RequireCaptcha *bool   `yaml:"require_captcha,omitempty" json:"require_captcha,omitempty"`
	Fields         []Field `yaml:"fields" json:"fields"`
}

// CaptchaRequired reports whether ALTCHA proof-of-work verification is required (default true).
func (f *Form) CaptchaRequired() bool {
	if f == nil || f.RequireCaptcha == nil {
		return true
	}
	return *f.RequireCaptcha
}

// ValidFormID reports whether id is a valid kebab-case form identifier (2..64 chars).
func ValidFormID(id string) bool {
	return validFormIDRegex.MatchString(strings.TrimSpace(id))
}

// ValidFieldName reports whether name is a valid form field key.
func ValidFieldName(name string) bool {
	return validFieldNameRegex.MatchString(strings.TrimSpace(name))
}

// ParseYAML decodes and validates a YAML form definition.
func ParseYAML(data []byte) (*Form, error) {
	var f Form
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("forms: parse yaml: %w", err)
	}
	normalizeForm(&f)
	if err := ValidateForm(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

// ParseJSON decodes and validates a JSON form definition.
func ParseJSON(data []byte) (*Form, error) {
	var f Form
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("forms: parse json: %w", err)
	}
	normalizeForm(&f)
	if err := ValidateForm(&f); err != nil {
		return nil, err
	}
	return &f, nil
}

// MarshalYAML validates and encodes a form definition as YAML.
func MarshalYAML(f *Form) ([]byte, error) {
	if f == nil {
		return nil, errors.New("forms: form is nil")
	}
	normalizeForm(f)
	if err := ValidateForm(f); err != nil {
		return nil, err
	}
	return yaml.Marshal(f)
}

func normalizeForm(f *Form) {
	if f == nil {
		return
	}
	f.ID = strings.TrimSpace(f.ID)
	f.Title = strings.TrimSpace(f.Title)
	f.Description = strings.TrimSpace(f.Description)
	f.SubmitLabel = strings.TrimSpace(f.SubmitLabel)
	f.SuccessMessage = strings.TrimSpace(f.SuccessMessage)
	for i := range f.Fields {
		fld := &f.Fields[i]
		fld.Name = strings.TrimSpace(fld.Name)
		fld.Label = strings.TrimSpace(fld.Label)
		fld.Type = strings.ToLower(strings.TrimSpace(fld.Type))
		fld.Placeholder = strings.TrimSpace(fld.Placeholder)
		fld.HelpText = strings.TrimSpace(fld.HelpText)
		for j := range fld.Options {
			opt := &fld.Options[j]
			opt.Value = strings.TrimSpace(opt.Value)
			opt.Label = strings.TrimSpace(opt.Label)
			if opt.Value == "" && opt.Label != "" {
				opt.Value = opt.Label
			}
			if opt.Label == "" && opt.Value != "" {
				opt.Label = opt.Value
			}
		}
	}
}

// ValidateForm checks structural and semantic constraints on f.
func ValidateForm(f *Form) error {
	if f == nil {
		return errors.New("forms: form is nil")
	}
	normalizeForm(f)
	if !ValidFormID(f.ID) {
		return errors.New("forms: invalid form id (must match ^[a-z0-9][a-z0-9-]{1,63}$)")
	}
	if f.Title == "" || len([]rune(f.Title)) > 160 {
		return errors.New("forms: title is required (max 160 characters)")
	}
	if len(f.Fields) == 0 || len(f.Fields) > 50 {
		return errors.New("forms: form must define between 1 and 50 fields")
	}

	seen := make(map[string]bool, len(f.Fields))
	for i, fld := range f.Fields {
		if !ValidFieldName(fld.Name) {
			return fmt.Errorf("forms: field %d has invalid name %q", i+1, fld.Name)
		}
		lowerName := strings.ToLower(fld.Name)
		if seen[lowerName] {
			return fmt.Errorf("forms: duplicate field name %q", fld.Name)
		}
		seen[lowerName] = true

		if !AllowedFieldTypes[fld.Type] {
			return fmt.Errorf("forms: field %q has unsupported type %q", fld.Name, fld.Type)
		}
		if fld.Label == "" || len([]rune(fld.Label)) > 200 {
			return fmt.Errorf("forms: field %q requires a label (max 200 characters)", fld.Name)
		}
		if fld.MaxLength < 0 || fld.MaxLength > 10000 {
			return fmt.Errorf("forms: field %q max_length must be between 0 and 10000", fld.Name)
		}
		if fld.Type == "select" || fld.Type == "radio" {
			if len(fld.Options) == 0 {
				return fmt.Errorf("forms: field %q of type %s requires at least one option", fld.Name, fld.Type)
			}
		}
		for j, opt := range fld.Options {
			if opt.Value == "" || opt.Label == "" {
				return fmt.Errorf("forms: field %q option %d must have a value and label", fld.Name, j+1)
			}
		}
	}
	return nil
}

func isValidEmail(email string) bool {
	if email == "" || len(email) > 254 || strings.ContainsAny(email, " \t\r\n") {
		return false
	}
	at := strings.IndexByte(email, '@')
	if at <= 0 || at == len(email)-1 {
		return false
	}
	domain := email[at+1:]
	dot := strings.IndexByte(domain, '.')
	return dot > 0 && dot < len(domain)-1
}

// ValidateSubmission validates and normalizes raw submission fields against f.
// Unknown keys not declared in f.Fields are dropped.
func ValidateSubmission(f *Form, raw map[string]any) (map[string]any, error) {
	if f == nil {
		return nil, errors.New("forms: form is nil")
	}
	if raw == nil {
		raw = map[string]any{}
	}
	cleaned := make(map[string]any, len(f.Fields))

	for _, fld := range f.Fields {
		val, exists := raw[fld.Name]
		switch fld.Type {
		case "checkbox":
			if len(fld.Options) == 0 {
				b, ok := parseBoolValue(val)
				if !exists {
					b = false
					ok = true
				}
				if !ok {
					return nil, fmt.Errorf("Veld %q heeft een ongeldige waarde.", fld.Label)
				}
				if fld.Required && !b {
					return nil, fmt.Errorf("Veld %q is verplicht.", fld.Label)
				}
				cleaned[fld.Name] = b
				continue
			}

			selected, ok := parseStringSlice(val)
			if !exists || val == nil {
				selected = []string{}
				ok = true
			}
			if !ok {
				return nil, fmt.Errorf("Veld %q heeft een ongeldige selectie.", fld.Label)
			}
			allowed := make(map[string]bool, len(fld.Options))
			for _, opt := range fld.Options {
				allowed[opt.Value] = true
			}
			dedup := make([]string, 0, len(selected))
			seen := make(map[string]bool, len(selected))
			for _, item := range selected {
				if !allowed[item] {
					return nil, fmt.Errorf("Ongeldige keuze voor veld %q.", fld.Label)
				}
				if !seen[item] {
					seen[item] = true
					dedup = append(dedup, item)
				}
			}
			if fld.Required && len(dedup) == 0 {
				return nil, fmt.Errorf("Selecteer minstens één optie voor %q.", fld.Label)
			}
			cleaned[fld.Name] = dedup

		default:
			strVal := ""
			if exists && val != nil {
				switch v := val.(type) {
				case string:
					strVal = strings.TrimSpace(v)
				case float64, int, int64, bool:
					strVal = strings.TrimSpace(fmt.Sprint(v))
				default:
					return nil, fmt.Errorf("Veld %q heeft een ongeldige waarde.", fld.Label)
				}
			}

			if strVal == "" {
				if fld.Required {
					return nil, fmt.Errorf("Veld %q is verplicht.", fld.Label)
				}
				cleaned[fld.Name] = ""
				continue
			}

			maxLen := fld.MaxLength
			if maxLen <= 0 {
				if fld.Type == "textarea" {
					maxLen = 4000
				} else {
					maxLen = 500
				}
			}
			if len([]rune(strVal)) > maxLen {
				return nil, fmt.Errorf("Veld %q overschrijdt de maximale lengte (%d tekens).", fld.Label, maxLen)
			}

			switch fld.Type {
			case "email":
				if !isValidEmail(strVal) {
					return nil, fmt.Errorf("Gelieve een geldig e-mailadres op te geven voor %q.", fld.Label)
				}
			case "number":
				if _, err := strconv.ParseFloat(strVal, 64); err != nil {
					return nil, fmt.Errorf("Veld %q moet een geldig getal zijn.", fld.Label)
				}
			case "date":
				if _, err := time.Parse("2006-01-02", strVal); err != nil {
					return nil, fmt.Errorf("Veld %q moet een geldige datum zijn (JJJJ-MM-DD).", fld.Label)
				}
			case "select", "radio":
				validOpt := false
				for _, opt := range fld.Options {
					if opt.Value == strVal {
						validOpt = true
						break
					}
				}
				if !validOpt {
					return nil, fmt.Errorf("Ongeldige keuze voor veld %q.", fld.Label)
				}
			}

			cleaned[fld.Name] = strVal
		}
	}

	return cleaned, nil
}

func parseBoolValue(v any) (bool, bool) {
	switch tv := v.(type) {
	case nil:
		return false, true
	case bool:
		return tv, true
	case string:
		s := strings.ToLower(strings.TrimSpace(tv))
		switch s {
		case "", "false", "0", "no", "nee":
			return false, true
		case "true", "1", "yes", "ja", "on":
			return true, true
		default:
			return false, false
		}
	default:
		return false, false
	}
}

func parseStringSlice(v any) ([]string, bool) {
	switch tv := v.(type) {
	case nil:
		return []string{}, true
	case []string:
		out := make([]string, 0, len(tv))
		for _, item := range tv {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		return out, true
	case []any:
		out := make([]string, 0, len(tv))
		for _, rawItem := range tv {
			s, ok := rawItem.(string)
			if !ok {
				return nil, false
			}
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out, true
	case string:
		if trimmed := strings.TrimSpace(tv); trimmed != "" {
			return []string{trimmed}, true
		}
		return []string{}, true
	default:
		return nil, false
	}
}

// LoadDir reads all valid form definitions (.yaml, .yml, .json) from dir.
// Missing directories return an empty map without error.
func LoadDir(dir string) (map[string]*Form, error) {
	out := make(map[string]*Form)
	if strings.TrimSpace(dir) == "" {
		return out, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, fmt.Errorf("forms: read dir %s: %w", dir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".yaml" && ext != ".yml" && ext != ".json" {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(dir, name))
		if readErr != nil {
			return nil, fmt.Errorf("forms: read %s: %w", name, readErr)
		}
		var (
			form     *Form
			parseErr error
		)
		if ext == ".json" {
			form, parseErr = ParseJSON(raw)
		} else {
			form, parseErr = ParseYAML(raw)
		}
		if parseErr != nil {
			return nil, fmt.Errorf("forms: %s: %w", name, parseErr)
		}
		out[form.ID] = form
	}
	return out, nil
}

// ExportDirToJSON parses all forms from srcDir, writes <id>.json files to dstDir,
// and removes stale .json files in dstDir that no longer exist in srcDir.
func ExportDirToJSON(srcDir, dstDir string) (int, error) {
	loaded, err := LoadDir(srcDir)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return 0, fmt.Errorf("forms: mkdir %s: %w", dstDir, err)
	}

	expected := make(map[string]bool, len(loaded))
	ids := make([]string, 0, len(loaded))
	for id := range loaded {
		ids = append(ids, id)
		expected[id+".json"] = true
	}
	sort.Strings(ids)

	for _, id := range ids {
		b, err := json.MarshalIndent(loaded[id], "", "  ")
		if err != nil {
			return 0, fmt.Errorf("forms: marshal %s: %w", id, err)
		}
		b = append(b, '\n')
		if err := os.WriteFile(filepath.Join(dstDir, id+".json"), b, 0o644); err != nil {
			return 0, fmt.Errorf("forms: write %s.json: %w", id, err)
		}
	}

	if existing, err := os.ReadDir(dstDir); err == nil {
		for _, entry := range existing {
			if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
				continue
			}
			if !expected[entry.Name()] {
				_ = os.Remove(filepath.Join(dstDir, entry.Name()))
			}
		}
	}

	return len(ids), nil
}
