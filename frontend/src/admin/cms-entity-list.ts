import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { t } from '../stores/admin-i18n';
import {
  ensurePresenceConnected,
  getClientId,
  presenceByResourceSignal,
  subscribeResourceUpdates,
  type PresenceEntry,
} from '../stores/presence-store';
import './cms-search-input';

/**
 * Light DOM Lit controller for the Admin Entity List page.
 * Renders the debounced <cms-search-input> + item count bar and progressively enhances
 * server-rendered pagination, clear links, and entity deletion on its target container.
 */
@customElement('cms-entity-list')
export class CmsEntityList extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  action = '';

  @property({ type: String })
  query = '';

  @property({ type: String })
  placeholder = 'Filter op naam/titel of ID/slug...';

  @property({ type: String })
  target = '#admin-entity-results';

  @property({ type: Number })
  debounce = 300;

  @property({ type: String, attribute: 'count-text' })
  countText = '';

  private currentQuery = signal('');
  private currentCount = signal('');
  private loading = signal(false);
  private controller: AbortController | null = null;
  private boundClickHandler = (e: Event) => this.handleTargetClick(e);
  private unsubUpdates: (() => void) | null = null;
  private refreshTimer: number | null = null;

  override connectedCallback() {
    super.connectedCallback();
    this.currentQuery.set(this.query || '');
    this.currentCount.set(this.countText || '');
    const targetEl = this.targetElement();
    if (targetEl) {
      targetEl.addEventListener('click', this.boundClickHandler);
    }
    ensurePresenceConnected();
    const listType = this.entityType();
    if (listType) {
      this.unsubUpdates = subscribeResourceUpdates((evt) => {
        if (!evt.resource.startsWith(`entity:${listType}/`)) return;
        if (this.refreshTimer !== null) {
          window.clearTimeout(this.refreshTimer);
        }
        this.refreshTimer = window.setTimeout(() => {
          this.refreshTimer = null;
          if (!this.loading.get()) {
            void this.loadListURL(window.location.pathname + window.location.search, false);
          }
        }, 400);
      });
    }
    this.syncPresenceBadges();
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    if (this.controller) {
      this.controller.abort();
      this.controller = null;
    }
    if (this.unsubUpdates) {
      this.unsubUpdates();
      this.unsubUpdates = null;
    }
    if (this.refreshTimer !== null) {
      window.clearTimeout(this.refreshTimer);
      this.refreshTimer = null;
    }
    const targetEl = this.targetElement();
    if (targetEl) {
      targetEl.removeEventListener('click', this.boundClickHandler);
    }
  }

  protected override updated(changed: Map<string, unknown>) {
    super.updated(changed);
    this.syncPresenceBadges();
  }

  private entityType(): string {
    const match = (this.action || window.location.pathname).match(/\/admin\/entities\/([^/]+)\/?/);
    return match ? decodeURIComponent(match[1]) : '';
  }

  private syncPresenceBadges() {
    const targetEl = this.targetElement();
    if (!targetEl) return;
    const typeName = this.entityType();
    if (!typeName) return;
    const presenceMap = presenceByResourceSignal.get();
    const myId = getClientId();
    const rows = targetEl.querySelectorAll('tbody tr');
    rows.forEach((row) => {
      const keys = new Set<string>();
      const delBtn = row.querySelector('.btn-delete-entity') as HTMLElement | null;
      const slug = delBtn?.getAttribute('data-slug')?.trim();
      if (slug) {
        keys.add(`entity:${typeName}/${slug}`);
      }
      row.querySelectorAll('a[href*="/admin/entities/"]').forEach((link) => {
        const href = link.getAttribute('href') || '';
        const m = href.match(/\/admin\/entities\/([^/]+)\/edit\/([^?#]+)(?:\?.*?\blang=([^&#]+))?/);
        if (!m) return;
        const tName = decodeURIComponent(m[1]);
        const baseId = decodeURIComponent(m[2]);
        const lang = m[3] ? decodeURIComponent(m[3]) : '';
        keys.add(`entity:${tName}/${baseId}`);
        if (lang && !baseId.endsWith(`-${lang}`)) {
          keys.add(`entity:${tName}/${baseId}-${lang}`);
        }
      });

      const active: PresenceEntry[] = [];
      const seen = new Set<string>();
      for (const k of keys) {
        const list = presenceMap.get(k);
        if (!list) continue;
        for (const entry of list) {
          if (entry.client_id === myId || seen.has(entry.client_id)) continue;
          seen.add(entry.client_id);
          active.push(entry);
        }
      }

      const cell = row.querySelector('th[scope="row"], td');
      if (!cell) return;
      let container = cell.querySelector('.cms-row-presence') as HTMLElement | null;
      if (active.length === 0) {
        container?.remove();
        return;
      }
      if (!container) {
        container = document.createElement('span');
        container.className = 'cms-row-presence';
        container.style.cssText = 'display:inline-flex;gap:0.3rem;margin-left:0.5rem;flex-wrap:wrap;vertical-align:middle;';
        const strong = cell.querySelector('strong');
        if (strong && strong.parentNode === cell) {
          strong.after(container);
        } else {
          cell.appendChild(container);
        }
      }
      container.innerHTML = '';
      for (const entry of active) {
        const pill = document.createElement('span');
        pill.className = 'cms-presence-pill';
        const isEditing = entry.mode === 'editing';
        pill.textContent = isEditing
          ? t('collab.row_editing', { name: entry.name }, `${entry.name} editing`)
          : t('collab.row_viewing', { name: entry.name }, `${entry.name} viewing`);
        pill.style.cssText = isEditing
          ? 'display:inline-flex;align-items:center;padding:0.1rem 0.45rem;border-radius:999px;font-size:0.72rem;font-weight:600;background:#fef3c7;color:#92400e;border:1px solid #f59e0b;'
          : 'display:inline-flex;align-items:center;padding:0.1rem 0.45rem;border-radius:999px;font-size:0.72rem;font-weight:500;background:#eff6ff;color:#1d4ed8;border:1px solid #93c5fd;';
        container.appendChild(pill);
      }
    });
  }

  private targetElement(): HTMLElement | null {
    return this.target ? (document.querySelector(this.target) as HTMLElement | null) : null;
  }

  private buildURL(query: string): string {
    const base = this.action || window.location.pathname;
    const url = new URL(base, window.location.origin);
    const trimmed = (query || '').trim();
    if (trimmed) {
      url.searchParams.set('q', trimmed);
    }
    return url.pathname + url.search;
  }

  private async loadListURL(targetURL: string, updateHistory: boolean) {
    const targetEl = this.targetElement();
    if (!targetEl) {
      window.location.href = targetURL;
      return;
    }
    if (this.controller) {
      this.controller.abort();
    }
    this.controller = new AbortController();
    this.loading.set(true);
    targetEl.style.opacity = '0.6';

    try {
      const res = await fetch(targetURL, {
        headers: { 'X-Requested-With': 'fetch' },
        signal: this.controller.signal,
      });
      if (!res.ok) return;
      const htmlText = await res.text();
      const doc = new DOMParser().parseFromString(htmlText, 'text/html');
      const nextResults = doc.querySelector(this.target);
      if (nextResults) {
        targetEl.innerHTML = nextResults.innerHTML;
        this.syncPresenceBadges();
      }
      const nextListEl = doc.querySelector('cms-entity-list');
      if (nextListEl) {
        const nextCount = nextListEl.getAttribute('count-text') || '';
        this.currentCount.set(nextCount);
      }
      const urlObj = new URL(targetURL, window.location.origin);
      this.currentQuery.set((urlObj.searchParams.get('q') || '').trim());
      if (updateHistory) {
        window.history.replaceState(null, '', urlObj.pathname + urlObj.search);
      }
    } catch (err: unknown) {
      if (!(err instanceof DOMException && err.name === 'AbortError')) {
        window.location.href = targetURL;
      }
    } finally {
      this.loading.set(false);
      targetEl.style.opacity = '';
    }
  }

  private handleSearchChange(e: CustomEvent<{ value: string }>) {
    const nextVal = e.detail?.value ?? '';
    this.currentQuery.set(nextVal);
    void this.loadListURL(this.buildURL(nextVal), true);
  }

  private async handleTargetClick(e: Event) {
    const target = e.target as HTMLElement | null;
    if (!target || !target.closest) return;

    const clearLink = target.closest('.admin-clear-filter') as HTMLAnchorElement | null;
    if (clearLink) {
      e.preventDefault();
      const searchInput = this.querySelector('cms-search-input') as (HTMLElement & { clear?: () => void }) | null;
      if (searchInput && typeof searchInput.clear === 'function') {
        searchInput.clear();
      } else {
        this.currentQuery.set('');
        void this.loadListURL(this.buildURL(''), true);
      }
      return;
    }

    const pageLink = target.closest('.admin-pagination a') as HTMLAnchorElement | null;
    if (pageLink) {
      e.preventDefault();
      const href = pageLink.getAttribute('href');
      if (href) {
        void this.loadListURL(href, true);
      }
      return;
    }

    const deleteBtn = target.closest('.btn-delete-entity') as HTMLButtonElement | null;
    if (deleteBtn) {
      const type = deleteBtn.getAttribute('data-type');
      const slug = deleteBtn.getAttribute('data-slug');
      if (!type || !slug) return;
      if (!window.confirm(t('list.confirm_delete', { slug, type }))) {
        return;
      }
      deleteBtn.disabled = true;
      deleteBtn.textContent = t('common.deleting');
      try {
        const res = await fetch(`/api/cms/entities/${encodeURIComponent(type)}/${encodeURIComponent(slug)}`, {
          method: 'DELETE',
        });
        if (res.ok) {
          await this.loadListURL(window.location.pathname + window.location.search, false);
        } else {
          const err = await res.json().catch(() => ({ error: 'Unknown error' }));
          window.alert(t('list.delete_error', { error: err.error || 'Unknown error' }));
          deleteBtn.disabled = false;
          deleteBtn.textContent = t('common.delete');
        }
      } catch {
        window.alert(t('list.delete_network_error'));
        deleteBtn.disabled = false;
        deleteBtn.textContent = t('common.delete');
      }
    }
  }

  render() {
    // Subscribe reactively to presenceByResourceSignal so updated() refreshes row pills
    void presenceByResourceSignal.get();
    return html`
      <div class="admin-filter-form">
        <cms-search-input
          name="q"
          .value=${this.currentQuery.get()}
          placeholder=${this.placeholder}
          label=${this.placeholder}
          .debounce=${this.debounce}
          @search-change=${this.handleSearchChange}
        ></cms-search-input>
        <span class="muted admin-entity-count" aria-live="polite">
          ${this.loading.get() ? t('common.filtering') : this.currentCount.get()}
        </span>
      </div>
    `;
  }
}
