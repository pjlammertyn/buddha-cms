# Site Authoring & Extension Guide (`site/`)

**Buddha-CMS** is 100% site-agnostic. Your website lives entirely in its own repository (mounted locally at `./site` for development, or built standalone in CI/CD) without hardcoding schemas, templates, styles, or custom widgets in Go or core TypeScript.

### Customization Ladder (80 / 15 / 5 Rule)

You do **not** need to learn every layer upfront — start with a starter kit ([`starters/README.md`](starters/README.md)) and climb only when needed:

- **80% — Everyday Site Setup (no code):** Edit **YAML schemas (`schemas/*.yaml`)**, Markdown content, and brand tokens in **`styles/custom.css`** (see [The 1-Rule CSS Guide](#the-1-rule-css-guide)).
- **15% — Custom Layouts (optional):** Tweak Go `html/template` files (`templates/*.html`) or add co-located HTML components (`components/<name>/`).
- **5% — Escape Hatch (optional):** Build interactive **Light DOM Lit widgets (`widgets/<tag>/`)** *only* when you need a bespoke client-side app such as a calculator, scheduler, or booking flow.

---

## 1. Site Repository Structure

```text
site/                            # Root of your site repository (e.g. buddha-cms-example)
├── content/
│   ├── settings.yaml            # Site title, URL, theme, accent color, entity_layout, languages, home_blocks
│   ├── permissions.yaml         # OIDC RBAC allow/deny rules for admin sections & schemas
│   ├── rag.yaml                 # Optional AI assistant persona, synonyms, stopwords & disclaimer
│   ├── media.yaml               # Auto-managed media library manifest
│   └── <folder>/                # Markdown + YAML frontmatter files (one folder per non-singleton schema)
├── schemas/
│   └── <type>.yaml              # Declarative content type schemas
├── templates/
│   ├── layout.html              # Master shell ({{.BodyHTML}}, SEO head, CSS/JS preloads)
│   ├── header.html              # {{define "site_header"}} partial + optional header.css
│   ├── footer.html              # {{define "site_footer"}} partial + optional footer.css
│   ├── index.html               # Home page template
│   ├── <type>.html              # Entity detail templates + optional sibling <type>.css
│   ├── blocks/                  # Home section blocks (block_<name>.html + optional .css)
│   └── search/                  # global.html (+ optional scoped.html / <type>.html)
├── components/                  # Site HTML components (<name>.html, .yaml, optional .css)
├── widgets/                     # Custom interactive Light DOM Lit widgets (<tag>.ts, .yaml, optional .css)
├── forms/                       # Declarative YAML forms (<id>.yaml -> /api/forms/<id>)
├── styles/
│   ├── themes/                  # Selectable base themes (light.css, dark.css, custom themes)
│   └── custom.css               # Site stylesheet / admin-editable overrides
├── static/                      # Static root files (favicon.ico, etc.) copied verbatim into dist/static/
└── media_lib/                   # Generated responsive WebP folders (<slug>-<hash8>/) and documents
```

> **Two-Branch Git Workflow (`draft` -> `live`):** The `draft -> live` workflow applies **only to this site content repository** — `cmd/cms` saves drafts on `draft`, and approving in Review UI merges `draft -> live` to trigger static CI/CD prerendering. The `buddha-cms` engine repository uses `main` + `v*` tags to release container images to GHCR.

---

## 2. Visual Editing on Draft

When browsing the `Draft` preview (`http://localhost:8080/`), `internal/renderer` annotates rendered entities, home blocks, templates, and embedded Markdown components with nonce-protected `data-cms-*` overlays:

![Draft Visual Editing](docs/visual-editing.png)

- Hover any content region, home block, or component to inspect its schema label and open **Edit content** directly to that item/tab in CMS Studio (`/admin/entities/...` or `/admin/components/...`).
- Use the **`...`** quick menu on an entity frame to jump directly to **Metadata**, **SEO**, or its **HTML/CSS template**.
- On Production (`cmd/prerender`), visual-edit metadata is **never** emitted — zero extra HTML bytes or admin links reach public visitors.

---

## 3. Declarative Content Schemas (`schemas/*.yaml`)

Adding a new content type requires only a `.yaml` file under `site/schemas/` (or creating one in `/admin/schemas/`, which can scaffold starter templates automatically):

```yaml
name: article
labels:
  nl: Artikels
  fr: Articles
  en: Articles
descriptions:
  en: News, updates, and guides sorted by publish date.
folder: content/articles
template: article.html
overview:
  enabled: true
  routes:
    en: /articles/
    nl: /nl/artikels/
  titles:
    en: Articles
sort:
  field: publish_date
  order: desc
search:
  scoped_index: true
  exclude_from_global: false
permissions:
  read:
    roles: [cms.reader, cms.editor]
  write:
    roles: [cms.editor]
fields:
  - name: title
    label: Title
    type: text
    required: true
  - name: author
    label: Author
    type: select
    relation: team
  - name: cover
    label: Cover Image
    type: image
  - name: body
    label: Body
    type: markdown
  - name: seo
    label: SEO
    type: component
    component: seo
```

### Supported Field Types

| `type` | Storage / Behavior | Admin UI Widget |
| :--- | :--- | :--- |
| `text` | Single-line string | Text input |
| `textarea` | Multi-line string | Multi-line textarea |
| `boolean` | `true` / `false` | Checkbox / toggle |
| `radio` | Enum string (`options:`) | Radio group |
| `select` | Enum string or single `relation: <schema>` | Select dropdown |
| `multiselect` | String list or multi `relation: <schema>` (with bidirectional `.Related` backlinks & build-time integrity checks) | Multi-select picker |
| `image` | `{ base, widths, alt }` object; auto-emits `<head>` responsive `<link rel="preload" imagesrcset=...>` | Media Library image picker (client-side Wasm 5-width WebP) |
| `file` / `media` | `{ url, filename, mime_type, size, title }` | Media Library document/file picker |
| `page_link` | Relative internal route string | Interactive **Choose Page** route picker modal |
| `markdown` | Markdown body + `:::component:<name>` blocks (optional `components:` allowlist) | Visual block editor + raw Markdown + live preview |
| `blocks` | Reorderable sections on singletons/landing pages | Structured block editor |
| `component` | Nested component object (`component: <name>`, e.g. `seo`) | Nested component fields |

---

## 4. Custom HTML Components (`components/<name>/`)

Create a folder `site/components/<kebab-name>/` with up to three co-located files:

- `<name>.yaml` — Component schema (`name`, `labels`, `descriptions`, `fields`) so authors can insert and edit it visually in the Markdown editor without typing YAML.
- `<name>.html` — Go `html/template` fragment rendered both in Draft/Live Go rendering and client-side preview (for templates using `{{.field}}` and `{{if}}`/`{{else}}`).
- `<name>.css` — Optional stylesheet loaded automatically **only** on pages where the component appears (hashed during `cmd/prerender` as `comp-<name>-<hash>.css`).

### Built-In Conventions for Site HTML Components

- **Automatic Markdown `BodyHTML` Prop:** Any HTML component that accepts a `body` Markdown prop automatically receives `{{.BodyHTML}}` pre-rendered through Goldmark + Bluemonday.
- **Directory Lists (`<schema>_list`):** Any HTML component named `<schema>_list` (or passing `schema: <schema>`) automatically receives `.Items`, `.Schema`, `.ActionURL`, `.SearchTabs`, `.Placeholder`, and `.FacetLabel` in `components.go` and triggers incremental rebuilds when `<schema>` entities change.
- **Latest N Feeds (`latest_<schema>`):** Components named `latest_<schema>` (or passing `schema: <schema>` and optional `count: "3"`) receive up to `count` items sorted by schema `sort` plus `.AllURL`.
- **Search Page (`search_page`):** Receives `.Scope`, `.SearchTabs`, `.ActionURL`, `.PageSize`, `.Badge`, `.Placeholder`, and `.Labels`.

### Field-Level Structured List Editor (`list_editor`)

Any component or schema `text` field can declare a multi-column UI editor in its `.yaml` without writing TypeScript:

```yaml
- name: slots
  label: Schedule
  type: text
  list_editor:
    row_sep: "|"
    col_sep: ":"
    columns:
      - key: day
        labels: { en: Day, nl: Dag }
        options: ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday"]
      - key: hours
        labels: { en: Hours, nl: Uren }
        placeholders: { en: "09:00 - 17:00" }
```

Both `<cms-form>` (editing) and `<cms-markdown-renderer>` (live preview) render `list_editor` fields dynamically from the schema.

---

## 5. Custom Lit Web Component Widgets (`widgets/<tag>/`) — Optional Escape Hatch

Most sites never need to write TypeScript or Lit — built-in engine components (Section 6) and YAML/HTML components (Section 4) cover typical pages, directories, forms, and search. Use `site/widgets/<tag>/` only when you need bespoke client-side interactivity (such as a calculator, live scheduler, or booking flow).

> **Security Note:** Editing `.ts` widgets in Draft Admin requires the dedicated **`widgets`** permission in `site/content/permissions.yaml` (separate from `templates`) because saving triggers `node vite build` inside `cmd/cms` on Draft.

Interactive client-side islands belong under `site/widgets/<tag>/` (with a hyphenated Web Component tag name):

```text
site/widgets/my-calculator/
├── my-calculator.ts       # @customElement('my-calculator') extending SignalWatcher(LitElement)
├── my-calculator.yaml     # Optional schema for CMS Markdown block insertion & editor UI
└── my-calculator.css      # Optional stylesheet loaded only on pages rendering <my-calculator>
```

Minimal Light DOM example (`my-calculator.ts`):

```ts
import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { SignalWatcher, signal } from '@lit-labs/signals';

@customElement('my-calculator')
export class MyCalculator extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this; // Light DOM so global & per-component CSS apply directly
  }

  @property({ type: String }) heading = '';
  @property({ type: String, attribute: 'default-rate' }) defaultRate = '1.0';
  private count = signal(0);

  render() {
    return html`
      <section class="my-calculator">
        ${this.heading ? html`<h2>${this.heading}</h2>` : null}
        <button type="button" @click=${() => this.count.set(this.count.get() + 1)}>
          Clicks: ${this.count.get()}
        </button>
      </section>
    `;
  }
}
```

### Zero-Configuration Integration

With **zero changes to Go or `frontend/src/`**:
1. **Bluemonday Sanitization:** `renderer.New()` automatically scans `site/widgets/*/*.ts` and `site/components/*/*.ts`, extracts the custom element tag name (`@customElement` / `customElements.define`), and allowlists both YAML-declared fields and safe `@property(...)` attributes (including explicit `attribute: '...'` and camelCase-to-kebab-case names, while blocking unsafe `on*`, `style`, and `srcdoc` attributes).
2. **Markdown Auto-Rendering:** Authors can insert `:::component:my_calculator` in Markdown even without writing a `.html` wrapper — Go automatically renders `<div class="cms-component cms-component-my-calculator"><my-calculator ...></my-calculator></div>`.
3. **Eager Island JS Preloading:** `renderWithLayout()` detects `<my-calculator` on the page and adds modulepreload + Vite ESM bundle loading automatically; pages without custom widgets still ship **0 KB** of external JS.
4. **Per-Component CSS Splitting:** `my-calculator.css` is automatically linked only on pages containing `<my-calculator>`.

---

## 6. Built-In Engine Components (`frontend/src/components/`)

These reusable `cms-*` components ship with the Buddha-CMS engine and are ready to embed in Markdown or templates:

| Component | Short Markdown Name | Purpose |
| :--- | :--- | :--- |
| `cms-accordion` | `:::component:accordion` | Accessible collapsible FAQ items |
| `cms-public-form` | `:::component:form` | SSR + progressive-enhancement ALTCHA form backed by `site/forms/<id>.yaml` |
| `cms-image` | `:::component:image` | Responsive WebP image (`srcset` + `width`/`height`) |
| `cms-file` | `:::component:file` | Document / PDF download link card |
| `cms-map` | `:::component:map` | Interactive OpenStreetMap / Leaflet embed |
| `cms-video` | `:::component:video` | Responsive video embed |
| `cms-podcast` | `:::component:podcast` | Responsive audio / podcast embed |
| `cms-quick-actions` | `:::component:quick_actions` | Semantic zero-JS quick-link grid |
| `cms-search` & `cms-search-results` | Used in templates / `search_page` | Header lazy search & Pagefind paginated results |
| `cms-content-list` | Used in `*_list` templates | Client-filtered/paginated directory listing |
| `cms-share-bar` & `cms-font-size-toggle` | Used in templates | Lazy share & accessibility controls |
| `cms-lightbox` | Auto-triggered on image click | Lazy image lightbox |
| `site-chatbot` | Included in `layout.html` | Lazy RAG chat drawer |

---

## 7. Forms (`forms/*.yaml`), Themes (`styles/`), Permissions & RAG

### The 1-Rule CSS Guide

Keep styling dead simple:
1. **Edit `styles/themes/light.css`** for shared layout and the light palette, and **`styles/themes/dark.css`** for dark-mode overrides (selected automatically by browser/OS `prefers-color-scheme`).
2. Both theme files are directly editable in `/admin/css/` and merged into a single hashed stylesheet on Live prerender.
3. Only create a component `.css` file (`components/<name>/<name>.css`, `widgets/<tag>/<tag>.css`, or `styles/components/<tag>.css`) if you are building a brand-new component.
4. `<style scoped>` beside templates (`templates/page.css`, `templates/blocks/hero.css`) is completely optional for advanced layouts — Go automatically scopes selectors with `data-s-<hash8>` and hoists them into `<head>`.

- **Forms (`site/forms/<id>.yaml`):** Define `id`, `title`, `description`, `submit_label`, `success_message`, `fields` (`text`, `email`, `tel`, `textarea`, `select`, `radio`, `checkbox`, `number`, `date`), and embed via `:::component:form` (`form_id: <id>`). Manage forms and inspect submissions in `/admin/forms/`.
- **Permissions (`site/content/permissions.yaml`):** Define OIDC role/email allow and deny rules for `media`, `forms`, `templates`, `widgets` (separate from `templates` because saving `.ts` widgets triggers a Vite build on Draft), `schemas`, `css`, `settings`, `publish` (governs immediate publishing, scheduled publishing, and review revert), and per-schema read/write overrides. Access **fails closed** when `permissions.yaml` is missing or omits an `allow:` map for a section.
- **Localization & Custom Languages (`settings.yaml` + `locales/<lang>.json`):** Configure custom per-language search paths via `search_routes` in `site/content/settings.yaml` (replacing hardcoded `nl`/`fr`/`en` engine routes). Add or override UI and visual-editor strings (including `visual_edit.*` and `site.*` keys) with JSON files in `site/locales/<lang>.json` or `frontend/templates_admin/locales/<lang>.json`.
- **RAG Bot Tuning (`site/content/rag.yaml`):** Customize `bot:` persona (`site_name`, `contact_phone`, `contact_url`, `emergency_number`, `fallback_no_info`, `medical_disclaimer`, `system_prompt`), `synonyms:`, and `stopwords:`.
