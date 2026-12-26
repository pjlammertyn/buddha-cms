package renderer

import (
	"encoding/json"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"buddha-cms/internal/content"
	"buddha-cms/internal/forms"
)

func TestPersonComponentEmbedsPhoneComponent(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	md := `:::component:person
name: "Dr. Jan Peeters"
role: "Cardioloog"
phone:
  number: "+32 3 123 45 67"
  label: "Secretariaat"
:::`

	out, err := r.RenderMarkdown(md)
	if err != nil {
		t.Fatalf("RenderMarkdown failed: %v", err)
	}
	html := string(out)

	if !strings.Contains(html, `cms-component-person`) {
		t.Fatalf("expected person component wrapper, got:\n%s", html)
	}
	if !strings.Contains(html, `cms-component-phone`) || !strings.Contains(html, `phone-number`) || !strings.Contains(html, `href="tel:+32`) {
		t.Fatalf("expected embedded phone component markup inside person component, got:\n%s", html)
	}
	if !strings.Contains(html, `phone-label`) || !strings.Contains(html, `(Secretariaat)`) {
		t.Fatalf("expected phone label inside embedded phone component, got:\n%s", html)
	}
	for _, cssName := range []string{"person", "phone", "feedback-form", "cms-public-form"} {
		if p := r.ComponentStylePath(cssName); p == "" {
			t.Fatalf("expected resolved stylesheet path for %s", cssName)
		}
	}
	if !bodyUsesComponentStyle(html, "person") || !bodyUsesComponentStyle(html, "phone") {
		t.Fatalf("expected bodyUsesComponentStyle to match person and phone in rendered html")
	}
}

func TestPersonComponentPriorityAndHeadingOrder(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	md := `:::component:person
name: "Dr. Elena Vance"
role: "Algemeen directeur"
priority: "high"
image:
  url: "/static/media_lib/dr-elena-vance-71da4f0b/200w.webp"
  alt: "Dr. Elena Vance"
:::

:::component:person
name: "Marcus Sterling"
image:
  url: "/static/media_lib/marcus-sterling-f889042b/200w.webp"
  alt: "Marcus Sterling"
:::`

	out, err := r.RenderMarkdown(md)
	if err != nil {
		t.Fatalf("RenderMarkdown failed: %v", err)
	}
	html := string(out)

	if !strings.Contains(html, `<h3 class="person-name"`) {
		t.Fatalf("expected h3 heading for person-name, got:\n%s", html)
	}
	if !strings.Contains(html, `fetchpriority="high"`) {
		t.Fatalf("expected fetchpriority=high for priority person photo, got:\n%s", html)
	}
	if !strings.Contains(html, `loading="lazy"`) {
		t.Fatalf("expected loading=lazy for non-priority person photo, got:\n%s", html)
	}
}

func TestMediaEmbedComponentsInMarkdown(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	md := `:::component:accordion
heading: "Veelgestelde vragen"
items: "Vraag 1::Antwoord 1"
:::

:::component:map
link: "https://www.openstreetmap.org/?mlat=50.9181&mlon=3.1657#map=16/50.9181/3.1657"
title: "Campus Rumbeke"
:::

:::component:video
link: "https://www.youtube.com/watch?v=EQ_9EocVQco"
title: "Hartzorg"
description: "Uitleg over cardiologie"
type: "card"
:::

:::component:podcast
link: "https://open.spotify.com/embed/episode/4wChEnE2sxLr3UDZBulbKW?utm_source=generator"
title: "Medical Center Podcast"
:::`

	out, err := r.RenderMarkdown(md)
	if err != nil {
		t.Fatalf("RenderMarkdown failed: %v", err)
	}
	html := string(out)

	if !strings.Contains(html, `<cms-accordion heading="Veelgestelde vragen"`) {
		t.Fatalf("expected cms-accordion element rendered from built-in template, got:\n%s", html)
	}
	if !strings.Contains(html, `<cms-map link="https://www.openstreetmap.org/`) || !strings.Contains(html, `title="Campus Rumbeke"`) {
		t.Fatalf("expected cms-map element preserved by bluemonday, got:\n%s", html)
	}
	if !strings.Contains(html, `<cms-video`) || !strings.Contains(html, `link="https://www.youtube.com/watch?v=EQ_9EocVQco"`) || !strings.Contains(html, `type="card"`) || !strings.Contains(html, `description="Uitleg over cardiologie"`) {
		t.Fatalf("expected cms-video element preserved by bluemonday, got:\n%s", html)
	}
	if !strings.Contains(html, `<cms-podcast link="https://open.spotify.com/embed/episode/4wChEnE2sxLr3UDZBulbKW`) || !strings.Contains(html, `title="Medical Center Podcast"`) {
		t.Fatalf("expected cms-podcast element preserved by bluemonday, got:\n%s", html)
	}
	for _, cssName := range []string{"cms-accordion", "cms-map", "cms-video", "cms-podcast", "cms-quick-actions", "cms-file", "cms-image"} {
		if p := r.ComponentStylePath(cssName); p == "" {
			t.Fatalf("expected resolved stylesheet path for %s", cssName)
		}
	}
}

