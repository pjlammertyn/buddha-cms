package renderer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"buddha-cms/internal/content"
)

func TestRenderEntitySanitizesAndRendersCleanHTML(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"content/specialisms/cardiology-nl.md": []byte("---\nlang: nl\nurl: /specialismen/cardiologie\ntitle: Cardiologie\ncategory: Internal & Cardiovascular\nsummary: Hartzorg\n---\n\nHart.\n"),
		"content/doctors/dr-jan-nl.md":         []byte("---\nlang: nl\nurl: /dokters/dr-jan\ntitle: Dr. Jan\nrole: Senior Consultant\navailability: accepting\nspecialisms: [cardiology]\nphoto:\n  base: /static/uploads/dr-jan-12345678\n  widths: [400, 800]\n  alt: Dr. Jan\n---\n\nHello **world**! See [Cardiologie](specialisms/cardiology.md)\n\n<script>alert('xss')</script>\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}
	doc := site.Entities["doctor"]["dr-jan-nl"]

	out, err := r.RenderEntity(site, doc, site.SchemasByName["doctor"], false)
	if err != nil {
		t.Fatalf("RenderEntity failed: %v", err)
	}
	html := string(out)

	if !strings.Contains(html, `href="/specialismen/cardiologie/"`) {
		t.Fatal("expected .md link to be translated to /specialismen/cardiologie/")
	}

	if strings.Contains(html, "data-pagefind") || strings.Contains(html, "data-search-exclude-global") {
		t.Fatal("expected rendered HTML to omit data-pagefind and data-search-exclude-global attributes")
	}

	if strings.Contains(html, "<script>alert") {
		t.Fatal("expected bluemonday to strip <script> tag from markdown")
	}
	if strings.Contains(html, "<cms-markdown-renderer>") {
		t.Fatal("expected static Live doctor page to omit <cms-markdown-renderer> wrapper")
	}
	if !strings.Contains(html, `<div class="markdown-body"`) {
		t.Fatal("expected markdown-body wrapper on Live doctor page")
	}
	if !strings.Contains(html, `srcset="/static/uploads/dr-jan-12345678/400w.webp 400w, /static/uploads/dr-jan-12345678/800w.webp 800w"`) {
		t.Fatal("expected responsive WebP srcset")
	}
	if !strings.Contains(html, `<a href="/specialismen/cardiologie/"`) || !strings.Contains(html, `>Cardiologie</a>`) {
		t.Fatal("expected standard anchor link to specialism")
	}
	// Pure static Live doctor page ships 0 KB external JS: no <script src=...> or modulepreload,
	// only the prerendered fallback search form and tiny lazy cms-search bootstrapper.
	if strings.Contains(html, `<script type="module" src=`) || strings.Contains(html, `<link rel="modulepreload"`) {
		t.Fatal("expected pure static Live doctor page to ship 0 KB external JS on initial load")
	}
	if !strings.Contains(html, `<form class="header-search-form"`) || !strings.Contains(html, `cms-search[mode="header"]`) {
		t.Fatal("expected prerendered header search form and lazy cms-search bootstrapper")
	}
	if !strings.Contains(html, `<script type="module">try{const k="cms_preferred_lang"`) {
		t.Fatal("expected deferred, minimized module language script in head")
	}
	if strings.Contains(html, `href="/static/assets/search`) || strings.Contains(html, `src="/static/assets/search`) || strings.Contains(html, "/static/assets/admin") {
		t.Fatal("expected doctor page not to load search or admin assets")
	}

	// Draft preview should wrap with <cms-markdown-renderer> and preload/load main.js for live client updates
	draftOut, err := r.RenderEntity(site, doc, site.SchemasByName["doctor"], true)
	if err != nil {
		t.Fatalf("RenderEntity Draft failed: %v", err)
	}
	draftHTML := string(draftOut)
	if !strings.Contains(draftHTML, `<cms-markdown-renderer`) || !strings.Contains(draftHTML, `<div class="markdown-body"`) {
		t.Fatal("expected Draft doctor page to include Light DOM cms-markdown-renderer wrapper")
	}
	if !strings.Contains(draftHTML, `<link rel="modulepreload" href="/static/assets/main`) {
		t.Fatal("expected Draft page with cms-markdown-renderer island to emit modulepreload for main entry")
	}
}

func TestRenderSearchTemplates(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"site/content/settings.yaml": []byte("site_title: Test Hospital\nlanguages: [nl]\ndefault_language: nl\n"),
		"site/content/pages/zoeken-nl.md": []byte(
			"---\nlang: nl\nurl: /zoeken/\ntitle: Zoeken\n---\n\n:::component:search_page\nscope: global\nplaceholder: \"Zoek in alle content...\"\npage_size: \"5\"\n:::\n",
		),
		"site/content/pages/dokters-zoeken-nl.md": []byte(
			"---\nlang: nl\nurl: /dokters/zoeken/\ntitle: Dokters zoeken\n---\n\n:::component:search_page\nscope: doctor\nbadge: \"Dokter\"\npage_size: \"5\"\n:::\n",
		),
		"site/content/pages/specialismen-zoeken-nl.md": []byte(
			"---\nlang: nl\nurl: /specialismen/zoeken/\ntitle: Specialismen zoeken\n---\n\n:::component:search_page\nscope: specialism\nbadge: \"Specialisme\"\npage_size: \"5\"\n:::\n",
		),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	// Global search page
	out, err := r.RenderEntity(site, site.Entities["page"]["zoeken-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity global search failed: %v", err)
	}
	html := string(out)
	if !strings.Contains(html, `<cms-search mode="page" type="global"`) || !strings.Contains(html, `<cms-search-results type="global"`) {
		t.Fatalf("expected cms-search and cms-search-results in global search output, got:\n%s", html)
	}
	if !strings.Contains(html, `/styles/components/search-page.css`) {
		t.Fatalf("expected search-page component stylesheet in search output")
	}
	if !strings.Contains(html, `/styles/components/cms-pagination.css`) {
		t.Fatalf("expected cms-pagination component stylesheet in search output")
	}
	if strings.Contains(html, `search.css`) {
		t.Fatalf("expected no legacy search.css link in search output")
	}

	// Doctor search page
	docOut, err := r.RenderEntity(site, site.Entities["page"]["dokters-zoeken-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity doctor search failed: %v", err)
	}
	docHtml := string(docOut)
	if !strings.Contains(docHtml, `<cms-search-results type="doctor"`) || !strings.Contains(docHtml, `badge="Dokter"`) {
		t.Fatalf("expected doctor cms-search-results attributes, got:\n%s", docHtml)
	}

	// Specialism search page
	specOut, err := r.RenderEntity(site, site.Entities["page"]["specialismen-zoeken-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity specialism search failed: %v", err)
	}
	specHtml := string(specOut)
	if !strings.Contains(specHtml, `<cms-search-results type="specialism"`) || !strings.Contains(specHtml, `badge="Specialisme"`) {
		t.Fatalf("expected specialism cms-search-results attributes, got:\n%s", specHtml)
	}
}

func TestRenderAdminTemplates(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	schemas := []*content.Schema{
		{Name: "doctor", Label: "Dokter", Folder: "content/doctors"},
		{Name: "specialism", Label: "Specialisme", Folder: "content/specialisms"},
	}
	site := &content.SiteData{
		Settings: content.DefaultSettings(),
		Schemas:  schemas,
		EntityLists: map[string][]*content.Entity{
			"doctor": {
				{
					Type:   "doctor",
					ID:     "dr-jan-fr",
					BaseID: "dr-jan",
					Lang:   "fr",
					Title:  "Dr. Jan (FR)",
					Route:  "/fr/medecins/dr-jan/",
					Translations: map[string]string{
						"nl": "/dokters/dr-jan/",
						"fr": "/fr/medecins/dr-jan/",
					},
				},
				{
					Type:   "doctor",
					ID:     "dr-jan-nl",
					BaseID: "dr-jan",
					Lang:   "nl",
					Title:  "Dr. Jan",
					Route:  "/dokters/dr-jan/",
					Translations: map[string]string{
						"nl": "/dokters/dr-jan/",
						"fr": "/fr/medecins/dr-jan/",
					},
				},
			},
		},
	}

	// 1. Dashboard (index.html) should combine all content types into one tile linking to /admin/content-types/
	dashOut, err := r.RenderAdminDashboard(site, schemas, "admin@example.com", "nl")
	if err != nil {
		t.Fatalf("RenderAdminDashboard failed: %v", err)
	}
	dashHtml := string(dashOut)
	if !strings.Contains(dashHtml, "CMS Studio Dashboard") {
		t.Fatalf("expected CMS Studio Dashboard in output, got: %s", dashHtml)
	}
	if !strings.Contains(dashHtml, `href="/admin/content-types/"`) {
		t.Fatalf("expected combined Content Types tile linking to /admin/content-types/, got: %s", dashHtml)
	}
	if !strings.Contains(dashHtml, ">2 types<") {
		t.Fatalf("expected '2 types' badge on combined Content Types tile, got: %s", dashHtml)
	}
	if !strings.Contains(dashHtml, "admin@example.com") {
		t.Fatalf("expected user email in output")
	}
	if !strings.Contains(dashHtml, `<summary class="admin-nav-dropdown-toggle">Content Types</summary>`) {
		t.Fatalf("expected Content Types dropdown menu in admin nav")
	}
	if !strings.Contains(dashHtml, `<a href="/admin/entities/doctor/">Dokter</a>`) {
		t.Fatalf("expected doctor link inside Content Types dropdown")
	}

	// 1b. Content Types page (content_types.html) should list all content types and count unique items by BaseID (1 doctor, not 2 translations)
	typesOut, err := r.RenderAdminContentTypes(site, schemas, "admin@example.com", "nl")
	if err != nil {
		t.Fatalf("RenderAdminContentTypes failed: %v", err)
	}
	typesHtml := string(typesOut)
	if !strings.Contains(typesHtml, ">1 item<") {
		t.Fatalf("expected unique count '1 item' for multilingual doctor on content types page, got: %s", typesHtml)
	}
	if !strings.Contains(typesHtml, `href="/admin/entities/doctor/"`) || !strings.Contains(typesHtml, `href="/admin/entities/specialism/"`) {
		t.Fatalf("expected doctor and specialism cards on content types page, got: %s", typesHtml)
	}

	// 2. Entity List (list.html) should show only 1 row for dr-jan, omit language tabs & Taal column, and include search filter
	allListOut, err := r.RenderAdminEntityList(site, schemas[0], schemas, AdminListOptions{}, "admin@example.com", "nl")
	if err != nil {
		t.Fatalf("RenderAdminEntityList failed: %v", err)
	}
	allListHtml := string(allListOut)
	if strings.Count(allListHtml, "<tr>") != 2 { // 1 thead row + 1 unique tbody row
		t.Fatalf("expected 1 unique doctor row in list, got:\n%s", allListHtml)
	}
	if strings.Contains(allListHtml, "admin-lang-tabs") || strings.Contains(allListHtml, "<th>Taal</th>") {
		t.Fatalf("expected language filter tabs and Taal column to be removed, got:\n%s", allListHtml)
	}
	if !strings.Contains(allListHtml, `name="q"`) || !strings.Contains(allListHtml, "Dokter Overzicht") {
		t.Fatalf("expected search filter input and heading in entity list")
	}

	// 2b. Filter by title/slug and paginate
	site.EntityLists["doctor"] = append(site.EntityLists["doctor"], &content.Entity{
		Type:   "doctor",
		ID:     "dr-sophie-nl",
		BaseID: "dr-sophie",
		Lang:   "nl",
		Title:  "Dr. Sophie Claes",
		Route:  "/dokters/dr-sophie/",
	})
	filteredOut, err := r.RenderAdminEntityList(site, schemas[0], schemas, AdminListOptions{Query: "sophie"}, "admin@example.com", "nl")
	if err != nil {
		t.Fatalf("RenderAdminEntityList filtered failed: %v", err)
	}
	filteredHtml := string(filteredOut)
	if !strings.Contains(filteredHtml, "Dr. Sophie Claes") || strings.Contains(filteredHtml, "Dr. Jan") {
		t.Fatalf("expected only Sophie after filtering by 'sophie', got:\n%s", filteredHtml)
	}

	pagedOut, err := r.RenderAdminEntityList(site, schemas[0], schemas, AdminListOptions{Page: 1, PageSize: 1}, "admin@example.com", "nl")
	if err != nil {
		t.Fatalf("RenderAdminEntityList paginated failed: %v", err)
	}
	pagedHtml := string(pagedOut)
	if !strings.Contains(pagedHtml, "Pagina 1 van 2") || !strings.Contains(pagedHtml, "page=2") {
		t.Fatalf("expected pagination controls for 2 items with pageSize=1, got:\n%s", pagedHtml)
	}

	// 3. Entity Edit (edit.html)
	editOut, err := r.RenderAdminEntityEdit(site, schemas[0], schemas, "dr-jan", "nl", "admin@example.com", "nl")
	if err != nil {
		t.Fatalf("RenderAdminEntityEdit failed: %v", err)
	}
	editHtml := string(editOut)
	if !strings.Contains(editHtml, "Bewerk Dokter: dr-jan") {
		t.Fatalf("expected edit title in output")
	}
	if !strings.Contains(editHtml, `<cms-form type="doctor" slug="dr-jan" lang="nl">`) {
		t.Fatalf("expected cms-form tag in edit output")
	}
}

func TestRenderAdminSettingsNavAndDirectEdit(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	schemas := []*content.Schema{
		{Name: "doctor", Label: "Dokter", Folder: "content/doctors"},
		{Name: "specialism", Label: "Specialisme", Folder: "content/specialisms"},
		content.BuiltInSettingsSchema(),
	}
	site := &content.SiteData{
		Settings: content.DefaultSettings(),
		Schemas:  schemas,
	}

	// 1. Dashboard & Content Types exclude singleton settings from Content Types,
	//    while Studio nav & Dashboard tile show /admin/settings/ when Access.Settings == true.
	adminAccess := DefaultAdminAccess()
	dashOut, err := r.RenderAdminDashboard(site, schemas, "admin@example.com", "nl", adminAccess)
	if err != nil {
		t.Fatalf("RenderAdminDashboard failed: %v", err)
	}
	dashHTML := string(dashOut)
	if !strings.Contains(dashHTML, ">2 types<") {
		t.Fatalf("expected '2 types' (excluding singleton settings), got:\n%s", dashHTML)
	}
	if strings.Contains(dashHTML, "/admin/entities/settings/") {
		t.Fatalf("expected no /admin/entities/settings/ link in dashboard/nav")
	}
	if !strings.Contains(dashHTML, `href="/admin/settings/"`) {
		t.Fatalf("expected /admin/settings/ link in Studio nav / dashboard when Access.Settings=true")
	}

	typesOut, err := r.RenderAdminContentTypes(site, schemas, "admin@example.com", "nl", adminAccess)
	if err != nil {
		t.Fatalf("RenderAdminContentTypes failed: %v", err)
	}
	if strings.Contains(string(typesOut), "/admin/entities/settings/") {
		t.Fatalf("expected singleton settings to be omitted from /admin/content-types/")
	}

	// 2. When Access.Settings == false, /admin/settings/ is hidden from nav & dashboard.
	editorAccess := DefaultAdminAccess()
	editorAccess.Settings = false
	editorDashOut, err := r.RenderAdminDashboard(site, schemas, "editor@example.com", "nl", editorAccess)
	if err != nil {
		t.Fatalf("RenderAdminDashboard (editor) failed: %v", err)
	}
	if strings.Contains(string(editorDashOut), `href="/admin/settings/"`) {
		t.Fatalf("expected /admin/settings/ to be hidden when Access.Settings=false")
	}

	// 3. Direct RenderAdminEntityEdit for singleton settings uses direct title and breadcrumb (no list step).
	settingsEditOut, err := r.RenderAdminEntityEdit(site, content.BuiltInSettingsSchema(), schemas, "site", "nl", "admin@example.com", "nl", adminAccess)
	if err != nil {
		t.Fatalf("RenderAdminEntityEdit (settings) failed: %v", err)
	}
	settingsEditHTML := string(settingsEditOut)
	if !strings.Contains(settingsEditHTML, `<cms-form type="settings" slug="site"`) {
		t.Fatalf("expected <cms-form type=\"settings\" slug=\"site\">")
	}
	if !strings.Contains(settingsEditHTML, "<h1>Site-instellingen &amp; Layout</h1>") {
		t.Fatalf("expected direct settings heading without ': site', got:\n%s", settingsEditHTML)
	}
	if strings.Contains(settingsEditHTML, "/admin/entities/settings/") {
		t.Fatalf("expected breadcrumbs on settings edit page to omit /admin/entities/settings/")
	}
}

func TestRenderSEOMetaTagsAndSitemapNoIndex(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"content/settings.yaml":      []byte("site_title: Medical Center\nsite_url: https://hospital.example\nseo_meta_title: Medical Center | Care\nseo_meta_description: Default hospital description.\nseo_keywords: Hospital, Care\nseo_og_image: /static/media_lib/site-logo-a1b2c3d4/site-logo.svg\nlanguages: [nl, fr]\ndefault_language: nl\n"),
		"content/pages/public-nl.md": []byte("---\nlang: nl\nurl: /patient/bereikbaarheid\ntitle: Bereikbaarheid\nsummary: Parkeren en route.\n---\n\nWelkom.\n"),
		"content/pages/public-fr.md": []byte("---\nlang: fr\nurl: /fr/patient/acces\ntitle: Accès\nsummary: Parking et itinéraire.\n---\n\nBienvenue.\n"),
		"content/pages/hidden-nl.md": []byte("---\nlang: nl\nurl: /patient/intern\ntitle: Interne Pagina\nseo:\n  meta_title: Custom SEO Title\n  meta_description: Custom SEO description for search engines.\n  keywords: cardio, rumbeke\n  noindex: true\n  nofollow: true\n  og_image: https://cdn.example/og.png\n---\n\nIntern.\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	// 1. Page with explicit SEO component overrides renders custom meta, OG, Twitter, and robots tags
	hidden := site.Entities["page"]["hidden-nl"]
	hiddenOut, err := r.RenderEntity(site, hidden, site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity hidden failed: %v", err)
	}
	hiddenHTML := string(hiddenOut)
	for _, want := range []string{
		`<title>Custom SEO Title</title>`,
		`<meta name="description" content="Custom SEO description for search engines.">`,
		`<meta name="keywords" content="cardio, rumbeke">`,
		`<meta name="robots" content="noindex, nofollow">`,
		`<meta property="og:title" content="Custom SEO Title">`,
		`<meta property="og:image" content="https://cdn.example/og.png">`,
		`<meta name="twitter:card" content="summary_large_image">`,
		`<meta name="twitter:image" content="https://cdn.example/og.png">`,
		`<link rel="canonical" href="https://hospital.example/patient/intern/">`,
	} {
		if !strings.Contains(hiddenHTML, want) {
			t.Fatalf("expected %s in rendered HTML, got:\n%s", want, hiddenHTML)
		}
	}

	// 2. Page without explicit SEO block falls back to title, summary, and settings.yaml defaults (with absolute og:image)
	pub := site.Entities["page"]["public-nl"]
	pubOut, err := r.RenderEntity(site, pub, site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity public failed: %v", err)
	}
	pubHTML := string(pubOut)
	for _, want := range []string{
		`<title>Bereikbaarheid — Medical Center</title>`,
		`<link rel="canonical" href="https://hospital.example/patient/bereikbaarheid/">`,
		`<link rel="alternate" hreflang="nl" href="https://hospital.example/patient/bereikbaarheid/">`,
		`<link rel="alternate" hreflang="fr" href="https://hospital.example/fr/patient/acces/">`,
		`<meta name="description" content="Parkeren en route.">`,
		`<meta name="keywords" content="Hospital, Care">`,
		`<meta name="robots" content="index, follow">`,
		`<meta property="og:image" content="https://hospital.example/static/media_lib/site-logo-a1b2c3d4/site-logo.svg">`,
	} {
		if !strings.Contains(pubHTML, want) {
			t.Fatalf("expected fallback %s in rendered HTML, got:\n%s", want, pubHTML)
		}
	}

	// 3. noindex page is excluded from sitemap.xml while public page is included
	sm, err := BuildSitemapXML(site, schemas, "", nil, true, nil, time.Now())
	if err != nil {
		t.Fatalf("BuildSitemapXML failed: %v", err)
	}
	smStr := string(sm)
	if !strings.Contains(smStr, "https://hospital.example/patient/bereikbaarheid/") {
		t.Fatalf("expected public page in sitemap.xml, got:\n%s", smStr)
	}
	if strings.Contains(smStr, "https://hospital.example/patient/intern/") {
		t.Fatalf("expected noindex page to be excluded from sitemap.xml, got:\n%s", smStr)
	}

	// 4. manifest.webmanifest link & BuildWebManifest output
	if !strings.Contains(pubHTML, `<link rel="manifest" href="/manifest.webmanifest">`) {
		t.Fatalf("expected manifest.webmanifest link in head")
	}
	manifestStr := string(BuildWebManifest(site.Settings))
	if !strings.Contains(manifestStr, `"name": "Medical Center"`) || !strings.Contains(manifestStr, `"start_url": "/"`) {
		t.Fatalf("unexpected webmanifest JSON: %s", manifestStr)
	}

	// 5. Schema-defined image fields emit responsive <link rel="preload" as="image"> tags for all 5 breakpoints
	filesWithImg := map[string][]byte{
		"content/settings.yaml":    files["content/settings.yaml"],
		"content/pages/hero-nl.md": []byte("---\nlang: nl\nurl: /patient/hero\ntitle: Hero Page\nhero_image:\n  base: /static/media_lib/header-7a99577a\n  widths: [64, 768, 1000, 1920, 2560]\n  alt: Header\n---\n\nBody.\n"),
	}
	siteImg, err := content.LoadFromFilesWithSchemas(filesWithImg, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}
	heroOut, err := r.RenderEntity(siteImg, siteImg.Entities["page"]["hero-nl"], siteImg.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity hero failed: %v", err)
	}
	heroHTML := string(heroOut)
	for _, want := range []string{
		`<link rel="preload" as="image" imagesrcset="/static/media_lib/header-7a99577a/2560w.webp" media="(min-width: 1920px)" fetchpriority="high">`,
		`<link rel="preload" as="image" imagesrcset="/static/media_lib/header-7a99577a/1920w.webp" media="(min-width: 1000px) and (max-width: 1919px)" fetchpriority="high">`,
		`<link rel="preload" as="image" imagesrcset="/static/media_lib/header-7a99577a/1000w.webp" media="(min-width: 769px) and (max-width: 999px)" fetchpriority="high">`,
		`<link rel="preload" as="image" imagesrcset="/static/media_lib/header-7a99577a/768w.webp" media="(min-width: 64px) and (max-width: 768px)" fetchpriority="high">`,
		`<link rel="preload" as="image" imagesrcset="/static/media_lib/header-7a99577a/64w.webp" media="(max-width: 64px)" fetchpriority="high">`,
	} {
		if !strings.Contains(heroHTML, want) {
			t.Fatalf("expected image preload %s in HTML, got:\n%s", want, heroHTML)
		}
	}
}

func TestPerComponentCSSAutoLoading(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"content/settings.yaml":     []byte("site_title: Test Hospital\nlanguages: [nl]\ndefault_language: nl\n"),
		"content/pages/plain-nl.md": []byte("---\nlang: nl\nurl: /plain\ntitle: Plain Page\n---\n\nJust static text.\n"),
		"content/pages/sched-nl.md": []byte("---\nlang: nl\nurl: /sched\ntitle: Schedule Page\n---\n\n:::component:doctor_schedule\nheading: Raadplegingen\nslots: \"Maandag::09:00-12:00\"\n:::\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	// 1. Plain page must NOT load doctor-schedule.css, cms-accordion.css, or site-chatbot.css eagerly
	plainOut, err := r.RenderEntity(site, site.Entities["page"]["plain-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity plain failed: %v", err)
	}
	plainHTML := string(plainOut)
	for _, unwanted := range []string{
		"doctor-schedule.css",
		"cms-accordion.css",
		"cost-simulator.css",
		`<link rel="stylesheet" href="/styles/components/site-chatbot.css">`,
		`<link rel="stylesheet" href="/styles/components/cms-lightbox.css">`,
	} {
		if strings.Contains(plainHTML, unwanted) {
			t.Fatalf("did not expect %s on plain page, got:\n%s", unwanted, plainHTML)
		}
	}
	// Chatbot FAB still receives data-chatbot-css for lazy-on-click loading
	if !strings.Contains(plainHTML, `data-chatbot-css="/styles/components/site-chatbot.css"`) {
		t.Fatalf("expected data-chatbot-css attribute on <site-chatbot>, got:\n%s", plainHTML)
	}

	// 2. Page with <doctor-schedule> loads doctor-schedule.css automatically
	schedOut, err := r.RenderEntity(site, site.Entities["page"]["sched-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity sched failed: %v", err)
	}
	if !strings.Contains(string(schedOut), `<link rel="stylesheet" href="/styles/components/doctor-schedule.css">`) {
		t.Fatalf("expected doctor-schedule.css link on schedule page, got:\n%s", string(schedOut))
	}

	// 3. Live hashed component CSS URLs override Draft /styles/components/ paths
	r.SetComponentCSSURLs(map[string]string{
		"doctor-schedule": "/static/assets/comp-doctor-schedule-deadbeef.css",
		"site-chatbot":    "/static/assets/comp-site-chatbot-cafebabe.css",
	})
	liveOut, err := r.RenderEntity(site, site.Entities["page"]["sched-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity sched Live failed: %v", err)
	}
	liveHTML := string(liveOut)
	if !strings.Contains(liveHTML, `<link rel="stylesheet" href="/static/assets/comp-doctor-schedule-deadbeef.css">`) {
		t.Fatalf("expected hashed Live doctor-schedule CSS URL, got:\n%s", liveHTML)
	}
	if !strings.Contains(liveHTML, `data-chatbot-css="/static/assets/comp-site-chatbot-cafebabe.css"`) {
		t.Fatalf("expected hashed Live data-chatbot-css URL, got:\n%s", liveHTML)
	}
}

func TestHierarchicalPageBreadcrumbs(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"content/settings.yaml":               []byte("site_title: Zenith Medical Center\nlanguages: [nl]\ndefault_language: nl\n"),
		"content/pages/ik-ben-bezoeker-nl.md": []byte("---\nlang: nl\nurl: /ik-ben-bezoeker\ntitle: Bezoeker\n---\n\nBezoeker.\n"),
		"content/pages/bereikbaarheid-nl.md":  []byte("---\nlang: nl\nurl: /bezoeker/bereikbaarheid\ntitle: Bereikbaarheid\n---\n\nRoute.\n"),
		"content/pages/parkeren-nl.md":        []byte("---\nlang: nl\nurl: /bezoeker/bereikbaarheid/parkeren\ntitle: Parkeren\n---\n\nParking.\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	out, err := r.RenderEntity(site, site.Entities["page"]["parkeren-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity failed: %v", err)
	}
	html := string(out)
	for _, want := range []string{
		`<a class="breadcrumb-link" href="/ik-ben-bezoeker/">Bezoeker</a>`,
		`<a class="breadcrumb-link" href="/bezoeker/bereikbaarheid/">Bereikbaarheid</a>`,
		`<span class="breadcrumb-current" aria-current="page">Parkeren</span>`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("expected breadcrumb %s in HTML, got:\n%s", want, html)
		}
	}
}

func TestRenderIncludesHoverPrerenderSpeculationRules(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"content/settings.yaml":     []byte("site_title: Test Site\nlanguages: [nl]\ndefault_language: nl\n"),
		"content/pages/plain-nl.md": []byte("---\nlang: nl\nurl: /plain\ntitle: Plain Page\n---\n\nHello.\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	out, err := r.RenderEntity(site, site.Entities["page"]["plain-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity failed: %v", err)
	}
	html := string(out)

	const openTag = `<script type="speculationrules">`
	start := strings.Index(html, openTag)
	if start == -1 {
		t.Fatalf("expected %s in rendered HTML", openTag)
	}
	rest := html[start+len(openTag):]
	end := strings.Index(rest, `</script>`)
	if end == -1 {
		t.Fatalf("expected closing </script> for speculationrules")
	}
	rawJSON := strings.TrimSpace(rest[:end])

	var parsed struct {
		Tag       string `json:"tag"`
		Prerender []struct {
			Eagerness string         `json:"eagerness"`
			Where     map[string]any `json:"where"`
		} `json:"prerender"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		t.Fatalf("speculationrules JSON is invalid: %v\nraw:\n%s", err, rawJSON)
	}
	if len(parsed.Prerender) == 0 || parsed.Prerender[0].Eagerness != "moderate" {
		t.Fatalf("expected moderate prerender rule, got: %+v", parsed.Prerender)
	}
	for _, excluded := range []string{"/admin", "/admin/*", "/api", "/api/*", "/static/*", "/logout", "/logout/*", "[download]"} {
		if !strings.Contains(rawJSON, excluded) {
			t.Fatalf("expected exclusion %q in speculationrules JSON:\n%s", excluded, rawJSON)
		}
	}
}

func TestClientRouterFeatureFlagDefaultDisabledAndOptIn(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)

	files := map[string][]byte{
		"content/settings.yaml":     []byte("site_title: Test Site\nlanguages: [nl]\ndefault_language: nl\n"),
		"content/pages/plain-nl.md": []byte("---\nlang: nl\nurl: /plain\ntitle: Plain Page\n---\n\nHello.\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}

	mainJSURL := r.assets.EntryJS("src/main.ts", "/static/assets/main.js")
	mainScriptTag := `src="` + mainJSURL + `"`

	// 1. Default disabled: no data-client-router, no eager main.js on plain static page, chatbot has data-persist="chat"
	disabledOut, err := r.RenderEntity(site, site.Entities["page"]["plain-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity (disabled) failed: %v", err)
	}
	disabledHTML := string(disabledOut)
	if strings.Contains(disabledHTML, `data-client-router="true"`) {
		t.Fatalf("expected client router disabled by default, got data-client-router in HTML")
	}
	if strings.Contains(disabledHTML, mainScriptTag) {
		t.Fatalf("expected plain static page to skip %s when client router is disabled", mainScriptTag)
	}
	if !strings.Contains(disabledHTML, `<site-chatbot data-persist="chat"`) {
		t.Fatalf("expected <site-chatbot data-persist=\"chat\"> in footer")
	}
	if !strings.Contains(disabledHTML, `<script type="speculationrules">`) {
		t.Fatalf("expected speculationrules when client router is disabled")
	}

	// 2. Opt-in enabled: data-client-router="true" on <html>, main.js loaded on plain static page, speculationrules omitted
	r.SetClientRouterEnabled(true)
	enabledOut, err := r.RenderEntity(site, site.Entities["page"]["plain-nl"], site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity (enabled) failed: %v", err)
	}
	enabledHTML := string(enabledOut)
	if !strings.Contains(enabledHTML, `data-client-router="true"`) {
		t.Fatalf("expected data-client-router=\"true\" when client router is enabled")
	}
	if !strings.Contains(enabledHTML, mainScriptTag) {
		t.Fatalf("expected %s to load on plain static page when client router is enabled", mainScriptTag)
	}
	if strings.Contains(enabledHTML, `<script type="speculationrules">`) {
		t.Fatalf("expected speculationrules to be omitted when client router is enabled")
	}
}

func TestBuildLangLinksIncludesExtraPageTranslations(t *testing.T) {
	settings := content.SiteSettings{
		DefaultLanguage: "nl",
		Languages:       []string{"nl"},
	}

	single := buildLangLinks(settings, "nl", map[string]string{"nl": "/contact/"})
	if len(single) != 1 || single[0].Code != "nl" || single[0].URL != "/contact/" || !single[0].Active {
		t.Fatalf("expected single language link for untranslated page, got %+v", single)
	}

	multi := buildLangLinks(settings, "fr", map[string]string{
		"nl": "/contact/",
		"fr": "/fr/contact/",
		"de": "/de/kontakt/",
	})
	if len(multi) != 3 {
		t.Fatalf("expected 3 lang links (nl, de, fr), got %+v", multi)
	}
	if multi[0].Code != "nl" || multi[1].Code != "de" || multi[2].Code != "fr" || !multi[2].Active {
		t.Fatalf("expected ordered lang links [nl, de, fr] with active fr, got %+v", multi)
	}
}

func TestGeneratorMetaInjectedInLiveAndDraftWithoutDuplication(t *testing.T) {
	baseTmplDir := filepath.Join("..", "..", "testdata", "site", "templates")
	adminDir := filepath.Join("..", "..", "frontend", "templates_admin")

	// 1. Minimal layout WITHOUT <meta name="generator"> still gets injected in both Live and Draft.
	customDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(customDir, "layout.html"), []byte(`<!DOCTYPE html><html><head><title>{{.PageTitle}}</title></head><body>{{.BodyHTML}}</body></html>`), 0o644)
	_ = os.WriteFile(filepath.Join(customDir, "page.html"), []byte(`{{.Current.ContentHTML}}`), 0o644)
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r, err := New(customDir, adminDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	r.SetSchemas(schemas)

	site, err := content.LoadFromFilesWithSchemas(map[string][]byte{
		"content/settings.yaml":    []byte("site_title: Test\nlanguages: [en]\ndefault_language: en\n"),
		"content/pages/hello.md":   []byte("---\nlang: en\nurl: /hello/\ntitle: Hello\n---\n\nHi\n"),
	}, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}
	page := site.Entities["page"]["hello"]

	for _, isDraft := range []bool{false, true} {
		out, err := r.RenderEntity(site, page, site.SchemasByName["page"], isDraft)
		if err != nil {
			t.Fatalf("RenderEntity(isDraft=%v) failed: %v", isDraft, err)
		}
		htmlStr := string(out)
		if count := strings.Count(htmlStr, `<meta name="generator" content="Buddha CMS">`); count != 1 {
			t.Fatalf("isDraft=%v: expected 1 generator meta tag inside head, got %d", isDraft, count)
		}
		headEnd := strings.Index(htmlStr, "</head>")
		genIdx := strings.Index(htmlStr, `<meta name="generator" content="Buddha CMS">`)
		if headEnd < 0 || genIdx < 0 || genIdx > headEnd {
			t.Fatalf("isDraft=%v: expected generator meta tag before </head>", isDraft)
		}
	}

	// 2. Layout that already contains <meta name="generator"> does not get duplicated.
	dupDir := t.TempDir()
	layoutWithGen := `<!DOCTYPE html><html><head><meta name="generator" content="Buddha CMS"></head><body>{{.BodyHTML}}</body></html>`
	_ = os.WriteFile(filepath.Join(dupDir, "layout.html"), []byte(layoutWithGen), 0o644)
	_ = os.WriteFile(filepath.Join(dupDir, "page.html"), []byte(`{{.Current.ContentHTML}}`), 0o644)
	rDup, err := New(dupDir, adminDir)
	if err != nil {
		t.Fatalf("New dup renderer failed: %v", err)
	}
	outDup, err := rDup.RenderEntity(site, page, site.SchemasByName["page"], false)
	if err != nil {
		t.Fatalf("RenderEntity dup failed: %v", err)
	}
	if count := strings.Count(strings.ToLower(string(outDup)), `name="generator"`); count != 1 {
		t.Fatalf("expected 1 generator meta tag when already present, got %d", count)
	}

	// 3. Draft admin pages also get the generator meta tag.
	rBase, err := New(baseTmplDir, adminDir)
	if err != nil {
		t.Fatalf("New base renderer failed: %v", err)
	}
	rBase.SetSchemas(schemas)
	adminOut, err := rBase.RenderAdminDashboard(site, schemas, "", "en")
	if err != nil {
		t.Fatalf("RenderAdminDashboard failed: %v", err)
	}
	if count := strings.Count(string(adminOut), `<meta name="generator" content="Buddha CMS">`); count != 1 {
		t.Fatalf("expected 1 generator meta tag in admin layout, got %d", count)
	}
}

func TestSanitizerPreservesImgAltPunctuation(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	in := `<img src="/static/hero.webp" alt="Zenith Medical Center — Care &amp; Safety: 24/7" width="1000" height="750">`
	out := r.sanitizer.Sanitize(in)
	if !strings.Contains(out, `alt="Zenith Medical Center — Care &amp; Safety: 24/7"`) {
		t.Fatalf("expected img alt punctuation to be preserved, got: %s", out)
	}
}

func TestInlineSmallComponentCSSInLiveAndExternalInDraft(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	schemas, err := content.LoadSchemas(filepath.Join("..", "..", "testdata", "site", "schemas"))
	if err != nil {
		t.Fatalf("LoadSchemas failed: %v", err)
	}
	r.SetSchemas(schemas)
	r.SetComponentCSSURLs(map[string]string{
		"cms-public-form": "/static/assets/comp-cms-public-form-deadbeef.css",
	})
	r.SetComponentInlineCSS(map[string]string{
		"cms-image": ".cms-image img{border-radius:12px;}",
	})

	files := map[string][]byte{
		"content/settings.yaml":    []byte("site_title: Test\nlanguages: [en]\ndefault_language: en\n"),
		"content/pages/test-en.md": []byte("---\nlang: en\nurl: /test/\ntitle: Test\n---\n\n:::component:image\nurl: \"/static/a.webp\"\nalt: \"A\"\n:::\n\n<cms-public-form form-id=\"contact\"></cms-public-form>\n"),
	}
	site, err := content.LoadFromFilesWithSchemas(files, schemas)
	if err != nil {
		t.Fatalf("LoadFromFilesWithSchemas failed: %v", err)
	}
	page := site.Entities["page"]["test-en"]
	sc := site.SchemasByName["page"]

	liveOut, err := r.RenderEntity(site, page, sc, false)
	if err != nil {
		t.Fatalf("RenderEntity live failed: %v", err)
	}
	liveHTML := string(liveOut)
	if !strings.Contains(liveHTML, `.cms-image img{border-radius:12px;}`) {
		t.Fatalf("expected small component CSS to be inlined into <style data-scoped> in Live, got:\n%s", liveHTML)
	}
	if strings.Contains(liveHTML, `href="/styles/components/cms-image.css"`) || strings.Contains(liveHTML, `comp-cms-image-`) {
		t.Fatalf("did not expect external link for inlined cms-image CSS in Live, got:\n%s", liveHTML)
	}
	if !strings.Contains(liveHTML, `href="/static/assets/comp-cms-public-form-deadbeef.css"`) {
		t.Fatalf("expected external link for non-inlined cms-public-form CSS in Live, got:\n%s", liveHTML)
	}

	draftOut, err := r.RenderEntity(site, page, sc, true)
	if err != nil {
		t.Fatalf("RenderEntity draft failed: %v", err)
	}
	draftHTML := string(draftOut)
	if !strings.Contains(draftHTML, `href="/styles/components/cms-image.css"`) {
		t.Fatalf("expected external /styles/components/cms-image.css link in Draft, got:\n%s", draftHTML)
	}
	if strings.Contains(draftHTML, `.cms-image img{border-radius:12px;}`) {
		t.Fatalf("did not expect Live inline CSS in Draft render, got:\n%s", draftHTML)
	}
}
