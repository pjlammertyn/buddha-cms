package renderer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buddha-cms/internal/content"
)

func TestRenderDirectoryComponentInPageAndBreadcrumbs(t *testing.T) {
	templatesDir := filepath.Join("..", "..", "testdata", "site", "templates")
	schemasDir := filepath.Join("..", "..", "testdata", "site", "schemas")

	r, err := New(templatesDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(schemasDir)
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"site/content/settings.yaml": []byte("site_title: Test Hospital\nlanguages: [nl]\ndefault_language: nl\n"),
		"site/content/specialisms/cardiology-nl.md": []byte(
			"---\nlang: nl\nurl: /specialismen/cardiologie\ntitle: Cardiologie\ncategory: Internal & Cardiovascular\nsummary: Hartzorg.\n---\n\nHart.\n",
		),
		"site/content/doctors/dr-jan-nl.md": []byte(
			"---\nlang: nl\nurl: /dokters/dr-jan\ntitle: Dr. Jan\nrole: Senior Consultant\navailability: accepting\nspecialisms: [cardiology]\nphoto:\n  base: /static/uploads/dr-jan-12345678\n  widths: [400, 800]\n  alt: Dr. Jan\n---\n\nBio.\n",
		),
		"site/content/news/open-dag-nl.md": []byte(
			"---\nlang: nl\nurl: /nieuws/open-dag\ntitle: Opendeurdag\npublish_date: \"2026-11-26\"\nevent_date: \"2026-12-10\"\ncategory: event\nsummary: Welkom op onze campus.\n---\n\nKom langs.\n",
		),
		"site/content/pages/dokters-nl.md": []byte(
			"---\nlang: nl\nurl: /dokters/\ntitle: Dokters\n---\n\n:::component:doctor_list\nplaceholder: \"Filter artsen...\"\nfacet_label: \"Specialisme\"\npage_size: \"12\"\n:::\n",
		),
		"site/content/pages/specialismen-nl.md": []byte(
			"---\nlang: nl\nurl: /specialismen/\ntitle: Specialismen\n---\n\n:::component:specialism_list\nplaceholder: \"Filter specialismen...\"\nfacet_label: \"Afdeling\"\n:::\n",
		),
		"site/content/pages/nieuws-nl.md": []byte(
			"---\nlang: nl\nurl: /nieuws/\ntitle: Nieuws\n---\n\n:::component:news_list\nplaceholder: \"Filter nieuws...\"\nfacet_label: \"Categorie\"\npage_size: \"12\"\n:::\n",
		),
	}

	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	// 1. Render doctors directory page and verify markup, assets, and sanitization.
	doctorsOut, err := r.RenderEntity(site, site.Entities["page"]["dokters-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity(dokters-nl) failed: %v", err)
	}
	doctorsHTML := string(doctorsOut)
	for _, want := range []string{
		`class="page-title"`,
		`>Dokters</h1>`,
		`class="cms-component cms-component-doctor-list"`,
		`<cms-content-list scope="doctor-nl" lang="nl" page-size="12"`,
		`<cms-search mode="page" type="doctor" scope="doctor-nl"`,
		`placeholder="Filter artsen..."`,
		`<select class="content-list-select" data-filter="tags"`,
		`>Specialisme</option>`,
		`data-content-list-reset`,
		`data-content-list-status`,
		`class="card-grid" data-content-list-items`,
		`data-url="/dokters/dr-jan/"`,
		`data-filter-tags="Cardiologie"`,
		`class="doctor-card-thumb" src="/static/uploads/dr-jan-12345678/800w.webp"`,
		`href="/dokters/dr-jan/"`,
		`Senior Consulent`,
		`class="tag-list"`,
		`href="/specialismen/cardiologie/"`,
		`<cms-pagination lang="nl"`,
		`/styles/components/cms-content-list.css`,
		`/styles/components/cms-pagination.css`,
		`/styles/components/doctor-list.css`,
	} {
		if !strings.Contains(doctorsHTML, want) {
			t.Fatalf("expected doctors page HTML to contain %q\nHTML:\n%s", want, doctorsHTML)
		}
	}
	if strings.Contains(doctorsHTML, "search-scope-tabs") {
		t.Fatalf("did not expect search-scope-tabs in doctors directory page")
	}
	if strings.Contains(doctorsHTML, `href="/dokters/dr-jan/" rel="nofollow"`) {
		t.Fatalf("expected internal directory links not to carry rel=\"nofollow\"")
	}
	if strings.Contains(doctorsHTML, "<pre>") || strings.Contains(doctorsHTML, "<code>") {
		t.Fatalf("expected no <pre>/<code> from broken Goldmark HTML block in doctors page")
	}

	// 2. Render specialisms directory page and verify category badge, summary, and stylesheet.
	specsOut, err := r.RenderEntity(site, site.Entities["page"]["specialismen-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity(specialismen-nl) failed: %v", err)
	}
	specsHTML := string(specsOut)
	for _, want := range []string{
		`class="page-title"`,
		`>Specialismen</h1>`,
		`class="cms-component cms-component-specialism-list"`,
		`/styles/components/specialism-list.css`,
		`Interne &amp; Cardiovasculaire Geneeskunde`,
		`>Hartzorg.</p>`,
	} {
		if !strings.Contains(specsHTML, want) {
			t.Fatalf("expected specialisms page HTML to contain %q\nHTML:\n%s", want, specsHTML)
		}
	}
	if strings.Contains(specsHTML, "<pre>") || strings.Contains(specsHTML, "<code>") {
		t.Fatalf("expected no <pre>/<code> from broken Goldmark HTML block in specialisms page")
	}

	// 3. Render news directory page and verify dates, category badge, and filter tags.
	newsOut, err := r.RenderEntity(site, site.Entities["page"]["nieuws-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity(nieuws-nl) failed: %v", err)
	}
	newsHTML := string(newsOut)
	for _, want := range []string{
		`class="page-title"`,
		`>Nieuws</h1>`,
		`class="cms-component cms-component-news-list"`,
		`/styles/components/news-list.css`,
		`data-filter-tags="Infoavond / Evenement"`,
		`class="badge"`,
		`>Infoavond / Evenement</p>`,
		`datetime="2026-11-26"`,
		`>2026-11-26</time>`,
		`datetime="2026-12-10"`,
		`>2026-12-10</time>`,
		`>Welkom op onze campus.</p>`,
	} {
		if !strings.Contains(newsHTML, want) {
			t.Fatalf("expected news page HTML to contain %q\nHTML:\n%s", want, newsHTML)
		}
	}
	if strings.Contains(newsHTML, "<pre>") || strings.Contains(newsHTML, "<code>") {
		t.Fatalf("expected no <pre>/<code> from broken Goldmark HTML block in news page")
	}

	// 4. Verify doctor detail page still resolves /dokters/ page as parent breadcrumb without schema overview.
	docOut, err := r.RenderEntity(site, site.Entities["doctor"]["dr-jan-nl"], site.SchemasByName["doctor"], false)
	if err != nil {
		t.Fatalf("RenderEntity(dr-jan-nl) failed: %v", err)
	}
	if !strings.Contains(string(docOut), `<a class="breadcrumb-link" href="/dokters/">Dokters</a>`) {
		t.Fatalf("expected doctor detail breadcrumbs to resolve /dokters/ page")
	}
}

