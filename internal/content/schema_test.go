package content

import (
	"path/filepath"
	"testing"
)

func TestLoadComponents(t *testing.T) {
	comps, err := LoadComponentsFromDirs(
		filepath.Join("..", "..", "frontend", "src", "components"),
		filepath.Join("..", "..", "testdata", "site", "components"),
		filepath.Join("..", "..", "testdata", "site", "widgets"),
	)
	if err != nil {
		t.Fatalf("LoadComponentsFromDirs failed: %v", err)
	}

	if len(comps) == 0 {
		t.Fatal("expected at least one component loaded")
	}

	compMap := make(map[string]*Component)
	for _, c := range comps {
		compMap[c.Name] = c
	}

	for _, builtin := range []string{"accordion", "map", "video", "podcast", "seo", "quick_actions", "image", "file"} {
		if _, ok := compMap[builtin]; !ok {
			t.Fatalf("expected built-in component %q to be loaded from frontend/src/components", builtin)
		}
	}

	// Verify phone
	phone, ok := compMap["phone"]
	if !ok {
		t.Fatal("expected phone component to be loaded")
	}
	if len(phone.Fields) < 2 {
		t.Errorf("expected at least 2 fields on phone component, got %d", len(phone.Fields))
	}

	// Verify image
	img, ok := compMap["image"]
	if !ok {
		t.Fatal("expected image component to be loaded")
	}
	if len(img.Fields) < 2 {
		t.Errorf("expected at least 2 fields on image component, got %d", len(img.Fields))
	}

	// Verify doctor_schedule (loaded from site/widgets)
	sched, ok := compMap["doctor_schedule"]
	if !ok {
		t.Fatal("expected doctor_schedule widget to be loaded from site/widgets")
	}
	if len(sched.Fields) == 0 {
		t.Errorf("expected fields on doctor_schedule widget, got 0")
	}

	// Verify person (with nested components)
	person, ok := compMap["person"]
	if !ok {
		t.Fatal("expected person component to be loaded")
	}
	var hasNestedImage, hasNestedPhone bool
	for _, f := range person.Fields {
		if f.Type == "component" && (f.Component == "image" || f.Name == "image") {
			hasNestedImage = true
		}
		if f.Type == "component" && (f.Component == "phone" || f.Name == "phone") {
			hasNestedPhone = true
		}
	}
	if !hasNestedImage || !hasNestedPhone {
		t.Errorf("expected person component to contain nested image and phone components, got fields: %+v", person.Fields)
	}
}

func TestSchemaAllowedComponents(t *testing.T) {
	schemas, err := LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}

	var doctorSchema *Schema
	for _, s := range schemas {
		if s.Name == "doctor" {
			doctorSchema = s
			break
		}
	}
	if doctorSchema == nil {
		t.Fatal("doctor schema not found")
	}

	var bodyField *SchemaField
	for i := range doctorSchema.Fields {
		if doctorSchema.Fields[i].Name == "body" {
			bodyField = &doctorSchema.Fields[i]
			break
		}
	}
	if bodyField == nil {
		t.Fatal("body field not found on doctor schema")
	}

	if len(bodyField.Components) == 0 {
		t.Errorf("expected body field to allow components, got %v", bodyField.Components)
	}
}