func TestQuickActionsWithEmptyIconFourColons(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	md := `:::component:quick_actions
heading: "Onderwerpen binnen Patiënt"
items: "Zorgaanbod::/specialismen/::::Ontdek al onze diensten||Artsen::/dokters/::::Zoek een arts"
:::`

	out, err := r.RenderMarkdown(md)
	if err != nil {
		t.Fatalf("RenderMarkdown failed: %v", err)
	}
	html := string(out)

	if strings.Contains(html, "::::") || strings.Contains(html, ":::") {
		t.Fatalf("expected raw component delimiters to be rendered, got:\n%s", html)
	}
	if !strings.Contains(html, `href="/specialismen/"`) || !strings.Contains(html, `Ontdek al onze diensten`) || !strings.Contains(html, `href="/dokters/"`) {
		t.Fatalf("expected rendered quick-actions links, got:\n%s", html)
	}
}

func TestLitComponentsAutoRenderWithoutHTMLWrappers(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	md := `:::component:doctor_schedule
heading: "Raadplegingen"
slots: "Maandag: 08:30 - 12:00|Dinsdag: 13:30 - 17:00"
:::

:::component:feedback_form
mode: "survey"
survey_id: "tevredenheid"
heading: "Geef uw mening"
:::

:::component:form
form_id: "contact"
heading: "Stel een vraag"
:::

:::component:cost_simulator
heading: "Bereken uw kostprijs"
:::`

	out, err := r.RenderMarkdown(md)
	if err != nil {
		t.Fatalf("RenderMarkdown failed: %v", err)
	}
	htmlOut := string(out)

	if !strings.Contains(htmlOut, `<doctor-schedule heading="Raadplegingen" slots="Maandag: 08:30 - 12:00|Dinsdag: 13:30 - 17:00"></doctor-schedule>`) {
		t.Fatalf("expected auto-rendered <doctor-schedule>, got:\n%s", htmlOut)
	}
	if !strings.Contains(htmlOut, `<feedback-form heading="Geef uw mening" mode="survey" survey-id="tevredenheid"></feedback-form>`) {
		t.Fatalf("expected auto-rendered <feedback-form> with kebab-case survey-id, got:\n%s", htmlOut)
	}
	if !strings.Contains(htmlOut, `<cms-public-form form-id="contact" heading="Stel een vraag"`) ||
		!strings.Contains(htmlOut, `data-form="`) ||
		!strings.Contains(htmlOut, `<form class="form-stack" method="post" action="/api/forms/contact"`) ||
		!strings.Contains(htmlOut, `name="name"`) ||
		!strings.Contains(htmlOut, `name="email"`) ||
		!strings.Contains(htmlOut, `name="message"`) ||
		!strings.Contains(htmlOut, `type="submit"`) {
		t.Fatalf("expected prerendered <cms-public-form> with form-id, heading, data-form, and form fields, got:\n%s", htmlOut)
	}
	if !strings.Contains(htmlOut, `<cost-simulator heading="Bereken uw kostprijs"></cost-simulator>`) {
		t.Fatalf("expected auto-rendered <cost-simulator> with heading attr, got:\n%s", htmlOut)
	}
}

