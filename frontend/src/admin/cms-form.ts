import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import '../components/cms-markdown-renderer/cms-markdown-renderer';
import './cms-dialog';
import './cms-media-library';
import './cms-link-picker';
import './cms-presence-bar';
import { t, localized } from '../stores/admin-i18n';
import {
  announcePresence,
  ensurePresenceConnected,
  leavePresence,
  requestLockTakeover,
  subscribeLockTaken,
  subscribeResourceUpdates,
} from '../stores/presence-store';
import {
  cloneValue,
  deepEqual,
  mergeEntityThreeWay,
  type EntitySnapshot,
  type FieldConflict,
} from './form/entity-merge';
import {
  schemasSignal,
  componentsSignal,
  entitiesByTypeSignal,
  languagesSignal,
  defaultLanguageSignal,
  linkablePagesSignal,
  refreshAuth,
  refreshSchemas,
  refreshDiff,
  type ContentBlock,
  type Schema,
  type SchemaField,
  type ComponentSchema,
} from '../stores/cms-store';
import {
  COMMON_LANGUAGES,
  VALID_LANG_CODE_RE,
  buildEntitySubmitRequest,
  deriveBaseSlug,
  deriveTargetSlug,
  extractResponseSHA,
  getFieldCategory,
  type ConflictState,
  type FileValue,
  type ImageValue,
} from './form/entity-utils';
import {
  computeMarkdownFormat,
  parseComponentYamlProps,
  parseMarkdownSegments,
  summarizeComponent,
  summarizeMarkdownText,
  type MarkdownFormatKind,
} from './form/markdown-segments';
import { renderComponentInsertModal } from './form/component-modal-view';
import { renderFormField } from './form/field-renderer';

