import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { SignalWatcher } from '@lit-labs/signals';
import {
  PagefindResultData,
  searchQuerySignal,
  searchResultsSignal,
  searchTotalResultsSignal,
  searchLoadingSignal,
  searchSearchedSignal,
  searchPagefindAvailableSignal,
} from '../../stores/search-store';

interface PagefindModule {
  search: (query: string) => Promise<{
    results: Array<{ data: () => Promise<PagefindResultData> }>;
  }>;
}

@customElement('cms-search')
export class SiteSearch extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  mode: 'header' | 'page' = 'header';

  @property({ type: String })
  type = 'global'; // 'global' or any schema name

  @property({ type: String })
  scope = '';

  @property({ type: String })
  lang = 'nl';

  @property({ type: String })
  action = '/zoeken/';

  @property({ type: String })
  placeholder = '';

  private headerQuery = '';
  private headerResults: PagefindResultData[] = [];
  private pagefind: PagefindModule | null = null;
  private loadedScope: string | null = null;
  private currentSearchId = 0;
  private pageDebounceTimer: number | null = null;
  private headerDebounceTimer: number | null = null;
  private initialSearchTimer: number | null = null;

  override disconnectedCallback() {
    super.disconnectedCallback();
    if (this.pageDebounceTimer !== null) {
      window.clearTimeout(this.pageDebounceTimer);
      this.pageDebounceTimer = null;
    }
    if (this.headerDebounceTimer !== null) {
      window.clearTimeout(this.headerDebounceTimer);
      this.headerDebounceTimer = null;
    }
    if (this.initialSearchTimer !== null) {
      window.clearTimeout(this.initialSearchTimer);
      this.initialSearchTimer = null;
    }
  }

  override connectedCallback() {
    // Capture any prerendered header input value & focus before Lit renders over Light DOM
    let preInputVal = '';
    let wasFocused = false;
    let selStart: number | null = null;
    let selEnd: number | null = null;
    if (this.mode === 'header') {
      const existing = this.querySelector<HTMLInputElement>('input.search-input');
      if (existing) {
        preInputVal = existing.value || '';
        wasFocused = document.activeElement === existing;
        selStart = existing.selectionStart;
        selEnd = existing.selectionEnd;
        if (preInputVal) {
          this.headerQuery = preInputVal;
        }
      }
      // Clear prerendered Light DOM fallback form so Lit renders a single search input cleanly
      this.replaceChildren();
    }

    super.connectedCallback();

    if (this.mode === 'header') {
      void this.updateComplete.then(() => {
        const input = this.querySelector<HTMLInputElement>('input.search-input');
        if (wasFocused && input) {
          input.focus();
          if (selStart !== null && selEnd !== null) {
            try {
              input.setSelectionRange(selStart, selEnd);
            } catch {
              // ignore selection errors on search inputs
            }
          }
        }
        if (wasFocused || preInputVal.trim()) {
          void this.ensurePagefind().then(() => {
            if (preInputVal.trim()) {
              void this.runSearch(preInputVal);
            }
          });
        }
      });
      return;
    }

    if (this.mode === 'page') {
      const params = new URLSearchParams(window.location.search);
      const initialQuery = params.get('q') || '';
      if (initialQuery.trim()) {
        searchQuerySignal.set(initialQuery);
        this.syncScopeTabLinks(initialQuery);
        this.initialSearchTimer = window.setTimeout(() => {
          this.initialSearchTimer = null;
          this.runSearch(initialQuery);
        }, 50);
      } else {
        searchQuerySignal.set('');
        this.clearPageResults();
      }
    }
  }

  private clearPageResults() {
    searchResultsSignal.set([]);
    searchTotalResultsSignal.set(0);
    searchLoadingSignal.set(false);
    searchSearchedSignal.set(false);
  }

  private syncScopeTabLinks(val: string) {
    try {
      const tabs = document.querySelectorAll<HTMLAnchorElement>('.search-scope-tabs a.search-tab');
      tabs.forEach((tab) => {
        const tabUrl = new URL(tab.href, window.location.origin);
        if (val.trim()) {
          tabUrl.searchParams.set('q', val.trim());
        } else {
          tabUrl.searchParams.delete('q');
        }
        tab.href = tabUrl.pathname + tabUrl.search;
      });
    } catch {
      // ignore invalid URLs in scope tabs
    }
  }

  private async ensurePagefind() {
    let cleanScope = this.scope.trim().replace(/^\/+|\/+$/g, '');
    if (!cleanScope && this.lang) {
      cleanScope = `global-${this.lang}`;
    }
    if (this.pagefind && this.loadedScope === cleanScope) return;

    try {
      const pagefindUrl = cleanScope ? `/pagefind/${cleanScope}/pagefind.js` : '/pagefind/pagefind.js';
      const mod = (await import(/* @vite-ignore */ pagefindUrl)) as PagefindModule;
      this.pagefind = mod;
      this.loadedScope = cleanScope;
      searchPagefindAvailableSignal.set(true);
    } catch (err) {
      console.error(`Failed to load Pagefind from URL ${cleanScope}:`, err);
      this.pagefind = null;
      searchPagefindAvailableSignal.set(false);
    }
  }

  private async runSearch(val: string) {
    const searchId = ++this.currentSearchId;
    await this.ensurePagefind();

    if (searchId !== this.currentSearchId) return;

    if (!val.trim()) {
      if (this.mode === 'header') {
        this.headerResults = [];
        this.requestUpdate();
      } else {
        this.clearPageResults();
      }
      return;
    }

    if (!this.pagefind) {
      searchPagefindAvailableSignal.set(false);
      if (this.mode === 'header') {
        this.headerResults = [];
        this.requestUpdate();
      } else {
        searchResultsSignal.set([]);
        searchTotalResultsSignal.set(0);
        searchSearchedSignal.set(true);
        searchLoadingSignal.set(false);
      }
      return;
    }

    if (this.mode === 'page') {
      searchLoadingSignal.set(true);
    }

    try {
      const search = await this.pagefind.search(val);
      if (searchId !== this.currentSearchId) return;

      if (!search || !search.results) {
        if (this.mode === 'header') {
          this.headerResults = [];
          this.requestUpdate();
        } else {
          searchResultsSignal.set([]);
          searchTotalResultsSignal.set(0);
          searchSearchedSignal.set(true);
        }
        return;
      }
      const count = search.results.length;

      if (this.mode === 'header') {
        const top = await Promise.all(search.results.slice(0, 5).map((r) => r.data()));
        if (searchId !== this.currentSearchId) return;
        this.headerResults = top;
        this.requestUpdate();
      } else {
        const top = await Promise.all(search.results.slice(0, 100).map((r) => r.data()));
        if (searchId !== this.currentSearchId) return;
        searchTotalResultsSignal.set(count);
        searchResultsSignal.set(top);
        searchSearchedSignal.set(true);
      }
    } catch (err) {
      if (searchId !== this.currentSearchId) return;
      console.error('Pagefind search failed:', err);
      if (this.mode === 'header') {
        this.headerResults = [];
        this.requestUpdate();
      } else {
        searchResultsSignal.set([]);
        searchTotalResultsSignal.set(0);
        searchSearchedSignal.set(true);
      }
    } finally {
      if (searchId === this.currentSearchId && this.mode === 'page') {
        searchLoadingSignal.set(false);
      }
    }
  }

  private onHeaderInput(e: Event) {
    const val = (e.target as HTMLInputElement).value;
    this.headerQuery = val;
    if (this.headerDebounceTimer) {
      window.clearTimeout(this.headerDebounceTimer);
    }
    this.headerDebounceTimer = window.setTimeout(async () => {
      await this.ensurePagefind();
      await this.runSearch(val);
    }, 150);
  }

  private onHeaderSubmit(e: Event) {
    e.preventDefault();
    const val = this.headerQuery.trim();
    const fallbackAction =
      this.lang === 'fr' ? '/fr/recherche/' : this.lang === 'en' ? '/en/search/' : '/zoeken/';
    const target = this.action || fallbackAction;
    const url = `${target}?q=${encodeURIComponent(val)}`;
    window.location.href = url;
  }

  private applyPageQuery(val: string) {
    searchQuerySignal.set(val);

    const url = new URL(window.location.href);
    if (val.trim()) {
      url.searchParams.set('q', val.trim());
    } else {
      url.searchParams.delete('q');
    }
    url.searchParams.delete('page');
    window.history.replaceState({}, '', url.toString());

    this.syncScopeTabLinks(val);

    if (this.pageDebounceTimer) {
      window.clearTimeout(this.pageDebounceTimer);
      this.pageDebounceTimer = null;
    }
    if (!val.trim()) {
      this.clearPageResults();
      return;
    }
    this.pageDebounceTimer = window.setTimeout(() => {
      this.pageDebounceTimer = null;
      this.runSearch(val);
    }, 150);
  }

  private onPageInput(e: Event) {
    const val = (e.target as HTMLInputElement).value;
    this.applyPageQuery(val);
  }

  private onPageKeyDown(e: KeyboardEvent) {
    if (e.isComposing) return;
    const input = e.target as HTMLInputElement;
    if (e.key === 'Escape' && input.value.trim()) {
      e.preventDefault();
      this.applyPageQuery('');
      return;
    }
    if (e.key === 'Enter') {
      if (this.pageDebounceTimer) {
        window.clearTimeout(this.pageDebounceTimer);
        this.pageDebounceTimer = null;
      }
      if (input.value.trim()) {
        void this.runSearch(input.value);
      } else {
        this.clearPageResults();
      }
    }
  }

  private renderHeader() {
    const items = this.headerResults;
    const q = this.headerQuery.trim();
    const placeholder =
      this.placeholder ||
      (this.lang === 'fr'
        ? 'Rechercher...'
        : this.lang === 'nl'
          ? 'Zoeken...'
          : 'Search...');
    const target =
      this.action ||
      (this.lang === 'fr'
        ? '/fr/recherche/'
        : this.lang === 'nl'
          ? '/zoeken/'
          : '/en/search/');

    return html`
      <form class="header-search-form" action=${target} method="GET" @submit=${this.onHeaderSubmit}>
        <input
          class="search-input"
          type="search"
          name="q"
          placeholder=${placeholder}
          aria-label=${placeholder}
          .value=${this.headerQuery}
          @focus=${() => this.ensurePagefind()}
          @input=${(e: Event) => this.onHeaderInput(e)}
          autocomplete="off"
        />
        ${q && items.length > 0
          ? html`
              <div class="search-results" role="listbox">
                ${items.map(
                  (item) => html`
                    <a class="search-result-item" href=${item.url}>
                      <strong>${item.meta?.title ?? item.url}</strong>
                    </a>
                  `
                )}
                <a class="search-result-more" href="${target}?q=${encodeURIComponent(q)}">
                  ${this.lang === 'fr'
                    ? 'Voir tous les résultats'
                    : this.lang === 'nl'
                      ? 'Bekijk alle resultaten'
                      : 'View all results'} &rarr;
                </a>
              </div>
            `
          : ''}
      </form>
    `;
  }

  private renderPage() {
    const placeholder =
      this.placeholder ||
      (this.lang === 'fr'
        ? 'Rechercher...'
        : this.lang === 'nl'
          ? 'Zoeken...'
          : 'Search...');

    return html`
      <div class="search-page-box">
        <div class="search-input-wrap">
          <input
            class="search-page-input"
            type="search"
            placeholder=${placeholder}
            aria-label=${placeholder}
            .value=${searchQuerySignal.get()}
            @focus=${() => this.ensurePagefind()}
            @input=${(e: Event) => this.onPageInput(e)}
            @keydown=${(e: KeyboardEvent) => this.onPageKeyDown(e)}
            autocomplete="off"
          />
          ${searchLoadingSignal.get() ? html`<span class="search-spinner" aria-hidden="true">⌛</span>` : ''}
        </div>
      </div>
    `;
  }

  render() {
    if (this.mode === 'page') {
      return this.renderPage();
    }
    return this.renderHeader();
  }
}
