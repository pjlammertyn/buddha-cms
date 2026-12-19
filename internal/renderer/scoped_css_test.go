package renderer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buddha-cms/internal/content"
)

func TestScopeCSSSelectorsAndAtRules(t *testing.T) {
	css := `
.card, .card > h2:hover { color: red; }
.badge::before { content: "•"; }
:global(.external) { margin: 0; }
:root { --x: 1; }
@media (max-width: 600px) {
  .card { padding: 1rem; }
}
@keyframes fade {
  0% { opacity: 0; }
  100% { opacity: 1; }
}
`
	got := scopeCSS(css, "data-s-12345678")

	for _, want := range []string{
		".card[data-s-12345678], .card > h2[data-s-12345678]:hover",
		".badge[data-s-12345678]::before",
		".external { margin: 0; }",
		":root { --x: 1; }",
		"@media (max-width: 600px)",
		".card[data-s-12345678] { padding: 1rem; }",
		"@keyframes fade",
		"0% { opacity: 0; }",
		"100% { opacity: 1; }",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected scoped CSS to contain %q, got:\n%s", want, got)
		}
	}
}

func TestScopedStyleHoistingInPageAndComponentTemplates(t *testing.T) {
	tmpDir := t.TempDir()
	tmplDir := filepath.Join(tmpDir, "templates")
	compDir := filepath.Join(tmplDir, "components")
	_ = os.MkdirAll(compDir, 0o755)

	layoutHTML := `<!DOCTYPE html><html><head>{{if .ScopedCSS}}<style data-scoped>{{.ScopedCSS}}</style>{{end}}</head><body>{{.BodyHTML}}</body></html>`
	pageHTML := `<style scoped>
.hero-box { border: 2px solid teal; }
</style>
<section class="hero-box">
  <h1>{{.Current.Title}}</h1>
  {{component "callout" (dict "text" "Important")}}
</section>`
	compHTML := `<style scoped>
.callout { background: #fef3c7; }
</style>
<aside class="callout"><p>{{.text}}</p></aside>`

	_ = os.WriteFile(filepath.Join(tmplDir, "layout.html"), []byte(layoutHTML), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "demo.html"), []byte(pageHTML), 0o644)
	_ = os.WriteFile(filepath.Join(compDir, "callout.html"), []byte(compHTML), 0o644)

	r, err := New(tmplDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	sc := &content.Schema{Name: "demo", Label: "Demo", Folder: "content/demos", Template: "demo.html"}
	r.SetSchemas([]*content.Schema{sc})

	site := &content.SiteData{
		Settings:      content.DefaultSettings(),
		Schemas:       []*content.Schema{sc},
		SchemasByName: map[string]*content.Schema{"demo": sc},
	}
	entity := &content.Entity{
		Type:  "demo",
		ID:    "hello-nl",
		Lang:  "nl",
		Title: "Hello Scoped CSS",
		Route: "/demos/hello/",
	}

	out, err := r.RenderEntity(site, entity, sc, false)
	if err != nil {
		t.Fatalf("RenderEntity failed: %v", err)
	}
	html := string(out)

	// No <style scoped> or <style data-scoped-hoist> should remain in body
	if strings.Contains(html, "<style scoped") || strings.Contains(html, "data-scoped-hoist") {
		t.Fatalf("expected all scoped styles to be hoisted out of body, got:\n%s", html)
	}
	// Single hoisted <style data-scoped> in <head> with both page and component rules scoped
	if !strings.Contains(html, `<style data-scoped>`) {
		t.Fatalf("expected <style data-scoped> in <head>, got:\n%s", html)
	}
	if !strings.Contains(html, `.hero-box[data-s-`) || !strings.Contains(html, `.callout[data-s-`) {
		t.Fatalf("expected both page and component selectors to be scoped, got:\n%s", html)
	}
	if !strings.Contains(html, `<section class="hero-box" data-s-`) || !strings.Contains(html, `<aside class="callout" data-s-`) {
		t.Fatalf("expected matching data-s-* attributes injected on HTML elements, got:\n%s", html)
	}
}