@customElement('cms-form')
export class CmsForm extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  type = '';

  @property({ type: String })
  slug = '';

  @property({ type: String })
  lang = '';

  private selectedType = signal('');
  private selectedSlug = signal('');
  private selectedLang = signal('nl');
  private existingLangs = signal<string[]>([]);
  private addedLangs = signal<string[]>([]);
  private showCustomLangInput = signal(false);
  private customLangInput = signal('');
  private lastLoadedURL = '';
  private lastLoadedLang = '';
  private loadedSHA = signal<string>('');
  private loadedTargetSlug = signal<string>('');
  private isNewEntity = signal<boolean>(true);
  private conflictState = signal<ConflictState | null>(null);
  private loadedSnapshot = signal<EntitySnapshot | null>(null);
  private mergeConflicts = signal<FieldConflict[]>([]);
  private remoteDeleted = signal<boolean>(false);
  private lockDismissed = signal<boolean>(false);
  private takenOverBy = signal<string>('');
  private presenceUnsubs: Array<() => void> = [];
  private lastAnnouncedKey = '';
  private boundPresenceFocus = (e: Event) => this.handlePresenceFocus(e);
  private boundPresenceEdit = () => this.syncPresenceState('editing');
  private slugInput = signal('');
  formValues = signal<Record<string, unknown>>({});
  bodyValue = signal('');
  private saving = signal(false);
  private uploading = signal(false);
  private feedback = signal<{ ok: boolean; text: string } | null>(null);
  private previewOpen = signal(false);
  private previewLoading = signal(false);
  private previewError = signal('');
  private previewHtml = signal('');
  private previewUrl = signal('');
  private previewFrameUrl = signal('');
  private previewRoute = signal('');
  private previewViewport = signal<'desktop' | 'tablet' | 'mobile'>('desktop');
  activeImageModal = signal<{
    fieldName: string;
    mode?: 'image' | 'file' | 'markdown' | 'component';
    filterKind?: '' | 'image' | 'file';
    parentKey?: string;
    isComponentField?: boolean;
    blockIdx?: number;
    scope?: string;
  } | null>(null);
  activeLinkModal = signal<
    | { mode: 'markdown'; fieldName: string; blockIdx?: number; scope?: string }
    | { mode: 'component'; fieldName: string; parentKey?: string }
    | { mode: 'callback'; onSelect: (route: string, label: string) => void }
    | null
  >(null);
  private readonly tabStorageKey = 'cms_form_active_tab';
  private activeTab = signal<'all' | 'metadata' | 'content' | 'seo'>('content');

  private setActiveTab(tab: 'all' | 'metadata' | 'content' | 'seo') {
    this.activeTab.set(tab);
    try {
      window.localStorage.setItem(this.tabStorageKey, tab);
    } catch {
      // ignore storage errors
    }
  }
  private rawMarkdownScopes = signal<Set<string>>(new Set());
  editingTextSeg = signal<{ scope: string; rawIdx: number } | null>(null);
  extraDraftTextScope = signal<string | null>(null);
  blockCollapseOverrides = signal<Map<string, boolean>>(new Map());
  private mdHistory = signal<Map<string, { past: string[]; future: string[]; lastTypedAt: number }>>(new Map());

  recordMarkdownHistory(scope: string, prev: string, next: string, coalesce = false) {
    if (prev === next) return;
    const prevMap = this.mdHistory.get();
    const cur = prevMap.get(scope) ?? { past: [], future: [], lastTypedAt: 0 };
    const now = Date.now();
    const shouldPush = !coalesce || cur.past.length === 0 || now - cur.lastTypedAt > 600;
    const past = shouldPush ? [...cur.past, prev].slice(-100) : cur.past;
    const nextMap = new Map(prevMap);
    nextMap.set(scope, {
      past,
      future: [],
      lastTypedAt: coalesce ? now : 0,
    });
    this.mdHistory.set(nextMap);
  }

  canUndoMarkdown(scope: string): boolean {
    return (this.mdHistory.get().get(scope)?.past.length ?? 0) > 0;
  }

  canRedoMarkdown(scope: string): boolean {
    return (this.mdHistory.get().get(scope)?.future.length ?? 0) > 0;
  }

  undoMarkdown(scope: string, current: string, onChange: (next: string) => void) {
    const prevMap = this.mdHistory.get();
    const cur = prevMap.get(scope);
    if (!cur || cur.past.length === 0) return;
    const nextPast = [...cur.past];
    const prev = nextPast.pop()!;
    const nextFuture = [...cur.future, current];
    const nextMap = new Map(prevMap);
    nextMap.set(scope, { past: nextPast, future: nextFuture, lastTypedAt: 0 });
    this.mdHistory.set(nextMap);
    if (this.extraDraftTextScope.get() === scope) {
      this.extraDraftTextScope.set(null);
    }
    onChange(prev);
  }

  redoMarkdown(scope: string, current: string, onChange: (next: string) => void) {
    const prevMap = this.mdHistory.get();
    const cur = prevMap.get(scope);
    if (!cur || cur.future.length === 0) return;
    const nextFuture = [...cur.future];
    const nextVal = nextFuture.pop()!;
    const nextPast = [...cur.past, current].slice(-100);
    const nextMap = new Map(prevMap);
    nextMap.set(scope, { past: nextPast, future: nextFuture, lastTypedAt: 0 });
    this.mdHistory.set(nextMap);
    if (this.extraDraftTextScope.get() === scope) {
      this.extraDraftTextScope.set(null);
    }
    onChange(nextVal);
  }

  onMarkdownUndoRedoKeydown(
    e: KeyboardEvent,
    scope: string,
    current: string,
    onChange: (next: string) => void
  ) {
    if (!(e.ctrlKey || e.metaKey) || e.altKey) return;
    const k = e.key.toLowerCase();
    if (k === 'z' && !e.shiftKey) {
      e.preventDefault();
      this.undoMarkdown(scope, current, onChange);
    } else if ((k === 'y' && !e.shiftKey) || (k === 'z' && e.shiftKey)) {
      e.preventDefault();
      this.redoMarkdown(scope, current, onChange);
    }
  }
  openBlockMenu = signal<string | null>(null);
  draggingBlock = signal<{ scope: string; index: number } | null>(null);
  dragOverBlock = signal<{ scope: string; index: number; position: 'before' | 'after' } | null>(null);
  activeComponentInsert = signal<{
    fieldName: string;
    schema: ComponentSchema;
    values: Record<string, any>;
    editRange?: { start: number; end: number };
    blockIdx?: number;
  } | null>(null);
  availableForms = signal<Array<{ id: string; title: string }>>([]);
  loadingAvailableForms = signal<boolean>(false);
  loadedAvailableForms = false;

  private readonly onDocumentClick = (e: MouseEvent) => {
    if (!this.openBlockMenu.get()) return;
    const target = e.target as HTMLElement | null;
    if (!target?.closest('.cms-block-menu-wrap')) {
      this.openBlockMenu.set(null);
    }
  };

  private readonly onDocumentKeydown = (e: KeyboardEvent) => {
    if (e.key === 'Escape' && this.openBlockMenu.get()) {
      this.openBlockMenu.set(null);
    }
  };

  private getFieldCategory(field: SchemaField): 'metadata' | 'content' | 'seo' {
    return getFieldCategory(field);
  }

  private getAvailableTabs(schema?: Schema): Array<{ id: 'all' | 'metadata' | 'content' | 'seo'; label: string }> {
    const fields = schema?.fields ?? [];
    const hasMeta = true; // URL slug + metadata fields
    const hasContent = fields.some((f) => this.getFieldCategory(f) === 'content');
    const hasSeo = fields.some((f) => this.getFieldCategory(f) === 'seo');
    const tabs: Array<{ id: 'all' | 'metadata' | 'content' | 'seo'; label: string }> = [
      { id: 'all', label: t('form.tab_all') },
    ];
    if (hasMeta) tabs.push({ id: 'metadata', label: t('form.tab_metadata') });
    if (hasContent) tabs.push({ id: 'content', label: t('form.tab_content') });
    if (hasSeo) tabs.push({ id: 'seo', label: t('form.tab_seo') });
    return tabs;
  }

  private onTabKeydown(
    e: KeyboardEvent,
    tabs: Array<{ id: 'all' | 'metadata' | 'content' | 'seo'; label: string }>,
    currentId: 'all' | 'metadata' | 'content' | 'seo'
  ) {
    const idx = tabs.findIndex((tb) => tb.id === currentId);
    if (idx < 0) return;
    let nextIdx = -1;
    if (e.key === 'ArrowRight') nextIdx = (idx + 1) % tabs.length;
    else if (e.key === 'ArrowLeft') nextIdx = (idx - 1 + tabs.length) % tabs.length;
    else if (e.key === 'Home') nextIdx = 0;
    else if (e.key === 'End') nextIdx = tabs.length - 1;
    if (nextIdx >= 0) {
      e.preventDefault();
      this.setActiveTab(tabs[nextIdx].id);
      requestAnimationFrame(() => {
        const btn = this.querySelector(`.cms-form-tab[data-tab-id="${tabs[nextIdx].id}"]`) as HTMLButtonElement | null;
        btn?.focus();
      });
    }
  }

  blockKey(scope: string, idx: number): string {
    return `${scope}:${idx}`;
  }

  isBlockCollapsed(scope: string, idx: number, defaultCollapsed = false): boolean {
    const override = this.blockCollapseOverrides.get().get(this.blockKey(scope, idx));
    return override !== undefined ? override : defaultCollapsed;
  }

  toggleBlockCollapsed(scope: string, idx: number, defaultCollapsed = false) {
    const key = this.blockKey(scope, idx);
    const cur = this.isBlockCollapsed(scope, idx, defaultCollapsed);
    const next = new Map(this.blockCollapseOverrides.get());
    next.set(key, !cur);
    this.blockCollapseOverrides.set(next);
  }

  setAllBlocksCollapsed(scope: string, count: number, collapsed: boolean) {
    const next = new Map(this.blockCollapseOverrides.get());
    for (let i = 0; i < count; i++) {
      next.set(this.blockKey(scope, i), collapsed);
    }
    this.blockCollapseOverrides.set(next);
  }

  areAllBlocksCollapsed(scope: string, defaults: boolean[]): boolean {
    if (defaults.length === 0) return false;
    return defaults.every((def, i) => this.isBlockCollapsed(scope, i, def));
  }

  remapCollapsedForScope(scope: string, count: number, mapOldToNew: (oldIdx: number) => number | null) {
    const prev = this.blockCollapseOverrides.get();
    const next = new Map<string, boolean>();
    const prefix = `${scope}:`;
    for (const [key, val] of prev.entries()) {
      if (!key.startsWith(prefix)) {
        next.set(key, val);
      }
    }
    for (let i = 0; i < count; i++) {
      const oldKey = this.blockKey(scope, i);
      if (prev.has(oldKey)) {
        const mapped = mapOldToNew(i);
        if (mapped !== null && mapped >= 0) {
          next.set(this.blockKey(scope, mapped), prev.get(oldKey)!);
        }
      }
    }
    this.blockCollapseOverrides.set(next);
  }

  reorderCollapsed(scope: string, count: number, fromIdx: number, toIdx: number) {
    this.remapCollapsedForScope(scope, count, (i) => {
      if (i === fromIdx) return toIdx;
      if (fromIdx < toIdx && i > fromIdx && i <= toIdx) return i - 1;
      if (fromIdx > toIdx && i >= toIdx && i < fromIdx) return i + 1;
      return i;
    });
  }

  private summarizeMarkdownText(raw: string): string {
    return summarizeMarkdownText(raw);
  }

  getMarkdownBody(fieldName: string, blockIdx?: number): string {
    if (typeof blockIdx === 'number') {
      const blocks = this.formValues.get()[fieldName] as ContentBlock[] | undefined;
      return blocks?.[blockIdx]?.body ?? '';
    }
    return this.bodyValue.get();
  }

  private setMarkdownBody(fieldName: string, next: string, blockIdx?: number) {
    if (typeof blockIdx === 'number') {
      const prev = Array.isArray(this.formValues.get()[fieldName])
        ? [...(this.formValues.get()[fieldName] as ContentBlock[])]
        : [];
      if (prev[blockIdx]) {
        prev[blockIdx] = { ...prev[blockIdx], body: next };
        this.setFieldValue(fieldName, prev);
      }
      return;
    }
    this.bodyValue.set(next);
  }

  isRawMarkdownScope(scope: string): boolean {
    return this.rawMarkdownScopes.get().has(scope);
  }

  toggleRawMarkdownScope(scope: string) {
    const next = new Set(this.rawMarkdownScopes.get());
    if (next.has(scope)) next.delete(scope);
    else next.add(scope);
    this.rawMarkdownScopes.set(next);
    if (this.editingTextSeg.get()?.scope === scope) {
      this.editingTextSeg.set(null);
    }
  }

  private parseComponentYamlProps(raw: string): Record<string, any> {
    return parseComponentYamlProps(raw);
  }

  private parseMarkdownSegments(text: string) {
    return parseMarkdownSegments(text);
  }

  private summarizeComponent(name: string, props: Record<string, any>): string {
    return summarizeComponent(name, props);
  }

  applyMarkdownFormat(
    fieldName: string,
    kind: MarkdownFormatKind,
    scope = `md:${fieldName}`,
    blockIdx?: number
  ) {
    // Find the currently active textarea in this scope (either raw textarea or active visual text segment)
    let ta = this.querySelector(`textarea[data-md-scope="${scope}"]:focus`) as HTMLTextAreaElement | null;
    if (!ta) ta = this.querySelector(`textarea[data-md-scope="${scope}"]`) as HTMLTextAreaElement | null;
    if (!ta) ta = this.querySelector(`textarea#f-${fieldName}`) as HTMLTextAreaElement | null;

    if (!ta) {
      // No text segment open for editing yet — open the first text segment and retry on next frame
      const segs = this.parseMarkdownSegments(this.getMarkdownBody(fieldName, blockIdx));
      const firstTextIdx = segs.findIndex((s) => s.kind === 'text');
      if (firstTextIdx >= 0) {
        this.editingTextSeg.set({ scope, rawIdx: firstTextIdx });
        requestAnimationFrame(() => {
          const opened = this.querySelector(
            `textarea[data-md-scope="${scope}"][data-seg-idx="${firstTextIdx}"]`
          ) as HTMLTextAreaElement | null;
          if (opened) {
            opened.focus();
            this.applyMarkdownFormat(fieldName, kind, scope, blockIdx);
          }
        });
      }
      return;
    }

    const val = ta.value;
    const start = ta.selectionStart ?? val.length;
    const end = ta.selectionEnd ?? start;
    const { nextValue, cursorPos } = computeMarkdownFormat(val, start, end, kind);

    ta.value = nextValue;
    ta.dispatchEvent(new Event('input', { bubbles: true }));
    ta.focus();
    ta.setSelectionRange(cursorPos, cursorPos);
  }

  formBuilderURL(formId?: string): string {
    const clean = (formId || '').trim();
    return clean ? `/admin/forms/?id=${encodeURIComponent(clean)}` : '/admin/forms/';
  }

  async ensureAvailableFormsLoaded(force = false) {
    if (!force && (this.loadedAvailableForms || this.loadingAvailableForms.get())) {
      return;
    }
    this.loadingAvailableForms.set(true);
    try {
      const res = await fetch('/api/admin/forms');
      if (!res.ok) return;
      const data = await res.json();
      const list = Array.isArray(data.forms)
        ? (data.forms as Array<{ id?: string; title?: string }>)
            .filter((f) => typeof f.id === 'string' && f.id.trim() !== '')
            .map((f) => ({ id: f.id!.trim(), title: (f.title || f.id!).trim() }))
        : [];
      this.availableForms.set(list);
      this.loadedAvailableForms = true;
    } catch {
      // Keep any previously loaded list
    } finally {
      this.loadingAvailableForms.set(false);
    }
  }

  openComponentBlockForEdit(fieldName: string, name: string, rawProps: string, start: number, end: number, blockIdx?: number) {
    const comp = (componentsSignal.get() || []).find((c) => c.name === name);
    if (!comp) return;
    if (name === 'form') {
      void this.ensureAvailableFormsLoaded(true);
    }
    this.activeComponentInsert.set({
      fieldName,
      schema: comp,
      values: this.parseComponentYamlProps(rawProps),
      editRange: { start, end },
      blockIdx,
    });
  }

  openComponentAtCursor(ta: HTMLTextAreaElement, fieldName: string, blockIdx?: number) {
    const text = ta.value || '';
    const pos = ta.selectionStart ?? 0;
    const re = /:::component:([a-zA-Z0-9_-]+)(?:[ \t]+([^\r\n]*?):::|\r?\n([\s\S]*?)\r?\n[ \t]*:::[ \t]*$)/gm;
    let m: RegExpExecArray | null;
    while ((m = re.exec(text)) !== null) {
      const start = m.index;
      const end = start + m[0].length;
      if (pos >= start && pos <= end) {
        const compName = m[1];
        const comp = (componentsSignal.get() || []).find((c) => c.name === compName);
        if (!comp) return;
        const rawProps = (m[2] ?? m[3] ?? '').trim();
        if (compName === 'form') {
          void this.ensureAvailableFormsLoaded(true);
        }
        this.activeComponentInsert.set({
          fieldName,
          schema: comp,
          values: this.parseComponentYamlProps(rawProps),
          editRange: { start, end },
          blockIdx,
        });
        return;
      }
    }
  }

  updateComponentValue(key: string, val: any, parentKey?: string) {
    const active = this.activeComponentInsert.get();
    if (!active) return;
    const currentValues = { ...active.values };
    if (parentKey) {
      const parentObj = { ...(currentValues[parentKey] || {}) };
      parentObj[key] = val;
      currentValues[parentKey] = parentObj;
    } else {
      currentValues[key] = val;
    }
    this.activeComponentInsert.set({
      ...active,
      values: currentValues,
    });
  }

  insertActiveComponent() {
    const active = this.activeComponentInsert.get();
    if (!active) return;

    const yamlLines: string[] = [`:::component:${active.schema.name}`];
    for (const [k, v] of Object.entries(active.values)) {
      if (v === undefined || v === null || v === '') continue;
      if (typeof v === 'object' && !Array.isArray(v)) {
        const subEntries = Object.entries(v as Record<string, any>).filter(
          ([, sv]) => sv !== undefined && sv !== null && sv !== ''
        );
        if (subEntries.length > 0) {
          yamlLines.push(`${k}:`);
          for (const [sk, sv] of subEntries) {
            yamlLines.push(`  ${sk}: "${String(sv).replace(/"/g, '\\"')}"`);
          }
        }
      } else {
        const str = String(v).replace(/\r\n/g, '\n');
        if (str.includes('\n')) {
          yamlLines.push(`${k}: |`);
          for (const bl of str.split('\n')) {
            yamlLines.push(bl ? `  ${bl}` : '');
          }
        } else {
          yamlLines.push(`${k}: ${JSON.stringify(str)}`);
        }
      }
    }
    yamlLines.push(':::');
    const blockText = yamlLines.join('\n');

    const histScope =
      typeof active.blockIdx === 'number' ? `md:${active.fieldName}:blk:${active.blockIdx}` : `md:${active.fieldName}`;

    if (typeof active.blockIdx === 'number') {
      const blocks = Array.isArray(this.formValues.get()[active.fieldName])
        ? [...(this.formValues.get()[active.fieldName] as ContentBlock[])]
        : [];
      const blk = blocks[active.blockIdx];
      if (blk) {
        const cur = blk.body || '';
        const nextBody = active.editRange
          ? cur.slice(0, active.editRange.start) + blockText + cur.slice(active.editRange.end)
          : `${cur}\n\n${blockText}\n\n`;
        this.recordMarkdownHistory(histScope, cur, nextBody, false);
        blocks[active.blockIdx] = { ...blk, body: nextBody };
        this.setFieldValue(active.fieldName, blocks);
      }
      this.activeComponentInsert.set(null);
      return;
    }

    const ta = this.querySelector(`#f-${active.fieldName}`) as HTMLTextAreaElement | null;
    const current = this.bodyValue.get();
    if (active.editRange) {
      const next =
        current.slice(0, active.editRange.start) + blockText + current.slice(active.editRange.end);
      this.recordMarkdownHistory(histScope, current, next, false);
      this.bodyValue.set(next);
    } else if (ta && typeof ta.selectionStart === 'number') {
      const snippet = `\n\n${blockText}\n\n`;
      const start = ta.selectionStart;
      const end = ta.selectionEnd ?? start;
      const next = current.slice(0, start) + snippet + current.slice(end);
      this.recordMarkdownHistory(histScope, current, next, false);
      this.bodyValue.set(next);
    } else {
      const snippet = `\n\n${blockText}\n\n`;
      const next = current ? `${current}${snippet}` : snippet.trimStart();
      this.recordMarkdownHistory(histScope, current, next, false);
      this.bodyValue.set(next);
    }

    this.activeComponentInsert.set(null);
  }

  componentStudioURL(compName: string): string {
    const clean = (compName || '').trim().replace(/_/g, '-');
    return clean ? `/admin/components/?component=${encodeURIComponent(clean)}` : '/admin/components/';
  }

  async connectedCallback() {
    super.connectedCallback();
    document.addEventListener('click', this.onDocumentClick);
    document.addEventListener('keydown', this.onDocumentKeydown);
    this.addEventListener('focusin', this.boundPresenceFocus);
    this.addEventListener('input', this.boundPresenceEdit);
    this.addEventListener('change', this.boundPresenceEdit);
    ensurePresenceConnected();
    this.presenceUnsubs.push(
      subscribeResourceUpdates((evt) => this.handleRemoteResourceUpdate(evt)),
      subscribeLockTaken((evt) => {
        if (evt.resource === this.currentResourceKey()) {
          this.takenOverBy.set(evt.by_name || evt.by_email || 'Another editor');
          this.lockDismissed.set(false);
        }
      }),
    );
    const urlTab = new URLSearchParams(window.location.search).get('tab');
    if (urlTab === 'all' || urlTab === 'metadata' || urlTab === 'content' || urlTab === 'seo') {
      this.activeTab.set(urlTab);
    } else {
      try {
        const storedTab = window.localStorage.getItem(this.tabStorageKey);
        if (storedTab === 'all' || storedTab === 'metadata' || storedTab === 'content' || storedTab === 'seo') {
          this.activeTab.set(storedTab);
        } else {
          this.activeTab.set('content');
        }
      } catch {
        this.activeTab.set('content');
      }
    }
    await Promise.all([refreshAuth(), refreshSchemas()]);
    if (this.lang) {
      this.selectedLang.set(this.lang);
    } else {
      this.selectedLang.set(defaultLanguageSignal.get());
    }
    if (this.type) {
      this.selectedType.set(this.type);
    } else {
      const schemas = schemasSignal.get();
      if (schemas.length > 0 && !schemas.some((s) => s.name === this.selectedType.get())) {
        this.selectedType.set(schemas[0].name);
      }
    }
    if (this.slug) {
      this.selectedSlug.set(this.slug);
      await this.loadEntityForLang(this.slug, this.selectedLang.get());
    } else if (this.type) {
      this.slugInput.set('');
      this.formValues.set(this.type === 'settings' ? {} : { lang: this.selectedLang.get() });
      this.bodyValue.set('');
    }
  }

  private currentSchema(): Schema | undefined {
    return schemasSignal.get().find((s) => s.name === this.selectedType.get());
  }

  disconnectedCallback() {
    document.removeEventListener('click', this.onDocumentClick);
    document.removeEventListener('keydown', this.onDocumentKeydown);
    this.removeEventListener('focusin', this.boundPresenceFocus);
    this.removeEventListener('input', this.boundPresenceEdit);
    this.removeEventListener('change', this.boundPresenceEdit);
    for (const unsub of this.presenceUnsubs) {
      unsub();
    }
    this.presenceUnsubs = [];
    leavePresence();
    super.disconnectedCallback();
  }

  private currentResourceKey(): string {
    if (this.isNewEntity.get()) return '';
    const typeName = this.selectedType.get();
    const targetSlug = this.loadedTargetSlug.get();
    if (!typeName || !targetSlug) return '';
    return `entity:${typeName}/${targetSlug}`;
  }

  private isFormDirty(): boolean {
    const snap = this.loadedSnapshot.get();
    if (!snap) return false;
    return (
      !deepEqual(this.formValues.get(), snap.frontmatter) ||
      this.bodyValue.get() !== snap.body
    );
  }

  private syncPresenceState(modeOverride?: 'viewing' | 'editing', fieldOverride?: string) {
    const resource = this.currentResourceKey();
    if (!resource) {
      if (this.lastAnnouncedKey) {
        leavePresence();
        this.lastAnnouncedKey = '';
      }
      return;
    }
    const dirty = this.isFormDirty();
    const mode: 'viewing' | 'editing' = dirty || modeOverride === 'editing' ? 'editing' : 'viewing';
    const field = fieldOverride ?? '';
    const dedupe = `${resource}|${mode}|${dirty}|${field}`;
    if (dedupe === this.lastAnnouncedKey) return;
    this.lastAnnouncedKey = dedupe;
    void announcePresence({ resource, field, mode, dirty });
  }

  private handlePresenceFocus(e: Event) {
    const el = e.target as HTMLElement | null;
    if (!el || !this.currentResourceKey()) return;
    const id = el.getAttribute('id') || el.getAttribute('name') || '';
    const label = id.replace(/^f-/, '').trim();
    if (label && label !== 'cms-type' && label !== 'cms-entity') {
      this.syncPresenceState(this.isFormDirty() ? 'editing' : 'viewing', label);
    }
  }

  private async handleTakeover() {
    const resKey = this.currentResourceKey();
    if (!resKey) return;
    await requestLockTakeover(resKey);
    this.lockDismissed.set(true);
    this.takenOverBy.set('');
  }

  private handleRemoteResourceUpdate(evt: { resource: string; sha?: string; author?: string; deleted?: boolean }) {
    const resKey = this.currentResourceKey();
    if (!resKey || evt.resource !== resKey) return;
    if (evt.deleted) {
      this.remoteDeleted.set(true);
      this.conflictState.set({
        message: t('form.remote_deleted', undefined, 'This item was deleted by another editor.'),
        lastAuthor: evt.author,
      });
      return;
    }
    if (evt.sha && evt.sha === this.loadedSHA.get()) {
      return;
    }
    if (!this.isFormDirty()) {
      const baseSlug = (this.slugInput.get() || this.selectedSlug.get()).trim();
      const lang = String(this.formValues.get()['lang'] || this.selectedLang.get() || defaultLanguageSignal.get());
      if (baseSlug) {
        void this.loadEntityForLang(baseSlug, lang).then(() => {
          this.feedback.set({
            ok: true,
            text: t(
              'form.remote_updated_reloaded',
              { author: evt.author || 'another editor' },
              `Updated by ${evt.author || 'another editor'} — reloaded latest version.`,
            ),
          });
        });
      }
      return;
    }
    this.conflictState.set({
      message: t('form.conflict_body', undefined, 'This item was modified by another editor since you opened it.'),
      currentSha: evt.sha || this.conflictState.get()?.currentSha,
      lastAuthor: evt.author || this.conflictState.get()?.lastAuthor,
    });
  }

  private async onTypeChange(typeName: string) {
    this.selectedType.set(typeName);
    this.selectedSlug.set('');
    this.existingLangs.set([]);
    this.addedLangs.set([]);
    this.showCustomLangInput.set(false);
    this.customLangInput.set('');
    this.lastLoadedURL = '';
    this.lastLoadedLang = '';
    this.loadedSHA.set('');
    this.loadedTargetSlug.set('');
    this.isNewEntity.set(true);
    this.conflictState.set(null);
    this.loadedSnapshot.set(null);
    this.mergeConflicts.set([]);
    this.remoteDeleted.set(false);
    this.lockDismissed.set(false);
    this.takenOverBy.set('');
    this.lastAnnouncedKey = '';
    leavePresence();
    this.slugInput.set('');
    this.formValues.set(typeName === 'settings' ? {} : { lang: this.selectedLang.get() });
    this.bodyValue.set('');
    this.blockCollapseOverrides.set(new Map());
    this.mdHistory.set(new Map());
    this.rawMarkdownScopes.set(new Set());
    this.extraDraftTextScope.set(null);
    this.editingTextSeg.set(null);
    this.feedback.set(null);
  }

  private async loadEntityForLang(baseSlug: string, lang: string) {
    this.blockCollapseOverrides.set(new Map());
    this.mdHistory.set(new Map());
    this.extraDraftTextScope.set(null);
    this.editingTextSeg.set(null);
    if (!baseSlug) {
      this.existingLangs.set([]);
      this.lastLoadedURL = '';
      this.lastLoadedLang = '';
      this.loadedSHA.set('');
      this.loadedTargetSlug.set('');
      this.isNewEntity.set(true);
      this.conflictState.set(null);
      this.loadedSnapshot.set(null);
      this.mergeConflicts.set([]);
      this.remoteDeleted.set(false);
      this.lastAnnouncedKey = '';
      leavePresence();
      this.slugInput.set('');
      this.formValues.set(this.selectedType.get() === 'settings' ? {} : { lang });
      this.bodyValue.set('');
      return;
    }

    const prevURL = String(this.formValues.get()['url'] ?? '').trim() || this.lastLoadedURL;
    const prevLang = String(this.formValues.get()['lang'] ?? '').trim() || this.lastLoadedLang;
    const typeName = this.selectedType.get();
    const targetSlug = typeName === 'settings' ? baseSlug : `${baseSlug}-${lang}`;
    const res = await fetch(`/api/cms/entities/${typeName}/${targetSlug}`);
    if (res.status === 404 && typeName !== 'settings') {
      void res.body?.cancel();
      // Fallback to unsuffixed slug only if its lang matches or is unset; otherwise start a fresh translation
      const fallbackRes = await fetch(`/api/cms/entities/${typeName}/${baseSlug}`);
      if (fallbackRes.ok) {
        const fbData = await fallbackRes.json();
        const fbFm = (fbData.frontmatter ?? {}) as Record<string, unknown>;
        const fbLang = String(fbFm.lang ?? '').trim().toLowerCase();
        if (!fbLang || fbLang === lang.toLowerCase()) {
          this.slugInput.set(baseSlug);
          if (!fbFm.lang) {
            fbFm.lang = lang;
          }
          const fbTranslations = Array.isArray(fbData.translations)
            ? (fbData.translations as string[]).filter((x) => typeof x === 'string' && x.trim() !== '')
            : [];
          if (!fbTranslations.includes(lang)) {
            fbTranslations.push(lang);
          }
          this.existingLangs.set(fbTranslations);
          this.lastLoadedURL = String(fbFm.url ?? '').trim();
          this.lastLoadedLang = String(fbFm.lang ?? lang).trim();
          this.loadedSHA.set(this.extractResponseSHA(fbData, fallbackRes));
          this.loadedTargetSlug.set(baseSlug);
          this.isNewEntity.set(false);
          this.conflictState.set(null);
          this.mergeConflicts.set([]);
          this.remoteDeleted.set(false);
          this.lockDismissed.set(false);
          this.takenOverBy.set('');
          this.formValues.set(fbFm);
          this.bodyValue.set(fbData.body ?? '');
          this.loadedSnapshot.set({ frontmatter: cloneValue(fbFm), body: fbData.body ?? '' });
          this.lastAnnouncedKey = '';
          this.syncPresenceState('viewing');
          return;
        }
      } else {
        void fallbackRes.body?.cancel();
      }
      const suggestedValues: Record<string, unknown> = { lang };
      const hasUrlField = (this.currentSchema()?.fields ?? []).some((f) => f.name === 'url');
      if (hasUrlField && prevURL) {
        let barePath = prevURL.startsWith('/') ? prevURL : `/${prevURL}`;
        if (prevLang) {
          const escapedPrev = prevLang.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
          const prefixRe = new RegExp(`^/${escapedPrev}(?=/|$)`, 'i');
          barePath = barePath.replace(prefixRe, '') || '/';
        }
        const defaultLang = defaultLanguageSignal.get();
        let suggestedURL = barePath;
        if (lang !== defaultLang) {
          suggestedURL = barePath === '/' ? `/${lang}/` : `/${lang}${barePath}`;
        }
        suggestedValues['url'] = suggestedURL;
      }
      this.slugInput.set(baseSlug);
      this.loadedSHA.set('');
      this.loadedTargetSlug.set('');
      this.isNewEntity.set(true);
      this.conflictState.set(null);
      this.formValues.set(suggestedValues);
      this.bodyValue.set('');
      if (this.activeTab.get() === 'content') {
        this.setActiveTab('all');
      }
      this.feedback.set({
        ok: true,
        text: t('form.creating_translation', { lang: lang.toUpperCase(), slug: baseSlug }),
      });
      return;
    }
    if (!res.ok) {
      void res.body?.cancel();
      this.feedback.set({ ok: false, text: 'Failed to load entity.' });
      return;
    }
    const data = await res.json();
    this.slugInput.set(baseSlug);
    const fm = (data.frontmatter ?? {}) as Record<string, unknown>;
    if (typeName !== 'settings' && !fm.lang) {
      fm.lang = lang;
    }
    if (typeName !== 'settings') {
      const trs = Array.isArray(data.translations)
        ? (data.translations as string[]).filter((x) => typeof x === 'string' && x.trim() !== '')
        : [];
      if (!trs.includes(lang)) {
        trs.push(lang);
      }
      this.existingLangs.set(trs);
    } else {
      this.existingLangs.set([]);
    }
    this.lastLoadedURL = String(fm.url ?? '').trim();
    this.lastLoadedLang = String(fm.lang ?? lang).trim();
    this.loadedSHA.set(this.extractResponseSHA(data, res));
    this.loadedTargetSlug.set(targetSlug);
    this.isNewEntity.set(false);
    this.conflictState.set(null);
    this.mergeConflicts.set([]);
    this.remoteDeleted.set(false);
    this.lockDismissed.set(false);
    this.takenOverBy.set('');
    this.formValues.set(fm);
    this.bodyValue.set(data.body ?? '');
    this.loadedSnapshot.set({ frontmatter: cloneValue(fm), body: data.body ?? '' });
    this.lastAnnouncedKey = '';
    this.syncPresenceState('viewing');
  }

  private async onEntitySelect(slug: string) {
    this.selectedSlug.set(slug);
    this.existingLangs.set([]);
    this.addedLangs.set([]);
    this.showCustomLangInput.set(false);
    this.customLangInput.set('');
    this.lastLoadedURL = '';
    this.lastLoadedLang = '';
    this.loadedSHA.set('');
    this.loadedTargetSlug.set('');
    this.isNewEntity.set(true);
    this.conflictState.set(null);
    this.feedback.set(null);
    await this.loadEntityForLang(slug, this.selectedLang.get());
  }

  async onLangSwitch(lang: string) {
    const clean = lang.trim().toLowerCase();
    if (!clean) return;
    this.selectedLang.set(clean);
    this.feedback.set(null);
    const baseSlug = this.selectedSlug.get() || this.slugInput.get();
    if (baseSlug && this.selectedType.get() !== 'settings') {
      await this.loadEntityForLang(baseSlug, clean);
    } else if (this.selectedType.get() !== 'settings') {
      this.setFieldValue('lang', clean);
    }
  }

  private visibleLanguages(): string[] {
    const ordered: string[] = [];
    const seen = new Set<string>();
    const add = (raw?: string) => {
      const code = (raw || '').trim().toLowerCase();
      if (!code || seen.has(code)) return;
      seen.add(code);
      ordered.push(code);
    };
    for (const l of languagesSignal.get()) add(l);
    for (const l of this.existingLangs.get()) add(l);
    for (const l of this.addedLangs.get()) add(l);
    if (this.selectedType.get() !== 'settings') {
      add(this.selectedLang.get());
    }
    return ordered;
  }

  private addableLanguages(): Array<{ code: string; label: string }> {
    const visible = new Set(this.visibleLanguages());
    const options: Array<{ code: string; label: string }> = [];
    const seen = new Set<string>();
    const pushOpt = (code: string, label: string) => {
      const clean = (code || '').trim().toLowerCase();
      if (!clean || visible.has(clean) || seen.has(clean)) return;
      seen.add(clean);
      options.push({ code: clean, label: label || clean.toUpperCase() });
    };
    const langField = (this.currentSchema()?.fields ?? []).find((f) => f.name === 'lang');
    for (const opt of langField?.options ?? []) {
      pushOpt(opt.value, this.optionLabel(opt));
    }
    for (const item of COMMON_LANGUAGES) {
      pushOpt(item.code, item.label);
    }
    return options;
  }

  private addAndSwitchLanguage(rawCode: string) {
    const code = (rawCode || '').trim().toLowerCase();
    if (!VALID_LANG_CODE_RE.test(code)) {
      this.feedback.set({ ok: false, text: t('form.add_language_invalid') });
      return;
    }
    if (!this.visibleLanguages().includes(code)) {
      this.addedLangs.set([...this.addedLangs.get(), code]);
    }
    this.showCustomLangInput.set(false);
    this.customLangInput.set('');
    void this.onLangSwitch(code);
  }

  setFieldValue(name: string, value: unknown) {
    this.formValues.set({ ...this.formValues.get(), [name]: value });
  }

  toggleMultiValue(name: string, value: string, checked: boolean) {
    const prev = (this.formValues.get()[name] as string[] | undefined) ?? [];
    const next = checked ? Array.from(new Set([...prev, value])) : prev.filter((v) => v !== value);
    this.setFieldValue(name, next);
  }

  private async onImageUpload(field: SchemaField, e: Event) {
    const input = e.target as HTMLInputElement;
    const file = input.files?.[0];
    if (!file) return;

    this.uploading.set(true);
    this.feedback.set(null);
    try {
      const fd = new FormData();
      fd.append('file', file);
      fd.append('slug', this.slugInput.get() || file.name.replace(/\.[^.]+$/, ''));
      fd.append('alt', String(this.formValues.get()['title'] ?? file.name));

      const res = await fetch('/api/media/upload', { method: 'POST', body: fd });
      const data = await res.json();
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || 'Image upload failed.' });
        return;
      }
      this.setFieldValue(field.name, data as ImageValue);
      await refreshDiff();
      this.feedback.set({ ok: true, text: `Uploaded ${data.widths?.length ?? 0} responsive WebP variants to Draft.` });
    } catch {
      this.feedback.set({ ok: false, text: 'Network error uploading image.' });
    } finally {
      this.uploading.set(false);
    }
  }

  private extractResponseSHA(data: Record<string, unknown> | null | undefined, res: Response): string {
    return extractResponseSHA(data, res);
  }

  private async reloadLatestAfterConflict() {
    const baseSlug = (this.slugInput.get() || this.selectedSlug.get()).trim();
    const lang = String(this.formValues.get()['lang'] || this.selectedLang.get() || defaultLanguageSignal.get());
    this.conflictState.set(null);
    this.mergeConflicts.set([]);
    this.remoteDeleted.set(false);
    this.saving.set(true);
    try {
      await this.loadEntityForLang(baseSlug, lang);
      this.feedback.set({ ok: true, text: t('form.conflict_reloaded') });
    } finally {
      this.saving.set(false);
    }
  }

  private async smartMergeAfterConflict() {
    const typeName = this.selectedType.get();
    const targetSlug = this.loadedTargetSlug.get();
    const base = this.loadedSnapshot.get();
    if (!typeName || !targetSlug || !base) {
      await this.reloadLatestAfterConflict();
      return;
    }
    this.saving.set(true);
    try {
      const res = await fetch(`/api/cms/entities/${typeName}/${targetSlug}`);
      if (!res.ok) {
        this.feedback.set({ ok: false, text: 'Failed to fetch latest version for merge.' });
        return;
      }
      const data = await res.json();
      const remoteFm = (data.frontmatter ?? {}) as Record<string, unknown>;
      const remoteBody = typeof data.body === 'string' ? data.body : '';
      const remoteSha = this.extractResponseSHA(data, res);
      const result = mergeEntityThreeWay(
        base,
        { frontmatter: cloneValue(this.formValues.get()), body: this.bodyValue.get() },
        { frontmatter: remoteFm, body: remoteBody },
      );

      this.formValues.set(result.frontmatter);
      this.bodyValue.set(result.body);
      if (remoteSha) {
        this.loadedSHA.set(remoteSha);
      }
      this.loadedSnapshot.set({ frontmatter: cloneValue(remoteFm), body: remoteBody });
      this.mergeConflicts.set(result.conflicts);

      if (result.conflicts.length === 0) {
        this.conflictState.set(null);
        this.feedback.set({
          ok: true,
          text: t(
            'form.conflict_merged_clean',
            { fields: result.autoMergedFields.join(', ') || '—' },
            `Merged remote changes cleanly (${result.autoMergedFields.join(', ') || '—'}). Review and save when ready.`,
          ),
        });
      } else {
        const conflictNames = result.conflicts.map((c) => c.field).join(', ');
        this.conflictState.set({
          ...this.conflictState.get(),
          message: t(
            'form.conflict_merged_partial',
            { fields: conflictNames },
            `Auto-merged non-overlapping fields. Both editors changed: ${conflictNames}. Your local edits were kept.`,
          ),
          currentSha: remoteSha || this.conflictState.get()?.currentSha,
        });
      }
    } finally {
      this.saving.set(false);
    }
  }

  private async onSubmit(e: Event) {
    e.preventDefault();
    await this.submitEntity(false);
  }

  private async submitEntity(forceOverwrite: boolean) {
    const schema = this.currentSchema();
    const values = this.formValues.get();

    // Validate required fields even if currently viewing another tab
    for (const field of schema?.fields ?? []) {
      if (!field.required) continue;
      const missing =
        field.type === 'markdown'
          ? !this.bodyValue.get().trim()
          : field.type === 'multiselect' || field.type === 'blocks'
            ? !Array.isArray(values[field.name]) || (values[field.name] as unknown[]).length === 0
            : values[field.name] === undefined || values[field.name] === null || String(values[field.name]).trim() === '';
      if (missing) {
        const cat = this.getFieldCategory(field);
        if (this.activeTab.get() !== 'all' && this.activeTab.get() !== cat) {
          this.activeTab.set(cat);
        }
        this.feedback.set({ ok: false, text: t('form.required_field_missing', { label: localized(field.label, field.labels) || field.name }) });
        requestAnimationFrame(() => {
          const el = this.querySelector(`#f-${field.name}`) as HTMLElement | null;
          el?.scrollIntoView({ behavior: 'smooth', block: 'center' });
          if (el && 'focus' in el) el.focus();
        });
        return;
      }
    }

    const baseSlug = deriveBaseSlug(this.slugInput.get(), values['title']);

    if (!baseSlug) {
      if (this.activeTab.get() !== 'all' && this.activeTab.get() !== 'metadata') {
        this.activeTab.set('metadata');
      }
      this.feedback.set({ ok: false, text: 'Please provide a slug or title.' });
      return;
    }

    const typeName = this.selectedType.get();
    const lang = String(this.formValues.get()['lang'] || this.selectedLang.get() || defaultLanguageSignal.get());
    const targetSlug = deriveTargetSlug(typeName, baseSlug, lang, {
      isNewEntity: this.isNewEntity.get(),
      loadedTargetSlug: this.loadedTargetSlug.get(),
      lastLoadedLang: this.lastLoadedLang,
    });
    const frontmatter =
      typeName === 'settings' ? this.formValues.get() : { ...this.formValues.get(), lang };

    const { headers, payload: reqPayload } = buildEntitySubmitRequest({
      frontmatter,
      body: this.bodyValue.get(),
      targetSlug,
      forceOverwrite,
      conflictCurrentSha: this.conflictState.get()?.currentSha,
      isNewEntity: this.isNewEntity.get(),
      loadedSHA: this.loadedSHA.get(),
      loadedTargetSlug: this.loadedTargetSlug.get(),
    });

    this.saving.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch(`/api/cms/entities/${typeName}/${targetSlug}`, {
        method: 'POST',
        headers,
        body: JSON.stringify(reqPayload),
      });
      const data = await res.json();
      if (res.status === 409) {
        this.conflictState.set({
          message: typeof data?.error === 'string' && data.error.trim() ? data.error : t('form.conflict_body'),
          currentSha: typeof data?.current_sha === 'string' ? data.current_sha : undefined,
          lastAuthor: typeof data?.last_author === 'string' ? data.last_author : undefined,
          lastDate: typeof data?.last_date === 'string' ? data.last_date : undefined,
          lastMessage: typeof data?.last_message === 'string' ? data.last_message : undefined,
        });
        this.feedback.set(null);
        requestAnimationFrame(() => {
          const el = this.querySelector('.cms-conflict-alert') as HTMLElement | null;
          el?.scrollIntoView({ behavior: 'smooth', block: 'center' });
        });
        return;
      }
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || 'Save failed.' });
        return;
      }
      this.selectedSlug.set(baseSlug);
      this.slugInput.set(baseSlug);
      const newSha = this.extractResponseSHA(data, res);
      if (newSha) {
        this.loadedSHA.set(newSha);
      }
      this.loadedTargetSlug.set(targetSlug);
      this.isNewEntity.set(false);
      this.conflictState.set(null);
      this.mergeConflicts.set([]);
      this.remoteDeleted.set(false);
      this.loadedSnapshot.set({ frontmatter: cloneValue(frontmatter), body: this.bodyValue.get() });
      this.lastAnnouncedKey = '';
      this.syncPresenceState('viewing');
      if (typeName !== 'settings') {
        const curExisting = this.existingLangs.get();
        if (!curExisting.includes(lang)) {
          this.existingLangs.set([...curExisting, lang]);
        }
        this.lastLoadedURL = String(frontmatter['url'] ?? '').trim();
        this.lastLoadedLang = lang;
      }
      await Promise.all([refreshSchemas(), refreshDiff()]);
      this.feedback.set({ ok: true, text: `Saved ${data.path} to Draft.` });
    } catch {
      this.feedback.set({ ok: false, text: 'Network error saving entity.' });
    } finally {
      this.saving.set(false);
    }
  }

  optionLabel(opt: { label?: string; labels?: Record<string, string>; value: string }): string {
    const langVal = this.formValues.get()['lang'];
    const lang = (typeof langVal === 'string' && langVal.trim() ? langVal : this.selectedLang.get() || defaultLanguageSignal.get())
      .trim()
      .toLowerCase();
    return localized(opt.label, opt.labels, lang) || opt.value;
  }

  private async openLivePreview() {
    const typeName = this.selectedType.get();
    if (!typeName || typeName === 'settings') return;

    const values = this.formValues.get();
    const rawBase = (this.slugInput.get() || String(values['title'] ?? ''))
      .toLowerCase()
      .replace(/[^a-z0-9-]+/g, '-')
      .replace(/^-|-$/g, '');
    const baseSlug = rawBase || 'preview';
    const lang = String(values['lang'] || this.selectedLang.get() || defaultLanguageSignal.get())
      .trim()
      .toLowerCase();
    const targetSlug = deriveTargetSlug(typeName, baseSlug, lang, {
      isNewEntity: this.isNewEntity.get(),
      loadedTargetSlug: this.loadedTargetSlug.get(),
      lastLoadedLang: this.lastLoadedLang,
    });
    const frontmatter = { ...values, lang };

    this.previewOpen.set(true);
    this.previewLoading.set(true);
    this.previewError.set('');
    this.previewRoute.set('');
    this.previewUrl.set('');
    this.previewFrameUrl.set('');

    try {
      const res = await fetch(`/api/cms/entities/${encodeURIComponent(typeName)}/${encodeURIComponent(targetSlug)}/preview`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          frontmatter,
          body: this.bodyValue.get(),
        }),
      });
      const data = await res.json();
      if (!res.ok || !data.ok) {
        this.previewError.set(data.error || t('form.preview_live_error'));
        this.previewHtml.set('');
        this.previewUrl.set('');
        this.previewFrameUrl.set('');
        return;
      }
      this.previewHtml.set(String(data.html || ''));
      this.previewUrl.set(String(data.preview_url || ''));
      this.previewFrameUrl.set(String(data.preview_frame_url || data.preview_url || ''));
      this.previewRoute.set(String(data.route || ''));
    } catch {
      this.previewError.set(t('form.preview_live_error'));
      this.previewHtml.set('');
      this.previewUrl.set('');
      this.previewFrameUrl.set('');
    } finally {
      this.previewLoading.set(false);
    }
  }

  private openPreviewInNewTab() {
    const url = this.previewUrl.get();
    if (!url) return;
    window.open(url, '_blank', 'noopener,noreferrer');
  }

  render() {
    const schemas = schemasSignal.get();
    const schema = this.currentSchema();
    const entities = entitiesByTypeSignal.get()[this.selectedType.get()] ?? [];
    const fb = this.feedback.get();
    const canWrite = schema?.can_write !== false;

    return html`
      <div class="form-stack">
        <div style="display:flex;align-items:center;justify-content:space-between;gap:0.75rem;flex-wrap:wrap;">
          <h2 style="margin:0;">Content Editor</h2>
          ${this.selectedType.get() !== 'settings'
            ? html`
                <button
                  type="button"
                  class="btn btn-sm btn-secondary"
                  @click=${() => void this.openLivePreview()}
                >
                  👁️ ${t('form.preview_live')}
                </button>
              `
            : nothing}
        </div>
        <cms-presence-bar
          .resource=${this.currentResourceKey()}
          .canWrite=${canWrite}
          .lockDismissed=${this.lockDismissed.get()}
          .takenOverBy=${this.takenOverBy.get()}
          .onTakeover=${() => void this.handleTakeover()}
          .onDismissLock=${() => this.lockDismissed.set(true)}
          .onDismissTakenOver=${() => this.takenOverBy.set('')}
        ></cms-presence-bar>
        ${!this.type
          ? html`
              <div class="field-group">
                <label for="cms-type">Content Type</label>
                <select
                  id="cms-type"
                  .value=${this.selectedType.get()}
                  @change=${(e: Event) => this.onTypeChange((e.target as HTMLSelectElement).value)}
                >
                  ${schemas.map((s) => html`<option value=${s.name}>${localized(s.label, s.labels) || s.name}</option>`)}
                </select>
              </div>
            `
          : ''}

        ${!this.slug
          ? html`
              <div class="field-group">
                <label for="cms-entity">Select Entry (or create new)</label>
                <select
                  id="cms-entity"
                  .value=${this.selectedSlug.get()}
                  @change=${(e: Event) => this.onEntitySelect((e.target as HTMLSelectElement).value)}
                >
                  <option value="">+ New ${localized(schema?.label, schema?.labels) || 'Entry'}</option>
                  ${entities.map((ent) => html`<option value=${ent.value}>${localized(ent.label, ent.labels) || ent.value} (${ent.value})</option>`)}
                </select>
              </div>
            `
          : ''}

        ${this.selectedType.get() !== 'settings'
          ? (() => {
              const visibleLangs = this.visibleLanguages();
              const addable = this.addableLanguages();
              const hasBaseSlug = Boolean(this.slugInput.get().trim());
              const knownExisting = this.existingLangs.get();
              return html`
                <div class="field-group">
                  <label>${t('form.content_language')}</label>
                  <div class="lang-switcher" style="display:flex;flex-wrap:wrap;gap:0.5rem;align-items:center;">
                    ${visibleLangs.map((lang) => {
                      const isUnsaved = hasBaseSlug && knownExisting.length > 0 && !knownExisting.includes(lang);
                      return html`
                        <button
                          type="button"
                          class="btn ${this.selectedLang.get() === lang ? 'btn-primary' : 'btn-secondary'}"
                          title=${isUnsaved ? t('form.lang_new_tooltip', { lang: lang.toUpperCase() }) : lang.toUpperCase()}
                          @click=${() => this.onLangSwitch(lang)}
                        >
                          ${lang.toUpperCase()}${isUnsaved ? ' +' : ''}
                        </button>
                      `;
                    })}
                    <select
                      aria-label=${t('form.add_language')}
                      style="width:auto;min-width:170px;"
                      @change=${(e: Event) => {
                        const sel = e.target as HTMLSelectElement;
                        const chosen = sel.value;
                        sel.value = '';
                        if (!chosen) return;
                        if (chosen === '__custom__') {
                          this.showCustomLangInput.set(true);
                          requestAnimationFrame(() => {
                            const inp = this.querySelector('.cms-custom-lang-input') as HTMLInputElement | null;
                            inp?.focus();
                          });
                          return;
                        }
                        this.addAndSwitchLanguage(chosen);
                      }}
                    >
                      <option value="">${t('form.add_language')}</option>
                      ${addable.map((item) => html`<option value=${item.code}>${item.label}</option>`)}
                      <option value="__custom__">${t('form.add_language_custom')}</option>
                    </select>
                    ${this.showCustomLangInput.get()
                      ? html`
                          <div style="display:inline-flex;gap:0.35rem;align-items:center;">
                            <input
                              type="text"
                              class="cms-custom-lang-input"
                              style="width:120px;"
                              placeholder=${t('form.add_language_placeholder')}
                              .value=${this.customLangInput.get()}
                              @input=${(e: Event) => this.customLangInput.set((e.target as HTMLInputElement).value)}
                              @keydown=${(e: KeyboardEvent) => {
                                if (e.key === 'Enter') {
                                  e.preventDefault();
                                  this.addAndSwitchLanguage(this.customLangInput.get());
                                } else if (e.key === 'Escape') {
                                  this.showCustomLangInput.set(false);
                                  this.customLangInput.set('');
                                }
                              }}
                            />
                            <button
                              type="button"
                              class="btn btn-sm btn-primary"
                              @click=${() => this.addAndSwitchLanguage(this.customLangInput.get())}
                            >
                              ${t('form.add_language_btn')}
                            </button>
                            <button
                              type="button"
                              class="btn btn-sm btn-secondary"
                              aria-label=${t('common.cancel')}
                              @click=${() => {
                                this.showCustomLangInput.set(false);
                                this.customLangInput.set('');
                              }}
                            >
                              ✕
                            </button>
                          </div>
                        `
                      : nothing}
                  </div>
                </div>
              `;
            })()
          : ''}

        <form class="form-stack" novalidate @submit=${(e: Event) => this.onSubmit(e)}>
          ${(() => {
            const tabs = this.getAvailableTabs(schema);
            const activeTab = tabs.some((tb) => tb.id === this.activeTab.get()) ? this.activeTab.get() : 'all';
            const showSlug = activeTab === 'all' || activeTab === 'metadata';
            const visibleFields = (schema?.fields ?? []).filter(
              (f) => activeTab === 'all' || this.getFieldCategory(f) === activeTab
            );
            return html`
              ${tabs.length > 2
                ? html`
                    <div class="cms-form-tabs" role="tablist" aria-label=${t('form.tabs_aria')}>
                      ${tabs.map(
                        (tab) => html`
                          <button
                            type="button"
                            role="tab"
                            data-tab-id=${tab.id}
                            class="cms-form-tab ${activeTab === tab.id ? 'is-active' : ''}"
                            aria-selected=${activeTab === tab.id ? 'true' : 'false'}
                            tabindex=${activeTab === tab.id ? '0' : '-1'}
                            @click=${() => this.setActiveTab(tab.id)}
                            @keydown=${(e: KeyboardEvent) => this.onTabKeydown(e, tabs, tab.id)}
                          >
                            ${tab.label}
                          </button>
                        `
                      )}
                    </div>
                  `
                : nothing}

              ${showSlug
                ? html`
                    <div class="field-group">
                      <label for="cms-slug">URL Slug</label>
                      <input
                        id="cms-slug"
                        type="text"
                        placeholder="dr-jan-peeters"
                        .value=${this.slugInput.get()}
                        @input=${(e: Event) => this.slugInput.set((e.target as HTMLInputElement).value)}
                      />
                    </div>
                  `
                : nothing}

              ${visibleFields.map((f) => renderFormField(this, f))}
            `;
          })()}

          <div style="display:flex;align-items:center;gap:0.65rem;flex-wrap:wrap;">
            <button class="btn btn-primary" type="submit" ?disabled=${this.saving.get() || !canWrite}>
              ${!canWrite
                ? 'Read-Only (Missing Write Claim)'
                : this.saving.get()
                  ? 'Committing to Draft...'
                  : 'Save to Draft'}
            </button>
            ${this.selectedType.get() !== 'settings'
              ? html`
                  <button
                    type="button"
                    class="btn btn-secondary"
                    @click=${() => void this.openLivePreview()}
                  >
                    👁️ ${t('form.preview_live')}
                  </button>
                `
              : nothing}
            ${schema && this.slugInput.get().trim()
              ? html`<cms-file-history
                  path=${schema.singleton || schema.folder === 'content'
                    ? schema.file || `site/content/${schema.name}.yaml`
                    : `${schema.folder.replace(/\/+$/, '')}/${this.loadedTargetSlug.get() || `${this.slugInput.get().trim()}${this.selectedLang.get() ? `-${this.selectedLang.get()}` : ''}`}.md`}
                  ?readonly=${!canWrite}
                  @file-restored=${(e: CustomEvent) => {
                    this.feedback.set({
                      ok: true,
                      text: t('history.restored_ok', { path: e.detail?.path || '', ref: e.detail?.short || '' }),
                    });
                    window.location.reload();
                  }}
                ></cms-file-history>`
              : nothing}
          </div>
        </form>

        ${(() => {
          const conflict = this.conflictState.get();
          if (!conflict) return nothing;
          const mConflicts = this.mergeConflicts.get();
          return html`
            <div class="alert alert-error cms-conflict-alert" role="alert" aria-live="assertive">
              <p style="margin:0 0 0.35rem;font-weight:600;">&#9888;&#65039; ${t('form.conflict_title')}</p>
              <p style="margin:0;">${conflict.message}</p>
              ${conflict.lastAuthor || conflict.lastDate
                ? html`<p class="muted" style="margin:0.35rem 0 0;font-size:0.875rem;">
                    ${t('form.conflict_meta', { author: conflict.lastAuthor || 'Unknown', date: conflict.lastDate || '' })}
                  </p>`
                : nothing}
              ${mConflicts.length > 0
                ? html`<p class="muted" style="margin:0.35rem 0 0;font-size:0.875rem;">
                    <strong>${t('form.conflict_fields_label', undefined, 'Overlapping fields:')}</strong>
                    ${mConflicts.map((c) => c.field).join(', ')}
                  </p>`
                : nothing}
              <div style="display:flex;gap:0.5rem;flex-wrap:wrap;margin-top:0.75rem;">
                ${!this.remoteDeleted.get() && this.loadedSnapshot.get()
                  ? html`
                      <button
                        type="button"
                        class="btn btn-sm btn-secondary cms-smart-merge-btn"
                        ?disabled=${this.saving.get()}
                        @click=${() => void this.smartMergeAfterConflict()}
                      >
                        ${t('form.conflict_smart_merge', undefined, 'Smart merge')}
                      </button>
                    `
                  : nothing}
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  ?disabled=${this.saving.get()}
                  @click=${() => void this.reloadLatestAfterConflict()}
                >
                  ${t('form.conflict_reload')}
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  ?disabled=${this.saving.get() || !canWrite}
                  @click=${() => void this.submitEntity(true)}
                >
                  ${t('form.conflict_overwrite')}
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-secondary"
                  ?disabled=${this.saving.get()}
                  @click=${() => {
                    this.conflictState.set(null);
                    this.mergeConflicts.set([]);
                  }}
                >
                  ${t('form.conflict_dismiss')}
                </button>
              </div>
            </div>
          `;
        })()}

        ${fb
          ? html`
              <div class="alert ${fb.ok ? 'alert-success' : 'alert-error'}" role=${fb.ok ? 'status' : 'alert'} aria-live=${fb.ok ? 'polite' : 'assertive'}>
                <p style="margin:0;">${fb.text}</p>
                ${fb.ok
                  ? html`<p style="margin:0.5rem 0 0;"><a class="btn btn-sm btn-secondary" href="/admin/entities/${this.selectedType.get()}/">&larr; Terug naar overzicht</a></p>`
                  : ''}
              </div>
            `
          : ''}

        ${this.activeComponentInsert.get()
          ? html`
              <cms-dialog
                open
                size="lg"
                heading=${`${this.activeComponentInsert.get()?.editRange ? 'Edit Component' : 'Insert Component'}: ${
                  localized(
                    this.activeComponentInsert.get()?.schema.label,
                    this.activeComponentInsert.get()?.schema.labels
                  ) || this.activeComponentInsert.get()?.schema.name || ''
                }`}
                @close-dialog=${() => this.activeComponentInsert.set(null)}
              >
                ${renderComponentInsertModal(this)}
              </cms-dialog>
            `
          : nothing}

        ${this.activeImageModal.get()
          ? html`
              <cms-dialog
                open
                size="lg"
                heading="Media Library"
                @close-dialog=${() => this.activeImageModal.set(null)}
              >
                <cms-media-library
                  mode="modal"
                  filter-kind=${(() => {
                    const modal = this.activeImageModal.get();
                    if (!modal) return '';
                    if (modal.filterKind !== undefined) return modal.filterKind;
                    if (modal.mode === 'file') return 'file';
                    if (modal.mode === 'markdown') return '';
                    return 'image';
                  })()}
                  .selectedBase=${(() => {
                    const modal = this.activeImageModal.get();
                    if (!modal || modal.isComponentField || modal.mode === 'markdown') return '';
                    const val = this.formValues.get()[modal.fieldName] as (ImageValue & FileValue) | undefined;
                    return val?.url || val?.base || '';
                  })()}
                  @select-media=${(e: CustomEvent) => {
                    const modal = this.activeImageModal.get();
                    if (!modal) return;
                    const detail = e.detail as {
                      kind: 'image' | 'file';
                      base: string;
                      url: string;
                      filename?: string;
                      mime_type?: string;
                      size?: number;
                      widths: number[];
                      alt: string;
                      slug: string;
                    };
                    if (modal.mode === 'markdown') {
                      const label = detail.alt || detail.filename || detail.slug || 'Download';
                      const targetUrl =
                        detail.kind === 'file'
                          ? detail.url
                          : `${detail.base}/${detail.widths?.includes(800) ? 800 : detail.widths?.[0] || 400}w.webp`;
                      const snippet = detail.kind === 'file' ? `[${label}](${targetUrl})` : `![${label}](${targetUrl})`;
                      const ta = (modal.scope
                        ? this.querySelector(`textarea[data-md-scope="${modal.scope}"]`)
                        : this.querySelector(`#f-${modal.fieldName}`)) as HTMLTextAreaElement | null;
                      const histScope = modal.scope || `md:${modal.fieldName}`;
                      const current = this.getMarkdownBody(modal.fieldName, modal.blockIdx);
                      if (ta && typeof ta.selectionStart === 'number') {
                        const start = ta.selectionStart;
                        const end = ta.selectionEnd ?? start;
                        const next = current.slice(0, start) + snippet + current.slice(end);
                        this.recordMarkdownHistory(histScope, current, next, false);
                        this.setMarkdownBody(modal.fieldName, next, modal.blockIdx);
                      } else {
                        const next = current ? `${current}\n${snippet}` : snippet;
                        this.recordMarkdownHistory(histScope, current, next, false);
                        this.setMarkdownBody(modal.fieldName, next, modal.blockIdx);
                      }
                    } else if (modal.mode === 'file') {
                      this.setFieldValue(modal.fieldName, {
                        url: detail.url,
                        filename: detail.filename || detail.slug,
                        mime_type: detail.mime_type || '',
                        size: detail.size || 0,
                        title: detail.alt || detail.filename || detail.slug,
                      } as FileValue);
                    } else if (modal.isComponentField) {
                      const targetUrl =
                        detail.kind === 'file'
                          ? detail.url
                          : `${detail.base}/${detail.widths?.includes(800) ? 800 : detail.widths?.[0] || 400}w.webp`;
                      this.updateComponentValue(modal.fieldName, targetUrl, modal.parentKey);
                      if (detail.alt) {
                        this.updateComponentValue('alt', detail.alt, modal.parentKey);
                      }
                    } else {
                      this.setFieldValue(modal.fieldName, {
                        base: detail.base,
                        widths: detail.widths,
                        alt: detail.alt,
                      });
                    }
                    this.activeImageModal.set(null);
                  }}
                  @close-modal=${() => this.activeImageModal.set(null)}
                ></cms-media-library>
              </cms-dialog>
            `
          : nothing}

        ${this.activeLinkModal.get()
          ? html`
              <cms-dialog
                open
                size="md"
                heading=${t('link_picker.title')}
                @close-dialog=${() => this.activeLinkModal.set(null)}
              >
                <cms-link-picker
                  @select-link=${(e: CustomEvent<{ value: string; route: string; label: string }>) => {
                    const modal = this.activeLinkModal.get();
                    const { value, route, label } = e.detail || {};
                    if (modal && (route || value)) {
                      if (modal.mode === 'callback') {
                        modal.onSelect(route || value, label || route || value);
                      } else if (modal.mode === 'component') {
                        this.updateComponentValue(modal.fieldName, route || value, modal.parentKey);
                      } else if (modal.mode === 'markdown') {
                        const snippet = `[${label || value}](${value})`;
                        const ta = (modal.scope
                          ? this.querySelector(`textarea[data-md-scope="${modal.scope}"]`)
                          : this.querySelector(`#f-${modal.fieldName}`)) as HTMLTextAreaElement | null;
                        const histScope = modal.scope || `md:${modal.fieldName}`;
                        const current = this.getMarkdownBody(modal.fieldName, modal.blockIdx);
                        if (ta && typeof ta.selectionStart === 'number') {
                          const start = ta.selectionStart;
                          const end = ta.selectionEnd ?? start;
                          const next = current.slice(0, start) + snippet + current.slice(end);
                          this.recordMarkdownHistory(histScope, current, next, false);
                          this.setMarkdownBody(modal.fieldName, next, modal.blockIdx);
                        } else {
                          const next = current ? `${current}\n${snippet}` : snippet;
                          this.recordMarkdownHistory(histScope, current, next, false);
                          this.setMarkdownBody(modal.fieldName, next, modal.blockIdx);
                        }
                      }
                    }
                    this.activeLinkModal.set(null);
                  }}
                ></cms-link-picker>
              </cms-dialog>
            `
          : nothing}

        ${this.previewOpen.get()
          ? (() => {
              const vp = this.previewViewport.get();
              const vpWidth = vp === 'mobile' ? '390px' : vp === 'tablet' ? '768px' : '100%';
              const route = this.previewRoute.get();
              const loading = this.previewLoading.get();
              const errMsg = this.previewError.get();
              const htmlContent = this.previewHtml.get();
              const previewUrl = this.previewUrl.get();
              const previewFrameUrl = this.previewFrameUrl.get();
              return html`
                <cms-dialog
                  open
                  size="xl"
                  heading=${route ? `${t('form.preview_live_title')} — ${route}` : t('form.preview_live_title')}
                  @close-dialog=${() => this.previewOpen.set(false)}
                >
                  <div class="cms-live-preview-toolbar">
                    <div class="cms-live-preview-controls" role="group" aria-label=${t('form.preview_live_title')}>
                      <button
                        type="button"
                        class="btn btn-sm ${vp === 'desktop' ? 'btn-primary' : 'btn-secondary'}"
                        @click=${() => this.previewViewport.set('desktop')}
                      >
                        ${t('form.preview_desktop')}
                      </button>
                      <button
                        type="button"
                        class="btn btn-sm ${vp === 'tablet' ? 'btn-primary' : 'btn-secondary'}"
                        @click=${() => this.previewViewport.set('tablet')}
                      >
                        ${t('form.preview_tablet')}
                      </button>
                      <button
                        type="button"
                        class="btn btn-sm ${vp === 'mobile' ? 'btn-primary' : 'btn-secondary'}"
                        @click=${() => this.previewViewport.set('mobile')}
                      >
                        ${t('form.preview_mobile')}
                      </button>
                    </div>
                    <div class="cms-live-preview-controls">
                      ${route ? html`<span class="badge">${route}</span>` : nothing}
                      <button
                        type="button"
                        class="btn btn-sm btn-secondary"
                        ?disabled=${loading}
                        @click=${() => void this.openLivePreview()}
                      >
                        ${t('form.preview_refresh')}
                      </button>
                      <button
                        type="button"
                        class="btn btn-sm btn-secondary"
                        ?disabled=${loading || !previewUrl}
                        @click=${() => this.openPreviewInNewTab()}
                      >
                        ${t('form.preview_new_tab')} &#8599;
                      </button>
                    </div>
                  </div>
                  ${errMsg
                    ? html`<div class="alert alert-error" role="alert">${errMsg}</div>`
                    : loading
                      ? html`<p class="muted" style="margin:0.75rem 0;">${t('common.loading')}</p>`
                      : previewFrameUrl
                        ? html`
                            <div class="cms-live-preview-stage">
                              <iframe
                                class="cms-live-preview-frame"
                                title=${t('form.preview_live_title')}
                                sandbox="allow-scripts allow-same-origin allow-forms allow-popups"
                                style="width:${vpWidth};"
                                src=${previewFrameUrl}
                              ></iframe>
                            </div>
                          `
                        : html`
                            <div class="cms-live-preview-stage">
                              <iframe
                                class="cms-live-preview-frame"
                                title=${t('form.preview_live_title')}
                                sandbox="allow-forms allow-popups"
                                style="width:${vpWidth};"
                                .srcdoc=${htmlContent}
                              ></iframe>
                            </div>
                          `}
                </cms-dialog>
              `;
            })()
          : nothing}
      </div>
    `;
  }
}
