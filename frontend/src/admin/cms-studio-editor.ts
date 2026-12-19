import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { unsafeHTML } from 'lit/directives/unsafe-html.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { schemasSignal, componentsSignal, refreshSchemas, refreshDiff, type Schema, type SchemaField } from '../stores/cms-store';
import { t, localized } from '../stores/admin-i18n';
import { highlightCode, type CodeLanguage } from '../utils/code-highlight';
import './cms-file-history';
import './cms-dialog';

interface AdminFileItem {
  name: string;
  path: string;
  css_path?: string;
  label?: string;
  labels?: Record<string, string>;
  detail_template?: string;
  overview_template?: string;
  content: string;
  css_content?: string;
  read_only?: boolean;
}

interface AdminComponentBundle {
  name: string;
  scope: 'site' | 'widget' | 'builtin';
  root_dir?: string;
  has_override?: boolean;
  files: AdminFileItem[];
}

interface ValidationIssue {
  line: number;
  message: string;
  schema?: string;
  field?: string;
}

interface ValidationState {
  ok: boolean;
  error?: string;
  line?: number;
  phase?: string;
  issues?: ValidationIssue[];
}

interface DraggableSnippet {
  label: string;
  type: string;
  snippet: string;
}

function toPascalCase(name: string): string {
  return name
    .split(/[_-]+/)
    .filter(Boolean)
    .map((p) => p.charAt(0).toUpperCase() + p.slice(1))
    .join('');
}

function buildBlockSnippet(blockName: string): string {
  switch (blockName) {
    case 'hero':
      return '{{template "block_hero" (dict "Block" $blk "Site" $.Site)}}';
    case 'rich_text':
      return '{{template "block_rich_text" (dict "Block" $blk "Site" $.Site "IsDraft" $.IsDraft)}}';
    default:
      return `{{template "block_${blockName}" .}}`;
  }
}

function buildComponentSnippet(compName: string): string {
  return `{{component "${compName}" .${compName}}}`;
}

function buildFieldSnippet(field: SchemaField, schemaName: string, isComponentTemplate: boolean): string {
  if (isComponentTemplate) {
    return `{{.${field.name}}}`;
  }
  if (field.name === 'title') {
    return '{{.Current.Title}}';
  }
  if (field.name === 'lang') {
    return '{{.Current.Lang}}';
  }
  if (field.name === 'url') {
    return '{{.Current.Route}}';
  }
  switch (field.type) {
    case 'select':
    case 'radio':
      if (schemaName) {
        return `{{optionLabel "${schemaName}" "${field.name}" (.Current.Field "${field.name}") .Current.Lang}}`;
      }
      return `{{.Current.Field "${field.name}"}}`;
    case 'image':
      return `{{$img := .Current.Image "${field.name}"}}{{if $img}}{{component "image" $img "alt_fallback" .Current.Title}}{{end}}`;
    case 'file':
    case 'media':
      return `{{$file := .Current.Field "${field.name}"}}{{if $file}}<a href="{{$file}}" target="_blank" rel="noopener">{{$file}}</a>{{end}}`;
    case 'markdown':
      return `<div class="markdown-body">{{.Current.ContentHTML}}</div>`;
    case 'multiselect':
      if (field.relation) {
        return `{{$rel := .Current.Related "${field.name}"}}\n{{if $rel}}\n<ul>\n  {{range $rel}}\n  <li><a href="{{.Route}}">{{.Title}}</a></li>\n  {{end}}\n</ul>\n{{end}}`;
      }
      return `{{.Current.Field "${field.name}"}}`;
    default:
      return `{{.Current.Field "${field.name}"}}`;
  }
}

