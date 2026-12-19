import { ReactiveElement } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import '../cms-pagination/cms-pagination';
import type { CmsPagination } from '../cms-pagination/cms-pagination';
import {
  searchLoadingSignal,
  searchPagefindAvailableSignal,
  searchQuerySignal,
  searchResultsSignal,
  searchSearchedSignal,
} from '../../stores/search-store';

function normalizePath(rawUrl: string): string {
  const trimmed = (rawUrl || '').trim();
  if (!trimmed) return '';
  let pathname = trimmed;
  try {
    pathname = new URL(trimmed, 'http://local.invalid').pathname;
  } catch {
    pathname = trimmed.split('#')[0].split('?')[0];
  }
  pathname = pathname.replace(/\/index\.html$/i, '/');
  if (!pathname.startsWith('/')) {
    pathname = '/' + pathname;
  }
  if (pathname.length > 1 && !pathname.endsWith('/')) {
    pathname += '/';
  }
  return pathname.toLowerCase();
}

interface UIMessages {
  loading: string;
  resultsCount: (matched: number, total: number) => string;
  pageOf: (page: number, totalPages: number) => string;
  emptyHint: string;
}

function messagesForLang(lang: string): UIMessages {
  const code = (lang || 'nl').trim().toLowerCase();
  if (code === 'fr') {
    return {
      loading: 'Recherche en cours...',
      resultsCount: (m, t) => `${m} sur ${t} résultats`,
      pageOf: (p, tp) => `Page ${p} sur ${tp}`,
      emptyHint: ' — ajustez votre recherche ou filtre.',
    };
  }
  if (code === 'en') {
    return {
      loading: 'Searching...',
      resultsCount: (m, t) => `${m} of ${t} results`,
      pageOf: (p, tp) => `Page ${p} of ${tp}`,
      emptyHint: ' — adjust your search term or filter.',
    };
  }
  return {
    loading: 'Zoeken...',
    resultsCount: (m, t) => `${m} van ${t} resultaten`,
    pageOf: (p, tp) => `Pagina ${p} van ${tp}`,
    emptyHint: ' — pas uw zoekterm of filter aan.',
  };
}

class LightReactiveElement extends ReactiveElement {}

@customElement('cms-content-list')
export class CmsContentList extends SignalWatcher(LightReactiveElement) {
  protected override createRenderRoot() {
    return this;
  }

  @property({ type: String })
  scope = '';

  @property({ type: String })
  lang = 'nl';

  @property({ type: Number, attribute: 'page-size' })
  pageSize = 0;

  private activeFilters = signal<Record<string, string>>({});
  private currentPage = signal(1);
  private totalCount = 0;
  private totalPages = 1;

  private listEl: HTMLElement | null = null;
  private initialItems: HTMLElement[] = [];
  private statusEl: HTMLElement | null = null;
  private resetBtn: HTMLButtonElement | null = null;
  private pagerEl: CmsPagination | null = null;
  private filterSelects: HTMLSelectElement[] = [];
  private cleanupListeners: Array<() => void> = [];

