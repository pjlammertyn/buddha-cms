import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { schemasSignal, componentsSignal, refreshSchemas, refreshDiff, type Schema } from '../stores/cms-store';
import { t, localized } from '../stores/admin-i18n';
import './cms-file-history';
import './cms-dialog';
import type {
  AdminComponentBundle,
  AdminFileItem,
  DraggableSnippet,
  ValidationState,
} from './studio/studio-types';
import {
  buildDraggableBlocks,
  buildDraggableComponents,
  buildDraggableSnippets,
  toPascalCase,
} from './studio/studio-snippets';
import { renderComponentsTab } from './studio/studio-components-view';
import { renderTemplatesTab } from './studio/studio-templates-view';
import { renderCSSTab, renderSchemasTab } from './studio/studio-schemas-css-view';

@customElement('cms-studio-editor')
export class CmsStudioEditor extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  section: 'templates' | 'components' | 'schemas' | 'css' | '' = '';

  private activeTab = signal<'templates' | 'components' | 'schemas' | 'css'>('templates');
  private loading = signal(false);
  saving = signal(false);
  feedback = signal<{ ok: boolean; text: string; line?: number } | null>(null);

  // Templates state
  templates = signal<AdminFileItem[]>([]);
  selectedTemplatePath = signal('');
  templateHtmlPart = signal('');
  templateCssPart = signal('');
  templateSubTab = signal<'html' | 'css'>('html');
  paletteSchemaName = signal('');
  templateValidation = signal<ValidationState | null>(null);
  validating = signal(false);
  dragOver = signal(false);
  private validateTimer: number | null = null;

  // Schemas state
  schemaFiles = signal<AdminFileItem[]>([]);
  selectedSchemaName = signal('');
  schemaContent = signal('');
  schemaSubTab = signal<'schema' | 'detail' | 'detail-css' | 'overview' | 'overview-css'>('schema');
  newSchemaName = signal('');

  // CSS state
  cssFiles = signal<AdminFileItem[]>([]);
  selectedCSSPath = signal('site/styles/themes/light.css');
  cssContent = signal('');

  // Components & Widgets state
  siteComponents = signal<AdminComponentBundle[]>([]);
  siteWidgets = signal<AdminComponentBundle[]>([]);
  builtinComponents = signal<AdminComponentBundle[]>([]);
  selectedComponentScope = signal<'site' | 'widget' | 'builtin'>('site');
  selectedComponentName = signal('');
  selectedComponentFilePath = signal('');
  componentFileContent = signal('');
  deleteConfirmComponent = signal<AdminComponentBundle | null>(null);
  deletingComponent = signal(false);
  private showNewComponentModal = signal(false);
  private newCompName = signal('');
  private newCompLabel = signal('');
  private newCompDesc = signal('');
  private newCompIncludeCSS = signal(true);
  private newCompIncludeTS = signal(false);
  private creatingComponent = signal(false);

  // Section Blocks create/delete state
  showNewBlockModal = signal(false);
  newBlockName = signal('');
  private creatingBlock = signal(false);
  deleteConfirmBlock = signal<string | null>(null);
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

  getNonSchemaTemplates(): AdminFileItem[] {
    const owned = this.getSchemaOwnedTemplates();
    return this.templates.get().filter((item) => !owned.has(item.name));
  }

  selectSchema(item: AdminFileItem) {
    this.selectedSchemaName.set(item.name);
    this.schemaContent.set(item.content);
    this.schemaSubTab.set('schema');
    this.paletteSchemaName.set(item.name);
    this.feedback.set(null);
  }

  selectTemplate(item: AdminFileItem, paletteSchema?: string) {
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

  scheduleValidateTemplate() {
    if (this.validateTimer) {
      window.clearTimeout(this.validateTimer);
    }
    this.validateTimer = window.setTimeout(() => {
      void this.validateCurrentTemplate();
    }, 450);
  }

  async validateCurrentTemplate(): Promise<ValidationState | null> {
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

  async saveTemplate() {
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

  async saveSchema() {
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

  createNewSchema() {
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

  async saveCSS() {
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

  insertIntoTemplate(snippet: string) {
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

  getDraggableSnippets(): DraggableSnippet[] {
    const schemas = schemasSignal.get();
    const activeSchema: Schema | undefined =
      schemas.find((s) => s.name === this.paletteSchemaName.get()) || schemas[0];
    return buildDraggableSnippets(activeSchema, this.selectedTemplatePath.get().startsWith('components/'));
  }

  getDraggableComponents(): DraggableSnippet[] {
    const comps = componentsSignal.get();
    const fromSchemas = new Map(comps.map((c) => [c.name.replace(/_/g, '-'), localized(c.label, c.labels) || c.name]));
    return buildDraggableComponents(fromSchemas, this.siteComponents.get(), this.siteWidgets.get());
  }

  getDraggableBlocks(): DraggableSnippet[] {
    return buildDraggableBlocks(this.templates.get());
  }

  selectComponent(bundle: AdminComponentBundle) {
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

  getSelectedComponentBundle(): AdminComponentBundle | undefined {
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

  async saveComponentFile() {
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

  async createCSSOverrideForBuiltin(compName: string) {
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

  openCSSOverrideForBuiltin(compName: string) {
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

  async confirmDeleteComponent() {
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

  openNewComponentModal(asWidget = false) {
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

  async addFileToSiteComponent(bundle: AdminComponentBundle, ext: 'css' | 'ts') {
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
            ? renderTemplatesTab(this)
            : tab === 'components'
              ? renderComponentsTab(this)
              : tab === 'schemas'
                ? renderSchemasTab(this)
                : renderCSSTab(this)}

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
