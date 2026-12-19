package forms

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func boolPtr(b bool) *bool { return &b }

func TestParseAndValidateFormYAML(t *testing.T) {
	yamlSrc := `
id: afspraak-aanvraag
title: Afspraak aanvragen
description: Vul uw gegevens in voor een raadpleging.
submit_label: Verzenden
success_message: Bedankt voor uw aanvraag.
require_captcha: true
fields:
  - name: full_name
    label: Volledige naam
    type: text
    required: true
    max_length: 120
  - name: email
    label: E-mailadres
    type: email
    required: true
  - name: department
    label: Dienst
    type: select
    required: true
    options:
      - value: cardiologie
        label: Cardiologie
      - value: orthopedie
        label: Orthopedie
  - name: privacy_ok
    label: Ik ga akkoord met het privacybeleid
    type: checkbox
    required: true
`
	f, err := ParseYAML([]byte(yamlSrc))
	if err != nil {
		t.Fatalf("ParseYAML failed: %v", err)
	}
	if f.ID != "afspraak-aanvraag" || !f.CaptchaRequired() {
		t.Fatalf("unexpected parsed form: %+v", f)
	}

	out, err := MarshalYAML(f)
	if err != nil {
		t.Fatalf("MarshalYAML failed: %v", err)
	}
	if !strings.Contains(string(out), "id: afspraak-aanvraag") {
		t.Fatalf("expected marshaled YAML to include id, got:\n%s", string(out))
	}

	// Default CaptchaRequired when omitted
	f2 := &Form{
		ID:    "feedback-kort",
		Title: "Korte feedback",
		Fields: []Field{
			{Name: "comment", Label: "Opmerking", Type: "textarea", Required: true},
		},
	}
	if err := ValidateForm(f2); err != nil {
		t.Fatalf("ValidateForm failed: %v", err)
	}
	if !f2.CaptchaRequired() {
		t.Fatal("expected CaptchaRequired to default to true")
	}

	// Invalid definitions
	badID := &Form{ID: "Bad ID!", Title: "Bad", Fields: []Field{{Name: "a", Label: "A", Type: "text"}}}
	if err := ValidateForm(badID); err == nil {
		t.Fatal("expected error for invalid form id")
	}
	missingOpts := &Form{ID: "test-select", Title: "Test", Fields: []Field{{Name: "choice", Label: "Keuze", Type: "select"}}}
	if err := ValidateForm(missingOpts); err == nil {
		t.Fatal("expected error for select field without options")
	}
	dupField := &Form{
		ID:    "dup-fields",
		Title: "Dup",
		Fields: []Field{
			{Name: "name", Label: "Naam", Type: "text"},
			{Name: "Name", Label: "Naam 2", Type: "text"},
		},
	}
	if err := ValidateForm(dupField); err == nil {
		t.Fatal("expected error for duplicate field names")
	}
}

