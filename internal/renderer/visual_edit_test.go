package renderer

import (
	"strings"
	"testing"

	"buddha-cms/internal/content"
)

func TestVisualEditDraftOnly(t *testing.T) {
	r, err := New("../../testdata/site/templates", "../../frontend/templates_admin")
	if err != nil {
		t.Fatalf("New renderer: %v", err)
	}

	site := &content.SiteData{
		Settings: content.DefaultSettings(),
	}
	site.Settings.HomeBlocks = []content.ContentBlock{
		{Type: "hero", Heading: "Welcome"},
	}

	// Draft index must include data-cms-edit on hero block and visual edit overlay script
	draftHome, err := r.RenderIndex(site, true)
	if err != nil {
		t.Fatalf("RenderIndex Draft: %v", err)
	}
	draftHomeStr := string(draftHome)
	if !strings.Contains(draftHomeStr, `data-cms-edit="/admin/entities/settings/edit/site?tab=content"`) {
		t.Errorf("expected Draft home to include data-cms-edit on hero block")
	}
	if !strings.Contains(draftHomeStr, `data-cms-label="Hero"`) {
		t.Errorf("expected Draft home to include data-cms-label=\"Hero\"")
	}
	if !strings.Contains(draftHomeStr, `data-cms-template-url="/admin/templates/?file=blocks%2Fhero.html"`) {
		t.Errorf("expected Draft home hero block to deep-link to blocks/hero.html")
	}
	if !strings.Contains(draftHomeStr, `data-cms-ve`) {
		t.Errorf("expected Draft home to include visual edit overlay script/style")
	}
	if !strings.Contains(draftHomeStr, `cms:navigate`) || !strings.Contains(draftHomeStr, `ensureMounted`) {
		t.Errorf("expected Draft overlay script to re-mount on cms:navigate router transitions")
	}

	// Live index must NOT contain any visual edit markers or overlay
	liveHome, err := r.RenderIndex(site, false)
	if err != nil {
		t.Fatalf("RenderIndex Live: %v", err)
	}
	liveHomeStr := string(liveHome)
	if strings.Contains(liveHomeStr, `data-cms-edit`) || strings.Contains(liveHomeStr, `data-cms-ve`) {
		t.Errorf("expected Live home to contain zero visual edit attributes or scripts")
	}

	// Draft entity page must link directly to entity editor with lang & tab
	entity := &content.Entity{
		ID:       "bereikbaarheid-nl",
		Type:     "page",
		Lang:     "nl",
		Title:    "Bereikbaarheid",
		Markdown: "Welkom op onze campus.\n\n:::component:phone\nnumber: \"+1 555 0100\"\nlabel: \"Onthaal\"\n:::",
	}
	schema := &content.Schema{Name: "page", Label: "Page", Template: "page.html"}
	draftEntity, err := r.RenderEntity(site, entity, schema, true)
	if err != nil {
		t.Fatalf("RenderEntity Draft: %v", err)
	}
	draftEntityStr := string(draftEntity)
	if !strings.Contains(draftEntityStr, `data-cms-edit="/admin/entities/page/edit/bereikbaarheid?lang=nl&amp;tab=content"`) {
		t.Errorf("expected Draft entity to link to /admin/entities/page/edit/bereikbaarheid?lang=nl&tab=content")
	}
	if !strings.Contains(draftEntityStr, `data-cms-seo-url="/admin/entities/page/edit/bereikbaarheid?lang=nl&amp;tab=seo"`) {
		t.Errorf("expected Draft entity to include SEO deep-link")
	}
	if !strings.Contains(draftEntityStr, `data-cms-template-url="/admin/templates/?file=page.html"`) {
		t.Errorf("expected Draft entity to deep-link to page.html template")
	}
	if !strings.Contains(draftEntityStr, `data-cms-component-url="/admin/components/?component=phone"`) {
		t.Errorf("expected Draft embedded component to deep-link to phone component")
	}

	// Live entity page must NOT contain any visual edit markers
	liveEntity, err := r.RenderEntity(site, entity, schema, false)
	if err != nil {
		t.Fatalf("RenderEntity Live: %v", err)
	}
	liveEntityStr := string(liveEntity)
	if strings.Contains(liveEntityStr, `data-cms-edit`) || strings.Contains(liveEntityStr, `data-cms-ve`) {
		t.Errorf("expected Live entity to contain zero visual edit attributes or scripts")
	}
}

