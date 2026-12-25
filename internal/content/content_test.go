package content

import (
	"fmt"
	"reflect"
	"sort"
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

func TestSchemaCanWriteFailsClosedWhenWritePermissionsMissingOrEmpty(t *testing.T) {
	reader := map[string]any{"roles": []any{"cms.reader"}}
	editor := map[string]any{"roles": []any{"cms.editor"}}
	admin := map[string]any{"roles": []any{"cms.admin"}}

	// 1. Nil *Schema denies both read and write.
	var nilSchema *Schema
	if nilSchema.CanRead(admin) || nilSchema.CanWrite(admin) {
		t.Fatal("expected nil schema to deny read and write")
	}

	// 2. Schema omitting permissions: entirely allows read for signed-in claims, denies write for all.
	noPerms, err := ParseSchema([]byte("name: page\nlabel: Page\nfolder: content/pages\nfields:\n  - name: title\n    label: Title\n    type: text\n"))
	if err != nil {
		t.Fatalf("ParseSchema noPerms failed: %v", err)
	}
	for _, claims := range []map[string]any{reader, editor, admin, nil} {
		if !noPerms.CanRead(claims) {
			t.Fatalf("expected read allowed when both read and write omitted for %+v", claims)
		}
		if noPerms.CanWrite(claims) {
			t.Fatalf("expected write denied when permissions omitted for %+v", claims)
		}
	}

	// 3. Schema with permissions.read only allows matching readers, denies write for all.
	readOnly, err := ParseSchema([]byte("name: page\nlabel: Page\nfolder: content/pages\npermissions:\n  read:\n    roles: [cms.reader]\nfields:\n  - name: title\n    label: Title\n    type: text\n"))
	if err != nil {
		t.Fatalf("ParseSchema readOnly failed: %v", err)
	}
	if !readOnly.CanRead(reader) {
		t.Fatal("expected cms.reader allowed to read")
	}
	for _, claims := range []map[string]any{reader, editor, admin, nil} {
		if readOnly.CanWrite(claims) {
			t.Fatalf("expected write denied when permissions.write omitted for %+v", claims)
		}
	}

	// 4. Explicit empty write maps/slices still deny write for all.
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"empty_map", "name: page\nlabel: Page\nfolder: content/pages\npermissions:\n  write: {}\nfields:\n  - name: title\n    label: Title\n    type: text\n"},
		{"empty_roles_slice", "name: page\nlabel: Page\nfolder: content/pages\npermissions:\n  write:\n    roles: []\nfields:\n  - name: title\n    label: Title\n    type: text\n"},
	} {
		sc, err := ParseSchema([]byte(tc.raw))
		if err != nil {
			t.Fatalf("ParseSchema %s failed: %v", tc.name, err)
		}
		for _, claims := range []map[string]any{reader, editor, admin, nil} {
			if sc.CanWrite(claims) {
				t.Fatalf("%s: expected write denied for %+v", tc.name, claims)
			}
		}
	}
}

