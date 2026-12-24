import { html, nothing } from 'lit';
import type { Signal } from '@lit-labs/signals';
import { componentsSignal } from '../../stores/cms-store';
import { localized, t } from '../../stores/admin-i18n';
import '../../components/cms-markdown-renderer/cms-markdown-renderer';
import {
  parseComponentYamlProps,
  parseMarkdownSegments,
  summarizeComponent,
  summarizeMarkdownText,
  type MarkdownFormatKind,
} from './markdown-segments';
import {
  renderBlockTypeIcon,
  renderChevronIcon,
  renderDotsIcon,
  renderGripIcon,
} from './form-icons';
import type {
  ActiveComponentInsert,
  ActiveImageModalState,
  ActiveLinkModalState,
} from './component-modal-view';

export interface MarkdownEditorOptions {
  fieldName: string;
  label: string;
  required?: boolean;
  allowedComponents?: string[];
  bodyText: string;
  onChange: (next: string) => void;
  scope: string;
  inputId: string;
  blockIdx?: number;
}

export interface MarkdownEditorHost {
  activeComponentInsert: Signal.State<ActiveComponentInsert | null>;
  activeImageModal: Signal.State<ActiveImageModalState | null>;
  activeLinkModal: Signal.State<ActiveLinkModalState>;
  editingTextSeg: Signal.State<{ scope: string; rawIdx: number } | null>;
  extraDraftTextScope: Signal.State<string | null>;
  blockCollapseOverrides: Signal.State<Map<string, boolean>>;
  openBlockMenu: Signal.State<string | null>;
  draggingBlock: Signal.State<{ scope: string; index: number } | null>;
  dragOverBlock: Signal.State<{ scope: string; index: number; position: 'before' | 'after' } | null>;
  getMarkdownBody(fieldName: string, blockIdx?: number): string;
  querySelector(selectors: string): Element | null;
  recordMarkdownHistory(scope: string, prev: string, next: string, coalesce?: boolean): void;
  canUndoMarkdown(scope: string): boolean;
  canRedoMarkdown(scope: string): boolean;
  undoMarkdown(scope: string, current: string, onChange: (next: string) => void): void;
  redoMarkdown(scope: string, current: string, onChange: (next: string) => void): void;
  onMarkdownUndoRedoKeydown(e: KeyboardEvent, scope: string, current: string, onChange: (next: string) => void): void;
  isRawMarkdownScope(scope: string): boolean;
  toggleRawMarkdownScope(scope: string): void;
  blockKey(scope: string, idx: number): string;
  isBlockCollapsed(scope: string, idx: number, defaultCollapsed?: boolean): boolean;
  toggleBlockCollapsed(scope: string, idx: number, defaultCollapsed?: boolean): void;
  setAllBlocksCollapsed(scope: string, count: number, collapsed: boolean): void;
  areAllBlocksCollapsed(scope: string, defaults: boolean[]): boolean;
  remapCollapsedForScope(scope: string, count: number, mapOldToNew: (oldIdx: number) => number | null): void;
  reorderCollapsed(scope: string, count: number, fromIdx: number, toIdx: number): void;
  applyMarkdownFormat(fieldName: string, kind: MarkdownFormatKind, scope?: string, blockIdx?: number): void;
  ensureAvailableFormsLoaded(force?: boolean): Promise<void>;
  openComponentBlockForEdit(fieldName: string, name: string, rawProps: string, start: number, end: number, blockIdx?: number): void;
  openComponentAtCursor(ta: HTMLTextAreaElement, fieldName: string, blockIdx?: number): void;
  formBuilderURL(formId?: string): string;
  componentStudioURL(compName: string): string;
}