func TestVisualEditStripsUntrustedMarkdownDataCMSAttrs(t *testing.T) {
	r, err := New("../../testdata/site/templates", "../../frontend/templates_admin")
	if err != nil {
		t.Fatalf("New renderer: %v", err)
	}
	site := &content.SiteData{
		Settings: content.DefaultSettings(),
	}
	entity := &content.Entity{
		ID:    "xss-attr-nl",
		Type:  "page",
		Lang:  "nl",
		Title: "Attr Test",
		Markdown: `<div data-cms-edit="javascript:alert(1)" data-cms-meta-url="javascript:alert(2)" data-cms-label="Fake">untrusted</div>` +
			"\n\n:::component:phone\nnumber: \"+1 555 0100\"\nlabel: \"Onthaal\"\n:::",
	}
	schema := &content.Schema{Name: "page", Label: "Page", Template: "page.html"}

	draftEntity, err := r.RenderEntity(site, entity, schema, true)
	if err != nil {
		t.Fatalf("RenderEntity Draft: %v", err)
	}
	out := string(draftEntity)
	if strings.Contains(out, "javascript:alert") || strings.Contains(out, `data-cms-label="Fake"`) {
		t.Fatalf("expected untrusted data-cms-* attributes from Markdown to be stripped, got:\n%s", out)
	}
	if !strings.Contains(out, `data-cms-component-url="/admin/components/?component=phone"`) {
		t.Fatalf("expected trusted phone component to retain data-cms-component-url, got:\n%s", out)
	}
	if !strings.Contains(out, "safeAdminHref") {
		t.Fatalf("expected visual edit overlay script to enforce safeAdminHref")
	}
}

func TestVisualEditCrossOriginAdminURLs(t *testing.T) {
	r, err := New("../../testdata/site/templates", "../../frontend/templates_admin")
	if err != nil {
		t.Fatalf("New renderer: %v", err)
	}
	r.SetAdminOrigin("https://admin-draft.example.com")

	site := &content.SiteData{
		Settings: content.DefaultSettings(),
	}
	entity := &content.Entity{
		ID:       "about-en",
		Type:     "page",
		Lang:     "en",
		Title:    "About",
		Markdown: "Hello\n\n:::component:phone\nnumber: \"+1 555 0100\"\nlabel: \"Desk\"\n:::",
	}
	schema := &content.Schema{Name: "page", Label: "Page", Template: "page.html"}

	gotBytes, err := r.RenderDraftEntity(site, entity, schema, "testnonce123")
	if err != nil {
		t.Fatalf("RenderDraftEntity: %v", err)
	}
	got := string(gotBytes)
	for _, want := range []string{
		`data-cms-edit="https://admin-draft.example.com/admin/entities/page/edit/about?lang=en&amp;tab=content"`,
		`data-cms-seo-url="https://admin-draft.example.com/admin/entities/page/edit/about?lang=en&amp;tab=seo"`,
		`data-cms-template-url="https://admin-draft.example.com/admin/templates/?file=page.html"`,
		`data-cms-component-url="https://admin-draft.example.com/admin/components/?component=phone"`,
		`const ADMIN_ORIGIN = "https://admin-draft.example.com";`,
		`<script data-cms-ve nonce="testnonce123">`,
		`'nonce-testnonce123'`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in cross-origin draft entity output", want)
		}
	}
	if strings.Contains(got, "sha256-") {
		t.Errorf("expected Draft nonce CSP without sha256 hashes")
	}
}

func TestVisualEditEscapesScriptBreakoutAndAvoidsLabelInnerHTML(t *testing.T) {
	i18n := &AdminI18n{
		bundles: map[string]map[string]string{
			"en": {
				"visual_edit.edit_content": "</script><script>alert(1)</script>\u2028",
				"visual_edit.show_overlay": "<img src=x onerror=alert(2)>",
			},
		},
	}
	snip := visualEditOverlaySnippet(i18n, "en", "https://admin.example.com</script>", "n1")
	if strings.Contains(snip, "</script><script>alert(1)") {
		t.Fatalf("expected </script> breakout to be escaped in overlay snippet")
	}
	if strings.Contains(snip, "innerHTML = ") && (strings.Contains(snip, "L.editContent") || strings.Contains(snip, "L.showOverlay")) {
		// Ensure neither label is interpolated directly into an innerHTML assignment line.
		for _, line := range strings.Split(snip, "\n") {
			if strings.Contains(line, "innerHTML") && (strings.Contains(line, "L.editContent") || strings.Contains(line, "L.showOverlay")) {
				t.Fatalf("expected label not concatenated into innerHTML, found line: %s", line)
			}
		}
	}
	if !strings.Contains(snip, "editLabel.textContent = L.editContent;") || !strings.Contains(snip, "restoreLabel.textContent = L.showOverlay;") {
		t.Fatalf("expected labels assigned via textContent")
	}
}