func TestSiteSchemasAndComponentsHaveAllThreeLanguages(t *testing.T) {
	langs := []string{"nl", "fr", "en"}

	comps, err := LoadComponentsFromDirs(
		filepath.Join("..", "..", "frontend", "src", "components"),
		filepath.Join("..", "..", "testdata", "site", "components"),
		filepath.Join("..", "..", "testdata", "site", "widgets"),
	)
	if err != nil {
		t.Fatalf("LoadComponentsFromDirs failed: %v", err)
	}
	if len(comps) == 0 {
		t.Fatal("expected site components to be loaded")
	}

	checkField := func(owner string, f SchemaField) {
		if f.Label != "" {
			t.Errorf("%s field %q has legacy singular label %q; use labels instead", owner, f.Name, f.Label)
		}
		if f.Placeholder != "" {
			t.Errorf("%s field %q has legacy singular placeholder %q; use placeholders instead", owner, f.Name, f.Placeholder)
		}
		for _, l := range langs {
			if f.Labels[l] == "" {
				t.Errorf("%s field %q missing labels[%s]", owner, f.Name, l)
			}
			if f.LabelForLang(l) != f.Labels[l] {
				t.Errorf("%s field %q LabelForLang(%s)=%q want %q", owner, f.Name, l, f.LabelForLang(l), f.Labels[l])
			}
			if len(f.Placeholders) > 0 {
				if f.Placeholders[l] == "" {
					t.Errorf("%s field %q missing placeholders[%s]", owner, f.Name, l)
				}
				if f.PlaceholderForLang(l) != f.Placeholders[l] {
					t.Errorf("%s field %q PlaceholderForLang(%s)=%q want %q", owner, f.Name, l, f.PlaceholderForLang(l), f.Placeholders[l])
				}
			}
			for _, opt := range f.Options {
				if opt.Label != "" {
					t.Errorf("%s field %q option %q has legacy singular label %q; use labels instead", owner, f.Name, opt.Value, opt.Label)
				}
				if opt.Labels[l] == "" {
					t.Errorf("%s field %q option %q missing labels[%s]", owner, f.Name, opt.Value, l)
				}
				if got := opt.LabelForLang(""); got != opt.Labels["en"] || got == "" {
					t.Errorf("%s field %q option %q LabelForLang(\"\")=%q want %q", owner, f.Name, opt.Value, got, opt.Labels["en"])
				}
				if got := opt.LabelForLang("de"); got != opt.Labels["en"] || got == "" {
					t.Errorf("%s field %q option %q LabelForLang(\"de\")=%q want %q", owner, f.Name, opt.Value, got, opt.Labels["en"])
				}
			}
		}
		if got := f.LabelForLang(""); got != f.Labels["en"] || got == "" {
			t.Errorf("%s field %q LabelForLang(\"\")=%q want %q", owner, f.Name, got, f.Labels["en"])
		}
		if got := f.LabelForLang("de"); got != f.Labels["en"] || got == "" {
			t.Errorf("%s field %q LabelForLang(\"de\")=%q want %q", owner, f.Name, got, f.Labels["en"])
		}
		if len(f.Placeholders) > 0 {
			if got := f.PlaceholderForLang(""); got != f.Placeholders["en"] || got == "" {
				t.Errorf("%s field %q PlaceholderForLang(\"\")=%q want %q", owner, f.Name, got, f.Placeholders["en"])
			}
			if got := f.PlaceholderForLang("de"); got != f.Placeholders["en"] || got == "" {
				t.Errorf("%s field %q PlaceholderForLang(\"de\")=%q want %q", owner, f.Name, got, f.Placeholders["en"])
			}
		}
	}

	for _, c := range comps {
		if c.Label != "" {
			t.Errorf("component %q has legacy singular label %q; use labels instead", c.Name, c.Label)
		}
		for _, l := range langs {
			if c.Labels[l] == "" {
				t.Errorf("component %q missing labels[%s]", c.Name, l)
			}
			if c.LabelForLang(l) != c.Labels[l] {
				t.Errorf("component %q LabelForLang(%s)=%q want %q", c.Name, l, c.LabelForLang(l), c.Labels[l])
			}
			if c.Description != "" && c.Descriptions != nil {
				if c.Descriptions[l] == "" {
					t.Errorf("component %q missing descriptions[%s]", c.Name, l)
				}
				if c.DescriptionForLang(l) != c.Descriptions[l] {
					t.Errorf("component %q DescriptionForLang(%s)=%q want %q", c.Name, l, c.DescriptionForLang(l), c.Descriptions[l])
				}
			}
		}
		if got := c.LabelForLang(""); got != c.Labels["en"] || got == "" {
			t.Errorf("component %q LabelForLang(\"\")=%q want %q", c.Name, got, c.Labels["en"])
		}
		if got := c.LabelForLang("de"); got != c.Labels["en"] || got == "" {
			t.Errorf("component %q LabelForLang(\"de\")=%q want %q", c.Name, got, c.Labels["en"])
		}
		for _, f := range c.Fields {
			checkField("component/"+c.Name, f)
		}
	}

	schemas, err := LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	if len(schemas) == 0 {
		t.Fatal("expected site schemas to be loaded")
	}
	for _, sc := range schemas {
		if sc.Label != "" {
			t.Errorf("schema %q has legacy singular label %q; use labels instead", sc.Name, sc.Label)
		}
		for _, l := range langs {
			if sc.Labels[l] == "" {
				t.Errorf("schema %q missing labels[%s]", sc.Name, l)
			}
			if sc.LabelForLang(l) != sc.Labels[l] {
				t.Errorf("schema %q LabelForLang(%s)=%q want %q", sc.Name, l, sc.LabelForLang(l), sc.Labels[l])
			}
		}
		if got := sc.LabelForLang(""); got != sc.Labels["en"] || got == "" {
			t.Errorf("schema %q LabelForLang(\"\")=%q want %q", sc.Name, got, sc.Labels["en"])
		}
		if got := sc.LabelForLang("de"); got != sc.Labels["en"] || got == "" {
			t.Errorf("schema %q LabelForLang(\"de\")=%q want %q", sc.Name, got, sc.Labels["en"])
		}
		for _, f := range sc.Fields {
			checkField("schema/"+sc.Name, f)
		}
	}
}