  override connectedCallback() {
    super.connectedCallback();
    this.cleanupDOMListeners();

    this.listEl =
      this.querySelector<HTMLElement>('[data-content-list-items]') ||
      this.querySelector<HTMLElement>('.card-grid') ||
      this.querySelector<HTMLElement>('ul, ol');

    if (this.listEl) {
      if (this.initialItems.length === 0) {
        this.initialItems = Array.from(this.listEl.children).filter(
          (el): el is HTMLElement => el instanceof HTMLElement
        );
      }
      this.totalCount = this.initialItems.length;
    }

    this.statusEl = this.querySelector<HTMLElement>('[data-content-list-status]');
    this.resetBtn = this.querySelector<HTMLButtonElement>('[data-content-list-reset]');
    const pager = this.ensurePagerEl();
    const onPageChange = (e: Event) => {
      const detail = (e as CustomEvent<{ page?: number }>).detail;
      if (detail && typeof detail.page === 'number') {
        this.goToPage(detail.page);
      }
    };
    pager.addEventListener('cms-page-change', onPageChange);
    this.cleanupListeners.push(() => pager.removeEventListener('cms-page-change', onPageChange));

    this.filterSelects = Array.from(this.querySelectorAll<HTMLSelectElement>('select[data-filter]'));
    for (const sel of this.filterSelects) {
      const key = (sel.dataset.filter || 'tags').trim() || 'tags';
      if (sel.options.length <= 1 && !sel.dataset.populated) {
        const valueSet = new Set<string>();
        for (const item of this.initialItems) {
          const raw = item.getAttribute(`data-filter-${key}`) || '';
          for (const part of raw.split('|')) {
            const trimmed = part.trim();
            if (trimmed) valueSet.add(trimmed);
          }
        }
        const sorted = Array.from(valueSet).sort((a, b) => a.localeCompare(b, this.lang || 'nl'));
        for (const val of sorted) {
          const opt = document.createElement('option');
          opt.value = val;
          opt.textContent = val;
          sel.appendChild(opt);
        }
        sel.dataset.populated = '1';
      }
      const onChange = () => {
        this.activeFilters.set({
          ...this.activeFilters.get(),
          [key]: sel.value,
        });
        this.goToPage(1, false);
      };
      sel.addEventListener('change', onChange);
      this.cleanupListeners.push(() => sel.removeEventListener('change', onChange));
    }

    if (this.resetBtn) {
      const onReset = () => this.clearAll();
      this.resetBtn.addEventListener('click', onReset);
      this.cleanupListeners.push(() => this.resetBtn?.removeEventListener('click', onReset));
    }

    if (typeof window !== 'undefined') {
      const params = new URLSearchParams(window.location.search);
      const initialPage = parseInt(params.get('page') || '1', 10);
      if (initialPage > 1) {
        this.currentPage.set(initialPage);
      }
    }
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    this.cleanupDOMListeners();
  }

  private cleanupDOMListeners() {
    for (const fn of this.cleanupListeners) {
      fn();
    }
    this.cleanupListeners = [];
  }

  private ensurePagerEl(): CmsPagination {
    if (this.pagerEl) {
      return this.pagerEl;
    }
    const existing = this.querySelector<CmsPagination>('cms-pagination');
    if (existing) {
      this.pagerEl = existing;
      return existing;
    }
    const legacy = this.querySelector<HTMLElement>('[data-content-list-pager]');
    const pager = document.createElement('cms-pagination') as CmsPagination;
    pager.lang = this.lang;
    pager.setAttribute('data-content-list-pager', '');
    if (legacy) {
      const aria = legacy.getAttribute('aria-label');
      if (aria) {
        pager.label = aria;
      }
      legacy.replaceWith(pager);
    } else {
      this.appendChild(pager);
    }
    this.pagerEl = pager;
    return pager;
  }

  protected override update(changed: Map<string, unknown>) {
    this.syncList();
    super.update(changed);
  }

  private itemURL(el: HTMLElement): string {
    const raw = el.dataset.url || el.querySelector('a[href]')?.getAttribute('href') || '';
    return normalizePath(raw);
  }

  private clearAll() {
    for (const sel of this.filterSelects) {
      sel.value = '';
    }
    this.activeFilters.set({});
    searchQuerySignal.set('');
    searchResultsSignal.set([]);
    searchLoadingSignal.set(false);
    searchSearchedSignal.set(false);
    this.currentPage.set(1);

    if (typeof window !== 'undefined') {
      const url = new URL(window.location.href);
      url.searchParams.delete('q');
      url.searchParams.delete('page');
      window.history.replaceState({}, '', url.toString());

      try {
        document.querySelectorAll<HTMLAnchorElement>('.search-scope-tabs a.search-tab').forEach((tab) => {
          const tabUrl = new URL(tab.href, window.location.origin);
          tabUrl.searchParams.delete('q');
          tab.href = tabUrl.pathname + tabUrl.search;
        });
      } catch {
        // ignore invalid tab hrefs
      }
    }
  }