func TestValidateSubmissionAllTypesAndUnknownStripping(t *testing.T) {
	f := &Form{
		ID:             "intake-form",
		Title:          "Intake",
		RequireCaptcha: boolPtr(false),
		Fields: []Field{
			{Name: "name", Label: "Naam", Type: "text", Required: true, MaxLength: 50},
			{Name: "email", Label: "E-mail", Type: "email", Required: true},
			{Name: "phone", Label: "Telefoon", Type: "tel"},
			{Name: "age", Label: "Leeftijd", Type: "number", Required: true},
			{Name: "visit_date", Label: "Datum", Type: "date", Required: true},
			{Name: "notes", Label: "Opmerkingen", Type: "textarea"},
			{Name: "campus", Label: "Campus", Type: "radio", Required: true, Options: []Option{{Value: "riv", Label: "Riverton"}}},
			{Name: "dept", Label: "Dienst", Type: "select", Required: true, Options: []Option{{Value: "cardio", Label: "Cardiologie"}}},
			{Name: "consent", Label: "Akkoord", Type: "checkbox", Required: true},
			{Name: "topics", Label: "Onderwerpen", Type: "checkbox", Required: true, Options: []Option{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}}},
		},
	}

	cleaned, err := ValidateSubmission(f, map[string]any{
		"name":       "  Jan Peeters ",
		"email":      "jan@example.be",
		"phone":      "+1 555 0100",
		"age":        "42",
		"visit_date": "2026-12-20",
		"notes":      "Graag in de voormiddag.",
		"campus":     "riv",
		"dept":       "cardio",
		"consent":    true,
		"topics":     []any{"a", "a", "b"},
		"injected":   "should-be-dropped",
	})
	if err != nil {
		t.Fatalf("expected valid submission, got error: %v", err)
	}
	if _, exists := cleaned["injected"]; exists {
		t.Fatal("expected unknown field 'injected' to be stripped")
	}
	if cleaned["name"] != "Jan Peeters" {
		t.Fatalf("expected trimmed name, got %v", cleaned["name"])
	}
	topics, ok := cleaned["topics"].([]string)
	if !ok || len(topics) != 2 || topics[0] != "a" || topics[1] != "b" {
		t.Fatalf("expected deduplicated topics [a b], got %#v", cleaned["topics"])
	}

	// Failure cases
	cases := []struct {
		name string
		raw  map[string]any
	}{
		{"missing required text", map[string]any{"email": "a@b.be", "age": "10", "visit_date": "2026-12-20", "campus": "riv", "dept": "cardio", "consent": true, "topics": []string{"a"}}},
		{"bad email", map[string]any{"name": "A", "email": "not-an-email", "age": "10", "visit_date": "2026-12-20", "campus": "riv", "dept": "cardio", "consent": true, "topics": []string{"a"}}},
		{"bad number", map[string]any{"name": "A", "email": "a@b.be", "age": "abc", "visit_date": "2026-12-20", "campus": "riv", "dept": "cardio", "consent": true, "topics": []string{"a"}}},
		{"bad date", map[string]any{"name": "A", "email": "a@b.be", "age": "10", "visit_date": "20-12-2026", "campus": "riv", "dept": "cardio", "consent": true, "topics": []string{"a"}}},
		{"invalid option", map[string]any{"name": "A", "email": "a@b.be", "age": "10", "visit_date": "2026-12-20", "campus": "riv", "dept": "unknown", "consent": true, "topics": []string{"a"}}},
		{"unchecked required bool", map[string]any{"name": "A", "email": "a@b.be", "age": "10", "visit_date": "2026-12-20", "campus": "riv", "dept": "cardio", "consent": false, "topics": []string{"a"}}},
		{"invalid multi checkbox option", map[string]any{"name": "A", "email": "a@b.be", "age": "10", "visit_date": "2026-12-20", "campus": "riv", "dept": "cardio", "consent": true, "topics": []string{"z"}}},
	}
	for _, tc := range cases {
		if _, err := ValidateSubmission(f, tc.raw); err == nil {
			t.Fatalf("case %q: expected validation error, got nil", tc.name)
		}
	}
}

func TestExportDirToJSON(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dst := filepath.Join(tmp, "dst")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "stale.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "contact.yaml"), []byte("id: contact\ntitle: Contact\nfields:\n  - name: name\n    label: Naam\n    type: text\n    required: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	count, err := ExportDirToJSON(src, dst)
	if err != nil {
		t.Fatalf("ExportDirToJSON failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 exported form, got %d", count)
	}
	if _, err := os.Stat(filepath.Join(dst, "contact.json")); err != nil {
		t.Fatalf("expected contact.json in dst: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "stale.json")); !os.IsNotExist(err) {
		t.Fatal("expected stale.json to be removed")
	}
}

func TestSiteContactFormYAML(t *testing.T) {
	formsMap, err := LoadDir(filepath.Join("..", "..", "testdata", "site", "forms"))
	if err != nil {
		t.Fatalf("LoadDir testdata/site/forms failed: %v", err)
	}
	f, ok := formsMap["contact"]
	if !ok {
		t.Fatalf("expected contact form in testdata/site/forms, got keys %v", formsMap)
	}
	if !f.CaptchaRequired() || len(f.Fields) != 3 {
		t.Fatalf("unexpected contact form definition: %+v", f)
	}
}
