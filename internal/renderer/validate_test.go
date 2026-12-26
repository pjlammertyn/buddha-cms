package renderer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buddha-cms/internal/content"
)

func TestValidateTemplateParseAndExecuteErrorsWithLineNumbers(t *testing.T) {
	tmplDir := filepath.Join("..", "..", "testdata", "site", "templates")
	r, err := New(tmplDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	// 1. Valid doctor template
	resOK := r.ValidateTemplate(tmplDir, "doctor.html", "<h1>{{.Current.Title}}</h1>\n<p>{{.Current.Field \"role\"}}</p>", nil)
	if !resOK.OK || resOK.Line != 0 {
		t.Fatalf("expected valid template, got %+v", resOK)
	}

	// 2. Parse error on line 3
	resParse := r.ValidateTemplate(tmplDir, "doctor.html", "<div>\n  <h1>{{.Current.Title}}</h1>\n  {{if .Current.Role}\n</div>", nil)
	if resParse.OK || resParse.Phase != "parse" || resParse.Line != 3 {
		t.Fatalf("expected parse error on line 3, got %+v", resParse)
	}

	// 3. Execution error on line 2 (non-existent field)
	resExec := r.ValidateTemplate(tmplDir, "doctor.html", "<h1>{{.Current.Title}}</h1>\n<p>{{.Current.DoesNotExist}}</p>", nil)
	if resExec.OK || resExec.Phase != "execute" || resExec.Line != 2 {
		t.Fatalf("expected execute error on line 2, got %+v", resExec)
	}

	// 4. Reject templates_admin path
	resAdmin := r.ValidateTemplate(tmplDir, "templates_admin/layout.html", "<html></html>", nil)
	if resAdmin.OK {
		t.Fatal("expected templates_admin path to be rejected")
	}
}

func TestValidateCSS(t *testing.T) {
	if ok, msg, _ := ValidateCSS("body { color: red; }\n/* comment */\n.card { padding: 1rem; }"); !ok {
		t.Fatalf("expected valid CSS, got %q", msg)
	}
	if ok, _, line := ValidateCSS("body {\n  color: red;\n"); ok || line != 1 {
		t.Fatalf("expected unclosed '{' on line 1, got ok=%v line=%d", ok, line)
	}
	if ok, _, line := ValidateCSS("body { color: red; }\n}"); ok || line != 2 {
		t.Fatalf("expected unexpected '}' on line 2, got ok=%v line=%d", ok, line)
	}
}

func TestValidateTemplateSchemaFields(t *testing.T) {
	tmplDir := filepath.Join("..", "..", "testdata", "site", "templates")
	schemasDir := filepath.Join("..", "..", "testdata", "site", "schemas")

	r, err := New(tmplDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(schemasDir)
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)
	site := &content.SiteData{
		Settings: content.DefaultSettings(),
		Schemas:  schemas,
	}

	// 1. All real public templates must pass schema field validation with zero false positives.
	err = filepath.WalkDir(tmplDir, func(full string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".html") {
			return walkErr
		}
		rel, err := filepath.Rel(tmplDir, full)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		raw, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		res := r.ValidateTemplate(tmplDir, rel, string(raw), site)
		if !res.OK {
			t.Errorf("expected real template %q to pass validation, got phase=%s line=%d error=%s", rel, res.Phase, res.Line, res.Error)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir failed: %v", err)
	}

	// 2. Typo in .Current.Field on detail template reports exact line and suggestion.
	resTypo := r.ValidateTemplate(tmplDir, "doctor.html", "<h1>{{.Current.Title}}</h1>\n<p>{{.Current.Field \"rol\"}}</p>", site)
	if resTypo.OK || resTypo.Phase != "schema" || resTypo.Line != 2 || !strings.Contains(resTypo.Error, `did you mean "role"`) {
		t.Fatalf("expected schema error on line 2 suggesting role, got %+v", resTypo)
	}

	// 3. Removed field from schema is caught on the exact line in the template.
	resRemoved := r.ValidateTemplate(tmplDir, "specialism.html", "<h1>{{.Current.Title}}</h1>\n<div>\n  <p>{{.Current.Field \"removed_field\"}}</p>\n</div>", site)
	if resRemoved.OK || resRemoved.Phase != "schema" || resRemoved.Line != 3 || !strings.Contains(resRemoved.Error, `"removed_field"`) {
		t.Fatalf("expected schema error on line 3 for removed_field, got %+v", resRemoved)
	}

	// 4. Typo in .Current.Image and wrong type for .Current.Image.
	resImgTypo := r.ValidateTemplate(tmplDir, "doctor.html", "{{$p := .Current.Image \"foto\"}}", site)
	if resImgTypo.OK || resImgTypo.Phase != "schema" || resImgTypo.Line != 1 || !strings.Contains(resImgTypo.Error, `did you mean "photo"`) {
		t.Fatalf("expected image typo error suggesting photo, got %+v", resImgTypo)
	}
	resImgType := r.ValidateTemplate(tmplDir, "doctor.html", "{{$p := .Current.Image \"role\"}}", site)
	if resImgType.OK || resImgType.Phase != "schema" || resImgType.Line != 1 || !strings.Contains(resImgType.Error, `expected "image"`) {
		t.Fatalf("expected image type mismatch error, got %+v", resImgType)
	}

	// 5. Typo in .Current.Related.
	resRelTypo := r.ValidateTemplate(tmplDir, "doctor.html", "{{$s := .Current.Related \"specialismz\"}}", site)
	if resRelTypo.OK || resRelTypo.Phase != "schema" || resRelTypo.Line != 1 || !strings.Contains(resRelTypo.Error, `did you mean "specialisms"`) {
		t.Fatalf("expected relation typo error suggesting specialisms, got %+v", resRelTypo)
	}

	// 6. Overview template ({{range .Items}}) validates item fields on exact line.
	var docWithOverview content.Schema
	for _, sc := range schemas {
		if sc != nil && sc.Name == "doctor" {
			docWithOverview = *sc
			docWithOverview.Overview.Enabled = true
			docWithOverview.Overview.Template = "doctors.html"
			break
		}
	}
	overviewSite := &content.SiteData{
		Settings: site.Settings,
		Schemas:  []*content.Schema{&docWithOverview},
	}
	resOverview := r.ValidateTemplate(tmplDir, "doctors.html", "<ul>\n{{range .Items}}\n  <li>{{.Field \"availabilty\"}}</li>\n{{end}}\n</ul>", overviewSite)
	if resOverview.OK || resOverview.Phase != "schema" || resOverview.Line != 3 || !strings.Contains(resOverview.Error, `did you mean "availability"`) {
		t.Fatalf("expected overview item field error on line 3, got %+v", resOverview)
	}

	// 7. Reverse relation loop in specialism.html validates doctor fields inside {{range $docs}}.
	resBacklink := r.ValidateTemplate(tmplDir, "specialism.html", "{{$docs := .Current.Related \"doctors\"}}\n{{range $docs}}\n  <p>{{.Field \"rol\"}}</p>\n{{end}}", site)
	if resBacklink.OK || resBacklink.Phase != "schema" || resBacklink.Line != 3 || !strings.Contains(resBacklink.Error, `on content type "doctor"`) {
		t.Fatalf("expected backlinked doctor field error on line 3, got %+v", resBacklink)
	}

	// 8. Block template ({{range index .Entities "doctor"}}) validates both schema name and item field.
	resBlockField := r.ValidateTemplate(tmplDir, "blocks/doctor_grid.html", "{{define \"block_doctor_grid\"}}\n{{range index .Entities \"doctor\"}}\n  <p>{{.Field \"rol\"}}</p>\n{{end}}\n{{end}}", site)
	if resBlockField.OK || resBlockField.Phase != "schema" || resBlockField.Line != 3 {
		t.Fatalf("expected block item field error on line 3, got %+v", resBlockField)
	}
	resBlockSchema := r.ValidateTemplate(tmplDir, "blocks/doctor_grid.html", "{{define \"block_doctor_grid\"}}\n{{range index .Entities \"doctr\"}}\n  <p>{{.Title}}</p>\n{{end}}\n{{end}}", site)
	if resBlockSchema.OK || resBlockSchema.Phase != "schema" || resBlockSchema.Line != 2 || !strings.Contains(resBlockSchema.Error, `did you mean "doctor"`) {
		t.Fatalf("expected block schema typo error on line 2, got %+v", resBlockSchema)
	}

	// 9. optionLabel validates both schema and field name, and multiple errors are all reported.
	multiSrc := "<h1>{{.Current.Title}}</h1>\n<p>{{.Current.Field \"rol\"}}</p>\n<p>{{optionLabel \"doctor\" \"availabilty\" \"accepting\" .Current.Lang}}</p>"
	resMulti := r.ValidateTemplate(tmplDir, "doctor.html", multiSrc, site)
	if resMulti.OK || resMulti.Phase != "schema" || len(resMulti.Issues) != 2 || resMulti.Issues[0].Line != 2 || resMulti.Issues[1].Line != 3 {
		t.Fatalf("expected 2 schema issues on lines 2 and 3, got %+v", resMulti)
	}
}

func TestValidateTemplateAbortsAboveOutputLimit(t *testing.T) {
	tmplDir := filepath.Join("..", "..", "testdata", "site", "templates")
	r, err := New(tmplDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	site := &content.SiteData{
		Settings: content.DefaultSettings(),
	}
	// Repeat a 1 KiB literal 70 times inside range over a string slice built via nested loops or literal text.
	chunk := strings.Repeat("X", 1024)
	src := strings.Repeat(chunk, 70)
	res := r.ValidateTemplate(tmplDir, "doctor.html", src, site)
	if res.OK || !strings.Contains(res.Error, errValidationOutputLimit.Error()) {
		t.Fatalf("expected output limit error (%q), got %+v", errValidationOutputLimit.Error(), res)
	}
}
