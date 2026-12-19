package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"buddha-cms/internal/content"
	"buddha-cms/internal/renderer"
)

func TestComputeDirtySetBidirectionalAndFullRebuild(t *testing.T) {
	files := map[string][]byte{
		"content/specialisms/cardiology.md": []byte("---\ntitle: Cardiology\n---\n\nHeart.\n"),
		"content/specialisms/pediatrics.md": []byte("---\ntitle: Pediatrics\n---\n\nKids.\n"),
		"content/doctors/dr-jan.md":         []byte("---\ntitle: Dr. Jan\nspecialisms: [cardiology]\n---\n\nBio.\n"),
	}
	site, err := content.LoadFromFiles(files)
	if err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	// Pre-populate output files so missing-file check doesn't mark pediatrics dirty
	for _, rel := range []string{"index.html", "nl/doctors/dr-jan/index.html", "nl/specialisms/cardiology/index.html", "nl/specialisms/pediatrics/index.html"} {
		p := filepath.Join(outDir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("cached"), 0o644)
	}

	ds := computeDirtySet(site, []string{"content/doctors/dr-jan.md"}, nil, outDir)
	if ds.FullRebuild {
		t.Fatal("did not expect FullRebuild for single doctor edit")
	}
	if !ds.Entities["doctor"]["dr-jan"] || !ds.Entities["specialism"]["cardiology"] {
		t.Fatalf("expected dr-jan and cardiology to be dirty, got %+v", ds)
	}
	if ds.Entities["specialism"]["pediatrics"] {
		t.Fatal("did not expect unrelated pediatrics to be dirty")
	}

	dsTemplate := computeDirtySet(site, []string{"templates/doctor.html"}, nil, outDir)
	if !dsTemplate.FullRebuild {
		t.Fatal("expected FullRebuild when templates/ changes")
	}
}

