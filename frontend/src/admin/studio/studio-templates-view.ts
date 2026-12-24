import { html, nothing } from 'lit';
import type { Signal } from '@lit-labs/signals';
import { schemasSignal } from '../../stores/cms-store';
import { t, localized } from '../../stores/admin-i18n';
import { getOtherPresence } from '../../stores/presence-store';
import { renderCodeEditor } from './studio-code-editor';
import { dragSnippetForTemplate, getTemplatePaneErrorLines, groupTemplates } from './studio-snippets';
import type { AdminFileItem, DraggableSnippet, ValidationState } from './studio-types';

export interface StudioTemplatesViewHost {
  templates: Signal.State<AdminFileItem[]>;
  selectedTemplatePath: Signal.State<string>;
  templateHtmlPart: Signal.State<string>;
  templateCssPart: Signal.State<string>;
  templateSubTab: Signal.State<'html' | 'css'>;
  paletteSchemaName: Signal.State<string>;
  templateValidation: Signal.State<ValidationState | null>;
  validating: Signal.State<boolean>;
  saving: Signal.State<boolean>;
  dragOver: Signal.State<boolean>;
  showNewBlockModal: Signal.State<boolean>;
  newBlockName: Signal.State<string>;
  deleteConfirmBlock: Signal.State<string | null>;
  feedback: Signal.State<{ ok: boolean; text: string; line?: number } | null>;
  getNonSchemaTemplates(): AdminFileItem[];
  selectTemplate(item: AdminFileItem, paletteSchema?: string): void;
  scheduleValidateTemplate(): void;
  validateCurrentTemplate(): Promise<ValidationState | null>;
  saveTemplate(): Promise<void>;
  insertIntoTemplate(snippet: string): void;
  getDraggableSnippets(): DraggableSnippet[];
  getDraggableComponents(): DraggableSnippet[];
  getDraggableBlocks(): DraggableSnippet[];
}

export function renderTemplateEditorWorkspace(host: StudioTemplatesViewHost, opts: { showDeleteBlock?: boolean; hideSubTabs?: boolean } = {}) {
    const selected = host.selectedTemplatePath.get();
    const valState = host.templateValidation.get();
    const subTab = host.templateSubTab.get();
    const htmlPart = host.templateHtmlPart.get();
    const cssPart = host.templateCssPart.get();
    const hasCSS = cssPart.trim().length > 0;
    const baseFilePath = selected.startsWith('components/') ? `site/${selected}` : `site/templates/${selected}`;
    const cssFilePath = baseFilePath.replace(/\.html$/i, '.css');
    const activeFilePath = subTab === 'css' ? cssFilePath : baseFilePath;

    return html`
      <div class="studio-toolbar">
        <div>
          <strong>${activeFilePath}</strong>
          ${host.validating.get()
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
                    host.templateCssPart.set(restored);
                    host.templates.set(
                      host.templates.get().map((item) =>
                        item.name === selected ? { ...item, css_content: restored } : item
                      )
                    );
                  } else {
                    host.templateHtmlPart.set(restored);
                    host.templates.set(
                      host.templates.get().map((item) =>
                        item.name === selected ? { ...item, content: restored } : item
                      )
                    );
                  }
                  host.feedback.set({
                    ok: true,
                    text: t('history.restored_ok', {
                      path: activeFilePath,
                      ref: e.detail?.short || '',
                    }),
                  });
                  void host.validateCurrentTemplate();
                }}
              ></cms-file-history>`
            : nothing}
          <button type="button" class="btn btn-sm btn-secondary" @click=${() => host.validateCurrentTemplate()}>
            ${t('studio.verify_template')}
          </button>
          <button
            type="button"
            class="btn btn-sm btn-primary"
            ?disabled=${host.saving.get() || (valState !== null && !valState.ok)}
            @click=${() => host.saveTemplate()}
          >
            ${host.saving.get() ? t('common.saving') : t('studio.save_to_draft')}
          </button>
          ${opts.showDeleteBlock && selected.startsWith('blocks/')
            ? html`
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  @click=${() => host.deleteConfirmBlock.set(selected)}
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
                @click=${() => host.templateSubTab.set('html')}
              >
                ${t('studio.subtab_html')}
              </button>
              <button
                type="button"
                role="tab"
                aria-selected=${subTab === 'css' ? 'true' : 'false'}
                class="admin-lang-tab ${subTab === 'css' ? 'active' : ''}"
                style="border:none;cursor:pointer;"
                @click=${() => host.templateSubTab.set('css')}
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
        ? renderCodeEditor(
            'studio-template-css-textarea',
            'css',
            cssPart,
            getTemplatePaneErrorLines('css', valState),
            (val) => {
              host.templateCssPart.set(val);
              host.scheduleValidateTemplate();
            }
          )
        : renderCodeEditor(
            'studio-template-textarea',
            'html-go',
            htmlPart,
            getTemplatePaneErrorLines('html', valState),
            (val) => {
              host.templateHtmlPart.set(val);
              host.scheduleValidateTemplate();
            },
            {
              isDragOver: host.dragOver.get(),
              onDragOver: (e: DragEvent) => {
                e.preventDefault();
                if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
                host.dragOver.set(true);
              },
              onDragLeave: () => host.dragOver.set(false),
              onDrop: (e: DragEvent) => {
                e.preventDefault();
                host.dragOver.set(false);
                const snippet = e.dataTransfer?.getData('text/plain');
                if (snippet) {
                  host.insertIntoTemplate(snippet);
                }
              },
            }
          )}
    `;

}