func TestPublicFormPrerendersAllFieldTypesAndSanitizesSafely(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}

	r.SetForms(map[string]*forms.Form{
		"intake": {
			ID:             "intake",
			Title:          "Intakeformulier",
			Description:    "Vul alle gegevens in.",
			SubmitLabel:    "Verstuur aanvraag",
			SuccessMessage: "Ontvangen!",
			Fields: []forms.Field{
				{Name: "full_name", Label: "Volledige naam", Type: "text", Required: true, MaxLength: 80},
				{Name: "email", Label: "E-mail", Type: "email", Required: true},
				{Name: "phone", Label: "Telefoon", Type: "tel"},
				{Name: "notes", Label: "Opmerkingen", Type: "textarea", HelpText: "Max 500 tekens", MaxLength: 500},
				{
					Name:     "department",
					Label:    "Dienst",
					Type:     "select",
					Required: true,
					Options: []forms.Option{
						{Value: "cardio", Label: "Cardiologie"},
						{Value: "ortho", Label: "Orthopedie"},
					},
				},
				{
					Name:     "contact_pref",
					Label:    "Voorkeur",
					Type:     "radio",
					Required: true,
					Options: []forms.Option{
						{Value: "mail", Label: "Via e-mail"},
						{Value: "tel", Label: "Telefonisch"},
					},
				},
				{
					Name:  "topics",
					Label: "Onderwerpen",
					Type:  "checkbox",
					Options: []forms.Option{
						{Value: "info", Label: "Info"},
						{Value: "afspraak", Label: "Afspraak"},
					},
				},
				{Name: "consent", Label: "Ik ga akkoord", Type: "checkbox", Required: true},
			},
		},
	})

	md := ":::component:form\nform_id: \"intake\"\n:::\n\n:::component:form\nform_id: \"unknown\"\nheading: \"Ontbrekend\"\n:::"
	out, err := r.RenderMarkdownForSite(nil, "nl", md)
	if err != nil {
		t.Fatalf("RenderMarkdownForSite failed: %v", err)
	}
	rendered := string(out)

	// Extract and decode data-form JSON to confirm bluemonday preserved it intact
	re := regexp.MustCompile(`data-form="([^"]+)"`)
	match := re.FindStringSubmatch(rendered)
	if len(match) != 2 {
		t.Fatalf("expected data-form attribute in rendered HTML, got:\n%s", rendered)
	}
	var decoded forms.Form
	if err := json.Unmarshal([]byte(html.UnescapeString(match[1])), &decoded); err != nil {
		t.Fatalf("data-form JSON corrupted after sanitization: %v\nraw=%s", err, match[1])
	}
	if decoded.ID != "intake" || len(decoded.Fields) != 8 {
		t.Fatalf("unexpected decoded data-form payload: %+v", decoded)
	}

	// Verify semantic elements and attributes survived bluemonday
	for _, want := range []string{
		`<form class="form-stack" method="post" action="/api/forms/intake" aria-labelledby="pf-ssr-intake-heading">`,
		`id="pf-ssr-intake-heading"`,
		`<input id="pf-ssr-intake-full_name" name="full_name" type="text" autocomplete="name" maxlength="80" required`,
		`type="email" inputmode="email" autocomplete="email" autocorrect="off" autocapitalize="none" spellcheck="false"`,
		`type="tel" inputmode="tel" autocomplete="tel" autocorrect="off" autocapitalize="none" spellcheck="false"`,
		`<textarea id="pf-ssr-intake-notes" name="notes" rows="4" maxlength="500" aria-invalid="false" aria-describedby="pf-ssr-intake-notes-hint"></textarea>`,
		`<select id="pf-ssr-intake-department" name="department" required`,
		`<fieldset class="cms-form-fieldset"><legend class="cms-form-legend">Voorkeur`,
		`type="radio" name="contact_pref" value="mail"`,
		`type="checkbox" name="topics" value="afspraak"`,
		`id="pf-ssr-intake-consent" type="checkbox" name="consent" required`,
		`name="website" type="text" tabindex="-1" autocomplete="off"`,
		`>Verstuur aanvraag</button>`,
		`<cms-public-form form-id="unknown" heading="Ontbrekend"></cms-public-form>`,
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("missing %q in prerendered form HTML:\n%s", want, rendered)
		}
	}
}