func TestValidateSchemaBlocksSecondSettingsSingleton(t *testing.T) {
	for _, raw := range []string{
		"name: siteconfig\nlabel: Site Config\nfolder: site/content\nsingleton: true\nfile: site/content/settings.yaml\nfields:\n  - name: site_title\n    type: text\n",
		"name: siteconfig\nlabel: Site Config\nfolder: content\nsingleton: true\nfile: content/settings.yml\nfields:\n  - name: site_title\n    type: text\n",
	} {
		if _, err := ParseSchema([]byte(raw)); err == nil {
			t.Fatalf("expected non-settings singleton targeting settings.yaml rejected:\n%s", raw)
		}
	}
	if _, err := ParseSchema([]byte("name: settings\nlabel: Settings\nfolder: site/content\nsingleton: true\nfile: site/content/settings.yaml\nfields:\n  - name: site_title\n    type: text\n")); err != nil {
		t.Fatalf("expected built-in settings schema allowed, got %v", err)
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

func snapshotSiteGraph(s *SiteData) (routes map[string]string, lists map[string][]string, translations map[string]map[string]string, relations map[string]map[string][]string, backlinks map[string]map[string][]string) {
	routes = make(map[string]string, len(s.Routes))
	for r, e := range s.Routes {
		routes[r] = e.Type + ":" + e.ID
	}
	lists = make(map[string][]string, len(s.EntityLists))
	translations = make(map[string]map[string]string)
	relations = make(map[string]map[string][]string)
	backlinks = make(map[string]map[string][]string)
	for typ, es := range s.EntityLists {
		ids := make([]string, len(es))
		for i, e := range es {
			ids[i] = e.ID
			key := typ + ":" + e.ID
			if len(e.Translations) > 0 {
				tc := make(map[string]string, len(e.Translations))
				for l, r := range e.Translations {
					tc[l] = r
				}
				translations[key] = tc
			}
			if len(e.Relations) > 0 {
				rm := make(map[string][]string)
				for f, list := range e.Relations {
					if len(list) == 0 {
						continue
					}
					vals := make([]string, len(list))
					for j, t := range list {
						vals[j] = t.Type + ":" + t.ID
					}
					rm[f] = vals
				}
				if len(rm) > 0 {
					relations[key] = rm
				}
			}
			if len(e.Backlinks) > 0 {
				bm := make(map[string][]string)
				for k, list := range e.Backlinks {
					if len(list) == 0 {
						continue
					}
					vals := make([]string, len(list))
					for j, t := range list {
						vals[j] = t.Type + ":" + t.ID
					}
					sort.Strings(vals)
					bm[k] = vals
				}
				if len(bm) > 0 {
					backlinks[key] = bm
				}
			}
		}
		lists[typ] = ids
	}
	return routes, lists, translations, relations, backlinks
}

func assertSiteGraphsEqual(t *testing.T, step string, got, want *SiteData) {
	t.Helper()
	gR, gL, gT, gRel, gB := snapshotSiteGraph(got)
	wR, wL, wT, wRel, wB := snapshotSiteGraph(want)
	if !reflect.DeepEqual(gR, wR) {
		t.Fatalf("%s: Routes mismatch:\ngot:  %v\nwant: %v", step, gR, wR)
	}
	if !reflect.DeepEqual(gL, wL) {
		t.Fatalf("%s: EntityLists mismatch:\ngot:  %v\nwant: %v", step, gL, wL)
	}
	if !reflect.DeepEqual(gT, wT) {
		t.Fatalf("%s: Translations mismatch:\ngot:  %v\nwant: %v", step, gT, wT)
	}
	if !reflect.DeepEqual(gRel, wRel) {
		t.Fatalf("%s: Relations mismatch:\ngot:  %v\nwant: %v", step, gRel, wRel)
	}
	if !reflect.DeepEqual(gB, wB) {
		t.Fatalf("%s: Backlinks mismatch:\ngot:  %v\nwant: %v", step, gB, wB)
	}
}

func TestIncrementalUpsertAndDeleteEquivalence(t *testing.T) {
	schemas := []*Schema{
		{
			Name:   "page",
			Label:  "Page",
			Folder: "site/content/pages",
			Sort:   SchemaSortConfig{Field: "title", Order: "asc"},
			Fields: []SchemaField{
				{Name: "title", Type: "text"},
				{Name: "related_pages", Type: "multiselect", Relation: "page"},
			},
		},
		{
			Name:   "specialism",
			Label:  "Specialism",
			Folder: "site/content/specialisms",
			Sort:   SchemaSortConfig{Field: "title", Order: "asc"},
			Fields: []SchemaField{{Name: "title", Type: "text"}},
		},
		{
			Name:   "doctor",
			Label:  "Doctor",
			Folder: "site/content/doctors",
			Sort:   SchemaSortConfig{Field: "order", Order: "desc"},
			Fields: []SchemaField{
				{Name: "title", Type: "text"},
				{Name: "order", Type: "text"},
				{Name: "specialisms", Type: "multiselect", Relation: "specialisms"},
				{Name: "colleagues", Type: "multiselect", Relation: "doctor"},
			},
		},
	}

	files := map[string][]byte{
		"site/content/settings.yaml":              []byte("site_title: Clinic\ndefault_language: nl\nlanguages: [nl, fr, en]\n"),
		"site/content/specialisms/cardio.md":      []byte("---\nlang: nl\ntitle: Cardio Base\nurl: /specialismen/cardio-base/\n---\nBase\n"),
		"site/content/specialisms/cardio-fr.md":   []byte("---\nlang: fr\ntitle: Cardiologie FR\nurl: /fr/specialites/cardio/\n---\nFR\n"),
		"site/content/doctors/dr-jan-nl.md":       []byte("---\nlang: nl\ntitle: Dr. Jan\norder: \"10\"\nurl: /dokters/jan/\nspecialisms: [cardio]\n---\nJan\n"),
		"site/content/doctors/dr-jan-fr.md":       []byte("---\nlang: fr\ntitle: Dr. Jan FR\norder: \"10\"\nurl: /fr/medecins/jan/\nspecialisms: [cardio]\n---\nJan FR\n"),
		"site/content/pages/home-nl.md":           []byte("---\nlang: nl\ntitle: Home\nurl: /\n---\nHome\n"),
	}

	inc, err := LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("initial LoadFromFilesWithSchemas: %v", err)
	}
	baseR, baseL, baseT, baseRel, baseB := snapshotSiteGraph(inc)

	applyUpsert := func(step, p string, raw []byte, sc *Schema) {
		t.Helper()
		ent, err := inc.ValidateEntityUpsert(p, raw, sc)
		if err != nil {
			t.Fatalf("%s: ValidateEntityUpsert: %v", step, err)
		}
		next, err := inc.WithUpsertedEntity(ent, sc)
		if err != nil {
			t.Fatalf("%s: WithUpsertedEntity: %v", step, err)
		}
		files[p] = raw
		want, err := LoadFromFilesWithSchemas(files, schemas)
		if err != nil {
			t.Fatalf("%s: full reload: %v", step, err)
		}
		assertSiteGraphsEqual(t, step, next, want)
		inc = next
	}

	applyDelete := func(step, p string) {
		t.Helper()
		next, deleted, err := inc.WithDeletedEntity(p)
		if err != nil {
			t.Fatalf("%s: WithDeletedEntity: %v", step, err)
		}
		if !deleted {
			t.Fatalf("%s: expected entity at %s to be deleted", step, p)
		}
		delete(files, p)
		want, err := LoadFromFilesWithSchemas(files, schemas)
		if err != nil {
			t.Fatalf("%s: full reload: %v", step, err)
		}
		assertSiteGraphsEqual(t, step, next, want)
		inc = next
	}

	origSnapshot := inc
	baseR, baseL, baseT, baseRel, baseB = snapshotSiteGraph(origSnapshot)

	// 1. Insert new doctor with self-reference and colleague relation.
	applyUpsert("insert-dr-eva", "site/content/doctors/dr-eva-nl.md",
		[]byte("---\nlang: nl\ntitle: Dr. Eva\norder: \"20\"\nurl: /dokters/eva/\nspecialisms: [cardio]\ncolleagues: [dr-jan, dr-eva]\n---\nEva\n"),
		schemas[2])

	// 2. Verify original snapshot remained completely immutable.
	gotR, gotL, gotT, gotRel, gotB := snapshotSiteGraph(origSnapshot)
	if !reflect.DeepEqual(gotR, baseR) || !reflect.DeepEqual(gotL, baseL) ||
		!reflect.DeepEqual(gotT, baseT) || !reflect.DeepEqual(gotRel, baseRel) ||
		!reflect.DeepEqual(gotB, baseB) {
		t.Fatalf("original SiteData snapshot was mutated after WithUpsertedEntity")
	}

	// 3. Update existing entity title, sort order, route, and mutual relation.
	applyUpsert("update-dr-jan", "site/content/doctors/dr-jan-nl.md",
		[]byte("---\nlang: nl\ntitle: Dr. Jan Updated\norder: \"30\"\nurl: /dokters/jan-updated/\nspecialisms: [cardio]\ncolleagues: [dr-eva]\n---\nJan v2\n"),
		schemas[2])

	// 4. Insert localized specialism shadowing base fallback ("cardio" -> "cardio-nl").
	applyUpsert("shadow-cardio-nl", "site/content/specialisms/cardio-nl.md",
		[]byte("---\nlang: nl\ntitle: Cardiologie NL\nurl: /specialismen/cardio/\n---\nNL\n"),
		schemas[1])

	// 5. Delete localized specialism reverting nl doctors back to base fallback ("cardio").
	applyDelete("delete-cardio-nl", "site/content/specialisms/cardio-nl.md")

	// 6. Delete unreferenced page.
	applyDelete("delete-home-nl", "site/content/pages/home-nl.md")
}

func TestValidateEntityUpsertEdgeCases(t *testing.T) {
	schemas := []*Schema{
		{
			Name:   "page",
			Label:  "Page",
			Folder: "content/pages",
			Fields: []SchemaField{
				{Name: "title", Type: "text"},
				{Name: "related", Type: "multiselect", Relation: "page"},
			},
		},
	}
	files := map[string][]byte{
		"site/content/pages/home-nl.md":  []byte("---\nlang: nl\ntitle: Home\nurl: /\n---\nHome\n"),
		"site/content/pages/about-nl.md": []byte("---\nlang: nl\ntitle: About\nurl: /about/\nrelated: [home]\n---\nAbout\n"),
	}
	site, err := LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas: %v", err)
	}

	// Duplicate route against different entity fails.
	_, err = site.ValidateEntityUpsert("content/pages/other-nl.md", []byte("---\nlang: nl\ntitle: Other\nurl: /about/\n---\n"), schemas[0])
	if err == nil || !strings.Contains(err.Error(), "duplicate route") {
		t.Fatalf("expected duplicate route error, got %v", err)
	}

	// Updating same entity via alias path ("content/..." vs "site/content/...") succeeds.
	ent, err := site.ValidateEntityUpsert("content/pages/home-nl.md", []byte("---\nlang: nl\ntitle: Home v2\nurl: /\n---\n"), schemas[0])
	if err != nil {
		t.Fatalf("expected alias upsert to succeed, got %v", err)
	}
	if ent.Title != "Home v2" {
		t.Fatalf("unexpected title %q", ent.Title)
	}

	// Broken relation fails.
	_, err = site.ValidateEntityUpsert("content/pages/bad-nl.md", []byte("---\nlang: nl\ntitle: Bad\nurl: /bad/\nrelated: [missing]\n---\n"), schemas[0])
	if err == nil || !strings.Contains(err.Error(), "broken relation") {
		t.Fatalf("expected broken relation error, got %v", err)
	}

	// Self-referencing new entity succeeds.
	selfEnt, err := site.ValidateEntityUpsert("content/pages/self-nl.md", []byte("---\nlang: nl\ntitle: Self\nurl: /self/\nrelated: [self]\n---\n"), schemas[0])
	if err != nil {
		t.Fatalf("expected self-reference upsert to succeed, got %v", err)
	}
	next, err := site.WithUpsertedEntity(selfEnt, schemas[0])
	if err != nil {
		t.Fatalf("WithUpsertedEntity self-reference: %v", err)
	}
	if got := next.Entities["page"]["self-nl"].Relations["related"]; len(got) != 1 || got[0].ID != "self-nl" {
		t.Fatalf("expected self-relation pointing to self-nl, got %+v", got)
	}

	// Deleting a referenced entity with no fallback fails.
	if _, _, err := site.WithDeletedEntity("content/pages/home-nl.md"); err == nil || !strings.Contains(err.Error(), "broken relation") {
		t.Fatalf("expected broken relation error when deleting referenced home-nl, got %v", err)
	}
}

