import { LitElement, html } from 'lit';
import { customElement } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { linkablePagesSignal, schemasSignal } from '../stores/cms-store';
import { localized, t } from '../stores/admin-i18n';
import './cms-search-input';

interface ParsedLinkItem {
  value: string;
  route: string;
  title: string;
  typeKey: string;
  typeLabel: string;
}

/**
 * Light DOM picker content for choosing an internal page link by content type and search query.
 * Designed to be rendered inside <cms-dialog>.
 * Dispatches `select-link` with `{ detail: { value, label } }`.
 */
@customElement('cms-link-picker')
export class CmsLinkPicker extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private selectedType = signal('');
  private query = signal('');

  override connectedCallback() {
    super.connectedCallback();
    requestAnimationFrame(() => {
      const input = this.querySelector('cms-search-input input') as HTMLInputElement | null;
      input?.focus();
    });
  }

  private select(item: ParsedLinkItem) {
    this.dispatchEvent(
      new CustomEvent<{ value: string; route: string; label: string }>('select-link', {
        detail: { value: item.value, route: item.route, label: item.title },
        bubbles: true,
        composed: true,
      })
    );
  }

  private parsedItems(): { items: ParsedLinkItem[]; types: Array<{ key: string; label: string }> } {
    const schemas = schemasSignal.get();
    const labelByFolder = new Map<string, { key: string; label: string }>();
    for (const sc of schemas) {
      const folderPart = (sc.folder || '').replace(/^content\//, '').replace(/\/$/, '');
      const scLabel = localized(sc.label, sc.labels) || sc.name;
      if (folderPart) {
        labelByFolder.set(folderPart, { key: sc.name, label: scLabel });
      }
      labelByFolder.set(sc.name, { key: sc.name, label: scLabel });
    }

    const typeMap = new Map<string, string>();
    const items: ParsedLinkItem[] = [];
    for (const raw of linkablePagesSignal.get()) {
      const isOverview = raw.value.startsWith('/');
      const folder = isOverview ? 'overzicht' : raw.value.includes('/') ? raw.value.split('/')[0] : 'other';
      const meta = isOverview
        ? { key: 'overview', label: 'Overzicht' }
        : labelByFolder.get(folder) ?? { key: folder, label: folder };
      const title = (raw.label || '').replace(/\s*\([^)]*\)$/, '').trim() || raw.value;
      typeMap.set(meta.key, meta.label);
      items.push({
        value: raw.value,
        route: raw.route || raw.value,
        title,
        typeKey: meta.key,
        typeLabel: meta.label,
      });
    }

    const types = Array.from(typeMap.entries())
      .map(([key, label]) => ({ key, label }))
      .sort((a, b) => a.label.localeCompare(b.label));

    return { items, types };
  }

  render() {
    const { items, types } = this.parsedItems();
    const activeType = this.selectedType.get();
    const q = this.query.get().trim().toLowerCase();

    const filtered = items.filter((item) => {
      if (activeType && item.typeKey !== activeType) return false;
      if (!q) return true;
      return (
        item.title.toLowerCase().includes(q) ||
        item.value.toLowerCase().includes(q) ||
        item.route.toLowerCase().includes(q) ||
        item.typeLabel.toLowerCase().includes(q)
      );
    });

    return html`
      <div class="cms-link-picker-body">
        <div class="cms-link-picker-controls">
          <div class="media-kind-tabs" role="tablist" aria-label=${t('nav.content_types')}>
            <button
              type="button"
              role="tab"
              aria-selected=${activeType === '' ? 'true' : 'false'}
              class="admin-lang-tab ${activeType === '' ? 'active' : ''}"
              @click=${() => this.selectedType.set('')}
            >
              ${t('media.tab_all')}
            </button>
            ${types.map(
              (tp) => html`
                <button
                  type="button"
                  role="tab"
                  aria-selected=${activeType === tp.key ? 'true' : 'false'}
                  class="admin-lang-tab ${activeType === tp.key ? 'active' : ''}"
                  @click=${() => this.selectedType.set(tp.key)}
                >
                  ${tp.label}
                </button>
              `
            )}
          </div>

          <cms-search-input
            name="link_q"
            .value=${this.query.get()}
            placeholder=${t('link_picker.search_placeholder')}
            label=${t('link_picker.search_placeholder')}
            .debounce=${150}
            @search-change=${(e: CustomEvent<{ value: string }>) => this.query.set(e.detail?.value ?? '')}
          ></cms-search-input>
        </div>

        <p class="visually-hidden" role="status" aria-live="polite">${filtered.length}</p>
        <div class="cms-link-picker-list">
          ${filtered.length === 0
            ? html`<p class="muted" style="padding:1rem;text-align:center;">${t('link_picker.empty')}</p>`
            : filtered.map(
                (item) => html`
                  <button
                    type="button"
                    class="cms-link-picker-item"
                    @click=${() => this.select(item)}
                  >
                    <span class="cms-link-picker-item-main">
                      <strong>${item.title}</strong>
                      <small class="muted"><code>${item.route}</code></small>
                    </span>
                    <span class="badge">${item.typeLabel}</span>
                  </button>
                `
              )}
        </div>
      </div>
    `;
  }
}