func TestDoctorScheduleRendersInDraftEntityPage(t *testing.T) {
	r, err := New(filepath.Join("..", "..", "testdata", "site", "templates"), filepath.Join("..", "..", "frontend", "templates_admin"))
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	if err := r.SetAssetManifest(filepath.Join("..", "..", "frontend", "dist")); err != nil {
		t.Fatalf("SetAssetManifest failed: %v", err)
	}

	site := &content.SiteData{
		Settings: content.DefaultSettings(),
	}
	entity := &content.Entity{
		ID:       "dr-bogaert-filip-nl",
		Type:     "doctor",
		Lang:     "nl",
		Title:    "Dr. Bogaert Filip",
		Markdown: "Verbonden aan: Anesthesie.\n\n:::component:doctor_schedule\nheading: \"Raadplegingen\"\nslots: \"Dinsdag:8 - 12 u / 12.30 - 16 u\"\n:::",
	}
	schema := &content.Schema{Name: "doctor", Label: "Doctor", Template: "doctor.html"}

	out, err := r.RenderEntity(site, entity, schema, true)
	if err != nil {
		t.Fatalf("RenderEntity Draft failed: %v", err)
	}
	html := string(out)

	if !strings.Contains(html, `<doctor-schedule heading="Raadplegingen" slots="Dinsdag:8 - 12 u / 12.30 - 16 u"`) {
		t.Fatalf("expected Draft doctor page to render <doctor-schedule> element, got:\n%s", html)
	}
	if !strings.Contains(html, `data-cms-component-url="/admin/components/?component=doctor-schedule"`) {
		t.Fatalf("expected Draft doctor-schedule to include visual edit component link, got:\n%s", html)
	}
	if !strings.Contains(html, `/styles/components/doctor-schedule.css`) {
		t.Fatalf("expected Draft doctor page to link /styles/components/doctor-schedule.css, got:\n%s", html)
	}
	if !strings.Contains(html, `/static/assets/main`) {
		t.Fatalf("expected Draft doctor page to load main JS entrypoint, got:\n%s", html)
	}
}

