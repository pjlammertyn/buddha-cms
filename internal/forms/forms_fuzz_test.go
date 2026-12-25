package forms

import (
	"encoding/json"
	"testing"
)

func FuzzValidateSubmission(f *testing.F) {
	form := &Form{
		ID:    "contact",
		Title: "Contact",
		Fields: []Field{
			{Name: "name", Label: "Name", Type: "text", Required: true, MaxLength: 80},
			{Name: "email", Label: "Email", Type: "email", Required: true},
			{Name: "age", Label: "Age", Type: "number"},
			{Name: "date", Label: "Date", Type: "date"},
			{Name: "topic", Label: "Topic", Type: "select", Options: []Option{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}}},
			{Name: "channel", Label: "Channel", Type: "radio", Options: []Option{{Value: "mail", Label: "Mail"}}},
			{Name: "consent", Label: "Consent", Type: "checkbox"},
			{Name: "tags", Label: "Tags", Type: "checkbox", Options: []Option{{Value: "x", Label: "X"}, {Value: "y", Label: "Y"}}},
		},
	}
	allowed := make(map[string]bool, len(form.Fields))
	for _, fld := range form.Fields {
		allowed[fld.Name] = true
	}

	seeds := [][]byte{
		[]byte(`{"name":"Alice","email":"alice@example.org","age":"42","date":"2026-01-01","topic":"a","channel":"mail","consent":true,"tags":["x"],"extra":"drop-me"}`),
		[]byte(`{"name":"","email":"bad","consent":"invalid","tags":[123]}`),
		[]byte(`{}`),
		[]byte(`{"nested":{"a":1}}`),
	}
	for _, s := range seeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 16<<10 {
			return
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			return
		}
		cleaned, err := ValidateSubmission(form, raw)
		if err != nil {
			return
		}
		for k := range cleaned {
			if !allowed[k] {
				t.Fatalf("ValidateSubmission leaked unknown key %q", k)
			}
		}
	})
}
