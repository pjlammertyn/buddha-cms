import { LitElement, html, PropertyValues } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { unsafeHTML } from 'lit/directives/unsafe-html.js';
import { SignalWatcher } from '@lit-labs/signals';
import DOMPurify from 'dompurify';
import '../cms-pagination/cms-pagination';
import {
  PagefindResultData,
  searchQuerySignal,
  searchResultsSignal,
  searchTotalResultsSignal,
  searchLoadingSignal,
  searchSearchedSignal,
} from '../../stores/search-store';

/** Allow only root-relative (non-protocol-relative) paths or http(s) URLs. */
export function sanitizeResultUrl(raw: string): string {
  const trimmed = String(raw || '').trim();
  if (!trimmed) return '#';
  if (trimmed.startsWith('/') && !trimmed.startsWith('//') && !trimmed.startsWith('/\\')) {
    return trimmed;
  }
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === 'http:' || parsed.protocol === 'https:') {
      return parsed.href;
    }
  } catch {
    // Reject malformed or dangerous schemes (javascript:, data:, vbscript:, etc.)
  }
  return '#';
}

/** Renders Pagefind search result cards and delegates paging to `<cms-pagination>`. */
@customElement('cms-search-results')
export class CmsSearchResults extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: Number, attribute: 'page-size' })
  pageSize = 5;

  @property({ type: String })
  lang = 'nl';

  @property({ type: String })
  type = 'global';

  @property({ type: String })
  badge = '';

  @property({ type: String, attribute: 'view-details-label' })
  viewDetailsLabel = '';

  @property({ type: Number })
  page = 1;

  private resultTemplateHtml = '';

  private extractTemplate() {
    if (this.resultTemplateHtml) return;
    const tmpl =
      this.querySelector<HTMLTemplateElement>('template[slot="result"]') ||
      this.querySelector<HTMLTemplateElement>('template[slot="results"]') ||
      this.querySelector<HTMLTemplateElement>('template');

    if (tmpl) {
      this.resultTemplateHtml = tmpl.innerHTML;
      tmpl.remove();
    }
  }

  override connectedCallback() {
    super.connectedCallback();
    this.extractTemplate();

    if (typeof window !== 'undefined') {
      const params = new URLSearchParams(window.location.search);
      const initialPage = parseInt(params.get('page') || '1', 10);
      if (initialPage > 1) {
        this.page = initialPage;
      }
    }
  }

  override firstUpdated(changedProperties: PropertyValues) {
    super.firstUpdated(changedProperties);
    this.extractTemplate();
  }

  private goToPage(p: number) {
    const items = searchResultsSignal.get();
    const totalPages = Math.max(1, Math.ceil(items.length / this.pageSize));
    const targetPage = Math.max(1, Math.min(p, totalPages));
    this.page = targetPage;

    const url = new URL(window.location.href);
    if (targetPage > 1) {
      url.searchParams.set('page', String(targetPage));
    } else {
      url.searchParams.delete('page');
    }
    window.history.replaceState({}, '', url.toString());

    const container = this.closest('.search-page-container') || this;
    if (container && typeof container.scrollIntoView === 'function') {
      const reduced = typeof window !== 'undefined' && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
      container.scrollIntoView({ behavior: reduced ? 'auto' : 'smooth', block: 'start' });
    }
  }

  private renderCard(item: PagefindResultData) {
    const title = item.meta?.title ? String(item.meta.title) : item.url;
    const url = sanitizeResultUrl(item.url);
    const rawExcerpt = item.excerpt || '';

    let badgeHtml = '';
    const isScoped = this.type && this.type !== 'global';
    if (isScoped && this.badge) {
      const safeType = this.type.replace(/[^a-z0-9_-]/gi, '');
      const temp = document.createElement('span');
      temp.className = `badge badge-${safeType}`;
      temp.textContent = this.badge;
      badgeHtml = temp.outerHTML;
    } else {
      const metaType = typeof item.meta?.type === 'string' ? item.meta.type.trim() : '';
      const metaLabel = typeof item.meta?.type_label === 'string' ? item.meta.type_label.trim() : '';
      const filterLabel = Array.isArray(item.filters?.type) && item.filters.type[0] ? String(item.filters.type[0]).trim() : '';
      const label = metaLabel || filterLabel;
      if (label) {
        const safeType = (metaType || 'item').replace(/[^a-z0-9_-]/gi, '') || 'item';
        const temp = document.createElement('span');
        temp.className = `badge badge-${safeType}`;
        temp.textContent = label;
        badgeHtml = temp.outerHTML;
      }
    }

    if (!this.resultTemplateHtml) {
      const cardClass = isScoped ? `search-card search-card-${this.type.replace(/[^a-z0-9_-]/gi, '')}` : 'search-card';
      return html`
        <li class=${cardClass}>
          ${badgeHtml ? html`<div class="search-card-badge-row">${unsafeHTML(badgeHtml)}</div>` : ''}
          <h2><a href=${url}>${title}</a></h2>
          <p class="search-card-url">${url}</p>
          ${rawExcerpt ? html`<p class="search-card-excerpt">${unsafeHTML(DOMPurify.sanitize(rawExcerpt))}</p>` : ''}
          ${isScoped && this.viewDetailsLabel
            ? html`<a class="result-card-action" href=${url}>${this.viewDetailsLabel} <span aria-hidden="true">&rarr;</span></a>`
            : ''}
        </li>
      `;
    }

    let cardStr = this.resultTemplateHtml;
    const safeHref = encodeURI(url).replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    cardStr = cardStr.replace(/\$\{url\}/g, safeHref);
    cardStr = cardStr.replace(/\$\{title\}/g, DOMPurify.sanitize(title));
    cardStr = cardStr.replace(/\$\{excerpt\}/g, DOMPurify.sanitize(rawExcerpt));
    cardStr = cardStr.replace(/\$\{badge\}/g, badgeHtml);

    return html`${unsafeHTML(DOMPurify.sanitize(cardStr, { ADD_TAGS: ['mark'] }))}`;
  }

  render() {
    this.extractTemplate();
    const loading = searchLoadingSignal.get();
    const searched = searchSearchedSignal.get();
    const q = searchQuerySignal.get().trim();
    const items = searchResultsSignal.get();
    const total = searchTotalResultsSignal.get();

    const totalPages = Math.max(1, Math.ceil(items.length / this.pageSize));
    const currentPage = Math.max(1, Math.min(this.page, totalPages));
    const startIndex = (currentPage - 1) * this.pageSize;
    const visibleItems = items.slice(startIndex, startIndex + this.pageSize);

    return html`
      <div class="search-page-results">
        ${loading ? html`<p class="muted">Loading results...</p>` : ''}
        ${!loading && searched && q && items.length === 0
          ? html`
              <div class="search-no-results alert alert-secondary" role="status" aria-live="polite">
                <p>
                  ${this.lang === 'fr'
                    ? `Aucun résultat trouvé pour "${q}".`
                    : this.lang === 'nl'
                      ? `Geen resultaten gevonden voor "${q}".`
                      : `No results found for "${q}".`}
                </p>
              </div>
            `
          : ''}
        ${!loading && items.length > 0
          ? html`
              <div class="search-results-meta" role="status" aria-live="polite">
                <p class="search-count muted">
                  ${total}
                  ${total === 1
                    ? this.lang === 'fr'
                      ? 'résultat trouvé'
                      : this.lang === 'nl'
                        ? 'resultaat gevonden'
                        : 'result found'
                    : this.lang === 'fr'
                      ? 'résultats trouvés'
                      : this.lang === 'nl'
                        ? 'resultaten gevonden'
                        : 'results found'}
                  ${totalPages > 1
                    ? ` — ${this.lang === 'fr' ? 'Page' : (this.lang === 'nl' ? 'Pagina' : 'Page')} ${currentPage} / ${totalPages}`
                    : ''}
                </p>
              </div>

              <ul class="search-cards-list">
                ${visibleItems.map((item) => this.renderCard(item))}
              </ul>

              ${totalPages > 1
                ? html`
                    <cms-pagination
                      .page=${currentPage}
                      .totalPages=${totalPages}
                      lang=${this.lang}
                      @cms-page-change=${(e: CustomEvent<{ page: number }>) => this.goToPage(e.detail.page)}
                    ></cms-pagination>
                  `
                : ''}
            `
          : ''}
      </div>
    `;
  }
}
