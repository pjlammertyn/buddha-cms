import { html, nothing } from 'lit';
import type { Signal } from '@lit-labs/signals';
import { refreshSchemas } from '../../stores/cms-store';
import { t, localized } from '../../stores/admin-i18n';
import { getOtherPresence } from '../../stores/presence-store';
import { renderCodeEditor } from './studio-code-editor';
import {
  renderTemplateEditorWorkspace,
  renderTemplatePalette,
  type StudioTemplatesViewHost,
} from './studio-templates-view';
import type { AdminFileItem } from './studio-types';

export interface StudioSchemasCSSViewHost extends StudioTemplatesViewHost {
  schemaFiles: Signal.State<AdminFileItem[]>;
  selectedSchemaName: Signal.State<string>;
  schemaContent: Signal.State<string>;
  schemaSubTab: Signal.State<'schema' | 'detail' | 'detail-css' | 'overview' | 'overview-css'>;
  newSchemaName: Signal.State<string>;
  cssFiles: Signal.State<AdminFileItem[]>;
  selectedCSSPath: Signal.State<string>;
  cssContent: Signal.State<string>;
  selectSchema(item: AdminFileItem): void;
  selectCSS(item: AdminFileItem): void;
  saveSchema(): Promise<void>;
  createNewSchema(): void;
  saveCSS(): Promise<void>;
}