func TestMarkdownCannotBypassBluemondayViaHoistedStyleTag(t *testing.T) {
	tmpDir := t.TempDir()
	tmplDir := filepath.Join(tmpDir, "templates")
	compDir := filepath.Join(tmplDir, "components")
	_ = os.MkdirAll(compDir, 0o755)

	layoutHTML := `<!DOCTYPE html><html><head>{{if .ScopedCSS}}<style data-scoped>{{.ScopedCSS}}</style>{{end}}</head><body>{{.BodyHTML}}</body></html>`
	pageHTML := `<article class="markdown-body">{{.Current.ContentHTML}}</article>`
	compHTML := `<style scoped>
.callout { background: #fef3c7; }
</style>
<aside class="callout"><p>{{.text}}</p></aside>`

	_ = os.WriteFile(filepath.Join(tmplDir, "layout.html"), []byte(layoutHTML), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "demo.html"), []byte(pageHTML), 0o644)
	_ = os.WriteFile(filepath.Join(compDir, "callout.html"), []byte(compHTML), 0o644)

	r, err := New(tmplDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	sc := &content.Schema{Name: "demo", Label: "Demo", Folder: "content/demos", Template: "demo.html"}
	r.SetSchemas([]*content.Schema{sc})

	site := &content.SiteData{
		Settings:      content.DefaultSettings(),
		Schemas:       []*content.Schema{sc},
		SchemasByName: map[string]*content.Schema{"demo": sc},
	}
	entity := &content.Entity{
		Type:  "demo",
		ID:    "xss-nl",
		Lang:  "nl",
		Title: "XSS Attempt",
		Route: "/demos/xss/",
		Markdown: "Hello\n\n" +
			`<style data-scoped-hoist></style ><script>alert(1)</script></style>` + "\n\n" +
			`<style data-scoped-hoist>body{display:none}</style>` + "\n\n" +
			":::component:callout text=\"Trusted\" :::\n",
	}

	out, err := r.RenderEntity(site, entity, sc, false)
	if err != nil {
		t.Fatalf("RenderEntity failed: %v", err)
	}
	rendered := string(out)

	if strings.Contains(rendered, "<script") || strings.Contains(rendered, "alert(1)") {
		t.Fatalf("expected <script> payload smuggled via <style data-scoped-hoist> to be stripped, got:\n%s", rendered)
	}
	if strings.Contains(rendered, "display:none") {
		t.Fatalf("expected raw Markdown <style data-scoped-hoist> CSS to be stripped, got:\n%s", rendered)
	}
	if strings.Contains(rendered, "data-scoped-hoist") {
		t.Fatalf("expected no data-scoped-hoist marker to remain in rendered HTML, got:\n%s", rendered)
	}
	if !strings.Contains(rendered, ".callout[data-s-") {
		t.Fatalf("expected trusted component scoped CSS to still hoist cleanly, got:\n%s", rendered)
	}
}