export function renderMarkdownEditor(host: MarkdownEditorHost, opts: MarkdownEditorOptions) {
    const { fieldName, label, required, allowedComponents, bodyText, onChange, scope, inputId, blockIdx } = opts;
    const allComponents = componentsSignal.get() || [];
    const allowedComponentNames = allowedComponents && allowedComponents.length > 0 ? allowedComponents : null;
    const availableComponents = allowedComponentNames
      ? allComponents.filter((c) => allowedComponentNames.includes(c.name))
      : allComponents;

    const rawSegments = parseMarkdownSegments(bodyText);
    const useRaw = host.isRawMarkdownScope(scope);
    const editingSeg = host.editingTextSeg.get();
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
      host.extraDraftTextScope.get() === scope &&
      (visualBlocks.length === 0 || visualBlocks[visualBlocks.length - 1].seg.kind === 'component')
    ) {
      visualBlocks.push({
        seg: { kind: 'text', raw: '', start: bodyText.length, end: bodyText.length },
        rawIdx: -1,
      });
    }

    const commitChange = (next: string, coalesce = false) => {
      host.recordMarkdownHistory(scope, bodyText, next, coalesce);
      onChange(next);
    };

    const reorderMdBlocks = (fromIdx: number, toIdx: number) => {
      if (fromIdx === toIdx || fromIdx < 0 || toIdx < 0 || toIdx >= visualBlocks.length) return;
      const items = visualBlocks.map((v) => v.seg.raw.trim());
      const [moved] = items.splice(fromIdx, 1);
      items.splice(toIdx, 0, moved);
      commitChange(items.filter(Boolean).join('\n\n'), false);
      host.reorderCollapsed(scope, visualBlocks.length, fromIdx, toIdx);
      if (host.editingTextSeg.get()?.scope === scope) host.editingTextSeg.set(null);
      if (host.extraDraftTextScope.get() === scope) host.extraDraftTextScope.set(null);
    };

    const duplicateMdBlock = (idx: number) => {
      const items = visualBlocks.map((v) => v.seg.raw.trim());
      items.splice(idx + 1, 0, items[idx]);
      commitChange(items.filter(Boolean).join('\n\n'), false);
      host.remapCollapsedForScope(scope, visualBlocks.length, (i) => (i > idx ? i + 1 : i));
      host.openBlockMenu.set(null);
    };

    const deleteMdBlock = (idx: number) => {
      if (visualBlocks[idx]?.rawIdx === -1) {
        if (host.extraDraftTextScope.get() === scope) host.extraDraftTextScope.set(null);
        host.openBlockMenu.set(null);
        return;
      }
      const items = visualBlocks.map((v) => v.seg.raw.trim()).filter((_, i) => i !== idx);
      commitChange(items.filter(Boolean).join('\n\n'), false);
      host.remapCollapsedForScope(scope, visualBlocks.length, (i) => (i === idx ? null : i > idx ? i - 1 : i));
      if (host.editingTextSeg.get()?.scope === scope) host.editingTextSeg.set(null);
      host.openBlockMenu.set(null);
    };

    const blockDefaults = visualBlocks.map((v) => v.seg.kind !== 'text');
    const allCollapsed = host.areAllBlocksCollapsed(scope, blockDefaults);
    const dragState = host.draggingBlock.get();
    const overState = host.dragOverBlock.get();

    const addMarkdownBlock = () => {
      if (host.isRawMarkdownScope(scope)) {
        host.toggleRawMarkdownScope(scope);
      }
      if (visualBlocks.length > 0 && visualBlocks[visualBlocks.length - 1].seg.kind === 'text') {
        const lastIdx = visualBlocks.length - 1;
        const nextOverrides = new Map(host.blockCollapseOverrides.get());
        nextOverrides.set(host.blockKey(scope, lastIdx), false);
        host.blockCollapseOverrides.set(nextOverrides);
        const lastRawIdx = visualBlocks[lastIdx].rawIdx;
        host.editingTextSeg.set({ scope, rawIdx: lastRawIdx });
        requestAnimationFrame(() => {
          const el = host.querySelector(
            `textarea[data-md-scope="${scope}"][data-seg-idx="${lastRawIdx}"]`
          ) as HTMLTextAreaElement | null;
          el?.focus();
        });
      } else {
        host.extraDraftTextScope.set(scope);
        requestAnimationFrame(() => {
          const el = host.querySelector(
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
        @click=${() => host.applyMarkdownFormat(fieldName, kind, scope, blockIdx)}
      >
        ${btnLabel}
      </button>
    `;

    return html`
      <div
        class="field-group"
        @keydown=${(e: KeyboardEvent) => host.onMarkdownUndoRedoKeydown(e, scope, bodyText, onChange)}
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
                    @click=${() => host.setAllBlocksCollapsed(scope, visualBlocks.length, !allCollapsed)}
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
              @click=${() => host.toggleRawMarkdownScope(scope)}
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
              ?disabled=${!host.canUndoMarkdown(scope)}
              title=${t('form.undo')}
              aria-label=${t('form.undo')}
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${() => host.undoMarkdown(scope, bodyText, onChange)}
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
              ?disabled=${!host.canRedoMarkdown(scope)}
              title=${t('form.redo')}
              aria-label=${t('form.redo')}
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${() => host.redoMarkdown(scope, bodyText, onChange)}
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
              @click=${() => host.activeLinkModal.set({ mode: 'markdown', fieldName, blockIdx, scope })}
            >
              🔗 Link
            </button>
            <button
              type="button"
              class="cms-tb-btn cms-tb-btn-text"
              title="Media of bestand invoegen"
              @mousedown=${(e: Event) => e.preventDefault()}
              @click=${() =>
                host.activeImageModal.set({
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
                            void host.ensureAvailableFormsLoaded(true);
                          }
                          host.activeComponentInsert.set({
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
                  host.openComponentAtCursor(e.target as HTMLTextAreaElement, fieldName, blockIdx)}
              ></textarea>
            `
          : html`
              <div class="cms-md-editor-box cms-block-list" id=${inputId}>
                ${visualBlocks.map((item, vIdx) => {
                  const { seg, rawIdx } = item;
                  const bKey = host.blockKey(scope, vIdx);
                  const defaultCollapsed = seg.kind !== 'text';
                  const isCollapsed = host.isBlockCollapsed(scope, vIdx, defaultCollapsed);
                  const isMenuOpen = host.openBlockMenu.get() === bKey;
                  const isDragging = dragState?.scope === scope && dragState.index === vIdx;
                  const isOverBefore =
                    overState?.scope === scope && overState.index === vIdx && overState.position === 'before';
                  const isOverAfter =
                    overState?.scope === scope && overState.index === vIdx && overState.position === 'after';

                  const isComp = seg.kind === 'component';
                  const compSchema = isComp ? allComponents.find((c) => c.name === seg.name) : undefined;
                  const compProps = isComp ? parseComponentYamlProps(seg.rawProps) : {};
                  const blockTitle = isComp ? localized(compSchema?.label, compSchema?.labels) || seg.name : t('form.block_markdown');
                  const blockSubtitle = isComp
                    ? summarizeComponent(seg.name, compProps)
                    : summarizeMarkdownText(seg.raw);
                  const iconKind = isComp ? seg.name : 'markdown';

                  const trimmed = seg.kind === 'text' ? seg.raw.replace(/^\r?\n+/, '').replace(/\r?\n+$/, '') : '';
                  const isEditingText =
                    !isComp && (activeSegIdx === rawIdx || rawIdx === -1 || (!trimmed && visualBlocks.length === 1));

                  return html`
                    <div
                      class="cms-block-card ${isCollapsed ? 'is-collapsed' : 'is-expanded'} ${isDragging ? 'is-dragging' : ''} ${isOverBefore ? 'is-drop-before' : ''} ${isOverAfter ? 'is-drop-after' : ''}"
                      @dragover=${(e: DragEvent) => {
                        const ds = host.draggingBlock.get();
                        if (!ds || ds.scope !== scope) return;
                        e.preventDefault();
                        e.stopPropagation();
                        if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
                        const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
                        const pos: 'before' | 'after' = e.clientY - rect.top < rect.height / 2 ? 'before' : 'after';
                        const cur = host.dragOverBlock.get();
                        if (!cur || cur.scope !== scope || cur.index !== vIdx || cur.position !== pos) {
                          host.dragOverBlock.set({ scope, index: vIdx, position: pos });
                        }
                      }}
                      @dragleave=${(e: DragEvent) => {
                        const ds = host.draggingBlock.get();
                        if (!ds || ds.scope !== scope) return;
                        e.stopPropagation();
                        const related = e.relatedTarget as Node | null;
                        if (related && (e.currentTarget as HTMLElement).contains(related)) return;
                        const cur = host.dragOverBlock.get();
                        if (cur && cur.scope === scope && cur.index === vIdx) {
                          host.dragOverBlock.set(null);
                        }
                      }}
                      @drop=${(e: DragEvent) => {
                        const ds = host.draggingBlock.get();
                        const os = host.dragOverBlock.get();
                        if (!ds || ds.scope !== scope) return;
                        e.preventDefault();
                        e.stopPropagation();
                        const pos = os?.scope === scope && os.index === vIdx ? os.position : 'after';
                        let targetIdx = pos === 'before' ? vIdx : vIdx + 1;
                        if (ds.index < targetIdx) targetIdx -= 1;
                        host.draggingBlock.set(null);
                        host.dragOverBlock.set(null);
                        reorderMdBlocks(ds.index, targetIdx);
                      }}
                      @dragend=${(e: DragEvent) => {
                        e.stopPropagation();
                        host.draggingBlock.set(null);
                        host.dragOverBlock.set(null);
                      }}
                    >
                      <div
                        class="cms-block-header"
                        draggable="true"
                        @dragstart=${(e: DragEvent) => {
                          e.stopPropagation();
                          host.draggingBlock.set({ scope, index: vIdx });
                          host.openBlockMenu.set(null);
                          if (e.dataTransfer) {
                            e.dataTransfer.effectAllowed = 'move';
                            e.dataTransfer.setData('text/plain', String(vIdx));
                          }
                        }}
                        @click=${(e: MouseEvent) => {
                          const target = e.target as HTMLElement | null;
                          if (target?.closest('.cms-block-controls')) return;
                          host.toggleBlockCollapsed(scope, vIdx, defaultCollapsed);
                        }}
                      >
                        <span class="cms-block-grip" title=${t('form.drag_to_reorder')} aria-hidden="true">
                          ${renderGripIcon()}
                        </span>
                        <span class="cms-block-icon" aria-hidden="true">${renderBlockTypeIcon(iconKind)}</span>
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
                                  ?disabled=${!host.canUndoMarkdown(scope)}
                                  title=${t('form.undo')}
                                  aria-label=${t('form.undo')}
                                  @mousedown=${(e: Event) => e.preventDefault()}
                                  @click=${(e: Event) => {
                                    e.stopPropagation();
                                    host.undoMarkdown(scope, bodyText, onChange);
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
                                  ?disabled=${!host.canRedoMarkdown(scope)}
                                  title=${t('form.redo')}
                                  aria-label=${t('form.redo')}
                                  @mousedown=${(e: Event) => e.preventDefault()}
                                  @click=${(e: Event) => {
                                    e.stopPropagation();
                                    host.redoMarkdown(scope, bodyText, onChange);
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
                              host.toggleBlockCollapsed(scope, vIdx, defaultCollapsed);
                            }}
                          >
                            ${renderChevronIcon(isCollapsed)}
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
                                host.openBlockMenu.set(isMenuOpen ? null : bKey);
                              }}
                            >
                              ${renderDotsIcon()}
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
                                              host.openBlockMenu.set(null);
                                              host.openComponentBlockForEdit(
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
                                            href=${host.componentStudioURL(seg.name)}
                                            @click=${() => host.openBlockMenu.set(null)}
                                          >
                                            ${t('form.open_component')}
                                          </a>
                                          ${seg.name === 'form'
                                            ? (() => {
                                                const formId = String(parseComponentYamlProps(seg.rawProps).form_id || '').trim();
                                                return html`
                                                  <a
                                                    role="menuitem"
                                                    class="cms-block-menu-item"
                                                    style="text-decoration:none;display:block;"
                                                    href=${host.formBuilderURL(formId)}
                                                    target="_blank"
                                                    rel="noopener noreferrer"
                                                    @click=${() => host.openBlockMenu.set(null)}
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
                                        host.openBlockMenu.set(null);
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
                                        host.openBlockMenu.set(null);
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
                                        host.openComponentBlockForEdit(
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
                                          host.openComponentBlockForEdit(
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
                                                host.extraDraftTextScope.set(null);
                                                const updatedSegs = parseMarkdownSegments(next);
                                                host.editingTextSeg.set({ scope, rawIdx: updatedSegs.length - 1 });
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
                                              if (host.extraDraftTextScope.get() === scope) {
                                                host.extraDraftTextScope.set(null);
                                              }
                                            } else if (
                                              host.editingTextSeg.get()?.scope === scope &&
                                              host.editingTextSeg.get()?.rawIdx === rawIdx
                                            ) {
                                              host.editingTextSeg.set(null);
                                              const latest = host.getMarkdownBody(fieldName, blockIdx);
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
                                            host.editingTextSeg.set({ scope, rawIdx });
                                            requestAnimationFrame(() => {
                                              const el = host.querySelector(
                                                `textarea[data-md-scope="${scope}"][data-seg-idx="${rawIdx}"]`
                                              ) as HTMLTextAreaElement | null;
                                              el?.focus();
                                            });
                                          }}
                                          @keydown=${(e: KeyboardEvent) => {
                                            if (e.key === 'Enter' || e.key === ' ') {
                                              e.preventDefault();
                                              host.editingTextSeg.set({ scope, rawIdx });
                                              requestAnimationFrame(() => {
                                                const el = host.querySelector(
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
                                            host.editingTextSeg.set({ scope, rawIdx });
                                            requestAnimationFrame(() => {
                                              const el = host.querySelector(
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