func TestParseSchemaSecurityValidation(t *testing.T) {
	invalidCases := []struct {
		name string
		yaml string
	}{
		{
			name: "target permissions.yaml via singleton file",
			yaml: "name: pwn\nlabel: Pwn\nfolder: site/content\nsingleton: true\nfile: site/content/permissions.yaml\n",
		},
		{
			name: "target permissions.yaml via name and folder",
			yaml: "name: permissions\nlabel: Perms\nfolder: site/content\n",
		},
		{
			name: "target media.yaml",
			yaml: "name: med\nlabel: Media\nfolder: content\nsingleton: true\nfile: content/media.yaml\n",
		},
		{
			name: "target publish-schedule.yaml",
			yaml: "name: sched\nlabel: Sched\nfolder: site/content\nsingleton: true\nfile: site/content/publish-schedule.yaml\n",
		},
		{
			name: "target CI pipeline outside content",
			yaml: "name: ci\nlabel: CI\nfolder: site/content\nsingleton: true\nfile: .gitlab-ci.yml\n",
		},
		{
			name: "folder traversal",
			yaml: "name: doc\nlabel: Doc\nfolder: ../etc\n",
		},
		{
			name: "schema name traversal",
			yaml: "name: ../../evil\nlabel: Evil\nfolder: site/content/evil\n",
		},
		{
			name: "template injection in field name",
			yaml: "name: doc\nlabel: Doc\nfolder: site/content/doc\nfields:\n  - name: title}}\n    type: text\n",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseSchema([]byte(tc.yaml)); err == nil {
				t.Fatalf("expected ParseSchema to reject %s", tc.name)
			}
		})
	}

	validCases := []string{
		"name: doctor\nlabel: Doctor\nfolder: site/content/doctors\nfields:\n  - name: full-name\n    type: text\n",
		"name: article\nlabel: Article\nfolder: content/articles\n",
		"name: settings\nlabel: Settings\nfolder: site/content\nsingleton: true\nfile: site/content/settings.yaml\n",
	}
	for _, y := range validCases {
		if _, err := ParseSchema([]byte(y)); err != nil {
			t.Fatalf("expected valid schema to pass, got %v for:\n%s", err, y)
		}
	}
}

func TestBuiltInSettingsSchemaEmbedded(t *testing.T) {
	sc := BuiltInSettingsSchema()
	if sc == nil {
		t.Fatal("expected BuiltInSettingsSchema to return non-nil schema")
	}
	if sc.Name != "settings" || !sc.IsSingleton() || sc.SingletonFile() != "site/content/settings.yaml" {
		t.Fatalf("unexpected built-in settings schema: name=%q singleton=%v file=%q", sc.Name, sc.IsSingleton(), sc.SingletonFile())
	}

	schemas, err := LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	settingsCount := 0
	for _, s := range schemas {
		if s != nil && s.Name == "settings" {
			settingsCount++
		}
	}
	if settingsCount != 1 {
		t.Fatalf("expected LoadSchemas to auto-register built-in settings schema once, got count=%d", settingsCount)
	}

	// EnsureBuiltInSchemas must not duplicate settings if already present.
	deduped := EnsureBuiltInSchemas(schemas)
	settingsCount = 0
	for _, s := range deduped {
		if s != nil && s.Name == "settings" {
			settingsCount++
		}
	}
	if settingsCount != 1 {
		t.Fatalf("expected EnsureBuiltInSchemas not to duplicate settings, got count=%d", settingsCount)
	}
}