func TestSiblingCSSFileScopingForPagesBlocksAndHeaderFooter(t *testing.T) {
	tmpDir := t.TempDir()
	tmplDir := filepath.Join(tmpDir, "templates")
	blocksDir := filepath.Join(tmplDir, "blocks")
	_ = os.MkdirAll(blocksDir, 0o755)

	layoutHTML := `<!DOCTYPE html><html><head>{{if .ScopedCSS}}<style data-scoped>{{.ScopedCSS}}</style>{{end}}</head><body>{{template "site_header" .}}<main>{{.BodyHTML}}</main>{{template "site_footer" .}}</body></html>`
	headerHTML := `{{define "site_header"}}<header class="site-top"><span>Header</span></header>{{end}}`
	headerCSS := `.site-top { border-bottom: 1px solid #ccc; }`
	footerHTML := `{{define "site_footer"}}<footer class="site-bottom"><span>Footer</span></footer>{{end}}`
	footerCSS := `.site-bottom { border-top: 1px solid #ccc; }`
	indexHTML := `<section class="home-shell">{{range .Site.Settings.HomeBlocks}}{{renderBlock . $.Site $.Entities $.Lang $.Labels $.IsDraft}}{{end}}</section>`
	indexCSS := `.home-shell { padding: 1rem; }`
	demoHTML := `<section class="demo-card"><h1>{{.Current.Title}}</h1></section>`
	demoCSS := `.demo-card { margin: 1rem; }`
	heroBlockHTML := `{{define "block_hero"}}<div class="hero-wrap"><h1>{{.Block.Heading}}</h1></div>{{end}}`
	heroBlockCSS := `.hero-wrap { color: navy; }`
	condBlockHTML := `{{define "block_cond"}}{{if .Block.Heading}}<div class="never-rendered">{{.Block.Heading}}</div>{{end}}{{end}}`
	condBlockCSS := `.never-rendered { display: block; }`

	_ = os.WriteFile(filepath.Join(tmplDir, "layout.html"), []byte(layoutHTML), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "header.html"), []byte(headerHTML), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "header.css"), []byte(headerCSS), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "footer.html"), []byte(footerHTML), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "footer.css"), []byte(footerCSS), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "index.html"), []byte(indexHTML), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "index.css"), []byte(indexCSS), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "demo.html"), []byte(demoHTML), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "demo.css"), []byte(demoCSS), 0o644)
	_ = os.WriteFile(filepath.Join(blocksDir, "hero.html"), []byte(heroBlockHTML), 0o644)
	_ = os.WriteFile(filepath.Join(blocksDir, "hero.css"), []byte(heroBlockCSS), 0o644)
	_ = os.WriteFile(filepath.Join(blocksDir, "cond.html"), []byte(condBlockHTML), 0o644)
	_ = os.WriteFile(filepath.Join(blocksDir, "cond.css"), []byte(condBlockCSS), 0o644)

	r, err := New(tmplDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	sc := &content.Schema{Name: "demo", Label: "Demo", Folder: "content/demos", Template: "demo.html"}
	r.SetSchemas([]*content.Schema{sc})

	settings := content.DefaultSettings()
	settings.HomeBlocks = []content.ContentBlock{
		{Type: "hero", Heading: "Welcome"},
		{Type: "cond", Heading: ""},
	}
	site := &content.SiteData{
		Settings:      settings,
		Schemas:       []*content.Schema{sc},
		SchemasByName: map[string]*content.Schema{"demo": sc},
		Entities:      map[string]map[string]*content.Entity{},
	}

	homeOut, err := r.RenderIndexForLang(site, "nl", false)
	if err != nil {
		t.Fatalf("RenderIndexForLang failed: %v", err)
	}
	homeHTML := string(homeOut)
	for _, want := range []string{
		`.site-top[data-s-`,
		`.site-bottom[data-s-`,
		`.home-shell[data-s-`,
		`.hero-wrap[data-s-`,
		`<header class="site-top" data-s-`,
		`<footer class="site-bottom" data-s-`,
		`<section class="home-shell" data-s-`,
		`<div class="hero-wrap" data-s-`,
	} {
		if !strings.Contains(homeHTML, want) {
			t.Errorf("expected RenderHome output to contain %q, got:\n%s", want, homeHTML)
		}
	}
	if strings.Contains(homeHTML, `.never-rendered`) {
		t.Errorf("expected empty conditional block CSS not to be hoisted, got:\n%s", homeHTML)
	}

	entity := &content.Entity{
		Type:  "demo",
		ID:    "hello-nl",
		Lang:  "nl",
		Title: "Sibling CSS",
		Route: "/demos/hello/",
	}
	out, err := r.RenderEntity(site, entity, sc, false)
	if err != nil {
		t.Fatalf("RenderEntity failed: %v", err)
	}
	entityHTML := string(out)
	if !strings.Contains(entityHTML, `.demo-card[data-s-`) || !strings.Contains(entityHTML, `<section class="demo-card" data-s-`) {
		t.Errorf("expected RenderEntity to scope demo.css onto demo.html, got:\n%s", entityHTML)
	}
}
