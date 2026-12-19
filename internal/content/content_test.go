package content

import (
	"strings"
	"testing"
)

func TestLoadFromFilesAndBidirectionalLink(t *testing.T) {
	files := map[string][]byte{
		"content/specialisms/cardiology-nl.md": []byte("---\nlang: nl\nurl: /specialismen/cardiologie\ntitle: Cardiologie\ncategory: Heart\nsummary: Hartzorg\n---\n\nCardiology body.\n"),
		"content/doctors/dr-jan-nl.md":         []byte("---\nlang: nl\nurl: /dokters/dr-jan\ntitle: Dr. Jan\nrole: Consultant\navailability: accepting\nspecialisms:\n  - cardiology\nphoto:\n  base: /static/uploads/dr-jan-12345678\n  widths: [400, 800]\n  alt: Dr. Jan\n---\n\nBio text.\n"),
	}

	data, err := LoadFromFiles(files)
	if err != nil {
		t.Fatalf("LoadFromFiles failed: %v", err)
	}

	doc := data.Entities["doctor"]["dr-jan-nl"]
	if doc == nil {
		t.Fatal("expected dr-jan-nl to be loaded")
	}
	if specs := doc.Related("specialisms"); len(specs) != 1 || specs[0].ID != "cardiology-nl" {
		t.Fatalf("expected forward link to cardiology-nl, got %+v", specs)
	}

	spec := data.Entities["specialism"]["cardiology-nl"]
	if spec == nil {
		t.Fatal("expected cardiology-nl to be loaded")
	}
	if docs := spec.Related("doctors"); len(docs) != 1 || docs[0].ID != "dr-jan-nl" {
		t.Fatalf("expected reverse link to dr-jan-nl, got %+v", docs)
	}

	expectedSrcSet := "/static/uploads/dr-jan-12345678/400w.webp 400w, /static/uploads/dr-jan-12345678/800w.webp 800w"
	if got := doc.Image("photo").SrcSet(); got != expectedSrcSet {
		t.Fatalf("expected srcset %q, got %q", expectedSrcSet, got)
	}
}

func TestBrokenRelationFails(t *testing.T) {
	schemas := []*Schema{
		{
			Name:   "doctor",
			Label:  "Doctor",
			Folder: "content/doctors",
			Fields: []SchemaField{
				{Name: "specialisms", Type: "multiselect", Relation: "specialisms"},
			},
		},
		{
			Name:   "specialism",
			Label:  "Specialism",
			Folder: "content/specialisms",
		},
	}
	files := map[string][]byte{
		"content/doctors/dr-jan-nl.md": []byte("---\ntitle: Dr. Jan\nspecialisms:\n  - nonexistent\n---\n\nBio.\n"),
	}

	_, err := LoadFromFilesWithSchemas(files, schemas)
	if err == nil {
		t.Fatal("expected error for broken relation")
	}
	if !strings.Contains(err.Error(), "nonexistent") {
		t.Fatalf("expected error to mention missing specialism ID, got: %v", err)
	}
}

func TestParseSchema(t *testing.T) {
	raw := []byte("name: doctor\nlabel: Doctor\nfolder: content/doctors\npermissions:\n  read:\n    roles: [cms.reader]\n  write:\n    roles: [cms.editor]\nfields:\n  - name: title\n    label: Name\n    type: text\n    required: true\n")
	s, err := ParseSchema(raw)
	if err != nil {
		t.Fatalf("ParseSchema failed: %v", err)
	}
	if s.Name != "doctor" || len(s.Fields) != 1 {
		t.Fatalf("unexpected schema: %+v", s)
	}

	readerClaims := map[string]any{"roles": []any{"cms.reader"}}
	editorClaims := map[string]any{"roles": []any{"cms.editor"}}
	otherClaims := map[string]any{"roles": []any{"guest"}}

	if !s.CanRead(readerClaims) || s.CanWrite(readerClaims) {
		t.Fatal("expected reader to have read-only access")
	}
	if !s.CanRead(editorClaims) || !s.CanWrite(editorClaims) {
		t.Fatal("expected editor to have read+write access")
	}
	if s.CanRead(otherClaims) || s.CanWrite(otherClaims) {
		t.Fatal("expected guest to have no access")
	}
}

