import { html, nothing } from 'lit';
import type { Signal } from '@lit-labs/signals';
import {
  componentsSignal,
  defaultLanguageSignal,
  entitiesByTypeSignal,
  languagesSignal,
  type ContentBlock,
  type SchemaField,
} from '../../stores/cms-store';
import { localized, t } from '../../stores/admin-i18n';
import type { FileValue, ImageValue } from './entity-utils';
import { summarizeMarkdownText } from './markdown-segments';
import {
  renderBlockTypeIcon,
  renderChevronIcon,
  renderDotsIcon,
  renderGripIcon,
} from './form-icons';
import type { ActiveImageModalState } from './component-modal-view';
import { renderMarkdownEditor, type MarkdownEditorHost } from './markdown-editor-view';

export interface FieldRendererHost extends MarkdownEditorHost {
  formValues: Signal.State<Record<string, unknown>>;
  bodyValue: Signal.State<string>;
  activeImageModal: Signal.State<ActiveImageModalState | null>;
  setFieldValue(name: string, value: unknown): void;
  toggleMultiValue(name: string, value: string, checked: boolean): void;
  optionLabel(opt: { label?: string; labels?: Record<string, string>; value: string }): string;
  onLangSwitch(lang: string): Promise<void>;
}

export function renderFormField(host: FieldRendererHost, field: SchemaField) {
    const values = host.formValues.get();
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
              @input=${(e: Event) => host.setFieldValue(field.name, (e.target as HTMLInputElement).value)}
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
              @input=${(e: Event) => host.setFieldValue(field.name, (e.target as HTMLTextAreaElement).value)}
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
                @change=${(e: Event) => host.setFieldValue(field.name, (e.target as HTMLInputElement).checked)}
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
          host.setFieldValue(field.name, { ...compObj, [subKey]: subVal });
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
                  void host.onLangSwitch(nextVal);
                } else {
                  host.setFieldValue(field.name, nextVal);
                }
              }}
            >
              <option value="">-- Select --</option>
              ${(field.options ?? []).map(
                (opt) => html`<option value=${opt.value} ?selected=${strVal === opt.value}>${host.optionLabel(opt)}</option>`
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
                        host.setFieldValue(
                          field.name,
                          opt.value === 'true' ? true : opt.value === 'false' ? false : opt.value
                        )}
                    />
                    ${host.optionLabel(opt)}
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
                        host.toggleMultiValue(field.name, opt.value, (e.target as HTMLInputElement).checked)}
                    />
                    ${host.optionLabel(opt)}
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
                            host.setFieldValue(field.name, {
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
                            host.activeImageModal.set({
                              fieldName: field.name,
                            })}
                        >
                          Kies andere afbeelding
                        </button>
                        <button
                          type="button"
                          class="btn btn-sm btn-secondary"
                          style="color:#dc2626;"
                          @click=${() => host.setFieldValue(field.name, null)}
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
                        host.activeImageModal.set({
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
                            host.setFieldValue(field.name, {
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
                            host.activeImageModal.set({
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
                          @click=${() => host.setFieldValue(field.name, null)}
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
                        host.activeImageModal.set({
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
        return renderMarkdownEditor(host, {
          fieldName: field.name,
          label: fieldLabel,
          required: field.required,
          allowedComponents: field.components,
          bodyText: host.bodyValue.get(),
          onChange: (next) => host.bodyValue.set(next),
          scope: `md:${field.name}`,
          inputId: `f-${field.name}`,
        });
      }

      case 'blocks': {
        const blocks = Array.isArray(val) ? (val as ContentBlock[]) : [];
        const scope = `blk:${field.name}`;
        const updateBlocks = (next: ContentBlock[]) => host.setFieldValue(field.name, next);
        const reorderBlocks = (fromIdx: number, toIdx: number) => {
          if (fromIdx === toIdx || fromIdx < 0 || toIdx < 0 || toIdx >= blocks.length) return;
          const copy = [...blocks];
          const [item] = copy.splice(fromIdx, 1);
          copy.splice(toIdx, 0, item);
          updateBlocks(copy);
          host.reorderCollapsed(scope, blocks.length, fromIdx, toIdx);
        };
        const duplicateBlock = (idx: number) => {
          const copy = [...blocks];
          copy.splice(idx + 1, 0, { ...blocks[idx] });
          updateBlocks(copy);
          host.remapCollapsedForScope(scope, blocks.length, (i) => (i > idx ? i + 1 : i));
          host.openBlockMenu.set(null);
        };
        const deleteBlock = (idx: number) => {
          updateBlocks(blocks.filter((_, i) => i !== idx));
          host.remapCollapsedForScope(scope, blocks.length, (i) => (i === idx ? null : i > idx ? i - 1 : i));
          host.openBlockMenu.set(null);
        };
        const updateBlockProp = (idx: number, key: keyof ContentBlock, v: string) => {
          const copy = blocks.map((b, i) => (i === idx ? { ...b, [key]: v } : b));
          updateBlocks(copy);
        };
        const addBlock = (typeVal: string) => {
          if (!typeVal) return;
          const nextOverrides = new Map(host.blockCollapseOverrides.get());
          nextOverrides.set(host.blockKey(scope, blocks.length), false);
          host.blockCollapseOverrides.set(nextOverrides);
          updateBlocks([...blocks, { type: typeVal as ContentBlock['type'], heading: '' }]);
        };

        const blockDefaults = blocks.map((b) => b.type !== 'rich_text');
        const allCollapsed = host.areAllBlocksCollapsed(scope, blockDefaults);
        const dragState = host.draggingBlock.get();
        const overState = host.dragOverBlock.get();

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
                      @click=${() => host.setAllBlocksCollapsed(scope, blocks.length, !allCollapsed)}
                    >
                      ${allCollapsed ? t('form.expand_all') : t('form.collapse_all')}
                    </button>
                  `
                : nothing}
            </div>
            <div class="cms-block-list">
              ${blocks.map((blk, idx) => {
                const bKey = host.blockKey(scope, idx);
                const defaultCollapsed = blk.type !== 'rich_text';
                const isCollapsed = host.isBlockCollapsed(scope, idx, defaultCollapsed);
                const isMenuOpen = host.openBlockMenu.get() === bKey;
                const isDragging = dragState?.scope === scope && dragState.index === idx;
                const isOverBefore =
                  overState?.scope === scope && overState.index === idx && overState.position === 'before';
                const isOverAfter =
                  overState?.scope === scope && overState.index === idx && overState.position === 'after';
                const optMatch = (field.options ?? []).find((o) => o.value === blk.type);
                const blockTitle = optMatch ? host.optionLabel(optMatch) : blk.type;
                const blockSubtitle = blk.heading || blk.subheading || (blk.body ? summarizeMarkdownText(blk.body) : '');

                return html`
                  <div
                    class="cms-block-card ${isCollapsed ? 'is-collapsed' : 'is-expanded'} ${isDragging ? 'is-dragging' : ''} ${isOverBefore ? 'is-drop-before' : ''} ${isOverAfter ? 'is-drop-after' : ''}"
                    @dragover=${(e: DragEvent) => {
                      const ds = host.draggingBlock.get();
                      if (!ds || ds.scope !== scope) return;
                      e.preventDefault();
                      if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
                      const rect = (e.currentTarget as HTMLElement).getBoundingClientRect();
                      const pos: 'before' | 'after' = e.clientY - rect.top < rect.height / 2 ? 'before' : 'after';
                      const cur = host.dragOverBlock.get();
                      if (!cur || cur.scope !== scope || cur.index !== idx || cur.position !== pos) {
                        host.dragOverBlock.set({ scope, index: idx, position: pos });
                      }
                    }}
                    @dragleave=${(e: DragEvent) => {
                      const related = e.relatedTarget as Node | null;
                      if (related && (e.currentTarget as HTMLElement).contains(related)) return;
                      const cur = host.dragOverBlock.get();
                      if (cur && cur.scope === scope && cur.index === idx) {
                        host.dragOverBlock.set(null);
                      }
                    }}
                    @drop=${(e: DragEvent) => {
                      const ds = host.draggingBlock.get();
                      const os = host.dragOverBlock.get();
                      if (!ds || ds.scope !== scope) return;
                      e.preventDefault();
                      const pos = os?.scope === scope && os.index === idx ? os.position : 'after';
                      let targetIdx = pos === 'before' ? idx : idx + 1;
                      if (ds.index < targetIdx) targetIdx -= 1;
                      host.draggingBlock.set(null);
                      host.dragOverBlock.set(null);
                      reorderBlocks(ds.index, targetIdx);
                    }}
                    @dragend=${() => {
                      host.draggingBlock.set(null);
                      host.dragOverBlock.set(null);
                    }}
                  >
                    <div
                      class="cms-block-header"
                      draggable="true"
                      @dragstart=${(e: DragEvent) => {
                        host.draggingBlock.set({ scope, index: idx });
                        host.openBlockMenu.set(null);
                        if (e.dataTransfer) {
                          e.dataTransfer.effectAllowed = 'move';
                          e.dataTransfer.setData('text/plain', String(idx));
                        }
                      }}
                      @click=${(e: MouseEvent) => {
                        const target = e.target as HTMLElement | null;
                        if (target?.closest('.cms-block-controls')) return;
                        host.toggleBlockCollapsed(scope, idx, defaultCollapsed);
                      }}
                    >
                      <span class="cms-block-grip" title=${t('form.drag_to_reorder')} aria-hidden="true">
                        ${renderGripIcon()}
                      </span>
                      <span class="cms-block-icon" aria-hidden="true">${renderBlockTypeIcon(blk.type)}</span>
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
                            host.toggleBlockCollapsed(scope, idx, defaultCollapsed);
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
                                  <button
                                    type="button"
                                    role="menuitem"
                                    class="cms-block-menu-item"
                                    ?disabled=${idx === 0}
                                    @click=${() => {
                                      host.openBlockMenu.set(null);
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
                                      host.openBlockMenu.set(null);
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
                              ? renderMarkdownEditor(host, {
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