func TestRemoveDeletedRoutes(t *testing.T) {
	outDir := t.TempDir()
	docDir := filepath.Join(outDir, "doctors", "dr-old")
	_ = os.MkdirAll(docDir, 0o755)
	_ = os.WriteFile(filepath.Join(docDir, "index.html"), []byte("old"), 0o644)

	schemas := []*content.Schema{
		{Name: "doctor", Folder: "content/doctors"},
	}
	if err := removeDeletedRoutes(outDir, schemas, []string{"content/doctors/dr-old.md"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(docDir); !os.IsNotExist(err) {
		t.Fatalf("expected deleted route directory %s to be removed", docDir)
	}
}

func TestComputeDirtySearchScopes(t *testing.T) {
	outDir := t.TempDir()
	languages := []string{"nl", "en"}
	site := &content.SiteData{
		Settings: content.SiteSettings{
			DefaultLanguage: "nl",
			Languages:       languages,
		},
	}

	for _, rel := range []string{
		"pagefind/doctor-nl/pagefind.js",
		"pagefind/doctor-en/pagefind.js",
		"pagefind/global-nl/pagefind.js",
		"pagefind/global-en/pagefind.js",
		"pagefind/media/pagefind.js",
	} {
		p := filepath.Join(outDir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("cached"), 0o644)
	}

	schemas := []*content.Schema{
		{Name: "doctor", Search: content.SchemaSearchConfig{ScopedIndex: true}},
		{Name: "specialism", Search: content.SchemaSearchConfig{ScopedIndex: false}},
	}

	// Only doctors dirty -> rebuild doctor-nl, doctor-en, global-nl, global-en, media
	dsDoc := newDirtySet()
	dsDoc.MarkEntity("doctor", "dr-jan")
	scopes := computeDirtySearchScopes(schemas, site, dsDoc, outDir)
	if len(scopes) != 5 {
		t.Fatalf("expected 5 scopes (2 doctor + 2 global + 1 media), got %+v", scopes)
	}

	// Nothing dirty and all indexes exist -> skip all
	dsClean := newDirtySet()
	if got := computeDirtySearchScopes(schemas, site, dsClean, outDir); len(got) != 0 {
		t.Fatalf("expected 0 dirty scopes when clean, got %+v", got)
	}
}

func TestBuildPagefindManifest(t *testing.T) {
	files := map[string][]byte{
		"content/specialisms/cardiology-nl.md": []byte("---\nlang: nl\nurl: /specialismen/cardiologie\ntitle: Cardiologie\ncategory: Hart\nsummary: Hartzorg.\n---\n\nBehandeling van **hart** en vaten.\n"),
		"content/doctors/dr-jan-nl.md":         []byte("---\nlang: nl\nurl: /dokters/dr-jan\ntitle: Dr. Jan\nrole: Senior Consultant\navailability: accepting\nspecialisms: [cardiology-nl]\n---\n\nSpecialist in **cardiologie** &amp; preventie.\n"),
	}
	site, err := content.LoadFromFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	rend, err := renderer.New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatal(err)
	}

	scopes := []SearchScope{
		{Name: "doctor-nl", Type: "doctor", Lang: "nl", Output: "dist/pagefind/doctor-nl"},
		{Name: "global-nl", Type: "global", Lang: "nl", Output: "dist/pagefind/global-nl"},
	}
	searchCfg := map[string]content.SchemaSearchConfig{
		"doctor":     {ScopedIndex: true, ExcludeFromGlobal: true},
		"specialism": {ScopedIndex: true, ExcludeFromGlobal: false},
	}

	manifest, err := buildPagefindManifest(scopes, site, searchCfg, rend)
	if err != nil {
		t.Fatalf("buildPagefindManifest failed: %v", err)
	}
	if len(manifest.Scopes) != 2 {
		t.Fatalf("expected 2 scopes in manifest, got %d", len(manifest.Scopes))
	}

	docScope := manifest.Scopes[0]
	if len(docScope.Records) != 1 {
		t.Fatalf("expected 1 doctor record, got %d", len(docScope.Records))
	}
	rec := docScope.Records[0]
	if rec.URL != "/dokters/dr-jan/" || rec.Meta["title"] != "Dr. Jan" || rec.Language != "nl" {
		t.Fatalf("unexpected doctor record: %+v", rec)
	}
	if strings.Contains(rec.Content, "**") || strings.Contains(rec.Content, "<") || !strings.Contains(rec.Content, "cardiologie & preventie") {
		t.Fatalf("expected plain text without markdown/html syntax, got %q", rec.Content)
	}

	// Global scope should exclude doctors because ExcludeFromGlobal=true, leaving only specialism
	globalScope := manifest.Scopes[1]
	if len(globalScope.Records) != 1 || globalScope.Records[0].URL != "/specialismen/cardiologie/" {
		t.Fatalf("expected global scope to contain only specialism when doctor is excluded, got %+v", globalScope.Records)
	}
}

func TestMinifyHTML(t *testing.T) {
	input := `<!DOCTYPE html>
<html>
  <head>
    <!-- comment -->
    <title>Test</title>
  </head>
  <body>
    <p>Hello   <strong>world</strong> <a href="/">link</a></p>
    <pre>  keep
    indent  </pre>
  </body>
</html>`

	got := string(minifyHTML([]byte(input)))
	if strings.Contains(got, "<!-- comment -->") {
		t.Fatalf("expected HTML comment to be stripped, got %q", got)
	}
	if !strings.Contains(got, "<p>Hello <strong>world</strong> <a href=\"/\">link</a></p>") {
		t.Fatalf("expected inline spacing preserved and multi-spaces collapsed, got %q", got)
	}
	if !strings.Contains(got, "<pre>  keep\n    indent  </pre>") {
		t.Fatalf("expected <pre> whitespace preserved, got %q", got)
	}
	if strings.Contains(got, "\n  <body>") {
		t.Fatalf("expected inter-tag newlines/indentation removed, got %q", got)
	}
}

func TestParallelRouteWriterGzipAndBrotli(t *testing.T) {
	outDir := t.TempDir()
	pw := newParallelRouteWriter(outDir, 2)
	pw.Submit("/dokters/dr-jan/", []byte("<!DOCTYPE html>\n<html>\n  <body><p>Dr. Jan</p></body>\n</html>"))
	pw.Submit("/specialismen/cardiologie/", []byte("<!DOCTYPE html>\n<html>\n  <body><p>Cardiologie</p></body>\n</html>"))
	if err := pw.CloseAndWait(); err != nil {
		t.Fatalf("CloseAndWait failed: %v", err)
	}

	for _, rel := range []string{"dokters/dr-jan/index.html", "specialismen/cardiologie/index.html"} {
		full := filepath.Join(outDir, filepath.FromSlash(rel))
		raw, err := os.ReadFile(full)
		if err != nil {
			t.Fatalf("read %s: %v", full, err)
		}
		if strings.Contains(string(raw), "\n  <body>") {
			t.Fatalf("expected minified HTML in %s, got %q", rel, string(raw))
		}

		// Verify gzip output matches minified HTML
		gzBytes, err := os.ReadFile(full + ".gz")
		if err != nil {
			t.Fatalf("read %s.gz: %v", full, err)
		}
		gr, err := gzip.NewReader(bytes.NewReader(gzBytes))
		if err != nil {
			t.Fatalf("gzip reader %s: %v", rel, err)
		}
		gzDecoded, err := io.ReadAll(gr)
		_ = gr.Close()
		if err != nil || !bytes.Equal(gzDecoded, raw) {
			t.Fatalf("gzip roundtrip mismatch for %s: err=%v", rel, err)
		}

		// Verify brotli output matches minified HTML
		brBytes, err := os.ReadFile(full + ".br")
		if err != nil {
			t.Fatalf("read %s.br: %v", full, err)
		}
		brDecoded, err := io.ReadAll(brotli.NewReader(bytes.NewReader(brBytes)))
		if err != nil || !bytes.Equal(brDecoded, raw) {
			t.Fatalf("brotli roundtrip mismatch for %s: err=%v", rel, err)
		}
	}
}

func TestWriteMergedThemeCSS(t *testing.T) {
	stylesDir := t.TempDir()
	outDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(stylesDir, "themes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stylesDir, "themes", "light.css"), []byte(":root{--bg:#fff;}\nbody{color:#111;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stylesDir, "themes", "dark.css"), []byte("@import \"./light.css\";\n:root{--bg:#0b1120;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	u, err := writeMergedThemeCSS(stylesDir, outDir)
	if err != nil {
		t.Fatalf("writeMergedThemeCSS failed: %v", err)
	}
	if !strings.HasPrefix(u, "/static/assets/theme-") || !strings.HasSuffix(u, ".css") {
		t.Fatalf("unexpected merged CSS URL: %q", u)
	}

	base := filepath.Join(outDir, strings.TrimPrefix(u, "/static/"))
	mergedRaw, err := os.ReadFile(base)
	if err != nil {
		t.Fatalf("expected merged CSS at %s: %v", base, err)
	}
	mergedStr := string(mergedRaw)
	if strings.Contains(mergedStr, `@import "./light.css";`) {
		t.Fatalf("expected @import ./light.css; to be stripped from merged CSS, got:\n%s", mergedStr)
	}
	if !strings.Contains(mergedStr, ":root{--bg:#fff;}") || !strings.Contains(mergedStr, "@media (prefers-color-scheme: dark)") || !strings.Contains(mergedStr, ":root{--bg:#0b1120;}") {
		t.Fatalf("expected merged CSS to contain light base and dark media query override, got:\n%s", mergedStr)
	}
	for _, ext := range []string{".gz", ".br"} {
		if _, err := os.Stat(base + ext); err != nil {
			t.Fatalf("expected %s to exist: %v", base+ext, err)
		}
	}

	// Verify styles/themes/light.css and dark.css trigger FullRebuild in computeDirtySet
	site := &content.SiteData{Settings: content.DefaultSettings()}
	for _, p := range []string{"styles/themes/light.css", "styles/themes/dark.css"} {
		ds := computeDirtySet(site, []string{p}, nil, outDir)
		if !ds.FullRebuild {
			t.Fatalf("expected %s change to trigger FullRebuild", p)
		}
	}
}

func TestComputeDirtySetMarksDirectoryEmbedderPagesDirty(t *testing.T) {
	schemas := []*content.Schema{
		{
			Name:     "doctor",
			Label:    "Doctor",
			Folder:   "site/content/doctors",
			Template: "doctor.html",
		},
		{
			Name:     "news",
			Label:    "News",
			Folder:   "site/content/news",
			Template: "news.html",
		},
		{
			Name:     "page",
			Label:    "Page",
			Folder:   "site/content/pages",
			Template: "page.html",
		},
	}

	files := map[string][]byte{
		"site/content/settings.yaml":        []byte("site_title: Test\nlanguages: [nl]\ndefault_language: nl\n"),
		"site/content/doctors/dr-jan-nl.md": []byte("---\nlang: nl\nurl: /dokters/dr-jan\ntitle: Dr. Jan\n---\n\nBio.\n"),
		"site/content/news/bericht-nl.md":   []byte("---\nlang: nl\nurl: /nieuws/bericht\ntitle: Bericht\n---\n\nBody.\n"),
		"site/content/pages/dokters-nl.md":  []byte("---\nlang: nl\nurl: /dokters/\ntitle: Dokters\n---\n\n:::component:doctor_list\nplaceholder: \"Filter...\"\n:::\n"),
		"site/content/pages/nieuws-nl.md":   []byte("---\nlang: nl\nurl: /nieuws/\ntitle: Nieuws\n---\n\n:::component:news_list schema=\"news\" :::\n"),
		"site/content/pages/about-nl.md":    []byte("---\nlang: nl\nurl: /over-ons/\ntitle: Over ons\n---\n\nStatic page.\n"),
	}

	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	outDir := t.TempDir()
	for _, rel := range []string{
		"index.html",
		"dokters/index.html",
		"dokters/dr-jan/index.html",
		"nieuws/index.html",
		"nieuws/bericht/index.html",
		"over-ons/index.html",
	} {
		p := filepath.Join(outDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte("cached"), 0o644)
	}

	// Editing a doctor must mark dokter detail + dokters page dirty, but NOT nieuws or about pages.
	dsEdit := computeDirtySet(site, []string{"site/content/doctors/dr-jan-nl.md"}, nil, outDir)
	if dsEdit.FullRebuild {
		t.Fatal("did not expect FullRebuild when editing single doctor")
	}
	if !dsEdit.Entities["doctor"]["dr-jan-nl"] {
		t.Fatal("expected edited doctor to be dirty")
	}
	if !dsEdit.Entities["page"]["dokters-nl"] {
		t.Fatal("expected page embedding :::component:directory for doctor to be dirty")
	}
	if dsEdit.Entities["page"]["nieuws-nl"] || dsEdit.Entities["page"]["about-nl"] {
		t.Fatalf("did not expect unrelated pages to be dirty, got %+v", dsEdit.Entities["page"])
	}

	// Deleting a news item must mark nieuws page (single-line directory component) dirty, but NOT dokters or about pages.
	dsDel := computeDirtySet(site, nil, []string{"site/content/news/bericht-nl.md"}, outDir)
	if !dsDel.Entities["page"]["nieuws-nl"] {
		t.Fatal("expected page embedding single-line :::component:directory for news to be dirty on delete")
	}
	if dsDel.Entities["page"]["dokters-nl"] || dsDel.Entities["page"]["about-nl"] {
		t.Fatalf("did not expect unrelated pages to be dirty on delete, got %+v", dsDel.Entities["page"])
	}
}

func TestPruneStaleHashedAssets(t *testing.T) {
	frontendDir := t.TempDir()
	staticOut := t.TempDir()
	assetsDir := filepath.Join(staticOut, "assets")
	if err := os.MkdirAll(filepath.Join(frontendDir, ".vite"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	manifest := `{
  "src/main.ts": {
    "file": "assets/main-LIVE1111.js",
    "css": ["assets/main-LIVE2222.css"]
  }
}`
	if err := os.WriteFile(filepath.Join(frontendDir, ".vite", "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	oldTime := now.Add(-20 * 24 * time.Hour)   // 20 days ago (expired for 14d retention)
	recentTime := now.Add(-2 * 24 * time.Hour) // 2 days ago (within 14d SWR window)

	writeAged := func(p string, mod time.Time) {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}

	// Active manifest files (even though 20 days old, must NEVER be deleted)
	activeJS := filepath.Join(assetsDir, "main-LIVE1111.js")
	activeJSBr := filepath.Join(assetsDir, "main-LIVE1111.js.br")
	writeAged(activeJS, oldTime)
	writeAged(activeJSBr, oldTime)

	// Recent unreferenced old hash (2 days old -> must be KEPT for SWR window)
	recentOldJS := filepath.Join(assetsDir, "main-RECENT99.js")
	writeAged(recentOldJS, recentTime)

	// Expired unreferenced old hash (20 days old -> must be DELETED)
	expiredJS := filepath.Join(assetsDir, "main-EXPIRED0.js")
	expiredJSGz := filepath.Join(assetsDir, "main-EXPIRED0.js.gz")
	writeAged(expiredJS, oldTime)
	writeAged(expiredJSGz, oldTime)

	// Active vs expired custom.css
	activeCustom := filepath.Join(staticOut, "custom-AAAA1111.css")
	expiredCustom := filepath.Join(staticOut, "custom-00000000.css")
	writeAged(activeCustom, oldTime)
	writeAged(expiredCustom, oldTime)

	removed, err := pruneStaleHashedAssets(frontendDir, staticOut, "/static/custom-AAAA1111.css", 14*24*time.Hour, now)
	if err != nil {
		t.Fatalf("pruneStaleHashedAssets failed: %v", err)
	}
	if removed != 3 {
		t.Fatalf("expected 3 expired files removed, got %d", removed)
	}

	for _, mustExist := range []string{activeJS, activeJSBr, recentOldJS, activeCustom} {
		if _, err := os.Stat(mustExist); err != nil {
			t.Fatalf("expected %s to be kept: %v", mustExist, err)
		}
	}
	for _, mustBeGone := range []string{expiredJS, expiredJSGz, expiredCustom} {
		if _, err := os.Stat(mustBeGone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be pruned", mustBeGone)
		}
	}
}

func TestFormChangesTriggerFullRebuildAndPrerenderContactPage(t *testing.T) {
	outDir := t.TempDir()
	site := &content.SiteData{Settings: content.DefaultSettings()}
	ds := computeDirtySet(site, []string{"site/forms/contact.yaml"}, nil, outDir)
	if !ds.FullRebuild {
		t.Fatal("expected FullRebuild=true when site/forms/contact.yaml changes")
	}

	siteRoot := filepath.Join("..", "..", "starters", "company")
	frontendDist := t.TempDir()
	if err := runTask(
		"html",
		filepath.Join(siteRoot, "content"),
		filepath.Join(siteRoot, "schemas"),
		filepath.Join(siteRoot, "templates"),
		filepath.Join(siteRoot, "styles"),
		filepath.Join(siteRoot, "media_lib"),
		filepath.Join(siteRoot, "static"),
		frontendDist,
		outDir,
		"",
		nil,
		nil,
		false,
		false,
		-1,
	); err != nil {
		t.Fatalf("runTask(html) failed: %v", err)
	}

	contactHTMLBytes, err := os.ReadFile(filepath.Join(outDir, "contact", "index.html"))
	if err != nil {
		t.Fatalf("read prerendered /contact/index.html: %v", err)
	}
	contactHTML := string(contactHTMLBytes)
	for _, want := range []string{
		`<cms-public-form form-id="contact"`,
		`data-form="`,
		`<form class="form-stack" method="post" action="/api/forms/contact"`,
		`name="name"`,
		`name="email"`,
		`name="message"`,
	} {
		if !strings.Contains(contactHTML, want) {
			t.Fatalf("expected prerendered /nl/contact/index.html to contain %q", want)
		}
	}
}