func BenchmarkIncrementalSaveVsFullReload(b *testing.B) {
	schemas := []*Schema{
		{
			Name:   "page",
			Label:  "Page",
			Folder: "site/content/pages",
			Sort:   SchemaSortConfig{Field: "title", Order: "asc"},
			Fields: []SchemaField{{Name: "title", Type: "text"}},
		},
		{
			Name:   "doctor",
			Label:  "Doctor",
			Folder: "site/content/doctors",
			Sort:   SchemaSortConfig{Field: "title", Order: "asc"},
			Fields: []SchemaField{
				{Name: "title", Type: "text"},
				{Name: "pages", Type: "multiselect", Relation: "page"},
			},
		},
	}
	files := make(map[string][]byte, 2001)
	files["site/content/settings.yaml"] = []byte("site_title: Bench\ndefault_language: nl\nlanguages: [nl]\n")
	for i := 0; i < 1500; i++ {
		p := fmt.Sprintf("site/content/pages/page-%04d-nl.md", i)
		files[p] = []byte(fmt.Sprintf("---\nlang: nl\ntitle: Page %04d\nurl: /p-%04d/\n---\nBody for page %d.\n", i, i, i))
	}
	for i := 0; i < 500; i++ {
		p := fmt.Sprintf("site/content/doctors/doc-%04d-nl.md", i)
		files[p] = []byte(fmt.Sprintf("---\nlang: nl\ntitle: Doctor %04d\nurl: /d-%04d/\npages: [page-%04d, page-%04d]\n---\nBio for doctor %d.\n", i, i, i%1500, (i+1)%1500, i))
	}

	site, err := LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		b.Fatalf("LoadFromFilesWithSchemas: %v", err)
	}
	targetPath := "site/content/doctors/doc-0100-nl.md"
	updated := []byte("---\nlang: nl\ntitle: Doctor 0100 Updated\nurl: /d-0100/\npages: [page-0100, page-0101]\n---\nUpdated bio.\n")

	b.Run("FullReload", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			cp := make(map[string][]byte, len(files))
			for k, v := range files {
				cp[k] = v
			}
			cp[targetPath] = updated
			if _, err := LoadFromFilesWithSchemas(cp, schemas); err != nil {
				b.Fatalf("LoadFromFilesWithSchemas: %v", err)
			}
		}
	})

	b.Run("IncrementalValidateAndUpsert", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			ent, err := site.ValidateEntityUpsert(targetPath, updated, schemas[1])
			if err != nil {
				b.Fatalf("ValidateEntityUpsert: %v", err)
			}
			if _, err := site.WithUpsertedEntity(ent, schemas[1]); err != nil {
				b.Fatalf("WithUpsertedEntity: %v", err)
			}
		}
	})
}
