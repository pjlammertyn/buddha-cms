import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';

interface PaginationMessages {
  ariaLabel: string;
  prev: string;
  next: string;
}

function messagesForLang(lang: string): PaginationMessages {
  const code = (lang || 'nl').trim().toLowerCase();
  if (code === 'fr') {
    return {
      ariaLabel: 'Pagination',
      prev: 'Précédent',
      next: 'Suivant',
    };
  }
  if (code === 'en') {
    return {
      ariaLabel: 'Pagination',
      prev: 'Previous',
      next: 'Next',
    };
  }
  return {
    ariaLabel: 'Paginatie',
    prev: 'Vorige',
    next: 'Volgende',
  };
}

/** Shared Light DOM pagination bar emitting `cms-page-change` events. */
@customElement('cms-pagination')
export class CmsPagination extends LitElement {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: Number })
  page = 1;

  @property({ type: Number, attribute: 'total-pages' })
  totalPages = 1;

  @property({ type: String })
  lang = 'nl';

  @property({ type: String })
  label = '';

  private selectPage(target: number) {
    const pages = Math.max(1, this.totalPages);
    const current = Math.max(1, Math.min(pages, this.page));
    const next = Math.max(1, Math.min(pages, target));
    if (next === current) {
      return;
    }
    this.page = next;
    this.dispatchEvent(
      new CustomEvent('cms-page-change', {
        detail: { page: next },
        bubbles: true,
        composed: true,
      }),
    );
  }

  override render() {
    const pages = Math.max(1, this.totalPages);
    if (pages <= 1) {
      return nothing;
    }

    const cur = Math.max(1, Math.min(pages, this.page));
    const msg = messagesForLang(this.lang);
    const ariaLabel = this.label.trim() || msg.ariaLabel;
    const nums = Array.from({ length: pages }, (_, i) => i + 1);

    return html`
      <nav class="cms-pagination" aria-label=${ariaLabel}>
        <button
          type="button"
          class="btn btn-secondary cms-page-btn cms-page-prev"
          ?disabled=${cur <= 1}
          @click=${() => this.selectPage(cur - 1)}
        >
          &larr; ${msg.prev}
        </button>
        <div class="cms-page-numbers">
          ${nums.map(
            (n) => html`
              <button
                type="button"
                class="cms-page-num ${n === cur ? 'active' : ''}"
                aria-current=${n === cur ? 'page' : nothing}
                @click=${() => this.selectPage(n)}
              >
                ${n}
              </button>
            `,
          )}
        </div>
        <button
          type="button"
          class="btn btn-secondary cms-page-btn cms-page-next"
          ?disabled=${cur >= pages}
          @click=${() => this.selectPage(cur + 1)}
        >
          ${msg.next} &rarr;
        </button>
      </nav>
    `;
  }
}
