package renderer

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"buddha-cms/internal/content"
)

func TestAdminI18nAutoDiscoveryAndFallback(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "en.json"), []byte(`{"_label":"English","nav.dashboard":"Dashboard","only.en":"Fallback EN"}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "de.json"), []byte(`{"_label":"Deutsch","nav.dashboard":"Übersicht"}`), 0o644)

	reg, err := LoadAdminI18n(dir)
	if err != nil {
		t.Fatalf("LoadAdminI18n failed: %v", err)
	}
	if !reg.Has("de") || !reg.Has("en") {
		t.Fatalf("expected de and en to be auto-discovered, got %+v", reg.Languages())
	}
	if got := reg.T("de", "nav.dashboard"); got != "Übersicht" {
		t.Fatalf("de nav.dashboard = %q, want Übersicht", got)
	}
	// Missing key in de.json should fall back to en.json
	if got := reg.T("de", "only.en"); got != "Fallback EN" {
		t.Fatalf("de fallback only.en = %q, want Fallback EN", got)
	}
}

func TestRenderAdminDashboardMultiLanguage(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	site := &content.SiteData{Settings: content.DefaultSettings()}
	schemas := []*content.Schema{{Name: "doctor", Label: "Doctor"}}

	frOut, err := r.RenderAdminDashboard(site, schemas, "", "fr")
	if err != nil {
		t.Fatalf("RenderAdminDashboard fr failed: %v", err)
	}
	frHTML := string(frOut)
	if !strings.Contains(frHTML, `<html lang="fr">`) || !strings.Contains(frHTML, "Tableau de bord") || !strings.Contains(frHTML, "Médiathèque") {
		t.Fatalf("expected French admin UI strings and html lang=fr, got:\n%s", frHTML)
	}
	if !strings.Contains(frHTML, `<script id="admin-i18n-data" type="application/json">`) {
		t.Fatalf("expected embedded admin-i18n-data JSON bundle in admin layout")
	}

	enOut, err := r.RenderAdminDashboard(site, schemas, "", "en")
	if err != nil {
		t.Fatalf("RenderAdminDashboard en failed: %v", err)
	}
	enHTML := string(enOut)
	if !strings.Contains(enHTML, `<html lang="en">`) || !strings.Contains(enHTML, "View Live Site") {
		t.Fatalf("expected English admin UI strings and html lang=en, got:\n%s", enHTML)
	}
	if !strings.Contains(enHTML, `class="admin-brand-logo"`) ||
		!strings.Contains(enHTML, `src="/static/buddha-cms-logo.png"`) ||
		!strings.Contains(enHTML, `class="admin-dashboard-logo"`) ||
		!strings.Contains(enHTML, "Buddha-CMS") {
		t.Fatalf("expected Buddha-CMS logo mark and wordmark in admin layout and dashboard")
	}
}

func TestPluggableLocaleVisualEditLabelsAndSearchRoutes(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "en.json"), []byte(`{
		"_label": "English",
		"visual_edit.edit_content": "Edit content",
		"visual_edit.hide_overlay": "Hide edit overlay",
		"site.search": "Search",
		"site.search_route": "/en/search/",
		"site.all_results": "All results"
	}`), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "de.json"), []byte(`{
		"_label": "Deutsch",
		"visual_edit.edit_content": "Inhalt bearbeiten",
		"visual_edit.hide_overlay": "Overlay ausblenden",
		"site.search": "Suche",
		"site.search_route": "/de/suche/",
		"site.all_results": "Alle Ergebnisse"
	}`), 0o644)

	reg, err := LoadAdminI18n(dir)
	if err != nil {
		t.Fatalf("LoadAdminI18n failed: %v", err)
	}

	// Visual edit labels use de.json and fall back to English (never Dutch) for missing keys or unknown locales.
	deVE := visualEditLabelsForLang(reg, "de")
	if deVE.EditContent != "Inhalt bearbeiten" || deVE.HideOverlay != "Overlay ausblenden" {
		t.Fatalf("unexpected German visual edit labels: %+v", deVE)
	}
	if deVE.EditMetadata != "Edit metadata" {
		t.Fatalf("expected English fallback for missing key in de.json, got %q", deVE.EditMetadata)
	}
	esVE := visualEditLabelsForLang(reg, "es")
	if esVE.EditContent != "Edit content" || esVE.HideOverlay != "Hide edit overlay" {
		t.Fatalf("expected English fallback for unknown locale es, got %+v", esVE)
	}

	// Renderer searchRoute, searchTranslations, and labelsForLang respect locale JSON and SiteSettings.SearchRoutes.
	r := &Renderer{adminI18n: reg}
	settings := content.SiteSettings{
		DefaultLanguage: "de",
		Languages:       []string{"de", "es"},
	}
	if got := r.searchRoute(settings, "de"); got != "/de/suche/" {
		t.Fatalf("searchRoute(de) = %q, want /de/suche/", got)
	}
	if got := r.searchRoute(settings, "es"); got != "/es/search/" {
		t.Fatalf("searchRoute(es) = %q, want /es/search/ (generic fallback, not /en/search/ or /zoeken/)", got)
	}
	settings.SearchRoutes = map[string]string{"de": "/suche/"}
	if got := r.searchRoute(settings, "de"); got != "/suche/" {
		t.Fatalf("searchRoute(de) with settings override = %q, want /suche/", got)
	}
	trans := r.searchTranslations(settings)
	if len(trans) != 2 || trans["de"] != "/suche/" || trans["es"] != "/es/search/" {
		t.Fatalf("unexpected searchTranslations: %+v", trans)
	}
	deLabels := r.labelsForLang(settings, "de")
	if deLabels.Search != "Suche" || deLabels.AllResults != "Alle Ergebnisse" || deLabels.SearchURL != "/suche/" {
		t.Fatalf("unexpected German UILabels: %+v", deLabels)
	}
}

func TestSiteLocalesDirectoryMergesCustomLanguage(t *testing.T) {
	siteRoot := t.TempDir()
	tmplDir := filepath.Join(siteRoot, "templates")
	localesDir := filepath.Join(siteRoot, "locales")
	if err := os.MkdirAll(tmplDir, 0o755); err != nil {
		t.Fatalf("mkdir templates: %v", err)
	}
	if err := os.MkdirAll(localesDir, 0o755); err != nil {
		t.Fatalf("mkdir locales: %v", err)
	}
	_ = os.WriteFile(filepath.Join(tmplDir, "layout.html"), []byte(`<!doctype html><html lang="{{.CurrentLang}}"><body>{{.BodyHTML}}</body></html>`), 0o644)
	_ = os.WriteFile(filepath.Join(tmplDir, "page.html"), []byte(`<main data-cms-edit="/admin/entities/page/edit/home">{{.Current.Title}}</main>`), 0o644)
	_ = os.WriteFile(filepath.Join(localesDir, "de.json"), []byte(`{
		"_label": "Deutsch",
		"visual_edit.edit_content": "Seite bearbeiten",
		"site.search_route": "/de/suche/"
	}`), 0o644)

	r, err := New(tmplDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	settings := content.SiteSettings{
		SiteTitle:       "Demo",
		DefaultLanguage: "de",
		Languages:       []string{"de"},
	}
	if got := r.searchRoute(settings, "de"); got != "/de/suche/" {
		t.Fatalf("expected /de/suche/ from <site>/locales/de.json, got %q", got)
	}
	site := &content.SiteData{Settings: settings}
	entity := &content.Entity{Type: "page", ID: "home", Lang: "de", Title: "Startseite", Route: "/"}
	out, err := r.RenderEntity(site, entity, nil, true)
	if err != nil {
		t.Fatalf("RenderEntity draft failed: %v", err)
	}
	if !strings.Contains(string(out), `"Seite bearbeiten"`) {
		t.Fatalf("expected German visual edit label from <site>/locales/de.json in Draft HTML, got:\n%s", string(out))
	}
}
