import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { t } from '../stores/admin-i18n';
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

  override connectedCallback() {
    super.connectedCallback();
    this.currentQuery.set(this.query || '');
    this.currentCount.set(this.countText || '');
    const targetEl = this.targetElement();
    if (targetEl) {
      targetEl.addEventListener('click', this.boundClickHandler);
    }
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    if (this.controller) {
      this.controller.abort();
      this.controller = null;
    }
    const targetEl = this.targetElement();
    if (targetEl) {
      targetEl.removeEventListener('click', this.boundClickHandler);
    }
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