func TestMultilingualRoutingAndMarkdownLinks(t *testing.T) {
	if got := NormalizeRoute("/dokters/sofie claes"); got != "/dokters/sofie-claes/" {
		t.Fatalf("expected /dokters/sofie-claes/, got %q", got)
	}

	files := map[string][]byte{
		"content/specialisms/cardiology-nl.md": []byte("---\nlang: nl\nurl: /specialismen/cardiologie\ntitle: Cardiologie\n---\n\nHart.\n"),
		"content/specialisms/cardiology-fr.md": []byte("---\nlang: fr\nurl: /fr/specialites/cardiologie\ntitle: Cardiologie\n---\n\nCoeur.\n"),
		"content/doctors/dr-jan-nl.md":         []byte("---\nlang: nl\nurl: /dokters/dr jan\ntitle: Dr. Jan\nspecialisms: [cardiology]\n---\n\nZie [Cardiologie](specialisms/cardiology.md).\n"),
	}

	data, err := LoadFromFiles(files)
	if err != nil {
		t.Fatalf("LoadFromFiles failed: %v", err)
	}
	doc := data.Entities["doctor"]["dr-jan-nl"]
	if doc == nil || doc.Route != "/dokters/dr-jan/" {
		t.Fatalf("unexpected doc route: %+v", doc)
	}
	if got := data.ResolveMarkdownLink("nl", "specialisms/cardiology.md"); got != "/specialismen/cardiologie/" {
		t.Fatalf("expected nl link /specialismen/cardiologie/, got %q", got)
	}
	if got := data.ResolveMarkdownLink("fr", "specialisms/cardiology.md"); got != "/fr/specialites/cardiologie/" {
		t.Fatalf("expected fr link /fr/specialites/cardiologie/, got %q", got)
	}
}

func TestNormalizeSettingsSanitizesInvalidLanguages(t *testing.T) {
	files := map[string][]byte{
		"site/content/settings.yaml": []byte("site_title: Test\ndefault_language: ../evil\nlanguages:\n  - nl\n  - ../../etc\n  - EN\n  - bad/lang\n"),
	}
	data, err := LoadFromFilesWithSchemas(files, nil)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}
	if len(data.Settings.Languages) != 2 || data.Settings.Languages[0] != "nl" || data.Settings.Languages[1] != "en" {
		t.Fatalf("expected sanitized languages [nl en], got %+v", data.Settings.Languages)
	}
	if data.Settings.DefaultLanguage != "nl" {
		t.Fatalf("expected fallback default language nl, got %q", data.Settings.DefaultLanguage)
	}
}

func TestLoadFromFilesLinksTranslationsOutsideGlobalSettingsLanguages(t *testing.T) {
	files := map[string][]byte{
		"site/content/settings.yaml":         []byte("site_title: Test\ndefault_language: nl\nlanguages:\n  - nl\n"),
		"site/content/pages/contact-nl.md":   []byte("---\nlang: nl\nurl: /contact\ntitle: Contact\n---\n\nNL\n"),
		"site/content/pages/contact-fr.md":   []byte("---\nlang: fr\nurl: /fr/contact\ntitle: Contactez-nous\n---\n\nFR\n"),
	}
	schemas := []*Schema{
		{Name: "page", Folder: "site/content/pages"},
	}
	data, err := LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}
	nlEnt := data.Entities["page"]["contact-nl"]
	frEnt := data.Entities["page"]["contact-fr"]
	if nlEnt == nil || frEnt == nil {
		t.Fatalf("expected both contact-nl and contact-fr entities, got %+v", data.Entities["page"])
	}
	if nlEnt.BaseID != "contact" || frEnt.BaseID != "contact" {
		t.Fatalf("expected shared BaseID contact, got nl=%q fr=%q", nlEnt.BaseID, frEnt.BaseID)
	}
	if nlEnt.Translations["nl"] != "/contact/" || nlEnt.Translations["fr"] != "/fr/contact/" {
		t.Fatalf("expected linked nl/fr translations, got %+v", nlEnt.Translations)
	}
}
