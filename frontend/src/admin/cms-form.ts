import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import '../components/cms-markdown-renderer/cms-markdown-renderer';
import './cms-dialog';
import './cms-media-library';
import './cms-link-picker';
import { t, localized } from '../stores/admin-i18n';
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

interface ImageValue {
  base: string;
  widths: number[];
  alt: string;
}

interface FileValue {
  url: string;
  filename?: string;
  mime_type?: string;
  size?: number;
  title?: string;
}

const COMMON_LANGUAGES: Array<{ code: string; label: string }> = [
  { code: 'nl', label: 'Nederlands (nl)' },
  { code: 'fr', label: 'Français (fr)' },
  { code: 'en', label: 'English (en)' },
  { code: 'de', label: 'Deutsch (de)' },
  { code: 'es', label: 'Español (es)' },
  { code: 'it', label: 'Italiano (it)' },
  { code: 'pt', label: 'Português (pt)' },
  { code: 'pl', label: 'Polski (pl)' },
  { code: 'tr', label: 'Türkçe (tr)' },
  { code: 'ar', label: 'العربية (ar)' },
  { code: 'uk', label: 'Українська (uk)' },
];

const VALID_LANG_CODE_RE = /^[a-z]{2,5}(?:-[a-z0-9]{2,4})?$/;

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
  private slugInput = signal('');
  private formValues = signal<Record<string, unknown>>({});
  private bodyValue = signal('');
  private saving = signal(false);
  private uploading = signal(false);
  private feedback = signal<{ ok: boolean; text: string } | null>(null);
  private previewOpen = signal(false);
  private previewLoading = signal(false);
  private previewError = signal('');
  private previewHtml = signal('');
  private previewRoute = signal('');
  private previewViewport = signal<'desktop' | 'tablet' | 'mobile'>('desktop');
  private activeImageModal = signal<{
    fieldName: string;
    mode?: 'image' | 'file' | 'markdown' | 'component';
    filterKind?: '' | 'image' | 'file';
    parentKey?: string;
    isComponentField?: boolean;
    blockIdx?: number;
    scope?: string;
  } | null>(null);
  private activeLinkModal = signal<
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
  private editingTextSeg = signal<{ scope: string; rawIdx: number } | null>(null);
  private extraDraftTextScope = signal<string | null>(null);
  private blockCollapseOverrides = signal<Map<string, boolean>>(new Map());
  private mdHistory = signal<Map<string, { past: string[]; future: string[]; lastTypedAt: number }>>(new Map());

  private recordMarkdownHistory(scope: string, prev: string, next: string, coalesce = false) {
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

  private canUndoMarkdown(scope: string): boolean {
    return (this.mdHistory.get().get(scope)?.past.length ?? 0) > 0;
  }

  private canRedoMarkdown(scope: string): boolean {
    return (this.mdHistory.get().get(scope)?.future.length ?? 0) > 0;
  }

  private undoMarkdown(scope: string, current: string, onChange: (next: string) => void) {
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

  private redoMarkdown(scope: string, current: string, onChange: (next: string) => void) {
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

  private onMarkdownUndoRedoKeydown(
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
  private openBlockMenu = signal<string | null>(null);
  private draggingBlock = signal<{ scope: string; index: number } | null>(null);
  private dragOverBlock = signal<{ scope: string; index: number; position: 'before' | 'after' } | null>(null);
  private activeComponentInsert = signal<{
    fieldName: string;
    schema: ComponentSchema;
    values: Record<string, any>;
    editRange?: { start: number; end: number };
    blockIdx?: number;
  } | null>(null);
  private availableForms = signal<Array<{ id: string; title: string }>>([]);
  private loadingAvailableForms = signal<boolean>(false);
  private loadedAvailableForms = false;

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
    if (field.name === 'seo' || field.component === 'seo' || field.name.startsWith('seo_')) {
      return 'seo';
    }
    if (field.type === 'markdown' || field.type === 'blocks') {
      return 'content';
    }
    return 'metadata';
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

  private blockKey(scope: string, idx: number): string {
    return `${scope}:${idx}`;
  }

  private isBlockCollapsed(scope: string, idx: number, defaultCollapsed = false): boolean {
    const override = this.blockCollapseOverrides.get().get(this.blockKey(scope, idx));
    return override !== undefined ? override : defaultCollapsed;
  }

  private toggleBlockCollapsed(scope: string, idx: number, defaultCollapsed = false) {
    const key = this.blockKey(scope, idx);
    const cur = this.isBlockCollapsed(scope, idx, defaultCollapsed);
    const next = new Map(this.blockCollapseOverrides.get());
    next.set(key, !cur);
    this.blockCollapseOverrides.set(next);
  }

  private setAllBlocksCollapsed(scope: string, count: number, collapsed: boolean) {
    const next = new Map(this.blockCollapseOverrides.get());
    for (let i = 0; i < count; i++) {
      next.set(this.blockKey(scope, i), collapsed);
    }
    this.blockCollapseOverrides.set(next);
  }

  private areAllBlocksCollapsed(scope: string, defaults: boolean[]): boolean {
    if (defaults.length === 0) return false;
    return defaults.every((def, i) => this.isBlockCollapsed(scope, i, def));
  }

  private remapCollapsedForScope(scope: string, count: number, mapOldToNew: (oldIdx: number) => number | null) {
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

  private reorderCollapsed(scope: string, count: number, fromIdx: number, toIdx: number) {
    this.remapCollapsedForScope(scope, count, (i) => {
      if (i === fromIdx) return toIdx;
      if (fromIdx < toIdx && i > fromIdx && i <= toIdx) return i - 1;
      if (fromIdx > toIdx && i >= toIdx && i < fromIdx) return i + 1;
      return i;
    });
  }

  private summarizeMarkdownText(raw: string): string {
    const segs = this.parseMarkdownSegments(raw || '');
    const firstMeaningful = segs.find((s) => s.kind === 'component' || s.raw.trim().length > 0);
    if (firstMeaningful && firstMeaningful.kind === 'component') {
      const compSchema = (componentsSignal.get() || []).find((c) => c.name === firstMeaningful.name);
      const label = localized(compSchema?.label, compSchema?.labels) || firstMeaningful.name;
      const summary = this.summarizeComponent(firstMeaningful.name, this.parseComponentYamlProps(firstMeaningful.rawProps));
      return [label, summary].filter(Boolean).join(' · ');
    }
    const firstLine = (raw || '')
      .split(/\r?\n/)
      .map((l) => l.trim())
      .find((l) => l.length > 0);
    if (!firstLine) return '';
    const cleaned = firstLine
      .replace(/^#{1,6}\s+/, '')
      .replace(/^[-*+>\d.]+\s+/, '')
      .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
      .replace(/[*_`~]/g, '')
      .trim();
    return cleaned.length > 96 ? `${cleaned.slice(0, 95)}…` : cleaned;
  }

  private getMarkdownBody(fieldName: string, blockIdx?: number): string {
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

  private isRawMarkdownScope(scope: string): boolean {
    return this.rawMarkdownScopes.get().has(scope);
  }

  private toggleRawMarkdownScope(scope: string) {
    const next = new Set(this.rawMarkdownScopes.get());
    if (next.has(scope)) next.delete(scope);
    else next.add(scope);
    this.rawMarkdownScopes.set(next);
    if (this.editingTextSeg.get()?.scope === scope) {
      this.editingTextSeg.set(null);
    }
  }

  private renderGripIcon() {
    return html`
      <svg width="14" height="14" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
        <circle cx="5.5" cy="3.5" r="1.25"></circle>
        <circle cx="10.5" cy="3.5" r="1.25"></circle>
        <circle cx="5.5" cy="8" r="1.25"></circle>
        <circle cx="10.5" cy="8" r="1.25"></circle>
        <circle cx="5.5" cy="12.5" r="1.25"></circle>
        <circle cx="10.5" cy="12.5" r="1.25"></circle>
      </svg>
    `;
  }

  private renderDotsIcon() {
    return html`
      <svg width="16" height="16" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true">
        <circle cx="3" cy="8" r="1.25"></circle>
        <circle cx="8" cy="8" r="1.25"></circle>
        <circle cx="13" cy="8" r="1.25"></circle>
      </svg>
    `;
  }

  private renderChevronIcon(collapsed: boolean) {
    return html`
      <svg
        width="14"
        height="14"
        viewBox="0 0 16 16"
        fill="none"
        stroke="currentColor"
        stroke-width="1.75"
        stroke-linecap="round"
        stroke-linejoin="round"
        class="cms-block-chevron ${collapsed ? 'is-collapsed' : ''}"
        aria-hidden="true"
      >
        <path d="M4 6l4 4 4-4"></path>
      </svg>
    `;
  }

  private renderBlockTypeIcon(kind: string) {
    switch (kind) {
      case 'markdown':
      case 'rich_text':
        return html`
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <rect x="3" y="3" width="7" height="7" rx="1"></rect>
            <rect x="14" y="3" width="7" height="7" rx="1"></rect>
            <rect x="3" y="14" width="7" height="7" rx="1"></rect>
            <rect x="14" y="14" width="7" height="7" rx="1"></rect>
          </svg>
        `;
      case 'quick_actions':
      case 'hero':
        return html`
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M3 11l18-5v12L3 14v-3z"></path>
            <path d="M11.6 16.8a3 3 0 1 1-5.8-1.6"></path>
          </svg>
        `;
      case 'image':
        return html`
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <rect x="3" y="3" width="18" height="18" rx="2"></rect>
            <circle cx="8.5" cy="8.5" r="1.5"></circle>
            <path d="M21 15l-5-5L5 21"></path>
          </svg>
        `;
      case 'file':
        return html`
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z"></path>
            <path d="M14 2v6h6"></path>
          </svg>
        `;
      case 'accordion':
        return html`
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <line x1="4" y1="6" x2="20" y2="6"></line>
            <line x1="4" y1="12" x2="20" y2="12"></line>
            <line x1="4" y1="18" x2="20" y2="18"></line>
          </svg>
        `;
      default:
        return html`
          <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M21 16V8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16z"></path>
            <polyline points="3.27 6.96 12 12.01 20.73 6.96"></polyline>
            <line x1="12" y1="22.08" x2="12" y2="12"></line>
          </svg>
        `;
    }
  }

  private parseComponentYamlProps(raw: string): Record<string, any> {
    const props: Record<string, any> = {};
    const lines = (raw || '').split(/\r?\n/);
    let currentObjKey: string | null = null;
    const unquote = (v: string) => {
      const t = v.trim();
      if (t.startsWith('"') && t.endsWith('"')) {
        try {
          return JSON.parse(t);
        } catch {
          return t.slice(1, -1).replace(/\\n/g, '\n').replace(/\\"/g, '"').replace(/\\\\/g, '\\');
        }
      }
      if (t.startsWith("'") && t.endsWith("'")) {
        return t.slice(1, -1).replace(/''/g, "'");
      }
      return t;
    };
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      if (!line.trim()) continue;
      if (currentObjKey && /^\s{2,}/.test(line)) {
        const subM = line.trim().match(/^([a-zA-Z0-9_-]+):\s*(.*)$/);
        if (subM) {
          props[currentObjKey][subM[1]] = unquote(subM[2]);
        }
        continue;
      }
      currentObjKey = null;
      const m = line.match(/^([a-zA-Z0-9_-]+):\s*(.*)$/);
      if (m) {
        const rhs = m[2].trim();
        if (rhs === '|' || rhs === '|-' || rhs === '|+' || rhs === '>' || rhs === '>-') {
          const isFolded = rhs.startsWith('>');
          const blockLines: string[] = [];
          let baseIndent = '';
          let j = i + 1;
          for (; j < lines.length; j++) {
            const bl = lines[j];
            if (bl.trim() === '') {
              blockLines.push('');
              continue;
            }
            const indentMatch = bl.match(/^(\s+)/);
            if (!indentMatch) {
              break;
            }
            if (!baseIndent) {
              baseIndent = indentMatch[1];
            }
            blockLines.push(bl.startsWith(baseIndent) ? bl.slice(baseIndent.length) : bl.trimStart());
          }
          while (blockLines.length > 0 && blockLines[blockLines.length - 1] === '') {
            blockLines.pop();
          }
          if (isFolded) {
            props[m[1]] = blockLines
              .map((l) => (l === '' ? '\n\n' : l))
              .join(' ')
              .replace(/ *\n\n */g, '\n\n')
              .trim();
          } else {
            props[m[1]] = blockLines.join('\n');
          }
          i = j - 1;
        } else if (!rhs) {
          currentObjKey = m[1];
          props[currentObjKey] = {};
        } else {
          props[m[1]] = unquote(m[2]);
        }
      } else {
        // Fallback for inline key="value" syntax
        for (const am of line.matchAll(/([a-zA-Z0-9_-]+)="([^"]*)"/g)) {
          props[am[1]] = am[2];
        }
      }
    }
    return props;
  }

  private parseMarkdownSegments(text: string): Array<
    | { kind: 'text'; raw: string; start: number; end: number }
    | { kind: 'component'; name: string; rawProps: string; raw: string; start: number; end: number }
  > {
    const segs: Array<
      | { kind: 'text'; raw: string; start: number; end: number }
      | { kind: 'component'; name: string; rawProps: string; raw: string; start: number; end: number }
    > = [];
    const re = /:::component:([a-zA-Z0-9_-]+)(?:[ \t]+([^\r\n]*?):::|\r?\n([\s\S]*?)\r?\n[ \t]*:::[ \t]*$)/gm;
    let last = 0;
    let m: RegExpExecArray | null;
    while ((m = re.exec(text)) !== null) {
      if (m.index > last) {
        segs.push({ kind: 'text', raw: text.slice(last, m.index), start: last, end: m.index });
      }
      segs.push({
        kind: 'component',
        name: m[1],
        rawProps: (m[2] ?? m[3] ?? '').trim(),
        raw: m[0],
        start: m.index,
        end: m.index + m[0].length,
      });
      last = m.index + m[0].length;
    }
    if (last < text.length || segs.length === 0) {
      segs.push({ kind: 'text', raw: text.slice(last), start: last, end: text.length });
    }
    return segs;
  }

  private summarizeComponent(name: string, props: Record<string, any>): string {
    if (name === 'quick_actions' || name === 'accordion') {
      const count = String(props.items || '')
        .split('||')
        .filter((s) => s.trim()).length;
      return [props.heading, `${count} ${count === 1 ? 'item' : 'items'}`].filter(Boolean).join(' · ');
    }
    const norm = name.replace(/-/g, '_');
    const compSchema = (componentsSignal.get() || []).find((c) => c.name === name || c.name === norm);
    const listField = compSchema?.fields?.find((fld) => fld.list_editor?.columns?.length);
    if (listField && listField.list_editor) {
      const sep = listField.list_editor.row_sep || '|';
      const count = String(props[listField.name] || '')
        .split(sep)
        .filter((s) => s.trim()).length;
      return [props.heading || props.title, `${count} ${count === 1 ? 'item' : 'items'}`].filter(Boolean).join(' · ');
    }
    if (name === 'file') {
      return props.label || props.title || props.url || '';
    }
    if (name === 'video' || name === 'podcast' || name === 'map') {
      return props.title || props.link || '';
    }
    if (props.name && props.role) {
      return `${props.name} — ${props.role}`;
    }
    if (props.number) {
      return [props.number, props.label].filter(Boolean).join(' — ');
    }
    return props.heading || props.title || props.label || props.name || (props.body ? this.summarizeMarkdownText(String(props.body)) : '') || props.image || '';
  }

  private applyMarkdownFormat(
    fieldName: string,
    kind: 'h2' | 'h3' | 'bold' | 'italic' | 'strike' | 'code' | 'ul' | 'ol' | 'quote' | 'table' | 'hr',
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
    const sel = val.slice(start, end);

    let replacement = sel;
    let cursorOffset = 0;
    const wrap = (pre: string, post: string, placeholder: string) => {
      const inner = sel || placeholder;
      replacement = pre + inner + post;
      cursorOffset = sel ? replacement.length : pre.length + inner.length;
    };
    const prefixLines = (prefix: string, placeholder: string) => {
      const text = sel || placeholder;
      replacement = text
        .split('\n')
        .map((l) => (l.startsWith(prefix) ? l : prefix + l))
        .join('\n');
      cursorOffset = replacement.length;
    };

    switch (kind) {
      case 'h2':
        prefixLines('## ', 'Koptekst');
        break;
      case 'h3':
        prefixLines('### ', 'Subkop');
        break;
      case 'bold':
        wrap('**', '**', 'vetgedrukte tekst');
        break;
      case 'italic':
        wrap('*', '*', 'cursieve tekst');
        break;
      case 'strike':
        wrap('~~', '~~', 'doorgehaald');
        break;
      case 'code':
        wrap('`', '`', 'code');
        break;
      case 'ul':
        prefixLines('- ', 'Lijstitem');
        break;
      case 'ol':
        prefixLines('1. ', 'Genummerd item');
        break;
      case 'quote':
        prefixLines('> ', 'Citaat');
        break;
      case 'table':
        replacement = '\n| Kolom 1 | Kolom 2 |\n| --- | --- |\n| Waarde 1 | Waarde 2 |\n';
        cursorOffset = replacement.length;
        break;
      case 'hr':
        replacement = '\n\n---\n\n';
        cursorOffset = replacement.length;
        break;
    }

    ta.value = val.slice(0, start) + replacement + val.slice(end);
    ta.dispatchEvent(new Event('input', { bubbles: true }));
    ta.focus();
    const newPos = start + cursorOffset;
    ta.setSelectionRange(newPos, newPos);
  }

  private formBuilderURL(formId?: string): string {
    const clean = (formId || '').trim();
    return clean ? `/admin/forms/?id=${encodeURIComponent(clean)}` : '/admin/forms/';
  }

  private async ensureAvailableFormsLoaded(force = false) {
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

  private openComponentBlockForEdit(fieldName: string, name: string, rawProps: string, start: number, end: number, blockIdx?: number) {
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

  private openComponentAtCursor(ta: HTMLTextAreaElement, fieldName: string, blockIdx?: number) {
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

  private updateComponentValue(key: string, val: any, parentKey?: string) {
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

  private insertActiveComponent() {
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

  private renderStructuredListEditor(
    fieldName: string,
    rawValue: string,
    rowSep: string,
    colSep: string,
    columns: Array<{
      key: string;
      label: string;
      placeholder?: string;
      multiline?: boolean;
      options?: string[];
      kind?: 'link';
    }>,
    parentKey?: string
  ) {
    const rows: string[][] = (rawValue || '').trim()
      ? rawValue
          .split(rowSep)
          .filter((r) => r.trim() !== '')
          .map((row) => {
            // Split into at most columns.length parts (for colSep=':' preserve colons in hours like 8:30)
            const parts: string[] = [];
            let rest = row;
            for (let i = 0; i < columns.length - 1; i++) {
              const idx = rest.indexOf(colSep);
              if (idx === -1) {
                parts.push(rest.trim());
                rest = '';
              } else {
                parts.push(rest.slice(0, idx).trim());
                rest = rest.slice(idx + colSep.length);
              }
            }
            parts.push(rest.trim());
            while (parts.length < columns.length) parts.push('');
            return parts;
          })
      : [];

    const serialize = (nextRows: string[][]) =>
      nextRows
        .map((r) => {
          // Strip rowSep everywhere and colSep from non-final columns (so hours like 08:30 keep their colon)
          const clean = r.map((v, idx) => {
            let s = v.replaceAll(rowSep, ' ');
            if (idx < columns.length - 1) s = s.replaceAll(colSep, ' ');
            return s.trim();
          });
          return clean.join(colSep);
        })
        .join(rowSep);

    const commit = (nextRows: string[][]) => {
      this.updateComponentValue(fieldName, serialize(nextRows), parentKey);
    };

    const updateCell = (rIdx: number, cIdx: number, val: string) => {
      const copy = rows.map((r, i) => (i === rIdx ? r.map((c, j) => (j === cIdx ? val : c)) : r));
      commit(copy);
    };

    const moveRow = (rIdx: number, delta: number) => {
      const target = rIdx + delta;
      if (target < 0 || target >= rows.length) return;
      const copy = [...rows];
      const [item] = copy.splice(rIdx, 1);
      copy.splice(target, 0, item);
      commit(copy);
    };

    const removeRow = (rIdx: number) => {
      commit(rows.filter((_, i) => i !== rIdx));
    };

    const addRow = () => {
      commit([...rows, columns.map((c) => (c.options ? c.options[0] : ''))]);
    };

    return html`
      <div style="display:flex;flex-direction:column;gap:0.65rem;margin-top:0.35rem;">
        ${rows.length === 0
          ? html`<p class="muted" style="margin:0;font-size:0.85rem;">Nog geen items toegevoegd.</p>`
          : rows.map(
              (row, rIdx) => html`
                <div style="border:1px solid var(--border);border-radius:var(--radius);padding:0.75rem;background:var(--surface-subtle, #f8fafc);">
                  <div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:0.5rem;">
                    <strong style="font-size:0.82rem;color:var(--primary);">#${rIdx + 1} ${row[0] || ''}</strong>
                    <div style="display:flex;gap:0.25rem;">
                      <button type="button" class="btn btn-sm btn-secondary" style="padding:0.1rem 0.45rem;font-size:0.78rem;" ?disabled=${rIdx === 0} @click=${() => moveRow(rIdx, -1)} aria-label="Omhoog">↑</button>
                      <button type="button" class="btn btn-sm btn-secondary" style="padding:0.1rem 0.45rem;font-size:0.78rem;" ?disabled=${rIdx === rows.length - 1} @click=${() => moveRow(rIdx, 1)} aria-label="Omlaag">↓</button>
                      <button type="button" class="btn btn-sm btn-secondary" style="padding:0.1rem 0.45rem;font-size:0.78rem;" @click=${() => removeRow(rIdx)} aria-label="Verwijderen">✕</button>
                    </div>
                  </div>
                  <div style="display:grid;grid-template-columns:repeat(auto-fit,minmax(200px,1fr));gap:0.5rem;">
                    ${columns.map(
                      (col, cIdx) => html`
                        <div>
                          <label style="font-size:0.78rem;display:block;margin-bottom:0.15rem;">${col.label}</label>
                          ${col.kind === 'link'
                            ? html`
                                <div style="display:flex;gap:0.35rem;align-items:center;">
                                  <input
                                    type="text"
                                    readonly
                                    style="flex:1;min-width:0;font-size:0.85rem;background:var(--surface);"
                                    placeholder="Kies een bestaande pagina..."
                                    .value=${row[cIdx] ?? ''}
                                  />
                                  <button
                                    type="button"
                                    class="btn btn-sm btn-secondary"
                                    style="white-space:nowrap;font-size:0.78rem;"
                                    @click=${() =>
                                      this.activeLinkModal.set({
                                        mode: 'callback',
                                        onSelect: (route, label) => {
                                          const copy = rows.map((r, i) => {
                                            if (i !== rIdx) return r;
                                            const nextRow = [...r];
                                            nextRow[cIdx] = route;
                                            if (cIdx > 0 && !nextRow[0]) nextRow[0] = label;
                                            return nextRow;
                                          });
                                          commit(copy);
                                        },
                                      })}
                                  >
                                    🔗 Kies pagina
                                  </button>
                                </div>
                              `
                            : col.options
                            ? html`
                                <select
                                  style="width:100%;font-size:0.85rem;"
                                  .value=${row[cIdx] ?? ''}
                                  @change=${(e: Event) => updateCell(rIdx, cIdx, (e.target as HTMLSelectElement).value)}
                                >
                                  ${col.options.map((opt) => html`<option value=${opt}>${opt}</option>`)}
                                </select>
                              `
                            : col.multiline
                              ? html`
                                  <textarea
                                    rows="2"
                                    style="width:100%;font-size:0.85rem;"
                                    placeholder=${col.placeholder ?? ''}
                                    .value=${row[cIdx] ?? ''}
                                    @input=${(e: Event) => updateCell(rIdx, cIdx, (e.target as HTMLTextAreaElement).value)}
                                  ></textarea>
                                `
                              : html`
                                  <input
                                    type="text"
                                    style="width:100%;font-size:0.85rem;"
                                    placeholder=${col.placeholder ?? ''}
                                    .value=${row[cIdx] ?? ''}
                                    @input=${(e: Event) => updateCell(rIdx, cIdx, (e.target as HTMLInputElement).value)}
                                  />
                                `}
                        </div>
                      `
                    )}
                  </div>
                </div>
              `
            )}
        <div>
          <button type="button" class="btn btn-sm btn-secondary" @click=${() => addRow()}>
            + Item toevoegen
          </button>
        </div>
      </div>
    `;
  }

  private renderComponentFieldInput(f: SchemaField, parentKey?: string): unknown {
    const active = this.activeComponentInsert.get();
    if (!active) return '';
    const currentVal = parentKey
      ? (active.values[parentKey] && active.values[parentKey][f.name]) ?? ''
      : active.values[f.name] ?? '';

    // Visual structured list editors (no raw pipes/colons exposed to editors)
    if (!parentKey && active.schema.name === 'quick_actions' && f.name === 'items') {
      return html`
        <div style="margin-top:0.5rem;">
          <label style="font-size:0.85rem;display:block;margin-bottom:0.2rem;font-weight:600;">${localized(f.label, f.labels) || f.name}</label>
          ${this.renderStructuredListEditor(f.name, String(currentVal), '||', '::', [
            { key: 'label', label: 'Titel', placeholder: 'Bv. Afspraak maken' },
            { key: 'href', label: 'Pagina', kind: 'link' },
            { key: 'icon', label: 'Icoon URL (optioneel)', placeholder: '/static/media_lib/...' },
            { key: 'description', label: 'Beschrijving (optioneel)', placeholder: 'Korte toelichting' },
          ])}
        </div>
      `;
    }
    if (!parentKey && active.schema.name === 'accordion' && f.name === 'items') {
      return html`
        <div style="margin-top:0.5rem;">
          <label style="font-size:0.85rem;display:block;margin-bottom:0.2rem;font-weight:600;">${localized(f.label, f.labels) || f.name}</label>
          ${this.renderStructuredListEditor(f.name, String(currentVal), '||', '::', [
            { key: 'question', label: 'Vraag', placeholder: 'Hoe maak ik een afspraak?' },
            { key: 'answer', label: 'Antwoord', placeholder: 'Bel naar +1 555 0100...', multiline: true },
          ])}
        </div>
      `;
    }
    if (f.list_editor?.columns?.length) {
      return html`
        <div style="margin-top:0.5rem;">
          <label style="font-size:0.85rem;display:block;margin-bottom:0.2rem;font-weight:600;">${localized(f.label, f.labels) || f.name}</label>
          ${this.renderStructuredListEditor(
            f.name,
            String(currentVal),
            f.list_editor.row_sep || '|',
            f.list_editor.col_sep || ':',
            f.list_editor.columns.map((col) => ({
              key: col.key,
              label: localized(col.label, col.labels) || col.key,
              placeholder: localized(col.placeholder, col.placeholders) || undefined,
              multiline: col.multiline,
              options: col.options,
              kind: col.kind === 'link' ? 'link' : undefined,
            })),
            parentKey
          )}
        </div>
      `;
    }

    if (f.type === 'component') {
      const childName = f.component || f.name;
      const childComp = (componentsSignal.get() || []).find((c) => c.name === childName);
      if (!childComp) return '';
      return html`
        <div style="border:1px dashed var(--border);border-radius:var(--radius);padding:0.75rem;margin:0.5rem 0;background:var(--surface);">
          <strong style="font-size:0.85rem;color:var(--primary);">🧩 ${localized(f.label || childComp.label, f.labels ?? childComp.labels) || childComp.name} (nested component)</strong>
          ${childComp.fields.map((cf) => this.renderComponentFieldInput(cf, f.name))}
        </div>
      `;
    }

    if (!parentKey && active.schema.name === 'form' && f.name === 'form_id') {
      if (!this.loadedAvailableForms && !this.loadingAvailableForms.get()) {
        void this.ensureAvailableFormsLoaded();
      }
      const selectedId = String(currentVal || '').trim();
      const forms = this.availableForms.get();
      const loading = this.loadingAvailableForms.get();
      const hasSelectedInList = selectedId !== '' && forms.some((item) => item.id === selectedId);
      return html`
        <div style="margin-top:0.5rem;">
          <label style="font-size:0.85rem;display:block;margin-bottom:0.2rem;">${localized(f.label, f.labels) || f.name}</label>
          <div style="display:flex;gap:0.5rem;align-items:center;flex-wrap:wrap;">
            <select
              style="flex:1;min-width:180px;font-size:0.9rem;"
              .value=${selectedId}
              @change=${(e: Event) =>
                this.updateComponentValue(f.name, (e.target as HTMLSelectElement).value, parentKey)}
            >
              <option value="" ?selected=${selectedId === ''}>
                ${loading ? t('common.loading') : t('form.select_form')}
              </option>
              ${forms.map(
                (frm) => html`
                  <option value=${frm.id} ?selected=${selectedId === frm.id}>
                    ${frm.title} (${frm.id})
                  </option>
                `
              )}
              ${selectedId && !hasSelectedInList
                ? html`
                    <option value=${selectedId} selected>
                      ${selectedId}${!loading ? ` (${t('form.form_missing')})` : ''}
                    </option>
                  `
                : nothing}
            </select>
            <a
              class="btn btn-sm btn-secondary"
              style="text-decoration:none;white-space:nowrap;"
              href=${this.formBuilderURL(selectedId)}
              target="_blank"
              rel="noopener noreferrer"
            >
              ${selectedId ? t('form.open_form') : t('form.manage_forms')} &#8599;
            </a>
          </div>
        </div>
      `;
    }

    const isPageLink = f.type === 'page_link';
    if (isPageLink) {
      return html`
        <div style="margin-top:0.5rem;">
          <label style="font-size:0.85rem;display:block;margin-bottom:0.2rem;">${localized(f.label, f.labels) || f.name}</label>
          <div style="display:flex;gap:0.35rem;align-items:center;">
            <input
              type="text"
              readonly
              style="flex:1;min-width:0;font-size:0.9rem;background:var(--surface);"
              placeholder="Kies een bestaande pagina..."
              .value=${String(currentVal)}
            />
            <button
              type="button"
              class="btn btn-sm btn-secondary"
              @click=${() => this.activeLinkModal.set({ mode: 'component', fieldName: f.name, parentKey })}
            >
              🔗 Kies pagina
            </button>
            ${currentVal
              ? html`
                  <button
                    type="button"
                    class="btn btn-sm btn-secondary"
                    aria-label="Link wissen"
                    @click=${() => this.updateComponentValue(f.name, '', parentKey)}
                  >
                    ✕
                  </button>
                `
              : nothing}
          </div>
        </div>
      `;
    }

    const isImageOrUrl = f.type === 'image' || f.name === 'url' || f.name === 'photo' || (active.schema.name === 'video' && f.name === 'link');
    return html`
      <div style="margin-top:0.5rem;">
        <div style="display:flex;justify-content:space-between;align-items:center;">
          <label style="font-size:0.85rem;display:block;margin-bottom:0.2rem;">${localized(f.label, f.labels) || f.name}</label>
          ${isImageOrUrl
            ? html`
                <button
                  type="button"
                  class="btn btn-sm btn-secondary"
                  style="font-size:0.75rem;padding:0.15rem 0.4rem;"
                  @click=${() =>
                    this.activeImageModal.set({
                      fieldName: f.name,
                      parentKey,
                      isComponentField: true,
                    })}
                >
                  🖼️ Kies uit Media Library
                </button>
              `
            : nothing}
        </div>
        ${f.type === 'textarea' || String(currentVal).length > 100
          ? html`
              <textarea
                rows=${f.type === 'textarea' ? '6' : '3'}
                style="width:100%;font-size:0.9rem;"
                placeholder=${localized(f.placeholder, f.placeholders)}
                .value=${String(currentVal)}
                @input=${(e: Event) =>
                  this.updateComponentValue(f.name, (e.target as HTMLTextAreaElement).value, parentKey)}
              ></textarea>
            `
          : f.options && f.options.length > 0
            ? html`
                <select
                  style="width:100%;font-size:0.9rem;"
                  .value=${String(currentVal)}
                  @change=${(e: Event) =>
                    this.updateComponentValue(f.name, (e.target as HTMLSelectElement).value, parentKey)}
                >
                  <option value="">--</option>
                  ${f.options.map((opt) => html`<option value=${opt.value}>${localized(opt.label, opt.labels) || opt.value}</option>`)}
                </select>
              `
            : html`
                <input
                  type="text"
                  style="width:100%;font-size:0.9rem;"
                  placeholder=${localized(f.placeholder, f.placeholders)}
                  .value=${String(currentVal)}
                  @input=${(e: Event) =>
                    this.updateComponentValue(f.name, (e.target as HTMLInputElement).value, parentKey)}
                />
              `}
      </div>
    `;
  }

  private componentStudioURL(compName: string): string {
    const clean = (compName || '').trim().replace(/_/g, '-');
    return clean ? `/admin/components/?component=${encodeURIComponent(clean)}` : '/admin/components/';
  }

  private renderComponentInsertModal() {
    const active = this.activeComponentInsert.get();
    if (!active) return '';
    const compDesc = localized(active.schema.description, active.schema.descriptions);

    return html`
      <div>
        ${compDesc ? html`<p class="muted" style="font-size:0.85rem;margin:0 0 0.75rem;">${compDesc}</p>` : ''}
        ${active.schema.fields.map((f) => this.renderComponentFieldInput(f))}
        <div style="display:flex;gap:0.5rem;margin-top:1.25rem;padding-top:0.75rem;border-top:1px solid var(--border);justify-content:flex-end;">
          <a
            class="btn btn-sm btn-secondary"
            style="margin-right:auto;text-decoration:none;"
            href=${this.componentStudioURL(active.schema.name)}
          >
            ${t('form.open_component')} &#8599;
          </a>
          <button
            type="button"
            class="btn btn-sm btn-secondary"
            @click=${() => this.activeComponentInsert.set(null)}
          >
            ${t('common.cancel')}
          </button>
          <button
            type="button"
            class="btn btn-sm btn-primary"
            @click=${() => this.insertActiveComponent()}
          >
            ${active.editRange ? 'Update Component' : 'Insert into Markdown'}
          </button>
        </div>
      </div>
    `;
  }

  async connectedCallback() {
    super.connectedCallback();
    document.addEventListener('click', this.onDocumentClick);
    document.addEventListener('keydown', this.onDocumentKeydown);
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
    super.disconnectedCallback();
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
          this.formValues.set(fbFm);
          this.bodyValue.set(fbData.body ?? '');
          return;
        }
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
    this.formValues.set(fm);
    this.bodyValue.set(data.body ?? '');
  }

  private async onEntitySelect(slug: string) {
    this.selectedSlug.set(slug);
    this.existingLangs.set([]);
    this.addedLangs.set([]);
    this.showCustomLangInput.set(false);
    this.customLangInput.set('');
    this.lastLoadedURL = '';
    this.lastLoadedLang = '';
    this.feedback.set(null);
    await this.loadEntityForLang(slug, this.selectedLang.get());
  }

  private async onLangSwitch(lang: string) {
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

  private setFieldValue(name: string, value: unknown) {
    this.formValues.set({ ...this.formValues.get(), [name]: value });
  }

  private toggleMultiValue(name: string, value: string, checked: boolean) {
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

  private async onSubmit(e: Event) {
    e.preventDefault();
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

    const baseSlug = (this.slugInput.get() || String(values['title'] ?? ''))
      .toLowerCase()
      .replace(/[^a-z0-9-]+/g, '-')
      .replace(/^-|-$/g, '');

    if (!baseSlug) {
      if (this.activeTab.get() !== 'all' && this.activeTab.get() !== 'metadata') {
        this.activeTab.set('metadata');
      }
      this.feedback.set({ ok: false, text: 'Please provide a slug or title.' });
      return;
    }

    const typeName = this.selectedType.get();
    const lang = String(this.formValues.get()['lang'] || this.selectedLang.get() || defaultLanguageSignal.get());
    const targetSlug =
      typeName === 'settings' || baseSlug.endsWith(`-${lang}`) ? baseSlug : `${baseSlug}-${lang}`;
    const frontmatter =
      typeName === 'settings' ? this.formValues.get() : { ...this.formValues.get(), lang };

    this.saving.set(true);
    this.feedback.set(null);
    try {
      const res = await fetch(`/api/cms/entities/${typeName}/${targetSlug}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          frontmatter,
          body: this.bodyValue.get(),
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.feedback.set({ ok: false, text: data.error || 'Save failed.' });
        return;
      }
      this.selectedSlug.set(baseSlug);
      this.slugInput.set(baseSlug);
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

  private optionLabel(opt: { label?: string; labels?: Record<string, string>; value: string }): string {
    const langVal = this.formValues.get()['lang'];
    const lang = (typeof langVal === 'string' && langVal.trim() ? langVal : this.selectedLang.get() || defaultLanguageSignal.get())
      .trim()
      .toLowerCase();
    return localized(opt.label, opt.labels, lang) || opt.value;
  }

  private renderMarkdownEditor(opts: {
    fieldName: string;
    label: string;
    required?: boolean;
    allowedComponents?: string[];
    bodyText: string;
    onChange: (next: string) => void;
    scope: string;
    inputId: string;
    blockIdx?: number;
  }) {
    const { fieldName, label, required, allowedComponents, bodyText, onChange, scope, inputId, blockIdx } = opts;
    const allComponents = componentsSignal.get() || [];
    const allowedComponentNames = allowedComponents && allowedComponents.length > 0 ? allowedComponents : null;
    const availableComponents = allowedComponentNames
      ? allComponents.filter((c) => allowedComponentNames.includes(c.name))
      : allComponents;

    const rawSegments = this.parseMarkdownSegments(bodyText);
    const useRaw = this.isRawMarkdownScope(scope);
    const editingSeg = this.editingTextSeg.get();
    const activeSegIdx = editingSeg?.scope === scope ? editingSeg.rawIdx : null;

    const visualBlocks: Array<{
      seg:
        | { kind: 'text'; raw: string; start: number; end: number }
        | { kind: 'component'; name: string; rawProps: string; raw: string; start: number; end: number };
      rawIdx: number;
    }> = [];
    rawSegments.forEach((seg, rawIdx) => {
      if (
        seg.kind === 'component' ||
        seg.raw.trim().length > 0 ||
        rawSegments.length === 1 ||
        rawIdx === activeSegIdx
      ) {
        visualBlocks.push({ seg, rawIdx });
      }
    });
    if (
      this.extraDraftTextScope.get() === scope &&
      (visualBlocks.length === 0 || visualBlocks[visualBlocks.length - 1].seg.kind === 'component')
    ) {
      visualBlocks.push({
        seg: { kind: 'text', raw: '', start: bodyText.length, end: bodyText.length },
        rawIdx: -1,
      });
    }

    const commitChange = (next: string, coalesce = false) => {
      this.recordMarkdownHistory(scope, bodyText, next, coalesce);
      onChange(next);
    };

    const reorderMdBlocks = (fromIdx: number, toIdx: number) => {
      if (fromIdx === toIdx || fromIdx < 0 || toIdx < 0 || toIdx >= visualBlocks.length) return;
      const items = visualBlocks.map((v) => v.seg.raw.trim());
      const [moved] = items.splice(fromIdx, 1);
      items.splice(toIdx, 0, moved);
      commitChange(items.filter(Boolean).join('\n\n'), false);
      this.reorderCollapsed(scope, visualBlocks.length, fromIdx, toIdx);
      if (this.editingTextSeg.get()?.scope === scope) this.editingTextSeg.set(null);
      if (this.extraDraftTextScope.get() === scope) this.extraDraftTextScope.set(null);
    };

    const duplicateMdBlock = (idx: number) => {
      const items = visualBlocks.map((v) => v.seg.raw.trim());
      items.splice(idx + 1, 0, items[idx]);
      commitChange(items.filter(Boolean).join('\n\n'), false);
      this.remapCollapsedForScope(scope, visualBlocks.length, (i) => (i > idx ? i + 1 : i));
      this.openBlockMenu.set(null);
    };

    const deleteMdBlock = (idx: number) => {
      if (visualBlocks[idx]?.rawIdx === -1) {
        if (this.extraDraftTextScope.get() === scope) this.extraDraftTextScope.set(null);
        this.openBlockMenu.set(null);
        return;
      }
      const items = visualBlocks.map((v) => v.seg.raw.trim()).filter((_, i) => i !== idx);
      commitChange(items.filter(Boolean).join('\n\n'), false);
      this.remapCollapsedForScope(scope, visualBlocks.length, (i) => (i === idx ? null : i > idx ? i - 1 : i));
      if (this.editingTextSeg.get()?.scope === scope) this.editingTextSeg.set(null);
      this.openBlockMenu.set(null);
    };

    const blockDefaults = visualBlocks.map((v) => v.seg.kind !== 'text');
    const allCollapsed = this.areAllBlocksCollapsed(scope, blockDefaults);
    const dragState = this.draggingBlock.get();
    const overState = this.dragOverBlock.get();

    const addMarkdownBlock = () => {
      if (this.isRawMarkdownScope(scope)) {
        this.toggleRawMarkdownScope(scope);
      }
      if (visualBlocks.length > 0 && visualBlocks[visualBlocks.length - 1].seg.kind === 'text') {
        const lastIdx = visualBlocks.length - 1;
        const nextOverrides = new Map(this.blockCollapseOverrides.get());
        nextOverrides.set(this.blockKey(scope, lastIdx), false);
        this.blockCollapseOverrides.set(nextOverrides);
        const lastRawIdx = visualBlocks[lastIdx].rawIdx;
        this.editingTextSeg.set({ scope, rawIdx: lastRawIdx });
        requestAnimationFrame(() => {
          const el = this.querySelector(
            `textarea[data-md-scope="${scope}"][data-seg-idx="${lastRawIdx}"]`
          ) as HTMLTextAreaElement | null;
          el?.focus();
        });
      } else {
        this.extraDraftTextScope.set(scope);
        requestAnimationFrame(() => {
          const el = this.querySelector(
            `textarea[data-md-scope="${scope}"][data-seg-idx="-1"]`
          ) as HTMLTextAreaElement | null;
          el?.focus();
        });
      }
    };

    const tbBtn = (
      btnLabel: string,
      title: string,
      kind: 'h2' | 'h3' | 'bold' | 'italic' | 'strike' | 'code' | 'ul' | 'ol' | 'quote' | 'table' | 'hr',
      style = ''
    ) => html`
      <button
        type="button"
        class="cms-tb-btn"
        style=${style}
        title=${title}
        aria-label=${title}
        @mousedown=${(e: Event) => e.preventDefault()}
        @click=${() => this.applyMarkdownFormat(fieldName, kind, scope, blockIdx)}
      >
        ${btnLabel}
      </button>
    `;

    return html`
      <div
        class="field-group"
        @keydown=${(e: KeyboardEvent) => this.onMarkdownUndoRedoKeydown(e, scope, bodyText, onChange)}
      >
        <div style="display:flex;justify-content:space-between;align-items:center;gap:0.5rem;flex-wrap:wrap;">
          <label for=${inputId}>${label}</label>
          <div style="display:flex;align-items:center;gap:0.4rem;">
            ${!useRaw && visualBlocks.length > 0
              ? html`
                  <button
                    type="button"
                    class="btn btn-sm btn-secondary"
                    style="font-size:0.8rem;"
                    @click=${() => this.setAllBlocksCollapsed(scope, visualBlocks.length, !allCollapsed)}
                  >
                    ${allCollapsed ? t('form.expand_all') : t('form.collapse_all')}
                  </button>
                `
              : nothing}
            <button
              type="button"
              class="btn btn-sm btn-secondary"
              style="font-size:0.8rem;"
              aria-pressed=${useRaw ? 'true' : 'false'}
              @click=${() => this.toggleRawMarkdownScope(scope)}
            >
              ${useRaw ? t('form.live_preview') : t('form.raw_markdown')}
            </button>
          </div>
        </div>

        <div class="cms-md-toolbar" role="toolbar" aria-label="Opmaakbalk">
          <div class="cms-tb-group">
            <button
              type="button"
              class="cms-tb-btn cms-tb-btn-text"
              style="gap:0.25rem;"
              ?disabled=${!this.canUndoMarkdown(scope)}
              title=${t('form.undo')}
              aria-label=${t('form.undo')}
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${() => this.undoMarkdown(scope, bodyText, onChange)}
            >
              <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M3 7v6h6"></path>
                <path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"></path>
              </svg>
              <span>${t('form.undo_short')}</span>
            </button>
            <button
              type="button"
              class="cms-tb-btn cms-tb-btn-text"
              style="gap:0.25rem;"
              ?disabled=${!this.canRedoMarkdown(scope)}
              title=${t('form.redo')}
              aria-label=${t('form.redo')}
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${() => this.redoMarkdown(scope, bodyText, onChange)}
            >
              <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M21 7v6h-6"></path>
                <path d="M3 17a9 9 0 0 1 9-9 9 9 0 0 1 6 2.3l3 2.7"></path>
              </svg>
              <span>${t('form.redo_short')}</span>
            </button>
          </div>
          <span class="cms-tb-sep" aria-hidden="true"></span>
          <div class="cms-tb-group">
            ${tbBtn('H2', 'Kop 2', 'h2', 'font-weight:700;')}
            ${tbBtn('H3', 'Kop 3', 'h3', 'font-weight:700;font-size:0.8rem;')}
          </div>
          <span class="cms-tb-sep" aria-hidden="true"></span>
          <div class="cms-tb-group">
            ${tbBtn('B', 'Vet', 'bold', 'font-weight:800;')}
            ${tbBtn('I', 'Cursief', 'italic', 'font-style:italic;font-family:serif;')}
            ${tbBtn('S', 'Doorhalen', 'strike', 'text-decoration:line-through;')}
            ${tbBtn('<>', 'Code', 'code', 'font-family:monospace;font-size:0.78rem;')}
          </div>
          <span class="cms-tb-sep" aria-hidden="true"></span>
          <div class="cms-tb-group">
            ${tbBtn('•', 'Opsommingslijst', 'ul')}
            ${tbBtn('1.', 'Genummerde lijst', 'ol')}
            ${tbBtn('❝', 'Citaat', 'quote')}
            ${tbBtn('⊞', 'Tabel invoegen', 'table')}
            ${tbBtn('—', 'Scheidingslijn', 'hr')}
          </div>
          <span class="cms-tb-sep" aria-hidden="true"></span>
          <div class="cms-tb-group">
            <button
              type="button"
              class="cms-tb-btn cms-tb-btn-text"
              title=${t('link_picker.open_btn')}
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${() => this.activeLinkModal.set({ mode: 'markdown', fieldName, blockIdx, scope })}
            >
              🔗 Link
            </button>
            <button
              type="button"
              class="cms-tb-btn cms-tb-btn-text"
              title="Media of bestand invoegen"
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${() =>
                this.activeImageModal.set({
                  fieldName,
                  mode: 'markdown',
                  filterKind: '',
                  blockIdx,
                  scope,
                })}
            >
              📎 Media
            </button>
            ${availableComponents.length > 0
              ? html`
                  <select
                    class="cms-tb-select"
                    aria-label="Insert component"
                    @change=${(e: Event) => {
                      const sel = e.target as HTMLSelectElement;
                      const compName = sel.value;
                      if (compName) {
                        const comp = allComponents.find((c) => c.name === compName);
                        if (comp) {
                          if (compName === 'form') {
                            void this.ensureAvailableFormsLoaded(true);
                          }
                          this.activeComponentInsert.set({
                            fieldName,
                            schema: comp,
                            values: {},
                            blockIdx,
                          });
                        }
                      }
                      sel.value = '';
                    }}
                  >
                    <option value="">🧩 + Component...</option>
                    ${availableComponents.map(
                      (c) => html`<option value=${c.name}>🧩 ${localized(c.label, c.labels) || c.name}</option>`
                    )}
                  </select>
                `
              : ''}
            <button
              type="button"
              class="cms-tb-btn cms-tb-btn-text"
              title=${t('form.add_markdown_block')}
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${() => addMarkdownBlock()}
            >
              ${t('form.add_markdown_block')}
            </button>
          </div>
        </div>

        ${useRaw
          ? html`
              <textarea
                id=${inputId}
                data-md-scope=${scope}
                rows="10"
                ?required=${required}
                .value=${bodyText}
                @input=${(e: Event) => commitChange((e.target as HTMLTextAreaElement).value, true)}
                @dblclick=${(e: MouseEvent) =>
                  this.openComponentAtCursor(e.target as HTMLTextAreaElement, fieldName, blockIdx)}
              ></textarea>
            `
          : html`
              <div class="cms-md-editor-box cms-block-list" id=${inputId}>
                ${visualBlocks.map((item, vIdx) => {
                  const { seg, rawIdx } = item;
                  const bKey = this.blockKey(scope, vIdx);
                  const defaultCollapsed = seg.kind !== 'text';
                  const isCollapsed = this.isBlockCollapsed(scope, vIdx, defaultCollapsed);
                  const isMenuOpen = this.openBlockMenu.get() === bKey;
                  const isDragging = dragState?.scope === scope && dragState.index === vIdx;
                  const isOverBefore =
                    overState?.scope === scope && overState.index === vIdx && overState.position === 'before';
                  const isOverAfter =
                    overState?.scope === scope && overState.index === vIdx && overState.position === 'after';

                  const isComp = seg.kind === 'component';
                  const compSchema = isComp ? allComponents.find((c) => c.name === seg.name) : undefined;
                  const compProps = isComp ? this.parseComponentYamlProps(seg.rawProps) : {};
                  const blockTitle = isComp ? localized(compSchema?.label, compSchema?.labels) || seg.name : t('form.block_markdown');
                  const blockSubtitle = isComp
                    ? this.summarizeComponent(seg.name, compProps)
                    : this.summarizeMarkdownText(seg.raw);
                  const iconKind = isComp ? seg.name : 'markdown';

                  const trimmed = seg.kind === 'text' ? seg.raw.replace(/^\r?\n+/, '').replace(/\r?\n+$/, '') : '';
                  const isEditingText =
                    !isComp && (activeSegIdx === rawIdx || rawIdx === -1 || (!trimmed && visualBlocks.length === 1));

                  return html`
                    <div
                      class="cms-block-card ${isCollapsed ? 'is-collapsed' : 'is-expanded'} ${isDragging ? 'is-dragging' : ''} ${isOverBefore ? 'is-drop-before' : ''} ${isOverAfter ? 'is-drop-after' : ''}"
                      @dragover=${(e: DragEvent) => {
                        const ds = this.draggingBlock.get();
                        if (!ds || ds.scope !== scope) return;
                        e.preventDefault();
                        e.stopPropagation();
                        if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
                        const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
                        const pos: 'before' | 'after' = e.clientY - rect.top < rect.height / 2 ? 'before' : 'after';
                        const cur = this.dragOverBlock.get();
                        if (!cur || cur.scope !== scope || cur.index !== vIdx || cur.position !== pos) {
                          this.dragOverBlock.set({ scope, index: vIdx, position: pos });
                        }
                      }}
                      @dragleave=${(e: DragEvent) => {
                        const ds = this.draggingBlock.get();
                        if (!ds || ds.scope !== scope) return;
                        e.stopPropagation();
                        const related = e.relatedTarget as Node | null;
                        if (related && (e.currentTarget as HTMLElement).contains(related)) return;
                        const cur = this.dragOverBlock.get();
                        if (cur && cur.scope === scope && cur.index === vIdx) {
                          this.dragOverBlock.set(null);
                        }
                      }}
                      @drop=${(e: DragEvent) => {
                        const ds = this.draggingBlock.get();
                        const os = this.dragOverBlock.get();
                        if (!ds || ds.scope !== scope) return;
                        e.preventDefault();
                        e.stopPropagation();
                        const pos = os?.scope === scope && os.index === vIdx ? os.position : 'after';
                        let targetIdx = pos === 'before' ? vIdx : vIdx + 1;
                        if (ds.index < targetIdx) targetIdx -= 1;
                        this.draggingBlock.set(null);
                        this.dragOverBlock.set(null);
                        reorderMdBlocks(ds.index, targetIdx);
                      }}
                      @dragend=${(e: DragEvent) => {
                        e.stopPropagation();
                        this.draggingBlock.set(null);
                        this.dragOverBlock.set(null);
                      }}
                    >
                      <div
                        class="cms-block-header"
                        draggable="true"
                        @dragstart=${(e: DragEvent) => {
                          e.stopPropagation();
                          this.draggingBlock.set({ scope, index: vIdx });
                          this.openBlockMenu.set(null);
                          if (e.dataTransfer) {
                            e.dataTransfer.effectAllowed = 'move';
                            e.dataTransfer.setData('text/plain', String(vIdx));
                          }
                        }}
                        @click=${(e: MouseEvent) => {
                          const target = e.target as HTMLElement | null;
                          if (target?.closest('.cms-block-controls')) return;
                          this.toggleBlockCollapsed(scope, vIdx, defaultCollapsed);
                        }}
                      >
                        <span class="cms-block-grip" title=${t('form.drag_to_reorder')} aria-hidden="true">
                          ${this.renderGripIcon()}
                        </span>
                        <span class="cms-block-icon" aria-hidden="true">${this.renderBlockTypeIcon(iconKind)}</span>
                        <div class="cms-block-heading">
                          <span class="cms-block-title">${blockTitle}</span>
                          ${blockSubtitle ? html`<span class="cms-block-subtitle">${blockSubtitle}</span>` : nothing}
                        </div>
                        <div class="cms-block-controls">
                          ${!isComp && !isCollapsed
                            ? html`
                                <button
                                  type="button"
                                  class="cms-block-icon-btn"
                                  ?disabled=${!this.canUndoMarkdown(scope)}
                                  title=${t('form.undo')}
                                  aria-label=${t('form.undo')}
                                  @mousedown=${(e: Event) => e.preventDefault()}
                                  @click=${(e: Event) => {
                                    e.stopPropagation();
                                    this.undoMarkdown(scope, bodyText, onChange);
                                  }}
                                >
                                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                    <path d="M3 7v6h6"></path>
                                    <path d="M21 17a9 9 0 0 0-9-9 9 9 0 0 0-6 2.3L3 13"></path>
                                  </svg>
                                </button>
                                <button
                                  type="button"
                                  class="cms-block-icon-btn"
                                  ?disabled=${!this.canRedoMarkdown(scope)}
                                  title=${t('form.redo')}
                                  aria-label=${t('form.redo')}
                                  @mousedown=${(e: Event) => e.preventDefault()}
                                  @click=${(e: Event) => {
                                    e.stopPropagation();
                                    this.redoMarkdown(scope, bodyText, onChange);
                                  }}
                                >
                                  <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                                    <path d="M21 7v6h-6"></path>
                                    <path d="M3 17a9 9 0 0 1 9-9 9 9 0 0 1 6 2.3l3 2.7"></path>
                                  </svg>
                                </button>
                              `
                            : nothing}
                          <button
                            type="button"
                            class="cms-block-icon-btn"
                            aria-expanded=${!isCollapsed ? 'true' : 'false'}
                            aria-label=${isCollapsed ? t('form.expand_block') : t('form.collapse_block')}
                            title=${isCollapsed ? t('form.expand_block') : t('form.collapse_block')}
                            @click=${(e: Event) => {
                              e.stopPropagation();
                              this.toggleBlockCollapsed(scope, vIdx, defaultCollapsed);
                            }}
                          >
                            ${this.renderChevronIcon(isCollapsed)}
                          </button>
                          <div class="cms-block-menu-wrap">
                            <button
                              type="button"
                              class="cms-block-icon-btn"
                              aria-haspopup="menu"
                              aria-expanded=${isMenuOpen ? 'true' : 'false'}
                              aria-label=${t('form.block_actions')}
                              title=${t('form.block_actions')}
                              @click=${(e: Event) => {
                                e.stopPropagation();
                                this.openBlockMenu.set(isMenuOpen ? null : bKey);
                              }}
                            >
                              ${this.renderDotsIcon()}
                            </button>
                            ${isMenuOpen
                              ? html`
                                  <div class="cms-block-menu" role="menu">
                                    ${isComp
                                      ? html`
                                          <button
                                            type="button"
                                            role="menuitem"
                                            class="cms-block-menu-item"
                                            @click=${() => {
                                              this.openBlockMenu.set(null);
                                              this.openComponentBlockForEdit(
                                                fieldName,
                                                seg.name,
                                                seg.rawProps,
                                                seg.start,
                                                seg.end,
                                                blockIdx
                                              );
                                            }}
                                          >
                                            ${t('common.edit')}
                                          </button>
                                          <a
                                            role="menuitem"
                                            class="cms-block-menu-item"
                                            style="text-decoration:none;display:block;"
                                            href=${this.componentStudioURL(seg.name)}
                                            @click=${() => this.openBlockMenu.set(null)}
                                          >
                                            ${t('form.open_component')}
                                          </a>
                                          ${seg.name === 'form'
                                            ? (() => {
                                                const formId = String(this.parseComponentYamlProps(seg.rawProps).form_id || '').trim();
                                                return html`
                                                  <a
                                                    role="menuitem"
                                                    class="cms-block-menu-item"
                                                    style="text-decoration:none;display:block;"
                                                    href=${this.formBuilderURL(formId)}
                                                    target="_blank"
                                                    rel="noopener noreferrer"
                                                    @click=${() => this.openBlockMenu.set(null)}
                                                  >
                                                    ${formId ? t('form.open_form') : t('form.manage_forms')} &#8599;
                                                  </a>
                                                `;
                                              })()
                                            : nothing}
                                        `
                                      : nothing}
                                    <button
                                      type="button"
                                      role="menuitem"
                                      class="cms-block-menu-item"
                                      ?disabled=${vIdx === 0}
                                      @click=${() => {
                                        this.openBlockMenu.set(null);
                                        reorderMdBlocks(vIdx, vIdx - 1);
                                      }}
                                    >
                                      ${t('form.move_up')}
                                    </button>
                                    <button
                                      type="button"
                                      role="menuitem"
                                      class="cms-block-menu-item"
                                      ?disabled=${vIdx === visualBlocks.length - 1}
                                      @click=${() => {
                                        this.openBlockMenu.set(null);
                                        reorderMdBlocks(vIdx, vIdx + 1);
                                      }}
                                    >
                                      ${t('form.move_down')}
                                    </button>
                                    <button
                                      type="button"
                                      role="menuitem"
                                      class="cms-block-menu-item"
                                      @click=${() => duplicateMdBlock(vIdx)}
                                    >
                                      ${t('form.duplicate_block')}
                                    </button>
                                    <button
                                      type="button"
                                      role="menuitem"
                                      class="cms-block-menu-item is-danger"
                                      @click=${() => deleteMdBlock(vIdx)}
                                    >
                                      ${t('common.delete')}
                                    </button>
                                  </div>
                                `
                              : nothing}
                          </div>
                        </div>
                      </div>

                      ${!isCollapsed
                        ? html`
                            <div class="cms-block-body">
                              ${isComp
                                ? html`
                                    <div
                                      class="cms-md-comp-preview-body"
                                      role="button"
                                      tabindex="0"
                                      title="Klik om dit component te bewerken"
                                      @click=${() =>
                                        this.openComponentBlockForEdit(
                                          fieldName,
                                          seg.name,
                                          seg.rawProps,
                                          seg.start,
                                          seg.end,
                                          blockIdx
                                        )}
                                      @keydown=${(e: KeyboardEvent) => {
                                        if (e.key === 'Enter' || e.key === ' ') {
                                          e.preventDefault();
                                          this.openComponentBlockForEdit(
                                            fieldName,
                                            seg.name,
                                            seg.rawProps,
                                            seg.start,
                                            seg.end,
                                            blockIdx
                                          );
                                        }
                                      }}
                                    >
                                      <div class="cms-md-comp-preview-inner">
                                        <cms-markdown-renderer .markdown=${seg.raw}></cms-markdown-renderer>
                                      </div>
                                    </div>
                                  `
                                : isEditingText
                                  ? (() => {
                                      const rows = Math.max(4, trimmed.split('\n').length + 1);
                                      const syncTextareaHeight = (ta: HTMLTextAreaElement) => {
                                        if (typeof CSS === 'undefined' || !CSS.supports('field-sizing', 'content')) {
                                          ta.style.height = 'auto';
                                          ta.style.height = `${ta.scrollHeight + 2}px`;
                                        }
                                      };
                                      return html`
                                        <textarea
                                          class="cms-md-text-seg is-editing"
                                          data-md-scope=${scope}
                                          data-seg-idx=${rawIdx}
                                          rows=${rows}
                                          aria-label="${label} deel ${vIdx + 1}"
                                          placeholder="Schrijf hier tekst..."
                                          .value=${trimmed}
                                          @focus=${(e: Event) => {
                                            const ta = e.target as HTMLTextAreaElement;
                                            syncTextareaHeight(ta);
                                            ta.scrollTop = 0;
                                          }}
                                          @input=${(e: Event) => {
                                            const ta = e.target as HTMLTextAreaElement;
                                            syncTextareaHeight(ta);
                                            const val = ta.value;
                                            if (rawIdx === -1) {
                                              if (val) {
                                                const next = bodyText ? `${bodyText.trimEnd()}\n\n${val}` : val;
                                                commitChange(next, true);
                                                this.extraDraftTextScope.set(null);
                                                const updatedSegs = this.parseMarkdownSegments(next);
                                                this.editingTextSeg.set({ scope, rawIdx: updatedSegs.length - 1 });
                                              }
                                              return;
                                            }
                                            const prefix = seg.start > 0 ? '\n\n' : '';
                                            const suffix = seg.end < bodyText.length ? '\n\n' : '';
                                            const next =
                                              bodyText.slice(0, seg.start) +
                                              (val ? prefix + val + suffix : '\n\n') +
                                              bodyText.slice(seg.end);
                                            commitChange(next.replace(/\n{3,}/g, '\n\n'), true);
                                          }}
                                          @blur=${() => {
                                            if (rawIdx === -1) {
                                              if (this.extraDraftTextScope.get() === scope) {
                                                this.extraDraftTextScope.set(null);
                                              }
                                            } else if (
                                              this.editingTextSeg.get()?.scope === scope &&
                                              this.editingTextSeg.get()?.rawIdx === rawIdx
                                            ) {
                                              this.editingTextSeg.set(null);
                                              const latest = this.getMarkdownBody(fieldName, blockIdx);
                                              const cleaned = latest.replace(/\n{3,}/g, '\n\n').trim();
                                              if (cleaned !== latest) {
                                                onChange(cleaned);
                                              }
                                            }
                                          }}
                                        ></textarea>
                                      `;
                                    })()
                                  : html`
                                      <div class="cms-md-rendered-seg-wrap">
                                        <div
                                          class="cms-md-rendered-seg"
                                          role="button"
                                          tabindex="0"
                                          title="Klik om tekst te bewerken"
                                          @click=${() => {
                                            this.editingTextSeg.set({ scope, rawIdx });
                                            requestAnimationFrame(() => {
                                              const el = this.querySelector(
                                                `textarea[data-md-scope="${scope}"][data-seg-idx="${rawIdx}"]`
                                              ) as HTMLTextAreaElement | null;
                                              el?.focus();
                                            });
                                          }}
                                          @keydown=${(e: KeyboardEvent) => {
                                            if (e.key === 'Enter' || e.key === ' ') {
                                              e.preventDefault();
                                              this.editingTextSeg.set({ scope, rawIdx });
                                              requestAnimationFrame(() => {
                                                const el = this.querySelector(
                                                  `textarea[data-md-scope="${scope}"][data-seg-idx="${rawIdx}"]`
                                                ) as HTMLTextAreaElement | null;
                                                el?.focus();
                                              });
                                            }
                                          }}
                                        >
                                          ${trimmed
                                            ? html`<div class="cms-md-rendered-inner"><cms-markdown-renderer .markdown=${trimmed}></cms-markdown-renderer></div>`
                                            : html`<span class="muted" style="font-size:0.88rem;">Klik om tekst toe te voegen...</span>`}
                                        </div>
                                        <button
                                          type="button"
                                          class="btn btn-sm btn-secondary cms-md-seg-edit-btn"
                                          title="Tekst bewerken"
                                          aria-label="Tekst bewerken"
                                          @click=${() => {
                                            this.editingTextSeg.set({ scope, rawIdx });
                                            requestAnimationFrame(() => {
                                              const el = this.querySelector(
                                                `textarea[data-md-scope="${scope}"][data-seg-idx="${rawIdx}"]`
                                              ) as HTMLTextAreaElement | null;
                                              el?.focus();
                                            });
                                          }}
                                        >
                                          ✏️
                                        </button>
                                      </div>
                                    `}
                            </div>
                          `
                        : nothing}
                    </div>
                  `;
                })}

              </div>
            `}
      </div>
    `;
  }

  private renderField(field: SchemaField) {
    const values = this.formValues.get();
    const val = values[field.name];

    const fieldLabel = localized(field.label, field.labels) || field.name;
    const fieldPlaceholder = localized(field.placeholder, field.placeholders);

    switch (field.type) {
      case 'text':
        return html`
          <div class="field-group">
            <label for="f-${field.name}">${fieldLabel}</label>
            <input
              id="f-${field.name}"
              type="text"
              ?required=${field.required}
              placeholder=${fieldPlaceholder}
              .value=${String(val ?? '')}
              @input=${(e: Event) => this.setFieldValue(field.name, (e.target as HTMLInputElement).value)}
            />
          </div>
        `;

      case 'textarea':
        return html`
          <div class="field-group">
            <label for="f-${field.name}">${fieldLabel}</label>
            <textarea
              id="f-${field.name}"
              rows="3"
              ?required=${field.required}
              placeholder=${fieldPlaceholder}
              .value=${String(val ?? '')}
              @input=${(e: Event) => this.setFieldValue(field.name, (e.target as HTMLTextAreaElement).value)}
            ></textarea>
          </div>
        `;

      case 'boolean':
        return html`
          <div class="field-group">
            <label style="display:inline-flex;align-items:center;gap:0.5rem;cursor:pointer;">
              <input
                id="f-${field.name}"
                type="checkbox"
                .checked=${val === true || val === 'true'}
                @change=${(e: Event) => this.setFieldValue(field.name, (e.target as HTMLInputElement).checked)}
              />
              <span>${fieldLabel}</span>
            </label>
          </div>
        `;

      case 'component': {
        const compDef = (componentsSignal.get() || []).find((c) => c.name === field.component);
        if (!compDef) {
          return nothing;
        }
        const compObj: Record<string, any> =
          val && typeof val === 'object' && !Array.isArray(val) ? { ...(val as Record<string, any>) } : {};
        const setNested = (subKey: string, subVal: any) => {
          this.setFieldValue(field.name, { ...compObj, [subKey]: subVal });
        };
        const isSEO = field.component === 'seo' || field.name === 'seo';
        const seoTitle = String(compObj.meta_title ?? '').trim();
        const seoDesc = String(compObj.meta_description ?? '').trim();
        const seoComplete = Boolean(seoTitle && seoDesc);
        const previewTitle = seoTitle || String(values.title ?? '').trim() || 'Page Title';
        const previewUrl = String(compObj.canonical_url || values.url || '/').trim();
        const previewDesc = seoDesc || String(values.summary ?? '').trim() || t('seo.preview_fallback_desc');
        const nestedDesc = localized(compDef.description, compDef.descriptions);

        return html`
          <details class="field-group cms-component-fieldset ${isSEO ? 'cms-seo-card' : ''}" ?open=${isSEO}>
            <summary class="cms-component-summary">
              <span class="cms-component-summary-title">
                ${isSEO ? html`<span aria-hidden="true">🔍</span>` : nothing}
                <span>${localized(field.label || compDef.label, field.labels ?? compDef.labels) || compDef.name}</span>
              </span>
              ${isSEO
                ? html`<span class="cms-seo-status ${seoComplete ? 'is-complete' : 'is-recommended'}">
                    ${seoComplete ? `✓ ${t('seo.badge_complete')}` : `★ ${t('seo.badge_recommended')}`}
                  </span>`
                : nothing}
            </summary>

            ${isSEO
              ? html`
                  <div class="cms-seo-callout" role="note">
                    <strong>${t('seo.importance_title')}</strong>
                    <p>${t('seo.importance_body')}</p>
                  </div>
                  <div class="cms-seo-preview" aria-label=${t('seo.preview_label')}>
                    <div class="cms-seo-preview-label">${t('seo.preview_label')}</div>
                    <div class="cms-seo-preview-title">${previewTitle}</div>
                    <div class="cms-seo-preview-url">${previewUrl}</div>
                    <div class="cms-seo-preview-desc">${previewDesc}</div>
                  </div>
                `
              : nestedDesc
                ? html`<p class="muted" style="font-size:0.85rem;margin:0.5rem 0 0.75rem;">${nestedDesc}</p>`
                : nothing}

            <div class="cms-component-fields">
              ${(compDef.fields ?? []).map((sf) => {
                const subId = `f-${field.name}-${sf.name}`;
                const subVal = compObj[sf.name];
                const sfLabel = localized(sf.label, sf.labels) || sf.name;
                const sfPlaceholder = localized(sf.placeholder, sf.placeholders);
                const charLen = String(subVal ?? '').trim().length;
                const charLimit = isSEO && sf.name === 'meta_title' ? 60 : isSEO && sf.name === 'meta_description' ? 160 : 0;
                if (sf.type === 'boolean') {
                  return html`
                    <label for=${subId} style="display:inline-flex;align-items:center;gap:0.5rem;cursor:pointer;">
                      <input
                        id=${subId}
                        type="checkbox"
                        .checked=${subVal === true || subVal === 'true'}
                        @change=${(e: Event) => setNested(sf.name, (e.target as HTMLInputElement).checked)}
                      />
                      <span>${sfLabel}</span>
                    </label>
                  `;
                }
                if (sf.type === 'textarea') {
                  return html`
                    <div>
                      <div class="cms-seo-field-header">
                        <label for=${subId}>${sfLabel}</label>
                        ${charLimit > 0
                          ? html`<span class="cms-seo-char-count ${charLen > charLimit ? 'is-over' : ''}">${t('seo.chars_count', { count: charLen, max: charLimit })}</span>`
                          : nothing}
                      </div>
                      <textarea
                        id=${subId}
                        rows="3"
                        ?required=${sf.required}
                        placeholder=${sfPlaceholder}
                        .value=${String(subVal ?? '')}
                        @input=${(e: Event) => setNested(sf.name, (e.target as HTMLTextAreaElement).value)}
                      ></textarea>
                    </div>
                  `;
                }
                return html`
                  <div>
                    <div class="cms-seo-field-header">
                      <label for=${subId}>${sfLabel}</label>
                      ${charLimit > 0
                        ? html`<span class="cms-seo-char-count ${charLen > charLimit ? 'is-over' : ''}">${t('seo.chars_count', { count: charLen, max: charLimit })}</span>`
                        : nothing}
                    </div>
                    <input
                      id=${subId}
                      type="text"
                      ?required=${sf.required}
                      placeholder=${sfPlaceholder}
                      .value=${String(subVal ?? '')}
                      @input=${(e: Event) => setNested(sf.name, (e.target as HTMLInputElement).value)}
                    />
                  </div>
                `;
              })}
            </div>
          </details>
        `;
      }

      case 'select': {
        const strVal = String(val ?? '');
        const hasOption = (field.options ?? []).some((opt) => opt.value === strVal);
        return html`
          <div class="field-group">
            <label for="f-${field.name}">${fieldLabel}</label>
            <select
              id="f-${field.name}"
              ?required=${field.required}
              .value=${strVal}
              @change=${(e: Event) => {
                const nextVal = (e.target as HTMLSelectElement).value;
                if (field.name === 'lang') {
                  void this.onLangSwitch(nextVal);
                } else {
                  this.setFieldValue(field.name, nextVal);
                }
              }}
            >
              <option value="">-- Select --</option>
              ${(field.options ?? []).map(
                (opt) => html`<option value=${opt.value} ?selected=${strVal === opt.value}>${this.optionLabel(opt)}</option>`
              )}
              ${field.name === 'lang' && strVal && !hasOption
                ? html`<option value=${strVal} selected>${strVal.toUpperCase()}</option>`
                : nothing}
            </select>
          </div>
        `;
      }

      case 'radio':
        return html`
          <div class="field-group">
            <label>${fieldLabel}</label>
            <div class="tag-list">
              ${(field.options ?? []).map(
                (opt) => html`
                  <label>
                    <input
                      type="radio"
                      name=${field.name}
                      value=${opt.value}
                      .checked=${String(val) === String(opt.value)}
                      @change=${() =>
                        this.setFieldValue(
                          field.name,
                          opt.value === 'true' ? true : opt.value === 'false' ? false : opt.value
                        )}
                    />
                    ${this.optionLabel(opt)}
                  </label>
                `
              )}
            </div>
          </div>
        `;

      case 'multiselect': {
        const selected = Array.isArray(val) ? (val as string[]) : [];
        return html`
          <div class="field-group">
            <label>${fieldLabel}</label>
            <div class="tag-list">
              ${(field.options ?? []).map(
                (opt) => html`
                  <label class="tag">
                    <input
                      type="checkbox"
                      .checked=${selected.includes(opt.value)}
                      @change=${(e: Event) =>
                        this.toggleMultiValue(field.name, opt.value, (e.target as HTMLInputElement).checked)}
                    />
                    ${this.optionLabel(opt)}
                  </label>
                `
              )}
            </div>
          </div>
        `;
      }

      case 'image': {
        const img = val as ImageValue | undefined;
        const hasImg = img && img.base;
        return html`
          <div class="field-group media-field-group">
            <label>${fieldLabel}</label>
            ${hasImg
              ? html`
                  <div class="media-selected-preview">
                    <img
                      class="media-preview-img"
                      src="${img.base}/${img.widths?.includes(768) ? 768 : img.widths?.includes(400) ? 400 : img.widths?.find((w) => w >= 200) ?? img.widths?.[img.widths.length - 1] ?? 768}w.webp"
                      alt="${img.alt || ''}"
                      loading="lazy"
                    />
                    <div class="media-preview-details">
                      <strong>${img.base.replace(/^\/static\/uploads\//, '')}</strong>
                      <div class="media-widths-row" style="margin:0.25rem 0;">
                        ${(img.widths || [400]).map((w) => html`<span class="badge media-width-badge">${w}w</span>`)}
                      </div>
                      <div style="margin-top:0.4rem;">
                        <label style="font-size:0.8rem;color:var(--muted);display:block;">Alt tekst:</label>
                        <input
                          type="text"
                          style="font-size:0.85rem;padding:0.25rem 0.5rem;width:100%;max-width:320px;"
                          .value=${img.alt || ''}
                          @input=${(e: Event) =>
                            this.setFieldValue(field.name, {
                              ...img,
                              alt: (e.target as HTMLInputElement).value,
                            })}
                        />
                      </div>
                      <div style="display:flex;gap:0.5rem;margin-top:0.5rem;">
                        <button
                          type="button"
                          class="btn btn-sm btn-secondary"
                          @click=${() =>
                            this.activeImageModal.set({
                              fieldName: field.name,
                            })}
                        >
                          Kies andere afbeelding
                        </button>
                        <button
                          type="button"
                          class="btn btn-sm btn-secondary"
                          style="color:#dc2626;"
                          @click=${() => this.setFieldValue(field.name, null)}
                        >
                          Verwijder afbeelding
                        </button>
                      </div>
                    </div>
                  </div>
                `
              : html`
                  <div class="media-empty-picker">
                    <button
                      type="button"
                      class="btn btn-secondary"
                      @click=${() =>
                        this.activeImageModal.set({
                          fieldName: field.name,
                        })}
                    >
                      🖼️ Kies afbeelding uit Media Library
                    </button>
                    <p class="muted" style="margin-top:0.35rem;font-size:0.85rem;">
                      Selecteer een bestaande foto of upload een nieuwe met automatische WebAssembly WebP conversie.
                    </p>
                  </div>
                `}
          </div>
        `;
      }

      case 'file':
      case 'media': {
        const fileVal = val as FileValue | string | undefined;
        const fObj: FileValue | null =
          typeof fileVal === 'string' && fileVal
            ? { url: fileVal, filename: fileVal.split('/').pop() || fileVal, title: fileVal.split('/').pop() || '' }
            : fileVal && typeof fileVal === 'object' && fileVal.url
              ? fileVal
              : null;
        const filterKind: '' | 'file' = field.type === 'file' ? 'file' : '';
        return html`
          <div class="field-group media-field-group">
            <label>${fieldLabel}</label>
            ${fObj
              ? html`
                  <div class="media-selected-preview">
                    <div class="media-doc-thumb" style="width:90px;height:90px;border-radius:var(--radius);border:1px solid var(--border);flex-shrink:0;">
                      <span style="font-size:2rem;" aria-hidden="true">📄</span>
                      <span class="badge media-doc-ext">${(fObj.filename || fObj.url).split('.').pop()?.toUpperCase() || 'FILE'}</span>
                    </div>
                    <div class="media-preview-details">
                      <strong>
                        <a href=${fObj.url} target="_blank" rel="noopener">${fObj.filename || fObj.url}</a>
                      </strong>
                      <small class="muted">${fObj.url}</small>
                      <div style="margin-top:0.4rem;">
                        <label style="font-size:0.8rem;color:var(--muted);display:block;">Titel / Linktekst:</label>
                        <input
                          type="text"
                          style="font-size:0.85rem;padding:0.25rem 0.5rem;width:100%;max-width:320px;"
                          .value=${fObj.title || fObj.filename || ''}
                          @input=${(e: Event) =>
                            this.setFieldValue(field.name, {
                              ...fObj,
                              title: (e.target as HTMLInputElement).value,
                            })}
                        />
                      </div>
                      <div style="display:flex;gap:0.5rem;margin-top:0.5rem;">
                        <button
                          type="button"
                          class="btn btn-sm btn-secondary"
                          @click=${() =>
                            this.activeImageModal.set({
                              fieldName: field.name,
                              mode: 'file',
                              filterKind,
                            })}
                        >
                          Kies ander bestand
                        </button>
                        <button
                          type="button"
                          class="btn btn-sm btn-secondary"
                          style="color:#dc2626;"
                          @click=${() => this.setFieldValue(field.name, null)}
                        >
                          Verwijder bestand
                        </button>
                      </div>
                    </div>
                  </div>
                `
              : html`
                  <div class="media-empty-picker">
                    <button
                      type="button"
                      class="btn btn-secondary"
                      @click=${() =>
                        this.activeImageModal.set({
                          fieldName: field.name,
                          mode: 'file',
                          filterKind,
                        })}
                    >
                      📎 Kies bestand uit Media Library
                    </button>
                    <p class="muted" style="margin-top:0.35rem;font-size:0.85rem;">
                      Selecteer een bestaand document (PDF, DOCX, XLSX, ...) of upload een nieuw bestand.
                    </p>
                  </div>
                `}
          </div>
        `;
      }

      case 'markdown': {
        return this.renderMarkdownEditor({
          fieldName: field.name,
          label: fieldLabel,
          required: field.required,
          allowedComponents: field.components,
          bodyText: this.bodyValue.get(),
          onChange: (next) => this.bodyValue.set(next),
          scope: `md:${field.name}`,
          inputId: `f-${field.name}`,
        });
      }

      case 'blocks': {
        const blocks = Array.isArray(val) ? (val as ContentBlock[]) : [];
        const scope = `blk:${field.name}`;
        const updateBlocks = (next: ContentBlock[]) => this.setFieldValue(field.name, next);
        const reorderBlocks = (fromIdx: number, toIdx: number) => {
          if (fromIdx === toIdx || fromIdx < 0 || toIdx < 0 || toIdx >= blocks.length) return;
          const copy = [...blocks];
          const [item] = copy.splice(fromIdx, 1);
          copy.splice(toIdx, 0, item);
          updateBlocks(copy);
          this.reorderCollapsed(scope, blocks.length, fromIdx, toIdx);
        };
        const duplicateBlock = (idx: number) => {
          const copy = [...blocks];
          copy.splice(idx + 1, 0, { ...blocks[idx] });
          updateBlocks(copy);
          this.remapCollapsedForScope(scope, blocks.length, (i) => (i > idx ? i + 1 : i));
          this.openBlockMenu.set(null);
        };
        const deleteBlock = (idx: number) => {
          updateBlocks(blocks.filter((_, i) => i !== idx));
          this.remapCollapsedForScope(scope, blocks.length, (i) => (i === idx ? null : i > idx ? i - 1 : i));
          this.openBlockMenu.set(null);
        };
        const updateBlockProp = (idx: number, key: keyof ContentBlock, v: string) => {
          const copy = blocks.map((b, i) => (i === idx ? { ...b, [key]: v } : b));
          updateBlocks(copy);
        };
        const addBlock = (typeVal: string) => {
          if (!typeVal) return;
          const nextOverrides = new Map(this.blockCollapseOverrides.get());
          nextOverrides.set(this.blockKey(scope, blocks.length), false);
          this.blockCollapseOverrides.set(nextOverrides);
          updateBlocks([...blocks, { type: typeVal as ContentBlock['type'], heading: '' }]);
        };

        const blockDefaults = blocks.map((b) => b.type !== 'rich_text');
        const allCollapsed = this.areAllBlocksCollapsed(scope, blockDefaults);
        const dragState = this.draggingBlock.get();
        const overState = this.dragOverBlock.get();

        return html`
          <div class="field-group" id="f-${field.name}">
            <div style="display:flex;justify-content:space-between;align-items:center;gap:0.5rem;flex-wrap:wrap;margin-bottom:0.4rem;">
              <label style="margin:0;">${fieldLabel}</label>
              ${blocks.length > 0
                ? html`
                    <button
                      type="button"
                      class="btn btn-sm btn-secondary"
                      style="font-size:0.8rem;"
                      @click=${() => this.setAllBlocksCollapsed(scope, blocks.length, !allCollapsed)}
                    >
                      ${allCollapsed ? t('form.expand_all') : t('form.collapse_all')}
                    </button>
                  `
                : nothing}
            </div>
            <div class="cms-block-list">
              ${blocks.map((blk, idx) => {
                const bKey = this.blockKey(scope, idx);
                const defaultCollapsed = blk.type !== 'rich_text';
                const isCollapsed = this.isBlockCollapsed(scope, idx, defaultCollapsed);
                const isMenuOpen = this.openBlockMenu.get() === bKey;
                const isDragging = dragState?.scope === scope && dragState.index === idx;
                const isOverBefore =
                  overState?.scope === scope && overState.index === idx && overState.position === 'before';
                const isOverAfter =
                  overState?.scope === scope && overState.index === idx && overState.position === 'after';
                const optMatch = (field.options ?? []).find((o) => o.value === blk.type);
                const blockTitle = optMatch ? this.optionLabel(optMatch) : blk.type;
                const blockSubtitle = blk.heading || blk.subheading || (blk.body ? this.summarizeMarkdownText(blk.body) : '');

                return html`
                  <div
                    class="cms-block-card ${isCollapsed ? 'is-collapsed' : 'is-expanded'} ${isDragging ? 'is-dragging' : ''} ${isOverBefore ? 'is-drop-before' : ''} ${isOverAfter ? 'is-drop-after' : ''}"
                    @dragover=${(e: DragEvent) => {
                      const ds = this.draggingBlock.get();
                      if (!ds || ds.scope !== scope) return;
                      e.preventDefault();
                      if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
                      const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
                      const pos: 'before' | 'after' = e.clientY - rect.top < rect.height / 2 ? 'before' : 'after';
                      const cur = this.dragOverBlock.get();
                      if (!cur || cur.scope !== scope || cur.index !== idx || cur.position !== pos) {
                        this.dragOverBlock.set({ scope, index: idx, position: pos });
                      }
                    }}
                    @dragleave=${(e: DragEvent) => {
                      const related = e.relatedTarget as Node | null;
                      if (related && (e.currentTarget as HTMLElement).contains(related)) return;
                      const cur = this.dragOverBlock.get();
                      if (cur && cur.scope === scope && cur.index === idx) {
                        this.dragOverBlock.set(null);
                      }
                    }}
                    @drop=${(e: DragEvent) => {
                      const ds = this.draggingBlock.get();
                      const os = this.dragOverBlock.get();
                      if (!ds || ds.scope !== scope) return;
                      e.preventDefault();
                      const pos = os?.scope === scope && os.index === idx ? os.position : 'after';
                      let targetIdx = pos === 'before' ? idx : idx + 1;
                      if (ds.index < targetIdx) targetIdx -= 1;
                      this.draggingBlock.set(null);
                      this.dragOverBlock.set(null);
                      reorderBlocks(ds.index, targetIdx);
                    }}
                    @dragend=${() => {
                      this.draggingBlock.set(null);
                      this.dragOverBlock.set(null);
                    }}
                  >
                    <div
                      class="cms-block-header"
                      draggable="true"
                      @dragstart=${(e: DragEvent) => {
                        this.draggingBlock.set({ scope, index: idx });
                        this.openBlockMenu.set(null);
                        if (e.dataTransfer) {
                          e.dataTransfer.effectAllowed = 'move';
                          e.dataTransfer.setData('text/plain', String(idx));
                        }
                      }}
                      @click=${(e: MouseEvent) => {
                        const target = e.target as HTMLElement | null;
                        if (target?.closest('.cms-block-controls')) return;
                        this.toggleBlockCollapsed(scope, idx, defaultCollapsed);
                      }}
                    >
                      <span class="cms-block-grip" title=${t('form.drag_to_reorder')} aria-hidden="true">
                        ${this.renderGripIcon()}
                      </span>
                      <span class="cms-block-icon" aria-hidden="true">${this.renderBlockTypeIcon(blk.type)}</span>
                      <div class="cms-block-heading">
                        <span class="cms-block-title">${blockTitle}</span>
                        ${blockSubtitle ? html`<span class="cms-block-subtitle">${blockSubtitle}</span>` : nothing}
                      </div>
                      <div class="cms-block-controls">
                        <button
                          type="button"
                          class="cms-block-icon-btn"
                          aria-expanded=${!isCollapsed ? 'true' : 'false'}
                          aria-label=${isCollapsed ? t('form.expand_block') : t('form.collapse_block')}
                          title=${isCollapsed ? t('form.expand_block') : t('form.collapse_block')}
                          @click=${(e: Event) => {
                            e.stopPropagation();
                            this.toggleBlockCollapsed(scope, idx, defaultCollapsed);
                          }}
                        >
                          ${this.renderChevronIcon(isCollapsed)}
                        </button>
                        <div class="cms-block-menu-wrap">
                          <button
                            type="button"
                            class="cms-block-icon-btn"
                            aria-haspopup="menu"
                            aria-expanded=${isMenuOpen ? 'true' : 'false'}
                            aria-label=${t('form.block_actions')}
                            title=${t('form.block_actions')}
                            @click=${(e: Event) => {
                              e.stopPropagation();
                              this.openBlockMenu.set(isMenuOpen ? null : bKey);
                            }}
                          >
                            ${this.renderDotsIcon()}
                          </button>
                          ${isMenuOpen
                            ? html`
                                <div class="cms-block-menu" role="menu">
                                  <button
                                    type="button"
                                    role="menuitem"
                                    class="cms-block-menu-item"
                                    ?disabled=${idx === 0}
                                    @click=${() => {
                                      this.openBlockMenu.set(null);
                                      reorderBlocks(idx, idx - 1);
                                    }}
                                  >
                                    ${t('form.move_up')}
                                  </button>
                                  <button
                                    type="button"
                                    role="menuitem"
                                    class="cms-block-menu-item"
                                    ?disabled=${idx === blocks.length - 1}
                                    @click=${() => {
                                      this.openBlockMenu.set(null);
                                      reorderBlocks(idx, idx + 1);
                                    }}
                                  >
                                    ${t('form.move_down')}
                                  </button>
                                  <a
                                    role="menuitem"
                                    class="cms-block-menu-item"
                                    style="text-decoration:none;display:block;"
                                    href="/admin/templates/?file=${encodeURIComponent(`blocks/${blk.type}.html`)}"
                                  >
                                    ${t('form.edit_block_template')}
                                  </a>
                                  <button
                                    type="button"
                                    role="menuitem"
                                    class="cms-block-menu-item"
                                    @click=${() => duplicateBlock(idx)}
                                  >
                                    ${t('form.duplicate_block')}
                                  </button>
                                  <button
                                    type="button"
                                    role="menuitem"
                                    class="cms-block-menu-item is-danger"
                                    @click=${() => deleteBlock(idx)}
                                  >
                                    ${t('common.delete')}
                                  </button>
                                </div>
                              `
                            : nothing}
                        </div>
                      </div>
                    </div>

                    ${!isCollapsed
                      ? html`
                          <div class="cms-block-body cms-block-body-padded">
                            <div class="field-group">
                              <label>Heading</label>
                              <input
                                type="text"
                                .value=${blk.heading ?? ''}
                                @input=${(e: Event) =>
                                  updateBlockProp(idx, 'heading', (e.target as HTMLInputElement).value)}
                              />
                            </div>
                            ${blk.type !== 'rich_text'
                              ? html`
                                  <div class="field-group">
                                    <label>Subheading</label>
                                    <input
                                      type="text"
                                      .value=${blk.subheading ?? ''}
                                      @input=${(e: Event) =>
                                        updateBlockProp(idx, 'subheading', (e.target as HTMLInputElement).value)}
                                    />
                                  </div>
                                `
                              : nothing}
                            ${!['hero', 'news_grid'].includes(blk.type)
                              ? this.renderMarkdownEditor({
                                  fieldName: field.name,
                                  label: 'Markdown Body',
                                  bodyText: blk.body ?? '',
                                  onChange: (next) => updateBlockProp(idx, 'body', next),
                                  scope: `md:${field.name}:blk:${idx}`,
                                  inputId: `f-${field.name}-blk-${idx}`,
                                  blockIdx: idx,
                                })
                              : nothing}
                          </div>
                        `
                      : nothing}
                  </div>
                `;
              })}
            </div>
            <div style="display:flex;gap:0.5rem;margin-top:0.65rem;flex-wrap:wrap;align-items:center;">
              <select
                aria-label="Add section block"
                style="flex:1;min-width:220px;"
                @change=${(e: Event) => {
                  const sel = e.target as HTMLSelectElement;
                  addBlock(sel.value);
                  sel.value = '';
                }}
              >
                <option value="">+ Add Section Block...</option>
                ${(field.options ?? []).map((opt) => html`<option value=${opt.value}>${localized(opt.label, opt.labels) || opt.value}</option>`)}
              </select>
              <a class="btn btn-sm btn-secondary" href="/admin/templates/?new_block=1">
                ${t('form.manage_section_blocks')}
              </a>
            </div>
          </div>
        `;
      }

      default:
        return html``;
    }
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
    const targetSlug = baseSlug.endsWith(`-${lang}`) ? baseSlug : `${baseSlug}-${lang}`;
    const frontmatter = { ...values, lang };

    this.previewOpen.set(true);
    this.previewLoading.set(true);
    this.previewError.set('');
    this.previewRoute.set('');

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
        return;
      }
      this.previewHtml.set(String(data.html || ''));
      this.previewRoute.set(String(data.route || ''));
    } catch {
      this.previewError.set(t('form.preview_live_error'));
      this.previewHtml.set('');
    } finally {
      this.previewLoading.set(false);
    }
  }

  private openPreviewInNewTab() {
    const raw = this.previewHtml.get();
    if (!raw) return;
    const baseTag = `<base href="${window.location.origin}/">`;
    const htmlWithBase = /<head[^>]*>/i.test(raw)
      ? raw.replace(/<head[^>]*>/i, (m) => `${m}${baseTag}`)
      : `${baseTag}${raw}`;
    const blob = new Blob([htmlWithBase], { type: 'text/html; charset=utf-8' });
    const url = URL.createObjectURL(blob);
    window.open(url, '_blank', 'noopener,noreferrer');
    setTimeout(() => URL.revokeObjectURL(url), 60_000);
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

              ${visibleFields.map((f) => this.renderField(f))}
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
                    : `${schema.folder.replace(/\/+$/, '')}/${this.slugInput.get().trim()}${this.selectedLang.get() ? `-${this.selectedLang.get()}` : ''}.md`}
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
                ${this.renderComponentInsertModal()}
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
                        ?disabled=${loading || !htmlContent}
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
                      : html`
                          <div class="cms-live-preview-stage">
                            <iframe
                              class="cms-live-preview-frame"
                              title=${t('form.preview_live_title')}
                              sandbox="allow-scripts allow-same-origin allow-forms allow-popups"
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
