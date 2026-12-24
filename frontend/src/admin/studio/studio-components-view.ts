import { html, nothing } from 'lit';
import type { Signal } from '@lit-labs/signals';
import { t } from '../../stores/admin-i18n';
import { getOtherPresence } from '../../stores/presence-store';
import { renderCodeEditor } from './studio-code-editor';
import { langForFilePath } from './studio-snippets';
import type { AdminComponentBundle } from './studio-types';

export interface StudioComponentsViewHost {
  siteComponents: Signal.State<AdminComponentBundle[]>;
  siteWidgets: Signal.State<AdminComponentBundle[]>;
  builtinComponents: Signal.State<AdminComponentBundle[]>;
  selectedComponentScope: Signal.State<'site' | 'widget' | 'builtin'>;
  selectedComponentName: Signal.State<string>;
  selectedComponentFilePath: Signal.State<string>;
  componentFileContent: Signal.State<string>;
  saving: Signal.State<boolean>;
  deleteConfirmComponent: Signal.State<AdminComponentBundle | null>;
  deletingComponent: Signal.State<boolean>;
  feedback: Signal.State<{ ok: boolean; text: string; line?: number } | null>;
  getSelectedComponentBundle(): AdminComponentBundle | undefined;
  selectComponent(bundle: AdminComponentBundle): void;
  openNewComponentModal(asWidget?: boolean): void;
  saveComponentFile(): Promise<void>;
  addFileToSiteComponent(bundle: AdminComponentBundle, ext: 'css' | 'ts'): Promise<void>;
  createCSSOverrideForBuiltin(compName: string): Promise<void>;
  openCSSOverrideForBuiltin(compName: string): void;
  confirmDeleteComponent(): Promise<void>;
}

export function renderComponentsTab(host: StudioComponentsViewHost) {
    const siteList = host.siteComponents.get();
    const widgetList = host.siteWidgets.get();
    const builtinList = host.builtinComponents.get();
    const selectedScope = host.selectedComponentScope.get();
    const selectedName = host.selectedComponentName.get();
    const bundle = host.getSelectedComponentBundle();
    const selectedFilePath = host.selectedComponentFilePath.get();
    const currentFile = bundle?.files.find((f) => f.path === selectedFilePath);
    const isReadOnly = Boolean(currentFile?.read_only);
    const fb = host.feedback.get();
    const pendingDelete = host.deleteConfirmComponent.get();

    const renderBundleButton = (comp: AdminComponentBundle, scope: 'site' | 'widget') => {
      const others = comp.files.flatMap((f) => getOtherPresence(`studio:component/${f.path}`));
      const uniqueCount = new Set(others.map((o) => o.client_id)).size;
      const isEditing = others.some((o) => o.mode === 'editing');
      return html`
      <button
        type="button"
        class="studio-file-btn ${selectedScope === scope && selectedName === comp.name ? 'active' : ''}"
        title=${comp.name}
        @click=${() => host.selectComponent(comp)}
      >
        <div style="display:flex;align-items:center;justify-content:space-between;gap:0.4rem;min-width:0;">
          <strong style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0;">${comp.name}</strong>
          <span style="display:inline-flex;align-items:center;gap:0.25rem;flex-shrink:0;">
            ${uniqueCount > 0
              ? html`<span
                  title=${others.map((o) => `${o.name} (${o.mode})`).join(', ')}
                  style="font-size:0.65rem;padding:0.05rem 0.35rem;border-radius:999px;background:${isEditing ? '#fef3c7' : '#eff6ff'};color:${isEditing ? '#92400e' : '#1d4ed8'};flex-shrink:0;"
                >${uniqueCount}</span>`
              : nothing}
            <span class="muted" style="font-size:0.7rem;white-space:nowrap;flex-shrink:0;">${comp.files.map((f) => f.name.split('.').pop()).join(' · ')}</span>
          </span>
        </div>
      </button>
    `;
    };

    return html`
      <div class="studio-layout studio-layout-2col">
        <aside class="studio-sidebar">
          <h4>${t('studio.site_components')}</h4>
          <button
            type="button"
            class="btn btn-sm btn-secondary"
            style="width:100%;margin-bottom:0.6rem;justify-content:center;"
            @click=${() => host.openNewComponentModal(false)}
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
            @click=${() => host.openNewComponentModal(true)}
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
                  @click=${() => host.selectComponent(comp)}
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
                            host.openCSSOverrideForBuiltin(comp.name);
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
                              @click=${() => host.openCSSOverrideForBuiltin(bundle.name)}
                            >
                              ${t('studio.open_css_override')}
                            </button>
                          `
                        : html`
                            <button
                              type="button"
                              class="btn btn-sm btn-secondary"
                              ?disabled=${host.saving.get()}
                              @click=${() => host.createCSSOverrideForBuiltin(bundle.name)}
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
                            ?disabled=${host.saving.get() || host.deletingComponent.get()}
                            @click=${() => host.deleteConfirmComponent.set(bundle)}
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
                            host.componentFileContent.set(restored);
                            host.feedback.set({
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
                            ?disabled=${host.saving.get()}
                            @click=${() => host.saveComponentFile()}
                          >
                            ${host.saving.get() ? t('common.saving') : t('studio.save_to_draft')}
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
                          host.selectedComponentFilePath.set(f.path);
                          host.componentFileContent.set(f.content);
                          host.feedback.set(null);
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
                                style="border:1px dashed var(--border);cursor:pointer;color:var(--muted);opacity:${host.saving.get() ? '0.6' : '1'};"
                                title=${t('studio.add_css_file')}
                                ?disabled=${host.saving.get()}
                                @click=${() => void host.addFileToSiteComponent(bundle, 'css')}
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
                                style="border:1px dashed var(--border);cursor:pointer;color:var(--muted);opacity:${host.saving.get() ? '0.6' : '1'};"
                                title=${t('studio.add_ts_file')}
                                ?disabled=${host.saving.get()}
                                @click=${() => void host.addFileToSiteComponent(bundle, 'ts')}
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

                ${renderCodeEditor(
                  'studio-component-textarea',
                  langForFilePath(selectedFilePath),
                  host.componentFileContent.get(),
                  fb && !fb.ok ? fb.line : undefined,
                  (val) => host.componentFileContent.set(val),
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
        @close-dialog=${() => host.deleteConfirmComponent.set(null)}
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
                  ?disabled=${host.deletingComponent.get()}
                  @click=${() => host.deleteConfirmComponent.set(null)}
                >
                  ${t('common.cancel')}
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  style="background:var(--danger);color:#fff;border-color:var(--danger);"
                  ?disabled=${host.deletingComponent.get()}
                  @click=${() => host.confirmDeleteComponent()}
                >
                  ${host.deletingComponent.get() ? t('common.deleting') : t('common.delete')}
                </button>
              </div>
            `
          : nothing}
      </cms-dialog>
    `;

}