func TestDynamicSiteLitWidgetWithoutHardcoding(t *testing.T) {
	tmpRoot := t.TempDir()
	tmplDir := filepath.Join(tmpRoot, "site", "templates")
	widgetDir := filepath.Join(tmpRoot, "site", "widgets", "zen-badge")
	compDir := filepath.Join(tmpRoot, "site", "components", "promo-card")
	distDir := filepath.Join(tmpRoot, "frontend", "dist", ".vite")
	for _, d := range []string{tmplDir, widgetDir, compDir, distDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	if err := os.WriteFile(filepath.Join(tmplDir, "layout.html"), []byte(`<!DOCTYPE html><html lang="{{.CurrentLang}}"><head><title>{{.PageTitle}}</title>{{range .ExtraCSS}}<link rel="stylesheet" href="{{.}}">{{end}}{{range .PreloadJS}}<link rel="modulepreload" href="{{.}}">{{end}}{{if .MainJS}}<script type="module" src="{{.MainJS}}"></script>{{end}}</head><body>{{.BodyHTML}}</body></html>`), 0o644); err != nil {
		t.Fatalf("write layout: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "page.html"), []byte(`<article>{{.Current.ContentHTML}}</article>`), 0o644); err != nil {
		t.Fatalf("write page template: %v", err)
	}
	if err := os.WriteFile(filepath.Join(widgetDir, "zen-badge.ts"), []byte(`import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';

@customElement('zen-badge')
export class ZenBadge extends LitElement {
  @property({ type: String }) title = '';
  @property({ type: String, attribute: 'badge-tone' }) badgeTone = '';
}
`), 0o644); err != nil {
		t.Fatalf("write widget ts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(widgetDir, "zen-badge.yaml"), []byte(`name: zen_badge
labels:
  en: Zen Badge
fields:
  - name: label
    type: text
`), 0o644); err != nil {
		t.Fatalf("write widget yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(widgetDir, "zen-badge.css"), []byte(`.zen-badge { display: inline-flex; }`), 0o644); err != nil {
		t.Fatalf("write widget css: %v", err)
	}
	if err := os.WriteFile(filepath.Join(compDir, "promo-card.html"), []byte(`<section class="cms-component cms-component-promo-card"><h2>{{.heading}}</h2><div class="promo-body">{{.BodyHTML}}</div></section>`), 0o644); err != nil {
		t.Fatalf("write promo-card html: %v", err)
	}
	if err := os.WriteFile(filepath.Join(distDir, "manifest.json"), []byte(`{
  "src/main.ts": {"file": "assets/main-11111111.js", "name": "main", "isEntry": true},
  "site/widgets/zen-badge/zen-badge.ts": {"file": "assets/zen-badge-22222222.js", "name": "zen-badge"}
}`), 0o644); err != nil {
		t.Fatalf("write vite manifest: %v", err)
	}

	r, err := New(tmplDir)
	if err != nil {
		t.Fatalf("New renderer failed: %v", err)
	}
	if err := r.SetAssetManifest(filepath.Join(tmpRoot, "frontend", "dist")); err != nil {
		t.Fatalf("SetAssetManifest failed: %v", err)
	}

	site := &content.SiteData{Settings: content.DefaultSettings()}
	entity := &content.Entity{
		ID:    "dynamic-page-nl",
		Type:  "page",
		Lang:  "nl",
		Title: "Dynamic Page",
		Markdown: `:::component:zen_badge
label: "Zero Hardcode"
badge_tone: "calm"
lang: "nl"
:::

<zen-badge title="Inline" badge-tone="warm" onclick="alert(1)"></zen-badge>

:::component:promo_card
heading: "Promo"
body: "Markdown **bold** body."
:::`,
	}
	schema := &content.Schema{Name: "page", Label: "Page", Template: "page.html"}

	out, err := r.RenderEntity(site, entity, schema, false)
	if err != nil {
		t.Fatalf("RenderEntity failed: %v", err)
	}
	htmlOut := string(out)

	for _, want := range []string{
		`<zen-badge badge-tone="calm" label="Zero Hardcode" lang="nl"></zen-badge>`,
		`<zen-badge title="Inline" badge-tone="warm"></zen-badge>`,
		`/styles/components/zen-badge.css`,
		`/static/assets/zen-badge-22222222.js`,
		`/static/assets/main-11111111.js`,
		`<div class="promo-body"><p>Markdown <strong>bold</strong> body.</p>`,
	} {
		if !strings.Contains(htmlOut, want) {
			t.Fatalf("expected rendered output to contain %q, got:\n%s", want, htmlOut)
		}
	}
	if strings.Contains(htmlOut, "onclick") || strings.Contains(htmlOut, "alert(1)") {
		t.Fatalf("expected unsafe onclick attribute to be stripped, got:\n%s", htmlOut)
	}
}

func TestLitComponentStripsUnsafeAndDataCMSAttrs(t *testing.T) {
	tmpRoot := t.TempDir()
	tmplDir := filepath.Join(tmpRoot, "site", "templates")
	widgetDir := filepath.Join(tmpRoot, "site", "widgets", "safe-card")
	for _, d := range []string{tmplDir, widgetDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "layout.html"), []byte(`<html><body>{{.BodyHTML}}</body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmplDir, "page.html"), []byte(`{{.Current.ContentHTML}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(widgetDir, "safe-card.ts"), []byte(`import { LitElement } from 'lit';
import { customElement, property } from 'lit/decorators.js';
@customElement('safe-card')
export class SafeCard extends LitElement {
  @property({ type: String }) title = '';
  @property({ type: String }) onclick = '';
  @property({ type: String }) onfocus = '';
  @property({ type: String }) style = '';
  @property({ type: String }) srcdoc = '';
  @property({ type: String, attribute: 'data-cms-edit' }) cmsEdit = '';
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := New(tmplDir)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.RenderMarkdown(`<safe-card title="OK" onclick="alert(1)" onfocus="alert(2)" style="color:red" srcdoc="<script>" data-cms-edit="/admin/x"></safe-card>`)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, `title="OK"`) {
		t.Fatalf("expected safe title attr preserved, got:\n%s", s)
	}
	for _, forbidden := range []string{"onclick", "onfocus", "style=", "srcdoc", "data-cms-edit"} {
		if strings.Contains(s, forbidden) {
			t.Fatalf("expected unsafe attr %q stripped, got:\n%s", forbidden, s)
		}
	}
}

func TestResolveFrontendRootSkipsDistOnlySiteFrontend(t *testing.T) {
	siteRoot := t.TempDir()
	distManifestDir := filepath.Join(siteRoot, "frontend", "dist", ".vite")
	if err := os.MkdirAll(distManifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(distManifestDir, "manifest.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := resolveFrontendRoot(siteRoot)
	wrong := filepath.Join(siteRoot, "frontend")
	if filepath.Clean(got) == filepath.Clean(wrong) {
		t.Fatalf("expected resolveFrontendRoot to skip dist-only %s, got %s", wrong, got)
	}
	qaPath := filepath.Join(got, "src", "components", "cms-quick-actions", "cms-quick-actions.html")
	if _, err := os.Stat(qaPath); err != nil {
		t.Fatalf("expected resolved frontend root %s to contain %s: %v", got, qaPath, err)
	}
}
