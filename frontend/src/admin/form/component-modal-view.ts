import { html, nothing } from 'lit';
import type { Signal } from '@lit-labs/signals';
import {
  componentsSignal,
  type ComponentSchema,
  type ListEditorConfig,
  type SchemaField,
} from '../../stores/cms-store';
import { localized, t } from '../../stores/admin-i18n';

export interface ActiveComponentInsert {
  fieldName: string;
  schema: ComponentSchema;
  values: Record<string, any>;
  editRange?: { start: number; end: number };
  blockIdx?: number;
}

export interface ActiveImageModalState {
  fieldName: string;
  mode?: 'image' | 'file' | 'markdown' | 'component';
  filterKind?: '' | 'image' | 'file';
  parentKey?: string;
  isComponentField?: boolean;
  blockIdx?: number;
  scope?: string;
}

export type ActiveLinkModalState =
  | { mode: 'markdown'; fieldName: string; blockIdx?: number; scope?: string }
  | { mode: 'component'; fieldName: string; parentKey?: string }
  | { mode: 'callback'; onSelect: (route: string, label: string) => void }
  | null;

export interface ComponentModalHost {
  activeComponentInsert: Signal.State<ActiveComponentInsert | null>;
  activeImageModal: Signal.State<ActiveImageModalState | null>;
  activeLinkModal: Signal.State<ActiveLinkModalState>;
  availableForms: Signal.State<Array<{ id: string; title: string }>>;
  loadingAvailableForms: Signal.State<boolean>;
  loadedAvailableForms: boolean;
  ensureAvailableFormsLoaded(force?: boolean): Promise<void>;
  formBuilderURL(formId?: string): string;
  componentStudioURL(compName: string): string;
  updateComponentValue(key: string, val: any, parentKey?: string): void;
  insertActiveComponent(): void;
}

export function renderStructuredListEditor(
  host: ComponentModalHost,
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
      host.updateComponentValue(fieldName, serialize(nextRows), parentKey);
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
                                      host.activeLinkModal.set({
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

export function renderComponentFieldInput(host: ComponentModalHost, f: SchemaField, parentKey?: string): unknown {
    const active = host.activeComponentInsert.get();
    if (!active) return '';
    const currentVal = parentKey
      ? (active.values[parentKey] && active.values[parentKey][f.name]) ?? ''
      : active.values[f.name] ?? '';

    // Visual structured list editors (no raw pipes/colons exposed to editors)
    if (!parentKey && active.schema.name === 'quick_actions' && f.name === 'items') {
      return html`
        <div style="margin-top:0.5rem;">
          <label style="font-size:0.85rem;display:block;margin-bottom:0.2rem;font-weight:600;">${localized(f.label, f.labels) || f.name}</label>
          ${renderStructuredListEditor(host, f.name, String(currentVal), '||', '::', [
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
          ${renderStructuredListEditor(host, f.name, String(currentVal), '||', '::', [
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
          ${renderStructuredListEditor(host, 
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
          ${childComp.fields.map((cf) => renderComponentFieldInput(host, cf, f.name))}
        </div>
      `;
    }

    if (!parentKey && active.schema.name === 'form' && f.name === 'form_id') {
      if (!host.loadedAvailableForms && !host.loadingAvailableForms.get()) {
        void host.ensureAvailableFormsLoaded();
      }
      const selectedId = String(currentVal || '').trim();
      const forms = host.availableForms.get();
      const loading = host.loadingAvailableForms.get();
      const hasSelectedInList = selectedId !== '' && forms.some((item) => item.id === selectedId);
      return html`
        <div style="margin-top:0.5rem;">
          <label style="font-size:0.85rem;display:block;margin-bottom:0.2rem;">${localized(f.label, f.labels) || f.name}</label>
          <div style="display:flex;gap:0.5rem;align-items:center;flex-wrap:wrap;">
            <select
              style="flex:1;min-width:180px;font-size:0.9rem;"
              .value=${selectedId}
              @change=${(e: Event) =>
                host.updateComponentValue(f.name, (e.target as HTMLSelectElement).value, parentKey)}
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
              href=${host.formBuilderURL(selectedId)}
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
              @click=${() => host.activeLinkModal.set({ mode: 'component', fieldName: f.name, parentKey })}
            >
              🔗 Kies pagina
            </button>
            ${currentVal
              ? html`
                  <button
                    type="button"
                    class="btn btn-sm btn-secondary"
                    aria-label="Link wissen"
                    @click=${() => host.updateComponentValue(f.name, '', parentKey)}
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
                    host.activeImageModal.set({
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
                  host.updateComponentValue(f.name, (e.target as HTMLTextAreaElement).value, parentKey)}
              ></textarea>
            `
          : f.options && f.options.length > 0
            ? html`
                <select
                  style="width:100%;font-size:0.9rem;"
                  .value=${String(currentVal)}
                  @change=${(e: Event) =>
                    host.updateComponentValue(f.name, (e.target as HTMLSelectElement).value, parentKey)}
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
                    host.updateComponentValue(f.name, (e.target as HTMLInputElement).value, parentKey)}
                />
              `}
      </div>
    `;

}

export function renderComponentInsertModal(host: ComponentModalHost) {
  const active = host.activeComponentInsert.get();
  if (!active) return '';
  const compDesc = localized(active.schema.description, active.schema.descriptions);

  return html`
    <div>
      ${compDesc ? html`<p class="muted" style="font-size:0.85rem;margin:0 0 0.75rem;">${compDesc}</p>` : ''}
      ${active.schema.fields.map((f) => renderComponentFieldInput(host, f))}
      <div style="display:flex;gap:0.5rem;margin-top:1.25rem;padding-top:0.75rem;border-top:1px solid var(--border);justify-content:flex-end;">
        <a
          class="btn btn-sm btn-secondary"
          style="margin-right:auto;text-decoration:none;"
          href=${host.componentStudioURL(active.schema.name)}
        >
          ${t('form.open_component')} &#8599;
        </a>
        <button
          type="button"
          class="btn btn-sm btn-secondary"
          @click=${() => host.activeComponentInsert.set(null)}
        >
          ${t('common.cancel')}
        </button>
        <button
          type="button"
          class="btn btn-sm btn-primary"
          @click=${() => host.insertActiveComponent()}
        >
          ${active.editRange ? 'Update Component' : 'Insert into Markdown'}
        </button>
      </div>
    </div>
  `;
}