func TestValidateDirectoryComponentTemplate(t *testing.T) {
	templatesDir := filepath.Join("..", "..", "testdata", "site", "templates")
	schemasDir := filepath.Join("..", "..", "testdata", "site", "schemas")

	r, err := New(templatesDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(schemasDir)
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	for _, comp := range []string{"doctor-list", "specialism-list", "news-list", "search-page", "hero", "latest-news", "feature-banner"} {
		tmplPath := filepath.Join("..", "..", "testdata", "site", "components", comp, comp+".html")
		src, err := os.ReadFile(tmplPath)
		if err != nil {
			t.Fatalf("ReadFile(%s) failed: %v", tmplPath, err)
		}
		res := r.ValidateTemplate(templatesDir, "components/"+comp+".html", string(src), nil)
		if !res.OK {
			t.Fatalf("expected %s template validation to pass, got phase=%s line=%d err=%s", comp, res.Phase, res.Line, res.Error)
		}
	}
}

func TestLoadAndRenderRealSiteDirectoryPages(t *testing.T) {
	site, err := content.LoadAll(filepath.Join("..", "..", "testdata", "site", "content"))
	if err != nil {
		t.Fatalf("content.LoadAll(site/content) failed: %v", err)
	}
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	r.SetSchemas(site.Schemas)

	tabLinks := []string{
		`<nav class="search-scope-tabs"`,
		`href="/zoeken/"`,
		`href="/dokters/"`,
		`href="/nieuws/"`,
		`href="/specialismen/"`,
	}

	for _, tc := range []struct {
		route       string
		schemaName  string
		expectedCSS string
	}{
		{route: "/dokters/", schemaName: "doctor", expectedCSS: "/styles/components/doctor-list.css"},
		{route: "/specialismen/", schemaName: "specialism", expectedCSS: "/styles/components/specialism-list.css"},
		{route: "/nieuws/", schemaName: "news", expectedCSS: "/styles/components/news-list.css"},
	} {
		sc := site.SchemasByName[tc.schemaName]
		if sc == nil {
			t.Fatalf("missing schema %q in site", tc.schemaName)
		}
		if sc.Overview.Enabled {
			t.Fatalf("expected %s schema overview.enabled to be false", tc.schemaName)
		}
		page := site.Routes[tc.route]
		if page == nil || page.Type != "page" {
			t.Fatalf("expected editable page entity at %s, got %+v", tc.route, page)
		}
		out, err := r.RenderEntity(site, page, site.SchemasByName["page"], false)
		if err != nil {
			t.Fatalf("RenderEntity(%s) failed: %v", tc.route, err)
		}
		html := string(out)
		wants := []string{
			`<cms-content-list scope="` + tc.schemaName + `-nl"`,
			`<cms-search mode="page" type="` + tc.schemaName + `" scope="` + tc.schemaName + `-nl"`,
			`<select class="content-list-select" data-filter="tags"`,
			`<cms-pagination lang="nl"`,
			`/styles/components/cms-content-list.css`,
			`/styles/components/cms-pagination.css`,
			tc.expectedCSS,
		}
		for _, want := range wants {
			if !strings.Contains(html, want) {
				t.Fatalf("expected rendered %s page to contain %q\nHTML:\n%s", tc.route, want, html)
			}
		}
		if strings.Contains(html, "search-scope-tabs") {
			t.Fatalf("did not expect search-scope-tabs on directory page %s", tc.route)
		}
	}

	// Verify /zoeken/ global search page renders with unified scope tabs linking /dokters/, /nieuws/, /specialismen/
	searchPage := site.Routes["/zoeken/"]
	if searchPage == nil || searchPage.Type != "page" {
		t.Fatalf("expected editable global search page entity at /zoeken/, got %+v", searchPage)
	}
	searchOut, err := r.RenderEntity(site, searchPage, site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity(/zoeken/) failed: %v", err)
	}
	searchHTML := string(searchOut)
	searchWants := append([]string{
		`scope="global-nl"`,
		`<cms-search-results type="global"`,
		`/styles/components/cms-pagination.css`,
		`/styles/components/search-page.css`,
	}, tabLinks...)
	for _, want := range searchWants {
		if !strings.Contains(searchHTML, want) {
			t.Fatalf("expected /zoeken/ page to contain %q\nHTML:\n%s", want, searchHTML)
		}
	}

	// Verify the 3 duplicate scoped search routes were removed
	for _, removed := range []string{"/dokters/zoeken/", "/nieuws/zoeken/", "/specialismen/zoeken/"} {
		if existing := site.Routes[removed]; existing != nil {
			t.Fatalf("expected duplicate scoped search route %s to be removed, still found %+v", removed, existing)
		}
	}
}

func TestLoadAndRenderRealSiteHomePage(t *testing.T) {
	site, err := content.LoadAll(filepath.Join("..", "..", "testdata", "site", "content"))
	if err != nil {
		t.Fatalf("content.LoadAll(site/content) failed: %v", err)
	}
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	r.SetSchemas(site.Schemas)

	homePage := site.Routes["/"]
	if homePage == nil || homePage.Type != "page" {
		t.Fatalf("expected editable page entity at /, got %+v", homePage)
	}

	liveOut, err := r.RenderIndex(site, false)
	if err != nil {
		t.Fatalf("RenderIndex(false) failed: %v", err)
	}
	liveHTML := string(liveOut)
	for _, want := range []string{
		`<title>Zenith Medical Center</title>`,
		`class="home-page"`,
		`class="cms-component cms-component-hero`,
		`Welkom bij Zenith Medisch Centrum`,
		`<form class="hero-search-form" action="/zoeken/" method="GET"`,
		`<input id="hero-search-input"`,
		`class="cms-component cms-component-quick-actions`,
		`Snel naar`,
		`class="cms-component cms-component-latest-news`,
		`BLIJF OP DE HOOGTE`,
		`MEER NIEUWS`,
		`class="cms-component cms-component-feature-banner`,
		`/static/media_lib/zenith-care-demo/1000w.webp`,
		`kwaliteitsvolle gezondheidszorg</strong>`,
		`/styles/components/hero.css`,
		`/styles/components/latest-news.css`,
		`/styles/components/feature-banner.css`,
		`/styles/components/cms-quick-actions.css`,
	} {
		if !strings.Contains(liveHTML, want) {
			t.Fatalf("expected Live homepage HTML to contain %q\nHTML:\n%s", want, liveHTML)
		}
	}
	for _, unwanted := range []string{`class="page-card"`, `class="breadcrumb"`, `<pre>`, `<code>`, `main.js`} {
		if strings.Contains(liveHTML, unwanted) {
			t.Fatalf("did not expect %q in Live homepage HTML\nHTML:\n%s", unwanted, liveHTML)
		}
	}

	draftOut, err := r.RenderIndex(site, true)
	if err != nil {
		t.Fatalf("RenderIndex(true) failed: %v", err)
	}
	draftHTML := string(draftOut)
	for _, want := range []string{
		`data-cms-edit="/admin/entities/page/edit/home?lang=nl&amp;tab=content"`,
		`data-cms-component-url="/admin/components/?component=hero"`,
		`data-cms-component-url="/admin/components/?component=latest-news"`,
		`data-cms-component-url="/admin/components/?component=feature-banner"`,
	} {
		if !strings.Contains(draftHTML, want) {
			t.Fatalf("expected Draft homepage HTML to contain %q", want)
		}
	}
}