export function renderSchemasTab(host: StudioSchemasCSSViewHost) {
    const list = host.schemaFiles.get();
    const selected = host.selectedSchemaName.get();
    const activeSchemaItem = list.find((s) => s.name === selected);
    const allTemplates = host.templates.get();
    const detailItem = activeSchemaItem?.detail_template
      ? allTemplates.find((tm) => tm.name === activeSchemaItem.detail_template)
      : undefined;
    const overviewItem = activeSchemaItem?.overview_template
      ? allTemplates.find((tm) => tm.name === activeSchemaItem.overview_template)
      : undefined;

    let activeSub = host.schemaSubTab.get();
    if ((activeSub === 'detail' || activeSub === 'detail-css') && !detailItem) activeSub = 'schema';
    if ((activeSub === 'overview' || activeSub === 'overview-css') && !overviewItem) activeSub = 'schema';

    const showingTemplate = activeSub !== 'schema';
    const showPalette = activeSub === 'detail' || activeSub === 'overview';
    const fb = host.feedback.get();
    const hasTemplateCSS = (item?: AdminFileItem): boolean => {
      if (!item) return false;
      const raw = host.selectedTemplatePath.get() === item.name ? host.templateCssPart.get() : (item.css_content ?? '');
      return raw.trim().length > 0;
    };
    const openSchemaTemplate = (
      item: AdminFileItem,
      sub: 'detail' | 'detail-css' | 'overview' | 'overview-css',
      pane: 'html' | 'css'
    ) => {
      host.schemaSubTab.set(sub);
      if (host.selectedTemplatePath.get() !== item.name) {
        host.selectTemplate(item, selected);
      }
      host.templateSubTab.set(pane);
    };

    return html`
      <div class="studio-layout ${showPalette ? '' : 'studio-layout-2col'}">
        <aside class="studio-sidebar">
          <h4>${t('studio.schemas_title')}</h4>
          <div class="studio-file-list">
            ${list.map((item) => {
              const others = getOtherPresence(`studio:schema/${item.name}`);
              const isEditing = others.some((p) => p.mode === 'editing');
              return html`
                <button
                  type="button"
                  class="studio-file-btn ${selected === item.name ? 'active' : ''}"
                  @click=${() => host.selectSchema(item)}
                >
                  <span style="display:flex;align-items:center;justify-content:space-between;gap:0.35rem;">
                    <span>${localized(item.label, item.labels) || item.name} <small class="muted">(${item.name}.yaml)</small></span>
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

          <div style="margin-top:1rem;padding-top:1rem;border-top:1px solid var(--border);">
            <label for="studio-new-schema" style="font-size:0.8rem;font-weight:600;display:block;margin-bottom:0.3rem;">${t('studio.new_schema')}</label>
            <div style="display:flex;gap:0.35rem;">
              <input
                id="studio-new-schema"
                type="text"
                placeholder=${t('studio.new_schema_placeholder')}
                style="flex:1;min-width:0;font-size:0.85rem;padding:0.35rem 0.5rem;"
                .value=${host.newSchemaName.get()}
                @input=${(e: Event) => host.newSchemaName.set((e.target as HTMLInputElement).value)}
              />
              <button type="button" class="btn btn-sm btn-secondary" aria-label=${t('studio.new_schema')} @click=${() => host.createNewSchema()}>+</button>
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
                      host.schemaSubTab.set('schema');
                      host.feedback.set(null);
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
            ? renderTemplateEditorWorkspace(host, { showDeleteBlock: false, hideSubTabs: true })
            : html`
                <div class="studio-toolbar">
                  <strong>site/schemas/${selected}.yaml</strong>
                  <div style="display:flex;gap:0.5rem;align-items:center;flex-wrap:wrap;">
                    ${selected
                      ? html`<cms-file-history
                          path=${`site/schemas/${selected}.yaml`}
                          @file-restored=${async (e: CustomEvent) => {
                            const restored = String(e.detail?.content ?? '');
                            host.schemaContent.set(restored);
                            host.schemaFiles.set(
                              host.schemaFiles.get().map((s) => (s.name === selected ? { ...s, content: restored } : s))
                            );
                            await refreshSchemas();
                            host.feedback.set({
                              ok: true,
                              text: t('history.restored_ok', { path: `site/schemas/${selected}.yaml`, ref: e.detail?.short || '' }),
                            });
                          }}
                        ></cms-file-history>`
                      : nothing}
                    <button
                      type="button"
                      class="btn btn-sm btn-primary"
                      ?disabled=${host.saving.get() || !selected}
                      @click=${() => host.saveSchema()}
                    >
                      ${host.saving.get() ? t('common.saving') : t('studio.validate_and_save')}
                    </button>
                  </div>
                </div>

                ${renderCodeEditor(
                  'studio-schema-textarea',
                  'yaml',
                  host.schemaContent.get(),
                  fb && !fb.ok ? fb.line : undefined,
                  (val) => host.schemaContent.set(val)
                )}
              `}
        </section>

        ${showPalette ? renderTemplatePalette(host, selected) : nothing}
      </div>
    `;

}

export function renderCSSTab(host: StudioSchemasCSSViewHost) {
    const list = host.cssFiles.get();
    const selected = host.selectedCSSPath.get();
    const currentFile = list.find((f) => f.path === selected);
    const isReadOnly = Boolean(currentFile?.read_only);
    const fb = host.feedback.get();

    return html`
      <div class="studio-layout studio-layout-2col">
        <aside class="studio-sidebar">
          <h4>${t('studio.css_files')}</h4>
          <p class="muted" style="font-size:0.8rem;margin:0 0 0.5rem;">
            ${t('studio.css_hint')}
          </p>
          <div class="studio-file-list">
            ${list.map((item) => {
              const others = getOtherPresence(`studio:css/${item.path}`);
              const isEditing = others.some((p) => p.mode === 'editing');
              return html`
                <button
                  type="button"
                  class="studio-file-btn ${selected === item.path ? 'active' : ''}"
                  @click=${() => host.selectCSS(item)}
                >
                  <div style="display:flex;align-items:center;justify-content:space-between;gap:0.35rem;">
                    <strong>${item.name}</strong>
                    <span style="display:inline-flex;align-items:center;gap:0.25rem;">
                      ${others.length > 0
                        ? html`<span
                            title=${others.map((o) => `${o.name} (${o.mode})`).join(', ')}
                            style="font-size:0.65rem;padding:0.05rem 0.35rem;border-radius:999px;background:${isEditing ? '#fef3c7' : '#eff6ff'};color:${isEditing ? '#92400e' : '#1d4ed8'};flex-shrink:0;"
                          >${others.length}</span>`
                        : nothing}
                      ${item.read_only
                        ? html`<span class="badge" style="font-size:0.65rem;padding:0.1rem 0.4rem;">${t('studio.read_only')}</span>`
                        : nothing}
                    </span>
                  </div>
                  <small class="muted" style="display:block;font-size:0.75rem;">${item.path}</small>
                </button>
              `;
            })}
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
                      host.cssContent.set(restored);
                      host.cssFiles.set(
                        host.cssFiles.get().map((f) => (f.path === selected ? { ...f, content: restored } : f))
                      );
                      host.feedback.set({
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
                      ?disabled=${host.saving.get() || !selected}
                      @click=${() => host.saveCSS()}
                    >
                      ${host.saving.get() ? t('common.saving') : t('studio.save_to_draft')}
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

          ${renderCodeEditor(
            'studio-css-textarea',
            'css',
            host.cssContent.get(),
            fb && !fb.ok ? fb.line : undefined,
            (val) => host.cssContent.set(val),
            undefined,
            isReadOnly
          )}
        </section>
      </div>
    `;

}