  private goToPage(page: number, scroll = true) {
    const clamped = Math.max(1, Math.min(this.totalPages, page));
    if (clamped !== this.currentPage.get()) {
      this.currentPage.set(clamped);
    }

    if (typeof window !== 'undefined') {
      const url = new URL(window.location.href);
      if (clamped > 1) {
        url.searchParams.set('page', String(clamped));
      } else {
        url.searchParams.delete('page');
      }
      window.history.replaceState({}, '', url.toString());

      if (scroll) {
        const reduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        this.scrollIntoView({ behavior: reduced ? 'auto' : 'smooth', block: 'start' });
      }
    }
  }

  private syncList() {
    if (!this.listEl) return;
    const q = searchQuerySignal.get().trim();
    const pfResults = searchResultsSignal.get();
    const pfAvailable = searchPagefindAvailableSignal.get();
    const pfLoading = searchLoadingSignal.get();
    const pfSearched = searchSearchedSignal.get();
    const filters = this.activeFilters.get();

    let candidates: HTMLElement[];
    if (!q) {
      candidates = [...this.initialItems];
    } else if (pfAvailable && pfSearched) {
      const rankMap = new Map<string, number>();
      pfResults.forEach((r, idx) => {
        const p = normalizePath(r.url || '');
        if (p && !rankMap.has(p)) {
          rankMap.set(p, idx);
        }
      });
      candidates = this.initialItems
        .filter((el) => {
          const u = this.itemURL(el);
          return u !== '' && rankMap.has(u);
        })
        .sort((a, b) => (rankMap.get(this.itemURL(a)) ?? 0) - (rankMap.get(this.itemURL(b)) ?? 0));
    } else {
      const qLower = q.toLowerCase();
      candidates = this.initialItems.filter((el) =>
        (el.dataset.filterText || el.textContent || '').toLowerCase().includes(qLower)
      );
    }

    const activeFilterEntries = Object.entries(filters).filter(([, val]) => Boolean(val));
    const matched =
      activeFilterEntries.length === 0
        ? candidates
        : candidates.filter((el) =>
            activeFilterEntries.every(([key, selected]) => {
              const tags = (el.getAttribute(`data-filter-${key}`) || '')
                .split('|')
                .map((s) => s.trim())
                .filter(Boolean);
              return tags.includes(selected);
            })
          );

    const matchedSet = new Set(matched);
    const remaining = this.initialItems.filter((el) => !matchedSet.has(el));
    const desiredOrder = [...matched, ...remaining];
    const currentOrder = Array.from(this.listEl.children);
    const orderChanged =
      desiredOrder.length !== currentOrder.length ||
      desiredOrder.some((el, i) => currentOrder[i] !== el);
    if (orderChanged) {
      for (const el of desiredOrder) {
        this.listEl.appendChild(el);
      }
    }

    const size = this.pageSize > 0 ? this.pageSize : 0;
    const pages = size > 0 ? Math.max(1, Math.ceil(matched.length / size)) : 1;
    this.totalPages = pages;

    let page = this.currentPage.get();
    if (page > pages) {
      page = pages;
      this.currentPage.set(page);
    } else if (page < 1) {
      page = 1;
      this.currentPage.set(1);
    }

    const start = size > 0 ? (page - 1) * size : 0;
    const end = size > 0 ? start + size : matched.length;
    const visibleSet = new Set(matched.slice(start, end));
    for (const el of this.initialItems) {
      el.hidden = !visibleSet.has(el);
    }

    if (this.resetBtn) {
      this.resetBtn.hidden = !(q || activeFilterEntries.length > 0);
    }

    if (this.pagerEl) {
      this.pagerEl.lang = this.lang;
      this.pagerEl.page = page;
      this.pagerEl.totalPages = size > 0 ? pages : 1;
    }

    if (this.statusEl) {
      const msg = messagesForLang(this.lang);
      if (pfLoading && q) {
        this.statusEl.textContent = msg.loading;
      } else {
        const parts = [msg.resultsCount(matched.length, this.totalCount)];
        if (size > 0 && pages > 1) {
          parts.push(` · ${msg.pageOf(page, pages)}`);
        }
        if (matched.length === 0) {
          parts.push(msg.emptyHint);
        }
        this.statusEl.textContent = parts.join('');
      }
    }
  }
}