export function renderTemplatePalette(host: StudioTemplatesViewHost, lockedSchemaName?: string) {
    const schemas = schemasSignal.get();
    const snippets = host.getDraggableSnippets();
    const componentSnippets = host.getDraggableComponents();
    const blockSnippets = host.getDraggableBlocks();

    return html`
      <aside class="studio-palette">
        <h4>${t('studio.palette_title')}</h4>
        <p class="muted" style="font-size:0.8rem;margin:0 0 0.5rem;">${t('studio.palette_hint')}</p>
        ${!lockedSchemaName
          ? html`
              <select
                aria-label=${t('studio.palette_select_aria')}
                style="width:100%;margin-bottom:0.75rem;font-size:0.85rem;"
                .value=${host.paletteSchemaName.get() || (schemas[0]?.name ?? '')}
                @change=${(e: Event) => host.paletteSchemaName.set((e.target as HTMLSelectElement).value)}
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
                @click=${() => host.insertIntoTemplate(item.snippet)}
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
                        @click=${() => host.insertIntoTemplate(item.snippet)}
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
                        @click=${() => host.insertIntoTemplate(item.snippet)}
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

export function renderTemplatesTab(host: StudioTemplatesViewHost) {
    const list = host.getNonSchemaTemplates();
    const selected = host.selectedTemplatePath.get();
    const templateGroups = groupTemplates(list);
    const showPalette = host.templateSubTab.get() === 'html';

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
              host.newBlockName.set('');
              host.showNewBlockModal.set(true);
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
                      const dragSnippet = dragSnippetForTemplate(item.name);
                      const resKey = `studio:template/${item.path || (item.name.startsWith('components/') ? `site/${item.name}` : `site/templates/${item.name}`)}`;
                      const others = getOtherPresence(resKey);
                      const isEditing = others.some((p) => p.mode === 'editing');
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
                          @click=${() => host.selectTemplate(item)}
                        >
                          <span style="display:flex;align-items:center;justify-content:space-between;gap:0.35rem;">
                            <span>${dragSnippet ? html`<span class="studio-chip-handle" aria-hidden="true" style="margin-right:0.3rem;">⠿</span>` : nothing}${displayName}</span>
                            ${others.length > 0
                              ? html`<span
                                  title=${others.map((o) => `${o.name} (${o.mode})`).join(', ')}
                                  style="font-size:0.65rem;padding:0.05rem 0.35rem;border-radius:999px;background:${isEditing ? '#fef3c7' : '#eff6ff'};color:${isEditing ? '#92400e' : '#1d4ed8'};flex-shrink:0;"
                                >${others.length}</span>`
                              : nothing}
                          </span>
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
          ${renderTemplateEditorWorkspace(host, { showDeleteBlock: true })}
        </section>

        ${showPalette ? renderTemplatePalette(host) : nothing}
      </div>
    `;

}