@customElement('cms-studio-editor')
export class CmsStudioEditor extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  section: 'templates' | 'components' | 'schemas' | 'css' | '' = '';

  private activeTab = signal<'templates' | 'components' | 'schemas' | 'css'>('templates');
  private loading = signal(false);
  private saving = signal(false);
  private feedback = signal<{ ok: boolean; text: string; line?: number } | null>(null);

  // Templates state
  private templates = signal<AdminFileItem[]>([]);
  private selectedTemplatePath = signal('');
  private templateHtmlPart = signal('');
  private templateCssPart = signal('');
  private templateSubTab = signal<'html' | 'css'>('html');
  private paletteSchemaName = signal('');
  private templateValidation = signal<ValidationState | null>(null);
  private validating = signal(false);
  private dragOver = signal(false);
  private validateTimer: number | null = null;

  // Schemas state
  private schemaFiles = signal<AdminFileItem[]>([]);
  private selectedSchemaName = signal('');
  private schemaContent = signal('');
  private schemaSubTab = signal<'schema' | 'detail' | 'detail-css' | 'overview' | 'overview-css'>('schema');
  private newSchemaName = signal('');

  // CSS state
  private cssFiles = signal<AdminFileItem[]>([]);
  private selectedCSSPath = signal('site/styles/themes/light.css');
  private cssContent = signal('');

  // Components & Widgets state
  private siteComponents = signal<AdminComponentBundle[]>([]);
  private siteWidgets = signal<AdminComponentBundle[]>([]);
  private builtinComponents = signal<AdminComponentBundle[]>([]);
  private selectedComponentScope = signal<'site' | 'widget' | 'builtin'>('site');
  private selectedComponentName = signal('');
  private selectedComponentFilePath = signal('');
  private componentFileContent = signal('');
  private deleteConfirmComponent = signal<AdminComponentBundle | null>(null);
  private deletingComponent = signal(false);
  private showNewComponentModal = signal(false);
  private newCompName = signal('');
  private newCompLabel = signal('');
  private newCompDesc = signal('');
  private newCompIncludeCSS = signal(true);
  private newCompIncludeTS = signal(false);
  private creatingComponent = signal(false);

  // Section Blocks create/delete state
  private showNewBlockModal = signal(false);
  private newBlockName = signal('');
  private creatingBlock = signal(false);
  private deleteConfirmBlock = signal<string | null>(null);
  private deletingBlock = signal(false);

  override connectedCallback() {
    super.connectedCallback();
    if (
      this.section === 'schemas' ||
      this.section === 'css' ||
      this.section === 'templates' ||
      this.section === 'components'
    ) {
      this.activeTab.set(this.section);
    } else {
      const params = new URLSearchParams(window.location.search);
      const tab = params.get('tab');
      if (tab === 'schemas' || tab === 'css' || tab === 'templates' || tab === 'components') {
        this.activeTab.set(tab);
      }
    }
    void this.loadAll();
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    if (this.validateTimer !== null) {
      window.clearTimeout(this.validateTimer);
      this.validateTimer = null;
    }
  }

  private async loadAll() {
    this.loading.set(true);
    try {
      await refreshSchemas();
      const [tmplRes, scRes, cssRes, compRes] = await Promise.all([
        fetch('/api/admin/templates', { cache: 'no-store' }),
        fetch('/api/admin/schemas', { cache: 'no-store' }),
        fetch('/api/admin/css', { cache: 'no-store' }),
        fetch('/api/admin/components', { cache: 'no-store' }),
      ]);

      const params = new URLSearchParams(window.location.search);

      if (scRes.ok) {
        const data = await scRes.json();
        const list: AdminFileItem[] = data.schemas ?? [];
        this.schemaFiles.set(list);
        const requestedSchema = params.get('schema')?.trim();
        if (list.length > 0 && !this.selectedSchemaName.get()) {
          const initialSchema =
            (requestedSchema ? list.find((s) => s.name === requestedSchema) : undefined) || list[0];
          this.selectSchema(initialSchema);
        }
      }

      if (tmplRes.ok) {
        const data = await tmplRes.json();
        const list: AdminFileItem[] = data.templates ?? [];
        this.templates.set(list);
        const requestedFile = params.get('file');
        if (params.get('new_block') === '1') {
          this.showNewBlockModal.set(true);
        }
        const activeSection = this.section || this.activeTab.get();
        if (requestedFile) {
          const owner = this.schemaFiles
            .get()
            .find((s) => s.detail_template === requestedFile || s.overview_template === requestedFile);
          const targetItem = list.find((t) => t.name === requestedFile);
          if (owner && targetItem && activeSection === 'schemas') {
            this.selectSchema(owner);
            this.schemaSubTab.set(owner.detail_template === requestedFile ? 'detail' : 'overview');
            this.selectTemplate(targetItem, owner.name);
          } else if (targetItem) {
            this.selectTemplate(targetItem);
          }
        } else if (!this.selectedTemplatePath.get()) {
          const nonSchema = this.getNonSchemaTemplates();
          const initial = nonSchema.find((t) => t.name === 'layout.html') || nonSchema[0] || list[0];
          if (initial) {
            this.selectTemplate(initial);
          }
        }
      }

      if (cssRes.ok) {
        const data = await cssRes.json();
        const list: AdminFileItem[] = data.files ?? [];
        this.cssFiles.set(list);
        if (list.length > 0) {
          const initial = list.find((f) => f.path === this.selectedCSSPath.get()) || list[0];
          this.selectedCSSPath.set(initial.path);
          this.cssContent.set(initial.content);
        }
      }

      if (compRes.ok) {
        const data = await compRes.json();
        const siteList: AdminComponentBundle[] = data.site ?? [];
        const widgetList: AdminComponentBundle[] = data.widgets ?? [];
        const builtinList: AdminComponentBundle[] = data.builtin ?? [];
        this.siteComponents.set(siteList);
        this.siteWidgets.set(widgetList);
        this.builtinComponents.set(builtinList);
        const requestedComp = new URLSearchParams(window.location.search).get('component')?.trim() || '';
        const requestedKebab = requestedComp.replace(/_/g, '-');
        const matchedComp = requestedComp
          ? [...siteList, ...widgetList, ...builtinList].find(
              (b) => b.name === requestedComp || b.name === requestedKebab || b.name === `cms-${requestedKebab}`
            )
          : undefined;
        if (matchedComp) {
          this.selectComponent(matchedComp);
        } else if (!this.selectedComponentName.get()) {
          const first = siteList[0] || widgetList[0] || builtinList[0];
          if (first) {
            this.selectComponent(first);
          }
        }
        if (new URLSearchParams(window.location.search).get('new_component') === '1') {
          this.openNewComponentModal();
        }
      }
    } finally {
      this.loading.set(false);
    }
  }

  private getSchemaOwnedTemplates(): Set<string> {
    const owned = new Set<string>();
    for (const sc of this.schemaFiles.get()) {
      if (sc.detail_template) owned.add(sc.detail_template);
      if (sc.overview_template) owned.add(sc.overview_template);
    }
    return owned;
  }

  private getNonSchemaTemplates(): AdminFileItem[] {
    const owned = this.getSchemaOwnedTemplates();
    return this.templates.get().filter((item) => !owned.has(item.name));
  }

  private selectSchema(item: AdminFileItem) {
    this.selectedSchemaName.set(item.name);
    this.schemaContent.set(item.content);
    this.schemaSubTab.set('schema');
    this.paletteSchemaName.set(item.name);
    this.feedback.set(null);
  }

  private selectTemplate(item: AdminFileItem, paletteSchema?: string) {
    this.selectedTemplatePath.set(item.name);
    this.templateHtmlPart.set(item.content ?? '');
    this.templateCssPart.set(item.css_content ?? '');
    this.templateSubTab.set('html');
    this.templateValidation.set(null);
    this.feedback.set(null);

    // Auto-select matching schema in drag-and-drop palette
    const schemas = schemasSignal.get();
    if (paletteSchema && schemas.some((s) => s.name === paletteSchema)) {
      this.paletteSchemaName.set(paletteSchema);
    } else {
      const base = item.name.replace(/^.*\//, '').replace(/\.html$/, '');
      const matched = schemas.find((s) => s.name === base);
      if (matched) {
        this.paletteSchemaName.set(matched.name);
      }
    }
    void this.validateCurrentTemplate();
  }

  private scheduleValidateTemplate() {
    if (this.validateTimer) {
      window.clearTimeout(this.validateTimer);
    }
    this.validateTimer = window.setTimeout(() => {
      void this.validateCurrentTemplate();
    }, 450);
  }

  private async validateCurrentTemplate(): Promise<ValidationState | null> {
    const path = this.selectedTemplatePath.get();
    if (!path) return null;
    this.validating.set(true);
    try {
      const res = await fetch('/api/admin/templates/validate', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          path,
          content: this.templateHtmlPart.get(),
          css_content: this.templateCssPart.get(),
        }),
      });
      const data: ValidationState = await res.json();
      this.templateValidation.set(data);
      return data;
    } catch {
      const err: ValidationState = { ok: false, error: 'Netwerkfout tijdens template validatie' };
      this.templateValidation.set(err);
      return err;
    } finally {
      this.validating.set(false);
    }
  }

  private async saveTemplate() {
    const path = this.selectedTemplatePath.get();
    if (!path) return;
    this.saving.set(true);
    this.feedback.set(null);
    const htmlContent = this.templateHtmlPart.get();
    const cssContent = this.templateCssPart.get();
    try {
      const res = await fetch('/api/admin/templates/save', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          path,
          content: htmlContent,
          css_content: cssContent,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.templateValidation.set({
          ok: false,
          error: data.error || 'Template kan niet gerenderd worden',
          line: data.line,
          phase: data.phase,
          issues: data.issues,
        });
        this.feedback.set({
          ok: false,
          text: data.line ? `Regel ${data.line}: ${data.error}` : data.error || 'Opslaan mislukt',
          line: data.line,
        });
        return;
      }
      this.templateValidation.set({ ok: true });
      this.templates.set(
        this.templates.get().map((t) =>
          t.name === path ? { ...t, content: htmlContent, css_content: cssContent } : t
        )
      );
      this.feedback.set({ ok: true, text: `Template ${data.path} opgeslagen op Draft en direct actief.` });
    } catch {
      this.feedback.set({ ok: false, text: 'Netwerkfout bij opslaan van template.' });
    } finally {
      this.saving.set(false);
    }
  }

  private async saveSchema() {
    const name = this.selectedSchemaName.get().trim();
    if (!name) return;
    this.saving.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch(`/api/admin/schemas/${encodeURIComponent(name)}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ content: this.schemaContent.get() }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.feedback.set({
          ok: false,
          text: data.line ? `Regel ${data.line}: ${data.error}` : data.error || 'Schema ongeldig',
          line: data.line,
        });
        return;
      }
      await refreshSchemas();
      const existing = this.schemaFiles.get();
      const idx = existing.findIndex((s) => s.name === name);
      const updatedItem: AdminFileItem = {
        name,
        path: data.path,
        label: localized(data.schema?.label, data.schema?.labels) || name,
        labels: data.schema?.labels,
        content: this.schemaContent.get(),
      };
      if (idx >= 0) {
        const next = [...existing];
        next[idx] = updatedItem;
        this.schemaFiles.set(next);
      } else {
        this.schemaFiles.set([...existing, updatedItem]);
      }
      const created: string[] = Array.isArray(data.created_templates) ? data.created_templates : [];
      try {
        const [scRefreshRes, tmplRefreshRes] = await Promise.all([
          fetch('/api/admin/schemas', { cache: 'no-store' }),
          fetch('/api/admin/templates', { cache: 'no-store' }),
        ]);
        if (scRefreshRes.ok) {
          const scData = await scRefreshRes.json();
          this.schemaFiles.set(scData.schemas ?? []);
        }
        if (tmplRefreshRes.ok) {
          const tmplData = await tmplRefreshRes.json();
          this.templates.set(tmplData.templates ?? []);
        }
      } catch {
        // ignore refresh errors
      }
      const createdNote = created.length > 0 ? ` (+ ${created.join(', ')})` : '';
      this.feedback.set({ ok: true, text: `${t('studio.saved_schema', { path: data.path })}${createdNote}` });
    } catch {
      this.feedback.set({ ok: false, text: t('studio.network_error') });
    } finally {
      this.saving.set(false);
    }
  }

  private createNewSchema() {
    const clean = this.newSchemaName
      .get()
      .trim()
      .toLowerCase()
      .replace(/[^a-z0-9-]+/g, '-')
      .replace(/^-|-$/g, '');
    if (!clean) return;
    const label = toPascalCase(clean);
    const plural = `${clean}s`;
    const starter = `name: ${clean}
labels:
  nl: ${label}
  fr: ${label}
  en: ${label}
folder: site/content/${plural}
template: ${clean}.html
overview:
  enabled: true
  template: ${plural}.html
  routes:
    nl: /${plural}/
    fr: /fr/${plural}/
    en: /en/${plural}/
  titles:
    nl: ${label}s
    fr: ${label}s
    en: ${label}s
search:
  scoped_index: false
  exclude_from_global: false
permissions:
  read:
    roles: [cms.reader, cms.editor, cms.admin]
  write:
    roles: [cms.editor, cms.admin]
fields:
  - name: lang
    labels:
      nl: Taal
      fr: Langue
      en: Language
    type: select
    required: true
    options:
      - labels:
          nl: Nederlands (nl)
          fr: Nederlands (nl)
          en: Nederlands (nl)
        value: nl
      - labels:
          nl: Français (fr)
          fr: Français (fr)
          en: Français (fr)
        value: fr
      - labels:
          nl: English (en)
          fr: English (en)
          en: English (en)
        value: en
  - name: url
    labels:
      nl: Pagina-URL
      fr: URL de la page
      en: Page URL
    type: text
    required: true
    placeholders:
      nl: /${plural}/voorbeeld
      fr: /fr/${plural}/exemple
      en: /en/${plural}/example
  - name: title
    labels:
      nl: Titel
      fr: Titre
      en: Title
    type: text
    required: true
  - name: summary
    labels:
      nl: Samenvatting
      fr: Résumé
      en: Summary
    type: text
    required: false
  - name: body
    labels:
      nl: Inhoud
      fr: Contenu
      en: Content
    type: markdown
    required: true
    components:
      - image
      - file
      - map
      - video
      - podcast
      - accordion
  - name: seo
    labels:
      nl: SEO
      fr: SEO
      en: SEO
    type: component
    component: seo
    required: false
`;
    this.selectedSchemaName.set(clean);
    this.schemaContent.set(starter);
    this.schemaSubTab.set('schema');
    this.newSchemaName.set('');
    this.feedback.set({ ok: true, text: `Nieuw schema "${clean}" klaargezet — klik op Opslaan om naar Draft te committen.` });
  }

  private async saveCSS() {
    const path = this.selectedCSSPath.get();
    if (!path) return;
    const current = this.cssFiles.get().find((f) => f.path === path);
    if (current?.read_only) return;
    this.saving.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch('/api/admin/css/save', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          path,
          content: this.cssContent.get(),
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.feedback.set({
          ok: false,
          text: data.line ? `Regel ${data.line}: ${data.error}` : data.error || 'CSS ongeldig',
          line: data.line,
        });
        return;
      }
      this.cssFiles.set(
        this.cssFiles.get().map((f) => (f.path === path ? { ...f, content: this.cssContent.get() } : f))
      );
      this.feedback.set({ ok: true, text: `Stylesheet ${data.path} opgeslagen op Draft.` });
    } catch {
      this.feedback.set({ ok: false, text: 'Netwerkfout bij opslaan van CSS.' });
    } finally {
      this.saving.set(false);
    }
  }

  private insertIntoTemplate(snippet: string) {
    this.templateSubTab.set('html');
    const ta = this.querySelector('#studio-template-textarea') as HTMLTextAreaElement | null;
    const current = this.templateHtmlPart.get();
    if (ta && typeof ta.selectionStart === 'number') {
      const start = ta.selectionStart;
      const end = ta.selectionEnd ?? start;
      const next = current.slice(0, start) + snippet + current.slice(end);
      this.templateHtmlPart.set(next);
      requestAnimationFrame(() => {
        ta.focus();
        const pos = start + snippet.length;
        ta.setSelectionRange(pos, pos);
      });
    } else {
      this.templateHtmlPart.set(current ? `${current}\n${snippet}` : snippet);
    }
    this.scheduleValidateTemplate();
  }

  private getDraggableSnippets(): DraggableSnippet[] {
    const schemas = schemasSignal.get();
    const activeSchema: Schema | undefined =
      schemas.find((s) => s.name === this.paletteSchemaName.get()) || schemas[0];
    const isComp = this.selectedTemplatePath.get().startsWith('components/');
    const items: DraggableSnippet[] = [];

    if (activeSchema) {
      for (const f of activeSchema.fields) {
        items.push({
          label: `${localized(f.label, f.labels) || f.name} (${f.name})`,
          type: f.type,
          snippet: buildFieldSnippet(f, activeSchema.name, isComp),
        });
      }
    }

    if (!isComp) {
      items.push(
        { label: 'Route URL', type: 'meta', snippet: '{{.Current.Route}}' },
        { label: 'Site Title', type: 'settings', snippet: '{{.Settings.SiteTitle}}' },
        { label: 'Conditional Block', type: 'logic', snippet: '{{if .Current.Title}}\n  ...\n{{end}}' }
      );
    }
    return items;
  }

  private getDraggableComponents(): DraggableSnippet[] {
    const comps = componentsSignal.get();
    const fromSchemas = new Map(comps.map((c) => [c.name.replace(/_/g, '-'), localized(c.label, c.labels) || c.name]));
    const seen = new Set<string>();
    const items: DraggableSnippet[] = [];

    for (const bundle of [...this.siteComponents.get(), ...this.siteWidgets.get()]) {
      const hasHtml = bundle.files.some((f) => f.name.endsWith('.html'));
      if (!hasHtml || seen.has(bundle.name)) continue;
      seen.add(bundle.name);
      items.push({
        label: `${fromSchemas.get(bundle.name) || toPascalCase(bundle.name)} (${bundle.name})`,
        type: 'component',
        snippet: buildComponentSnippet(bundle.name),
      });
    }
    return items;
  }

  private getDraggableBlocks(): DraggableSnippet[] {
    const items: DraggableSnippet[] = [];
    for (const tmpl of this.templates.get()) {
      if (!tmpl.name.startsWith('blocks/')) continue;
      const name = tmpl.name.slice('blocks/'.length).replace(/\.html$/i, '');
      if (!name) continue;
      items.push({
        label: `${toPascalCase(name)} (block_${name})`,
        type: 'block',
        snippet: buildBlockSnippet(name),
      });
    }
    return items;
  }

  private dragSnippetForTemplate(relName: string): string | null {
    if (relName.startsWith('components/')) {
      const name = relName.replace(/^.*\//, '').replace(/\.html$/i, '');
      return name ? buildComponentSnippet(name) : null;
    }
    if (relName.startsWith('blocks/')) {
      const name = relName.slice('blocks/'.length).replace(/\.html$/i, '');
      return name ? buildBlockSnippet(name) : null;
    }
    return null;
  }

  private renderCodeEditor(
    id: string,
    lang: CodeLanguage,
    value: string,
    errorLine: number | number[] | undefined,
    onInput: (val: string) => void,
    dropHandlers?: {
      onDragOver: (e: DragEvent) => void;
      onDragLeave: () => void;
      onDrop: (e: DragEvent) => void;
      isDragOver: boolean;
    },
    readOnly = false
  ) {
    const lines = value.split('\n');
    const lineCount = Math.max(lines.length, 15);
    const highlighted = highlightCode(value, lang);
    const errorLines = new Set<number>(
      Array.isArray(errorLine) ? errorLine : typeof errorLine === 'number' && errorLine > 0 ? [errorLine] : []
    );
    return html`
      <div class="studio-code-editor ${dropHandlers?.isDragOver ? 'drag-over' : ''} ${readOnly ? 'is-readonly' : ''}">
        <div class="studio-line-gutter" aria-hidden="true">
          ${Array.from({ length: lineCount }, (_, i) => {
            const num = i + 1;
            const isErr = errorLines.has(num);
            return html`<div class="studio-line-num ${isErr ? 'error-line' : ''}">${num}</div>`;
          })}
        </div>
        <div class="studio-code-stage">
          <pre class="studio-code-highlight" aria-hidden="true"><code>${unsafeHTML(highlighted)}</code></pre>
          <textarea
            id=${id}
            class="studio-code-textarea"
            aria-label=${`${lang.toUpperCase()} editor`}
            spellcheck="false"
            autocapitalize="off"
            autocomplete="off"
            ?readonly=${readOnly}
            aria-readonly=${readOnly ? 'true' : 'false'}
            .value=${value}
            @scroll=${(e: Event) => {
              const ta = e.target as HTMLTextAreaElement;
              const stage = ta.parentElement;
              const gutter = stage?.previousElementSibling as HTMLElement | null;
              const pre = stage?.querySelector('.studio-code-highlight') as HTMLElement | null;
              if (gutter) gutter.scrollTop = ta.scrollTop;
              if (pre) {
                pre.scrollTop = ta.scrollTop;
                pre.scrollLeft = ta.scrollLeft;
              }
            }}
            @blur=${(e: Event) => {
              delete (e.target as HTMLElement).dataset.tabReleased;
            }}
            @keydown=${(e: KeyboardEvent) => {
              if (readOnly) return;
              const ta = e.target as HTMLTextAreaElement;
              if (e.key === 'Escape') {
                ta.dataset.tabReleased = 'true';
                return;
              }
              if (e.key === 'Tab') {
                if (ta.dataset.tabReleased === 'true') {
                  delete ta.dataset.tabReleased;
                  return;
                }
                e.preventDefault();
                const start = ta.selectionStart ?? 0;
                const end = ta.selectionEnd ?? start;
                const next = ta.value.slice(0, start) + '  ' + ta.value.slice(end);
                onInput(next);
                requestAnimationFrame(() => {
                  ta.setSelectionRange(start + 2, start + 2);
                });
              } else if (ta.dataset.tabReleased) {
                delete ta.dataset.tabReleased;
              }
            }}
            @input=${(e: Event) => {
              if (readOnly) return;
              onInput((e.target as HTMLTextAreaElement).value);
            }}
            @dragover=${dropHandlers?.onDragOver}
            @dragleave=${dropHandlers?.onDragLeave}
            @drop=${dropHandlers?.onDrop}
          ></textarea>
        </div>
      </div>
    `;
  }

  private groupTemplates(list: AdminFileItem[]): Array<{ title: string; items: Array<{ item: AdminFileItem; displayName: string }> }> {
    const pagesAndLayout: Array<{ item: AdminFileItem; displayName: string }> = [];
    const blocks: Array<{ item: AdminFileItem; displayName: string }> = [];
    const components: Array<{ item: AdminFileItem; displayName: string }> = [];
    const search: Array<{ item: AdminFileItem; displayName: string }> = [];

    for (const item of list) {
      if (item.name.startsWith('blocks/')) {
        blocks.push({ item, displayName: item.name.slice('blocks/'.length) });
      } else if (item.name.startsWith('components/')) {
        components.push({ item, displayName: item.name.slice('components/'.length) });
      } else if (item.name.startsWith('search/')) {
        search.push({ item, displayName: item.name.slice('search/'.length) });
      } else {
        pagesAndLayout.push({ item, displayName: item.name });
      }
    }

    const groups = [
      { title: t('studio.group_layout_pages'), items: pagesAndLayout },
      { title: t('studio.group_blocks'), items: blocks },
      { title: t('studio.group_search'), items: search },
      { title: t('studio.group_components'), items: components },
    ];
    return groups.filter((g) => g.items.length > 0);
  }

  private selectComponent(bundle: AdminComponentBundle) {
    this.selectedComponentScope.set(bundle.scope);
    this.selectedComponentName.set(bundle.name);
    this.feedback.set(null);
    const preferred =
      bundle.files.find((f) => !f.read_only && f.name.endsWith('.html')) ||
      bundle.files.find((f) => !f.read_only && f.name.endsWith('.ts')) ||
      bundle.files.find((f) => !f.read_only && f.name.endsWith('.css')) ||
      bundle.files.find((f) => !f.read_only) ||
      bundle.files.find((f) => f.name.endsWith('.ts')) ||
      bundle.files.find((f) => f.name.endsWith('.html')) ||
      bundle.files.find((f) => f.name.endsWith('.css')) ||
      bundle.files[0];
    if (preferred) {
      this.selectedComponentFilePath.set(preferred.path);
      this.componentFileContent.set(preferred.content);
    } else {
      this.selectedComponentFilePath.set('');
      this.componentFileContent.set('');
    }
  }

  private getSelectedComponentBundle(): AdminComponentBundle | undefined {
    const scope = this.selectedComponentScope.get();
    const name = this.selectedComponentName.get();
    const list =
      scope === 'site'
        ? this.siteComponents.get()
        : scope === 'widget'
          ? this.siteWidgets.get()
          : this.builtinComponents.get();
    return list.find((b) => b.name === name);
  }

  private upsertSiteComponentFile(
    compName: string,
    fileItem: AdminFileItem,
    targetScope: 'site' | 'widget' = fileItem.path.startsWith('site/widgets/') ? 'widget' : 'site'
  ) {
    const sig = targetScope === 'widget' ? this.siteWidgets : this.siteComponents;
    const rootDir = targetScope === 'widget' ? 'site/widgets' : 'site/components';
    const current = sig.get();
    const existingIdx = current.findIndex((b) => b.name === compName);
    let nextList: AdminComponentBundle[];
    if (existingIdx >= 0) {
      nextList = current.map((b, idx) => {
        if (idx !== existingIdx) return b;
        const filtered = b.files.filter((f) => f.path !== fileItem.path && f.name !== fileItem.name);
        const nextFiles = [...filtered, fileItem].sort((a, c) => a.name.localeCompare(c.name));
        return { ...b, scope: targetScope, root_dir: rootDir, files: nextFiles };
      });
    } else {
      nextList = [...current, { name: compName, scope: targetScope, root_dir: rootDir, files: [fileItem] }].sort((a, b) =>
        a.name.localeCompare(b.name)
      );
    }
    sig.set(nextList);
  }

  private refreshComponentsInBackground(preserve?: { compName: string; scope: 'site' | 'widget'; fileItem: AdminFileItem }) {
    void fetch('/api/admin/components', { cache: 'no-store' })
      .then(async (compRes) => {
        if (!compRes.ok) return;
        const compData = await compRes.json();
        const siteList: AdminComponentBundle[] = compData.site ?? [];
        const widgetList: AdminComponentBundle[] = compData.widgets ?? [];
        this.siteComponents.set(siteList);
        this.siteWidgets.set(widgetList);
        this.builtinComponents.set(compData.builtin ?? []);
        if (preserve) {
          const targetList = preserve.scope === 'widget' ? widgetList : siteList;
          const matched = targetList.find((b) => b.name === preserve.compName);
          if (!matched || !matched.files.some((f) => f.path === preserve.fileItem.path)) {
            this.upsertSiteComponentFile(preserve.compName, preserve.fileItem, preserve.scope);
          }
        }
      })
      .catch(() => {});
  }

  private async saveComponentFile() {
    const filePath = this.selectedComponentFilePath.get();
    if (!filePath) return;
    const bundle = this.getSelectedComponentBundle();
    const currentFile = bundle?.files.find((f) => f.path === filePath);
    if (currentFile?.read_only) return;
    const nextContent = this.componentFileContent.get();
    this.saving.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch('/api/admin/components/save', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          path: filePath,
          content: nextContent,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.feedback.set({
          ok: false,
          text: data.line ? `Line ${data.line}: ${data.error}` : data.error || 'Save failed',
          line: data.line,
        });
        return;
      }
      const savedPath = data.path || filePath;
      const savedFile: AdminFileItem = {
        name: currentFile?.name || savedPath.split('/').pop() || savedPath,
        path: savedPath,
        content: nextContent,
        read_only: false,
      };
      if (bundle && (bundle.scope === 'site' || bundle.scope === 'widget')) {
        this.upsertSiteComponentFile(bundle.name, savedFile, bundle.scope);
        this.refreshComponentsInBackground({ compName: bundle.name, scope: bundle.scope, fileItem: savedFile });
      } else {
        this.refreshComponentsInBackground();
      }
      void refreshSchemas().catch(() => {});
      void refreshDiff().catch(() => {});
      this.feedback.set({
        ok: true,
        text: data.vite_rebuild
          ? t('studio.saved_component_vite', { path: savedPath })
          : t('studio.saved_component', { path: savedPath }),
      });
    } catch {
      this.feedback.set({ ok: false, text: t('studio.network_error') });
    } finally {
      this.saving.set(false);
    }
  }

  private async createCSSOverrideForBuiltin(compName: string) {
    const builtinBundle = this.builtinComponents.get().find((b) => b.name === compName);
    const isWidget = Boolean(builtinBundle?.files.some((f) => f.name.endsWith('.ts')));
    const targetScope: 'site' | 'widget' = isWidget ? 'widget' : 'site';
    const rootDir = isWidget ? 'site/widgets' : 'site/components';
    const overridePath = `${rootDir}/${compName}/${compName}.css`;
    const starter = `/* Site CSS override for built-in <${compName}> widget.\n * This file replaces frontend/src/components/${compName}/${compName}.css\n * and loads automatically only on pages using <${compName}>.\n */\n`;
    this.saving.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch('/api/admin/components/save', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: overridePath, content: starter }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || 'Failed to create CSS override' });
        return;
      }
      const overrideFile: AdminFileItem = {
        name: `${compName}.css`,
        path: data.path || overridePath,
        content: starter,
        read_only: false,
      };
      this.upsertSiteComponentFile(compName, overrideFile, targetScope);
      this.builtinComponents.set(
        this.builtinComponents.get().map((b) => (b.name === compName ? { ...b, has_override: true } : b))
      );
      this.selectedComponentScope.set(targetScope);
      this.selectedComponentName.set(compName);
      this.selectedComponentFilePath.set(overrideFile.path);
      this.componentFileContent.set(starter);
      this.refreshComponentsInBackground({ compName, scope: targetScope, fileItem: overrideFile });
      void refreshDiff().catch(() => {});
      this.feedback.set({ ok: true, text: t('studio.saved_component', { path: overrideFile.path }) });
    } catch {
      this.feedback.set({ ok: false, text: t('studio.network_error') });
    } finally {
      this.saving.set(false);
    }
  }

  private openCSSOverrideForBuiltin(compName: string) {
    const siteBundle = [...this.siteComponents.get(), ...this.siteWidgets.get()].find((b) => b.name === compName);
    if (!siteBundle) return;
    const cssFile =
      siteBundle.files.find((f) => f.name === `${compName}.css`) ||
      siteBundle.files.find((f) => f.name.endsWith('.css')) ||
      siteBundle.files[0];
    this.selectedComponentScope.set(siteBundle.scope);
    this.selectedComponentName.set(compName);
    this.feedback.set(null);
    if (cssFile) {
      this.selectedComponentFilePath.set(cssFile.path);
      this.componentFileContent.set(cssFile.content);
    }
  }

  private async confirmDeleteComponent() {
    const target = this.deleteConfirmComponent.get();
    if (!target) return;
    this.deletingComponent.set(true);
    this.feedback.set(null);
    try {
      const scopeParam = target.scope === 'widget' ? '?scope=widget' : target.scope === 'site' ? '?scope=site' : '';
      const res = await fetch(`/api/admin/components/${encodeURIComponent(target.name)}${scopeParam}`, {
        method: 'DELETE',
      });
      const data = await res.json();
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || t('studio.delete_component_error') });
        return;
      }
      this.deleteConfirmComponent.set(null);
      await refreshSchemas();
      const [compRes, tmplRes, cssRes] = await Promise.all([
        fetch('/api/admin/components', { cache: 'no-store' }),
        fetch('/api/admin/templates', { cache: 'no-store' }),
        fetch('/api/admin/css', { cache: 'no-store' }),
      ]);
      if (tmplRes.ok) {
        const tmplData = await tmplRes.json();
        this.templates.set(tmplData.templates ?? []);
      }
      if (cssRes.ok) {
        const cssData = await cssRes.json();
        this.cssFiles.set(cssData.files ?? []);
      }
      if (compRes.ok) {
        const compData = await compRes.json();
        const siteList: AdminComponentBundle[] = compData.site ?? [];
        const widgetList: AdminComponentBundle[] = compData.widgets ?? [];
        const builtinList: AdminComponentBundle[] = compData.builtin ?? [];
        this.siteComponents.set(siteList);
        this.siteWidgets.set(widgetList);
        this.builtinComponents.set(builtinList);
        const next = siteList[0] || widgetList[0] || builtinList[0];
        if (next) {
          this.selectComponent(next);
        } else {
          this.selectedComponentName.set('');
          this.selectedComponentFilePath.set('');
          this.componentFileContent.set('');
        }
      }
      this.feedback.set({
        ok: true,
        text: t('studio.deleted_component', { name: target.name }),
      });
    } catch {
      this.feedback.set({ ok: false, text: t('studio.network_error') });
    } finally {
      this.deletingComponent.set(false);
    }
  }

  private openNewComponentModal(asWidget = false) {
    this.newCompName.set('');
    this.newCompLabel.set('');
    this.newCompDesc.set('');
    this.newCompIncludeCSS.set(true);
    this.newCompIncludeTS.set(asWidget);
    this.feedback.set(null);
    this.showNewComponentModal.set(true);
  }

  private async createSiteComponent(e: Event) {
    e.preventDefault();
    const name = this.newCompName.get().trim();
    if (!name) return;
    this.creatingComponent.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch('/api/admin/components/create', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name,
          label: this.newCompLabel.get().trim(),
          description: this.newCompDesc.get().trim(),
          include_css: this.newCompIncludeCSS.get(),
          include_ts: this.newCompIncludeTS.get(),
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || t('studio.create_component_error') });
        return;
      }
      this.showNewComponentModal.set(false);
      const compRes = await fetch('/api/admin/components', { cache: 'no-store' });
      if (compRes.ok) {
        const compData = await compRes.json();
        const siteList: AdminComponentBundle[] = compData.site ?? [];
        const widgetList: AdminComponentBundle[] = compData.widgets ?? [];
        this.siteComponents.set(siteList);
        this.siteWidgets.set(widgetList);
        this.builtinComponents.set(compData.builtin ?? []);
        const created = [...widgetList, ...siteList].find((b) => b.name === data.name);
        if (created) {
          this.selectComponent(created);
        }
      }
      void Promise.all([refreshSchemas(), refreshDiff()]).catch(() => {});
      this.feedback.set({
        ok: true,
        text: data.vite_rebuild
          ? t('studio.created_component_vite', { name: data.name || name })
          : t('studio.created_component', { name: data.name || name }),
      });
    } catch {
      this.feedback.set({ ok: false, text: t('studio.network_error') });
    } finally {
      this.creatingComponent.set(false);
    }
  }

  private async addFileToSiteComponent(bundle: AdminComponentBundle, ext: 'css' | 'ts') {
    const compName = bundle.name;
    const rootDir = bundle.root_dir || (bundle.scope === 'widget' ? 'site/widgets' : 'site/components');
    const targetScope: 'site' | 'widget' = bundle.scope === 'widget' ? 'widget' : 'site';
    const filePath = `${rootDir}/${compName}/${compName}.${ext}`;
    const yamlName = compName.replace(/-/g, '_');
    const tagName = compName.includes('-') ? compName : `site-${compName}`;
    const className =
      tagName
        .split('-')
        .map((p) => (p ? p[0].toUpperCase() + p.slice(1) : ''))
        .join('') + 'Element';

    const starter =
      ext === 'css'
        ? `.cms-component-${yamlName} {\n  margin: 1.5rem 0;\n  padding: 1.25rem;\n  border: 1px solid var(--border, #e2e8f0);\n  border-radius: var(--radius, 0.5rem);\n  background: var(--surface, #ffffff);\n}\n`
        : `import { LitElement, html } from 'lit';\nimport { customElement, property } from 'lit/decorators.js';\n\n@customElement('${tagName}')\nexport class ${className} extends LitElement {\n  @property({ type: String }) title = '';\n\n  override createRenderRoot() {\n    return this;\n  }\n\n  override render() {\n    return html\`<div class="${compName}-inner">\${this.title}</div>\`;\n  }\n}\n`;

    this.saving.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch('/api/admin/components/save', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: filePath, content: starter }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || t('studio.network_error') });
        return;
      }
      const savedPath = data.path || filePath;
      const newFile: AdminFileItem = {
        name: `${compName}.${ext}`,
        path: savedPath,
        content: starter,
        read_only: false,
      };
      this.upsertSiteComponentFile(compName, newFile, targetScope);
      this.selectedComponentScope.set(targetScope);
      this.selectedComponentName.set(compName);
      this.selectedComponentFilePath.set(newFile.path);
      this.componentFileContent.set(starter);
      this.feedback.set({
        ok: true,
        text: data.vite_rebuild
          ? t('studio.saved_component_vite', { path: savedPath })
          : t('studio.saved_component', { path: savedPath }),
      });
      void refreshDiff().catch(() => {});
      this.refreshComponentsInBackground({ compName, scope: targetScope, fileItem: newFile });
    } catch {
      this.feedback.set({ ok: false, text: t('studio.network_error') });
    } finally {
      this.saving.set(false);
    }
  }

  private langForFilePath(p: string): CodeLanguage {
    if (p.endsWith('.css')) return 'css';
    if (p.endsWith('.yaml') || p.endsWith('.yml')) return 'yaml';
    if (p.endsWith('.ts')) return 'ts';
    return 'html-go';
  }

  private renderComponentsTab() {
    const siteList = this.siteComponents.get();
    const widgetList = this.siteWidgets.get();
    const builtinList = this.builtinComponents.get();
    const selectedScope = this.selectedComponentScope.get();
    const selectedName = this.selectedComponentName.get();
    const bundle = this.getSelectedComponentBundle();
    const selectedFilePath = this.selectedComponentFilePath.get();
    const currentFile = bundle?.files.find((f) => f.path === selectedFilePath);
    const isReadOnly = Boolean(currentFile?.read_only);
    const fb = this.feedback.get();
    const pendingDelete = this.deleteConfirmComponent.get();

    const renderBundleButton = (comp: AdminComponentBundle, scope: 'site' | 'widget') => html`
      <button
        type="button"
        class="studio-file-btn ${selectedScope === scope && selectedName === comp.name ? 'active' : ''}"
        title=${comp.name}
        @click=${() => this.selectComponent(comp)}
      >
        <div style="display:flex;align-items:center;justify-content:space-between;gap:0.4rem;min-width:0;">
          <strong style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0;">${comp.name}</strong>
          <span class="muted" style="font-size:0.7rem;white-space:nowrap;flex-shrink:0;">${comp.files.map((f) => f.name.split('.').pop()).join(' · ')}</span>
        </div>
      </button>
    `;

    return html`
      <div class="studio-layout studio-layout-2col">
        <aside class="studio-sidebar">
          <h4>${t('studio.site_components')}</h4>
          <button
            type="button"
            class="btn btn-sm btn-secondary"
            style="width:100%;margin-bottom:0.6rem;justify-content:center;"
            @click=${() => this.openNewComponentModal(false)}
          >
            ${t('studio.new_component_btn')}
          </button>
          <div class="studio-file-list" style="margin-bottom:1.25rem;">
            ${siteList.map((comp) => renderBundleButton(comp, 'site'))}
          </div>

          <h4>${t('studio.site_widgets')}</h4>
          <button
            type="button"
            class="btn btn-sm btn-secondary"
            style="width:100%;margin-bottom:0.6rem;justify-content:center;"
            @click=${() => this.openNewComponentModal(true)}
          >
            ${t('studio.new_widget_btn')}
          </button>
          <div class="studio-file-list" style="margin-bottom:1.25rem;">
            ${widgetList.map((comp) => renderBundleButton(comp, 'widget'))}
          </div>

          <h4>${t('studio.builtin_components')}</h4>
          <div class="studio-file-list">
            ${builtinList.map(
              (comp) => html`
                <button
                  type="button"
                  class="studio-file-btn ${selectedScope === 'builtin' && selectedName === comp.name ? 'active' : ''}"
                  title=${comp.name}
                  @click=${() => this.selectComponent(comp)}
                >
                  <div style="display:flex;align-items:center;justify-content:space-between;gap:0.4rem;min-width:0;">
                    <strong style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0;">${comp.name}</strong>
                    ${comp.has_override
                      ? html`<span
                          class="badge badge-ok"
                          style="font-size:0.65rem;padding:0.1rem 0.4rem;white-space:nowrap;flex-shrink:0;cursor:pointer;"
                          title=${t('studio.open_css_override')}
                          @click=${(e: Event) => {
                            e.stopPropagation();
                            this.openCSSOverrideForBuiltin(comp.name);
                          }}
                        >${t('studio.override_badge')} ↗</span>`
                      : html`<span class="badge" style="font-size:0.65rem;padding:0.1rem 0.4rem;white-space:nowrap;flex-shrink:0;">${t('studio.read_only')}</span>`}
                  </div>
                </button>
              `
            )}
          </div>
        </aside>

        <section class="studio-main-editor">
          ${bundle
            ? html`
                <div class="studio-toolbar" style="flex-wrap:wrap;gap:0.5rem;">
                  <div style="display:flex;align-items:center;gap:0.5rem;flex-wrap:wrap;">
                    <strong>${selectedFilePath || bundle.name}</strong>
                    ${isReadOnly ? html`<span class="badge">${t('studio.read_only')}</span>` : nothing}
                  </div>
                  <div style="display:flex;gap:0.5rem;align-items:center;flex-wrap:wrap;">
                    ${selectedScope === 'builtin' &&
                    bundle.files.some((f) => f.name.endsWith('.css') || f.name.endsWith('.html') || f.name.endsWith('.ts'))
                      ? bundle.has_override
                        ? html`
                            <button
                              type="button"
                              class="btn btn-sm btn-primary"
                              @click=${() => this.openCSSOverrideForBuiltin(bundle.name)}
                            >
                              ${t('studio.open_css_override')}
                            </button>
                          `
                        : html`
                            <button
                              type="button"
                              class="btn btn-sm btn-secondary"
                              ?disabled=${this.saving.get()}
                              @click=${() => this.createCSSOverrideForBuiltin(bundle.name)}
                            >
                              ${t('studio.create_css_override')}
                            </button>
                          `
                      : nothing}
                    ${selectedScope === 'site' || selectedScope === 'widget'
                      ? html`
                          <button
                            type="button"
                            class="btn btn-sm btn-secondary"
                            style="color:var(--danger);border-color:var(--danger-border);"
                            ?disabled=${this.saving.get() || this.deletingComponent.get()}
                            @click=${() => this.deleteConfirmComponent.set(bundle)}
                          >
                            ${t('studio.delete_component')}
                          </button>
                        `
                      : nothing}
                    ${selectedFilePath && (selectedScope === 'site' || selectedScope === 'widget') && !isReadOnly
                      ? html`<cms-file-history
                          path=${selectedFilePath}
                          @file-restored=${(e: CustomEvent) => {
                            const restored = String(e.detail?.content ?? '');
                            this.componentFileContent.set(restored);
                            this.feedback.set({
                              ok: true,
                              text: t('history.restored_ok', { path: selectedFilePath, ref: e.detail?.short || '' }),
                            });
                          }}
                        ></cms-file-history>`
                      : nothing}
                    ${!isReadOnly && selectedFilePath
                      ? html`
                          <button
                            type="button"
                            class="btn btn-sm btn-primary"
                            ?disabled=${this.saving.get()}
                            @click=${() => this.saveComponentFile()}
                          >
                            ${this.saving.get() ? t('common.saving') : t('studio.save_to_draft')}
                          </button>
                        `
                      : nothing}
                  </div>
                </div>

                <div class="admin-lang-tabs" style="margin-bottom:0.75rem;">
                  ${bundle.files.map(
                    (f) => html`
                      <button
                        type="button"
                        class="admin-lang-tab ${selectedFilePath === f.path ? 'active' : ''}"
                        style="border:none;cursor:pointer;"
                        @click=${() => {
                          this.selectedComponentFilePath.set(f.path);
                          this.componentFileContent.set(f.content);
                          this.feedback.set(null);
                        }}
                      >
                        ${f.name}${f.read_only ? ' 🔒' : ''}
                      </button>
                    `
                  )}
                  ${(selectedScope === 'site' || selectedScope === 'widget') && !isReadOnly
                    ? html`
                        ${!bundle.files.some((f) => f.name.endsWith('.css'))
                          ? html`
                              <button
                                type="button"
                                class="admin-lang-tab"
                                style="border:1px dashed var(--border);cursor:pointer;color:var(--muted);opacity:${this.saving.get() ? '0.6' : '1'};"
                                title=${t('studio.add_css_file')}
                                ?disabled=${this.saving.get()}
                                @click=${() => void this.addFileToSiteComponent(bundle, 'css')}
                              >
                                + .css
                              </button>
                            `
                          : nothing}
                        ${selectedScope === 'widget' && !bundle.files.some((f) => f.name.endsWith('.ts'))
                          ? html`
                              <button
                                type="button"
                                class="admin-lang-tab"
                                style="border:1px dashed var(--border);cursor:pointer;color:var(--muted);opacity:${this.saving.get() ? '0.6' : '1'};"
                                title=${t('studio.add_ts_file')}
                                ?disabled=${this.saving.get()}
                                @click=${() => void this.addFileToSiteComponent(bundle, 'ts')}
                              >
                                + .ts
                              </button>
                            `
                          : nothing}
                      `
                    : nothing}
                </div>

                ${isReadOnly
                  ? html`
                      <div class="alert" role="status" style="margin-bottom:0.75rem;background:var(--surface);border:1px solid var(--border);color:var(--muted);font-size:0.85rem;">
                        ${t('studio.builtin_readonly_notice')}
                      </div>
                    `
                  : nothing}

                ${this.renderCodeEditor(
                  'studio-component-textarea',
                  this.langForFilePath(selectedFilePath),
                  this.componentFileContent.get(),
                  fb && !fb.ok ? fb.line : undefined,
                  (val) => this.componentFileContent.set(val),
                  undefined,
                  isReadOnly
                )}
              `
            : html`<p class="muted">${t('common.loading')}</p>`}
        </section>
      </div>

      <cms-dialog
        ?open=${Boolean(pendingDelete)}
        heading=${t('studio.confirm_delete_component_title')}
        size="sm"
        @close-dialog=${() => this.deleteConfirmComponent.set(null)}
      >
        ${pendingDelete
          ? html`
              <p style="margin:0 0 0.75rem;">
                ${t('studio.confirm_delete_component_body', { name: pendingDelete.name })}
              </p>
              <ul style="margin:0 0 1.25rem;padding-left:1.2rem;font-family:monospace;font-size:0.82rem;color:var(--muted);">
                ${pendingDelete.files.map((f) => html`<li>${f.path}</li>`)}
              </ul>
              <div class="cms-dialog-actions">
                <button
                  type="button"
                  class="btn btn-secondary btn-sm"
                  ?disabled=${this.deletingComponent.get()}
                  @click=${() => this.deleteConfirmComponent.set(null)}
                >
                  ${t('common.cancel')}
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  style="background:var(--danger);color:#fff;border-color:var(--danger);"
                  ?disabled=${this.deletingComponent.get()}
                  @click=${() => this.confirmDeleteComponent()}
                >
                  ${this.deletingComponent.get() ? t('common.deleting') : t('common.delete')}
                </button>
              </div>
            `
          : nothing}
      </cms-dialog>
    `;
  }

  private async createSectionBlock(e: Event) {
    e.preventDefault();
    const raw = this.newBlockName.get().trim();
    const slug = raw
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '_')
      .replace(/^_+|_+$/g, '');
    if (!slug) {
      this.feedback.set({ ok: false, text: t('studio.new_block_invalid') });
      return;
    }
    const relPath = `blocks/${slug}.html`;
    if (this.templates.get().some((item) => item.name === relPath)) {
      this.feedback.set({ ok: false, text: t('studio.new_block_exists', { name: slug }) });
      return;
    }
    const kebab = slug.replace(/_/g, '-');
    const starter = `{{define "block_${slug}"}}\n<section class="directory-section block-${kebab}">\n  {{if .Block.Heading}}<h2>{{.Block.Heading}}</h2>{{end}}\n  {{if .Block.Subheading}}<p class="muted">{{.Block.Subheading}}</p>{{end}}\n  {{if .Block.BodyHTML}}\n  <div class="markdown-body">{{.Block.BodyHTML}}</div>\n  {{end}}\n</section>\n{{end}}\n`;
    const starterCSS = `.block-${kebab} {\n  padding: 2rem 0;\n}\n`;

    this.creatingBlock.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch('/api/admin/templates/save', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: relPath, content: starter, css_content: starterCSS }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || t('studio.network_error') });
        return;
      }
      const nextItem: AdminFileItem = {
        name: relPath,
        path: data.path || `site/templates/${relPath}`,
        css_path: data.css_path || `site/templates/${relPath.replace(/\.html$/i, '.css')}`,
        content: starter,
        css_content: starterCSS,
      };
      this.templates.set([...this.templates.get(), nextItem].sort((a, b) => a.name.localeCompare(b.name)));
      this.selectTemplate(nextItem);
      this.newBlockName.set('');
      this.showNewBlockModal.set(false);
      await Promise.all([refreshSchemas(), refreshDiff()]);
      this.feedback.set({ ok: true, text: t('studio.created_block', { name: slug }) });
    } catch {
      this.feedback.set({ ok: false, text: t('studio.network_error') });
    } finally {
      this.creatingBlock.set(false);
    }
  }

  private async confirmDeleteSectionBlock() {
    const relPath = this.deleteConfirmBlock.get();
    if (!relPath) return;
    this.deletingBlock.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch(`/api/admin/templates?path=${encodeURIComponent(relPath)}`, {
        method: 'DELETE',
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || t('studio.delete_block_error') });
        return;
      }
      const remaining = this.templates.get().filter((item) => item.name !== relPath);
      this.templates.set(remaining);
      if (this.selectedTemplatePath.get() === relPath) {
        const nonSchema = this.getNonSchemaTemplates();
        const next = nonSchema.find((item) => item.name.startsWith('blocks/')) || nonSchema[0] || remaining[0];
        if (next) {
          this.selectTemplate(next);
        } else {
          this.selectedTemplatePath.set('');
          this.templateHtmlPart.set('');
          this.templateCssPart.set('');
        }
      }
      this.deleteConfirmBlock.set(null);
      await Promise.all([refreshSchemas(), refreshDiff()]);
      this.feedback.set({ ok: true, text: t('studio.deleted_block', { path: relPath }) });
    } catch {
      this.feedback.set({ ok: false, text: t('studio.network_error') });
    } finally {
      this.deletingBlock.set(false);
    }
  }

  private getTemplatePaneErrorLines(pane: 'html' | 'css', valState: ValidationState | null): number[] | undefined {
    if (!valState || valState.ok) return undefined;
    const isCSSPhase = valState.phase === 'css';
    if ((pane === 'css') !== isCSSPhase) return undefined;
    const rawLines =
      valState.issues && valState.issues.length > 0
        ? valState.issues.map((i) => i.line)
        : valState.line
          ? [valState.line]
          : [];
    const mapped = rawLines.filter((line) => line > 0);
    return mapped.length > 0 ? mapped : undefined;
  }

  private renderTemplateEditorWorkspace(opts: { showDeleteBlock?: boolean; hideSubTabs?: boolean } = {}) {
    const selected = this.selectedTemplatePath.get();
    const valState = this.templateValidation.get();
    const subTab = this.templateSubTab.get();
    const htmlPart = this.templateHtmlPart.get();
    const cssPart = this.templateCssPart.get();
    const hasCSS = cssPart.trim().length > 0;
    const baseFilePath = selected.startsWith('components/') ? `site/${selected}` : `site/templates/${selected}`;
    const cssFilePath = baseFilePath.replace(/\.html$/i, '.css');
    const activeFilePath = subTab === 'css' ? cssFilePath : baseFilePath;

    return html`
      <div class="studio-toolbar">
        <div>
          <strong>${activeFilePath}</strong>
          ${this.validating.get()
            ? html`<span class="badge" style="margin-left:0.5rem;">${t('studio.validating')}</span>`
            : valState
              ? valState.ok
                ? html`<span class="badge badge-ok" style="margin-left:0.5rem;">✓ ${t('studio.render_ok')}</span>`
                : html`<span class="badge badge-err" style="margin-left:0.5rem;">✕ ${valState.line ? t('studio.render_err_line', { line: valState.line }) : t('studio.render_err')}</span>`
              : nothing}
        </div>
        <div style="display:flex;gap:0.5rem;align-items:center;flex-wrap:wrap;">
          ${selected
            ? html`<cms-file-history
                path=${activeFilePath}
                @file-restored=${(e: CustomEvent) => {
                  const restored = String(e.detail?.content ?? '');
                  if (subTab === 'css') {
                    this.templateCssPart.set(restored);
                    this.templates.set(
                      this.templates.get().map((item) =>
                        item.name === selected ? { ...item, css_content: restored } : item
                      )
                    );
                  } else {
                    this.templateHtmlPart.set(restored);
                    this.templates.set(
                      this.templates.get().map((item) =>
                        item.name === selected ? { ...item, content: restored } : item
                      )
                    );
                  }
                  this.feedback.set({
                    ok: true,
                    text: t('history.restored_ok', {
                      path: activeFilePath,
                      ref: e.detail?.short || '',
                    }),
                  });
                  void this.validateCurrentTemplate();
                }}
              ></cms-file-history>`
            : nothing}
          <button type="button" class="btn btn-sm btn-secondary" @click=${() => this.validateCurrentTemplate()}>
            ${t('studio.verify_template')}
          </button>
          <button
            type="button"
            class="btn btn-sm btn-primary"
            ?disabled=${this.saving.get() || (valState !== null && !valState.ok)}
            @click=${() => this.saveTemplate()}
          >
            ${this.saving.get() ? t('common.saving') : t('studio.save_to_draft')}
          </button>
          ${opts.showDeleteBlock && selected.startsWith('blocks/')
            ? html`
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  @click=${() => this.deleteConfirmBlock.set(selected)}
                >
                  ${t('studio.delete_block_btn')}
                </button>
              `
            : nothing}
        </div>
      </div>

      ${!opts.hideSubTabs
        ? html`
            <div class="admin-lang-tabs" style="margin-bottom:0.75rem;" role="tablist">
              <button
                type="button"
                role="tab"
                aria-selected=${subTab === 'html' ? 'true' : 'false'}
                class="admin-lang-tab ${subTab === 'html' ? 'active' : ''}"
                style="border:none;cursor:pointer;"
                @click=${() => this.templateSubTab.set('html')}
              >
                ${t('studio.subtab_html')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected=${subTab === 'css' ? 'true' : 'false'}
                class="admin-lang-tab ${subTab === 'css' ? 'active' : ''}"
                style="border:none;cursor:pointer;"
                @click=${() => this.templateSubTab.set('css')}
              >
                ${t('studio.subtab_scoped_css')}${hasCSS ? ' •' : ''}
              </button>
            </div>
          `
        : nothing}

      ${valState && !valState.ok
        ? html`
            <div class="alert alert-error" role="alert" style="margin-bottom:0.75rem;">
              <strong>${t('studio.template_error_heading')}${valState.line ? ` ${t('studio.on_line', { line: valState.line })}` : ''}${valState.phase ? ` (${valState.phase})` : ''}:</strong>
              ${valState.issues && valState.issues.length > 1
                ? html`
                    <ul style="margin:0.35rem 0 0 1.2rem;padding:0;font-family:monospace;font-size:0.85rem;">
                      ${valState.issues.map(
                        (iss) => html`<li><strong>${t('studio.on_line', { line: iss.line })}:</strong> ${iss.message}</li>`
                      )}
                    </ul>
                  `
                : html`<div style="font-family:monospace;font-size:0.85rem;margin-top:0.25rem;">${valState.error}</div>`}
            </div>
          `
        : nothing}

      ${subTab === 'css'
        ? this.renderCodeEditor(
            'studio-template-css-textarea',
            'css',
            cssPart,
            this.getTemplatePaneErrorLines('css', valState),
            (val) => {
              this.templateCssPart.set(val);
              this.scheduleValidateTemplate();
            }
          )
        : this.renderCodeEditor(
            'studio-template-textarea',
            'html-go',
            htmlPart,
            this.getTemplatePaneErrorLines('html', valState),
            (val) => {
              this.templateHtmlPart.set(val);
              this.scheduleValidateTemplate();
            },
            {
              isDragOver: this.dragOver.get(),
              onDragOver: (e: DragEvent) => {
                e.preventDefault();
                if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
                this.dragOver.set(true);
              },
              onDragLeave: () => this.dragOver.set(false),
              onDrop: (e: DragEvent) => {
                e.preventDefault();
                this.dragOver.set(false);
                const snippet = e.dataTransfer?.getData('text/plain');
                if (snippet) {
                  this.insertIntoTemplate(snippet);
                }
              },
            }
          )}
    `;
  }

  private renderTemplatePalette(lockedSchemaName?: string) {
    const schemas = schemasSignal.get();
    const snippets = this.getDraggableSnippets();
    const componentSnippets = this.getDraggableComponents();
    const blockSnippets = this.getDraggableBlocks();

    return html`
      <aside class="studio-palette">
        <h4>${t('studio.palette_title')}</h4>
        <p class="muted" style="font-size:0.8rem;margin:0 0 0.5rem;">${t('studio.palette_hint')}</p>
        ${!lockedSchemaName
          ? html`
              <select
                aria-label=${t('studio.palette_select_aria')}
                style="width:100%;margin-bottom:0.75rem;font-size:0.85rem;"
                .value=${this.paletteSchemaName.get() || (schemas[0]?.name ?? '')}
                @change=${(e: Event) => this.paletteSchemaName.set((e.target as HTMLSelectElement).value)}
              >
                ${schemas.map((s) => html`<option value=${s.name}>${localized(s.label, s.labels) || s.name} (${s.name})</option>`)}
              </select>
            `
          : nothing}

        <div class="studio-chip-list">
          ${snippets.map(
            (item) => html`
              <button
                type="button"
                class="studio-field-chip"
                draggable="true"
                title=${item.snippet}
                @dragstart=${(e: DragEvent) => {
                  e.dataTransfer?.setData('text/plain', item.snippet);
                  if (e.dataTransfer) e.dataTransfer.effectAllowed = 'copy';
                }}
                @click=${() => this.insertIntoTemplate(item.snippet)}
              >
                <span class="studio-chip-handle" aria-hidden="true">⠿</span>
                <div class="studio-chip-body">
                  <strong>${item.label}</strong>
                  <small class="muted">${item.type}</small>
                </div>
              </button>
            `
          )}
        </div>

        ${componentSnippets.length > 0
          ? html`
              <details class="studio-file-group" style="margin-top:0.75rem;">
                <summary class="studio-file-group-title">
                  <span class="studio-file-group-label">
                    <span class="studio-file-group-chevron" aria-hidden="true">▸</span>
                    <span>${t('studio.palette_components')}</span>
                  </span>
                  <span class="studio-file-group-count">${componentSnippets.length}</span>
                </summary>
                <div class="studio-chip-list" style="margin-top:0.4rem;">
                  ${componentSnippets.map(
                    (item) => html`
                      <button
                        type="button"
                        class="studio-field-chip"
                        draggable="true"
                        title=${item.snippet}
                        @dragstart=${(e: DragEvent) => {
                          e.dataTransfer?.setData('text/plain', item.snippet);
                          if (e.dataTransfer) e.dataTransfer.effectAllowed = 'copy';
                        }}
                        @click=${() => this.insertIntoTemplate(item.snippet)}
                      >
                        <span class="studio-chip-handle" aria-hidden="true">⠿</span>
                        <div class="studio-chip-body">
                          <strong>${item.label}</strong>
                          <small class="muted">${item.type}</small>
                        </div>
                      </button>
                    `
                  )}
                </div>
              </details>
            `
          : nothing}

        ${blockSnippets.length > 0
          ? html`
              <details class="studio-file-group" style="margin-top:0.5rem;">
                <summary class="studio-file-group-title">
                  <span class="studio-file-group-label">
                    <span class="studio-file-group-chevron" aria-hidden="true">▸</span>
                    <span>${t('studio.palette_blocks')}</span>
                  </span>
                  <span class="studio-file-group-count">${blockSnippets.length}</span>
                </summary>
                <div class="studio-chip-list" style="margin-top:0.4rem;">
                  ${blockSnippets.map(
                    (item) => html`
                      <button
                        type="button"
                        class="studio-field-chip"
                        draggable="true"
                        title=${item.snippet}
                        @dragstart=${(e: DragEvent) => {
                          e.dataTransfer?.setData('text/plain', item.snippet);
                          if (e.dataTransfer) e.dataTransfer.effectAllowed = 'copy';
                        }}
                        @click=${() => this.insertIntoTemplate(item.snippet)}
                      >
                        <span class="studio-chip-handle" aria-hidden="true">⠿</span>
                        <div class="studio-chip-body">
                          <strong>${item.label}</strong>
                          <small class="muted">${item.type}</small>
                        </div>
                      </button>
                    `
                  )}
                </div>
              </details>
            `
          : nothing}
      </aside>
    `;
  }

  private renderTemplatesTab() {
    const list = this.getNonSchemaTemplates();
    const selected = this.selectedTemplatePath.get();
    const templateGroups = this.groupTemplates(list);
    const showPalette = this.templateSubTab.get() === 'html';

    return html`
      <div class="studio-layout ${showPalette ? '' : 'studio-layout-2col'}">
        <aside class="studio-sidebar">
          <h4>${t('studio.templates_title')}</h4>
          <p class="muted" style="font-size:0.8rem;margin:0 0 0.65rem;">${t('studio.sidebar_templates_hint')}</p>
          <button
            type="button"
            class="btn btn-sm btn-primary"
            style="width:100%;margin-bottom:0.75rem;justify-content:center;"
            @click=${() => {
              this.newBlockName.set('');
              this.showNewBlockModal.set(true);
            }}
          >
            ${t('studio.new_block_btn')}
          </button>
          <div class="studio-file-groups">
            ${templateGroups.map(
              (group) => html`
                <details
                  class="studio-file-group"
                  ?open=${group.items.some(({ item }) => item.name === selected)}
                >
                  <summary class="studio-file-group-title">
                    <span class="studio-file-group-label">
                      <span class="studio-file-group-chevron" aria-hidden="true">▸</span>
                      <span>${group.title}</span>
                    </span>
                    <span class="studio-file-group-count">${group.items.length}</span>
                  </summary>
                  <div class="studio-file-list">
                    ${group.items.map(({ item, displayName }) => {
                      const dragSnippet = this.dragSnippetForTemplate(item.name);
                      return html`
                        <button
                          type="button"
                          class="studio-file-btn ${selected === item.name ? 'active' : ''}"
                          title=${dragSnippet ? `templates/${item.name} — ${dragSnippet}` : `templates/${item.name}`}
                          draggable=${dragSnippet ? 'true' : 'false'}
                          @dragstart=${(e: DragEvent) => {
                            if (!dragSnippet) return;
                            e.dataTransfer?.setData('text/plain', dragSnippet);
                            if (e.dataTransfer) e.dataTransfer.effectAllowed = 'copy';
                          }}
                          @click=${() => this.selectTemplate(item)}
                        >
                          ${dragSnippet ? html`<span class="studio-chip-handle" aria-hidden="true" style="margin-right:0.3rem;">⠿</span>` : nothing}${displayName}
                        </button>
                      `;
                    })}
                  </div>
                </details>
              `
            )}
          </div>
        </aside>

        <section class="studio-main-editor">
          ${this.renderTemplateEditorWorkspace({ showDeleteBlock: true })}
        </section>

        ${showPalette ? this.renderTemplatePalette() : nothing}
      </div>
    `;
  }

  private renderSchemasTab() {
    const list = this.schemaFiles.get();
    const selected = this.selectedSchemaName.get();
    const activeSchemaItem = list.find((s) => s.name === selected);
    const allTemplates = this.templates.get();
    const detailItem = activeSchemaItem?.detail_template
      ? allTemplates.find((tm) => tm.name === activeSchemaItem.detail_template)
      : undefined;
    const overviewItem = activeSchemaItem?.overview_template
      ? allTemplates.find((tm) => tm.name === activeSchemaItem.overview_template)
      : undefined;

    let activeSub = this.schemaSubTab.get();
    if ((activeSub === 'detail' || activeSub === 'detail-css') && !detailItem) activeSub = 'schema';
    if ((activeSub === 'overview' || activeSub === 'overview-css') && !overviewItem) activeSub = 'schema';

    const showingTemplate = activeSub !== 'schema';
    const showPalette = activeSub === 'detail' || activeSub === 'overview';
    const fb = this.feedback.get();
    const hasTemplateCSS = (item?: AdminFileItem): boolean => {
      if (!item) return false;
      const raw = this.selectedTemplatePath.get() === item.name ? this.templateCssPart.get() : (item.css_content ?? '');
      return raw.trim().length > 0;
    };
    const openSchemaTemplate = (
      item: AdminFileItem,
      sub: 'detail' | 'detail-css' | 'overview' | 'overview-css',
      pane: 'html' | 'css'
    ) => {
      this.schemaSubTab.set(sub);
      if (this.selectedTemplatePath.get() !== item.name) {
        this.selectTemplate(item, selected);
      }
      this.templateSubTab.set(pane);
    };

    return html`
      <div class="studio-layout ${showPalette ? '' : 'studio-layout-2col'}">
        <aside class="studio-sidebar">
          <h4>${t('studio.schemas_title')}</h4>
          <div class="studio-file-list">
            ${list.map(
              (item) => html`
                <button
                  type="button"
                  class="studio-file-btn ${selected === item.name ? 'active' : ''}"
                  @click=${() => this.selectSchema(item)}
                >
                  ${localized(item.label, item.labels) || item.name} <small class="muted">(${item.name}.yaml)</small>
                </button>
              `
            )}
          </div>

          <div style="margin-top:1rem;padding-top:1rem;border-top:1px solid var(--border);">
            <label for="studio-new-schema" style="font-size:0.8rem;font-weight:600;display:block;margin-bottom:0.3rem;">${t('studio.new_schema')}</label>
            <div style="display:flex;gap:0.35rem;">
              <input
                id="studio-new-schema"
                type="text"
                placeholder=${t('studio.new_schema_placeholder')}
                style="flex:1;min-width:0;font-size:0.85rem;padding:0.35rem 0.5rem;"
                .value=${this.newSchemaName.get()}
                @input=${(e: Event) => this.newSchemaName.set((e.target as HTMLInputElement).value)}
              />
              <button type="button" class="btn btn-sm btn-secondary" aria-label=${t('studio.new_schema')} @click=${() => this.createNewSchema()}>+</button>
            </div>
          </div>
        </aside>

        <section class="studio-main-editor">
          ${selected
            ? html`
                <div class="admin-lang-tabs" style="margin-bottom:0.75rem;" role="tablist">
                  <button
                    type="button"
                    role="tab"
                    aria-selected=${activeSub === 'schema' ? 'true' : 'false'}
                    class="admin-lang-tab ${activeSub === 'schema' ? 'active' : ''}"
                    style="border:none;cursor:pointer;"
                    @click=${() => {
                      this.schemaSubTab.set('schema');
                      this.feedback.set(null);
                    }}
                  >
                    ${t('studio.tab_schema_yaml')}
                  </button>
                  ${detailItem
                    ? html`
                        <button
                          type="button"
                          role="tab"
                          aria-selected=${activeSub === 'detail' ? 'true' : 'false'}
                          class="admin-lang-tab ${activeSub === 'detail' ? 'active' : ''}"
                          style="border:none;cursor:pointer;"
                          @click=${() => openSchemaTemplate(detailItem, 'detail', 'html')}
                        >
                          ${t('studio.tab_detail_template')}
                        </button>
                        <button
                          type="button"
                          role="tab"
                          aria-selected=${activeSub === 'detail-css' ? 'true' : 'false'}
                          class="admin-lang-tab ${activeSub === 'detail-css' ? 'active' : ''}"
                          style="border:none;cursor:pointer;"
                          @click=${() => openSchemaTemplate(detailItem, 'detail-css', 'css')}
                        >
                          ${t('studio.subtab_scoped_css')}${hasTemplateCSS(detailItem) ? ' •' : ''}
                        </button>
                      `
                    : nothing}
                  ${overviewItem
                    ? html`
                        <button
                          type="button"
                          role="tab"
                          aria-selected=${activeSub === 'overview' ? 'true' : 'false'}
                          class="admin-lang-tab ${activeSub === 'overview' ? 'active' : ''}"
                          style="border:none;cursor:pointer;"
                          @click=${() => openSchemaTemplate(overviewItem, 'overview', 'html')}
                        >
                          ${t('studio.tab_overview_template')}
                        </button>
                        <button
                          type="button"
                          role="tab"
                          aria-selected=${activeSub === 'overview-css' ? 'true' : 'false'}
                          class="admin-lang-tab ${activeSub === 'overview-css' ? 'active' : ''}"
                          style="border:none;cursor:pointer;"
                          @click=${() => openSchemaTemplate(overviewItem, 'overview-css', 'css')}
                        >
                          ${t('studio.tab_overview_css')}${hasTemplateCSS(overviewItem) ? ' •' : ''}
                        </button>
                      `
                    : nothing}
                </div>
              `
            : nothing}

          ${showingTemplate
            ? this.renderTemplateEditorWorkspace({ showDeleteBlock: false, hideSubTabs: true })
            : html`
                <div class="studio-toolbar">
                  <strong>site/schemas/${selected}.yaml</strong>
                  <div style="display:flex;gap:0.5rem;align-items:center;flex-wrap:wrap;">
                    ${selected
                      ? html`<cms-file-history
                          path=${`site/schemas/${selected}.yaml`}
                          @file-restored=${async (e: CustomEvent) => {
                            const restored = String(e.detail?.content ?? '');
                            this.schemaContent.set(restored);
                            this.schemaFiles.set(
                              this.schemaFiles.get().map((s) => (s.name === selected ? { ...s, content: restored } : s))
                            );
                            await refreshSchemas();
                            this.feedback.set({
                              ok: true,
                              text: t('history.restored_ok', { path: `site/schemas/${selected}.yaml`, ref: e.detail?.short || '' }),
                            });
                          }}
                        ></cms-file-history>`
                      : nothing}
                    <button
                      type="button"
                      class="btn btn-sm btn-primary"
                      ?disabled=${this.saving.get() || !selected}
                      @click=${() => this.saveSchema()}
                    >
                      ${this.saving.get() ? t('common.saving') : t('studio.validate_and_save')}
                    </button>
                  </div>
                </div>

                ${this.renderCodeEditor(
                  'studio-schema-textarea',
                  'yaml',
                  this.schemaContent.get(),
                  fb && !fb.ok ? fb.line : undefined,
                  (val) => this.schemaContent.set(val)
                )}
              `}
        </section>

        ${showPalette ? this.renderTemplatePalette(selected) : nothing}
      </div>
    `;
  }

  private renderCSSTab() {
    const list = this.cssFiles.get();
    const selected = this.selectedCSSPath.get();
    const currentFile = list.find((f) => f.path === selected);
    const isReadOnly = Boolean(currentFile?.read_only);
    const fb = this.feedback.get();

    return html`
      <div class="studio-layout studio-layout-2col">
        <aside class="studio-sidebar">
          <h4>${t('studio.css_files')}</h4>
          <p class="muted" style="font-size:0.8rem;margin:0 0 0.5rem;">
            ${t('studio.css_hint')}
          </p>
          <div class="studio-file-list">
            ${list.map(
              (item) => html`
                <button
                  type="button"
                  class="studio-file-btn ${selected === item.path ? 'active' : ''}"
                  @click=${() => {
                    this.selectedCSSPath.set(item.path);
                    this.cssContent.set(item.content);
                    this.feedback.set(null);
                  }}
                >
                  <div style="display:flex;align-items:center;justify-content:space-between;gap:0.35rem;">
                    <strong>${item.name}</strong>
                    ${item.read_only
                      ? html`<span class="badge" style="font-size:0.65rem;padding:0.1rem 0.4rem;">${t('studio.read_only')}</span>`
                      : nothing}
                  </div>
                  <small class="muted" style="display:block;font-size:0.75rem;">${item.path}</small>
                </button>
              `
            )}
          </div>
        </aside>

        <section class="studio-main-editor">
          <div class="studio-toolbar">
            <div style="display:flex;align-items:center;gap:0.5rem;">
              <strong>${selected}</strong>
              ${isReadOnly
                ? html`<span class="badge">${t('studio.read_only')}</span>`
                : nothing}
            </div>
            <div style="display:flex;gap:0.5rem;align-items:center;flex-wrap:wrap;">
              ${selected
                ? html`<cms-file-history
                    path=${selected}
                    ?readonly=${isReadOnly}
                    @file-restored=${(e: CustomEvent) => {
                      const restored = String(e.detail?.content ?? '');
                      this.cssContent.set(restored);
                      this.cssFiles.set(
                        this.cssFiles.get().map((f) => (f.path === selected ? { ...f, content: restored } : f))
                      );
                      this.feedback.set({
                        ok: true,
                        text: t('history.restored_ok', { path: selected, ref: e.detail?.short || '' }),
                      });
                    }}
                  ></cms-file-history>`
                : nothing}
              ${!isReadOnly
                ? html`
                    <button
                      type="button"
                      class="btn btn-sm btn-primary"
                      ?disabled=${this.saving.get() || !selected}
                      @click=${() => this.saveCSS()}
                    >
                      ${this.saving.get() ? t('common.saving') : t('studio.save_to_draft')}
                    </button>
                  `
                : nothing}
            </div>
          </div>

          ${isReadOnly
            ? html`
                <div class="alert" role="status" style="margin-bottom:0.75rem;background:var(--surface);border:1px solid var(--border);color:var(--muted);font-size:0.85rem;">
                  ${t('studio.css_theme_readonly_notice')}
                </div>
              `
            : nothing}

          ${this.renderCodeEditor(
            'studio-css-textarea',
            'css',
            this.cssContent.get(),
            fb && !fb.ok ? fb.line : undefined,
            (val) => this.cssContent.set(val),
            undefined,
            isReadOnly
          )}
        </section>
      </div>
    `;
  }

  render() {
    const tab = this.section || this.activeTab.get();
    const fb = this.feedback.get();

    return html`
      <div class="cms-studio-editor studio-workspace">
        ${!this.section
          ? html`
              <div class="admin-lang-tabs" style="margin-bottom:1.25rem;" role="tablist">
                ${(
                  [
                    ['templates', t('studio.tab_templates')],
                    ['components', t('studio.tab_components')],
                    ['schemas', t('studio.tab_schemas')],
                    ['css', t('studio.tab_css')],
                  ] as const
                ).map(
                  ([id, label]) => html`
                    <button
                      type="button"
                      role="tab"
                      aria-selected=${tab === id ? 'true' : 'false'}
                      class="admin-lang-tab ${tab === id ? 'active' : ''}"
                      style="border:none;cursor:pointer;"
                      @click=${() => {
                        this.activeTab.set(id);
                        this.feedback.set(null);
                        if (id === 'templates') {
                          const nonSchema = this.getNonSchemaTemplates();
                          if (!nonSchema.some((tm) => tm.name === this.selectedTemplatePath.get()) && nonSchema[0]) {
                            const preferred = nonSchema.find((tm) => tm.name === 'layout.html') || nonSchema[0];
                            this.selectTemplate(preferred);
                          }
                        } else if (id === 'schemas') {
                          this.schemaSubTab.set('schema');
                        }
                      }}
                    >
                      ${label}
                    </button>
                  `
                )}
              </div>
            `
          : nothing}

        ${fb
          ? html`
              <div class="alert ${fb.ok ? 'alert-success' : 'alert-error'}" role=${fb.ok ? 'status' : 'alert'} aria-live=${fb.ok ? 'polite' : 'assertive'} style="margin-bottom:1rem;">
                ${fb.text}
              </div>
            `
          : nothing}

        ${this.loading.get()
          ? html`<p class="muted">Laden...</p>`
          : tab === 'templates'
            ? this.renderTemplatesTab()
            : tab === 'components'
              ? this.renderComponentsTab()
              : tab === 'schemas'
                ? this.renderSchemasTab()
                : this.renderCSSTab()}

        <cms-dialog
          .open=${this.showNewBlockModal.get()}
          heading=${t('studio.new_block_title')}
          size="sm"
          @close-dialog=${() => {
            if (!this.creatingBlock.get()) this.showNewBlockModal.set(false);
          }}
        >
          <form @submit=${(e: Event) => void this.createSectionBlock(e)}>
            <p class="muted" style="margin:0;font-size:0.88rem;line-height:1.5;">${t('studio.new_block_desc')}</p>
            <div class="field-group">
              <label for="studio-new-block-name">${t('studio.new_block_name_label')}</label>
              <input
                id="studio-new-block-name"
                type="text"
                required
                autofocus
                placeholder=${t('studio.new_block_placeholder')}
                .value=${this.newBlockName.get()}
                @input=${(e: Event) => this.newBlockName.set((e.target as HTMLInputElement).value)}
              />
            </div>
            <div class="cms-dialog-actions">
              <button
                type="button"
                class="btn btn-secondary"
                ?disabled=${this.creatingBlock.get()}
                @click=${() => this.showNewBlockModal.set(false)}
              >
                ${t('common.cancel')}
              </button>
              <button type="submit" class="btn btn-primary" ?disabled=${this.creatingBlock.get()}>
                ${this.creatingBlock.get() ? t('common.saving') : t('studio.new_block_create_btn')}
              </button>
            </div>
          </form>
        </cms-dialog>

        <cms-dialog
          .open=${this.deleteConfirmBlock.get() !== null}
          heading=${t('studio.confirm_delete_block_title')}
          size="sm"
          @close-dialog=${() => {
            if (!this.deletingBlock.get()) this.deleteConfirmBlock.set(null);
          }}
        >
          ${this.deleteConfirmBlock.get()
            ? html`
                <p style="margin:0 0 1rem;">
                  ${t('studio.confirm_delete_block_body', { path: `site/templates/${this.deleteConfirmBlock.get()}` })}
                </p>
                <div class="cms-dialog-actions">
                  <button
                    type="button"
                    class="btn btn-secondary"
                    autofocus
                    ?disabled=${this.deletingBlock.get()}
                    @click=${() => this.deleteConfirmBlock.set(null)}
                  >
                    ${t('common.cancel')}
                  </button>
                  <button
                    type="button"
                    class="btn btn-danger"
                    ?disabled=${this.deletingBlock.get()}
                    @click=${() => void this.confirmDeleteSectionBlock()}
                  >
                    ${this.deletingBlock.get() ? t('common.deleting') : t('common.delete')}
                  </button>
                </div>
              `
            : nothing}
        </cms-dialog>

        <cms-dialog
          .open=${this.showNewComponentModal.get()}
          heading=${t('studio.new_component_title')}
          size="md"
          @close-dialog=${() => {
            if (!this.creatingComponent.get()) this.showNewComponentModal.set(false);
          }}
        >
          <form @submit=${(e: Event) => void this.createSiteComponent(e)}>
            <p class="muted" style="margin:0;font-size:0.88rem;line-height:1.5;">${t('studio.new_component_desc')}</p>
            <div class="field-group">
              <label for="studio-new-comp-name">${t('studio.new_component_name_label')}</label>
              <input
                id="studio-new-comp-name"
                type="text"
                required
                autofocus
                placeholder=${t('studio.new_component_name_placeholder')}
                .value=${this.newCompName.get()}
                @input=${(e: Event) => this.newCompName.set((e.target as HTMLInputElement).value)}
              />
            </div>
            <div class="field-group">
              <label for="studio-new-comp-label">${t('studio.new_component_label_label')}</label>
              <input
                id="studio-new-comp-label"
                type="text"
                placeholder=${t('studio.new_component_label_placeholder')}
                .value=${this.newCompLabel.get()}
                @input=${(e: Event) => this.newCompLabel.set((e.target as HTMLInputElement).value)}
              />
            </div>
            <div class="field-group">
              <label for="studio-new-comp-desc">${t('studio.new_component_desc_label')}</label>
              <input
                id="studio-new-comp-desc"
                type="text"
                placeholder=${t('studio.new_component_desc_placeholder')}
                .value=${this.newCompDesc.get()}
                @input=${(e: Event) => this.newCompDesc.set((e.target as HTMLInputElement).value)}
              />
            </div>
            <div class="cms-dialog-options">
              <label class="cms-dialog-checkbox">
                <input
                  type="checkbox"
                  .checked=${this.newCompIncludeCSS.get()}
                  @change=${(e: Event) => this.newCompIncludeCSS.set((e.target as HTMLInputElement).checked)}
                />
                <span>${t('studio.new_component_include_css')}</span>
              </label>
              <label class="cms-dialog-checkbox">
                <input
                  type="checkbox"
                  .checked=${this.newCompIncludeTS.get()}
                  @change=${(e: Event) => this.newCompIncludeTS.set((e.target as HTMLInputElement).checked)}
                />
                <span>${t('studio.new_component_include_ts')}</span>
              </label>
            </div>
            <div class="cms-dialog-actions">
              <button
                type="button"
                class="btn btn-secondary"
                ?disabled=${this.creatingComponent.get()}
                @click=${() => this.showNewComponentModal.set(false)}
              >
                ${t('common.cancel')}
              </button>
              <button type="submit" class="btn btn-primary" ?disabled=${this.creatingComponent.get()}>
                ${this.creatingComponent.get() ? t('common.saving') : t('studio.new_component_create_btn')}
              </button>
            </div>
          </form>
        </cms-dialog>
      </div>
    `;
  }
}
