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
