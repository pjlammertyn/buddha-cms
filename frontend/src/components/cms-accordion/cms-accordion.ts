import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';

let nextAccordionId = 0;

export interface AccordionItem {
  question: string;
  answer: string;
}

function parseItems(raw: string): AccordionItem[] {
  const trimmed = (raw || '').trim();
  if (!trimmed) return [];
  if (trimmed.startsWith('[')) {
    try {
      const parsed = JSON.parse(trimmed);
      if (Array.isArray(parsed)) {
        return parsed
          .filter((i) => i && typeof i.question === 'string' && typeof i.answer === 'string')
          .map((i) => ({ question: i.question.trim(), answer: i.answer.trim() }));
      }
    } catch {
      // fall through to pipe format
    }
  }
  // Pipe-delimited format: "Question 1::Answer 1||Question 2::Answer 2"
  return trimmed
    .split('||')
    .map((chunk) => {
      const idx = chunk.indexOf('::');
      if (idx <= 0) return null;
      return {
        question: chunk.slice(0, idx).trim(),
        answer: chunk.slice(idx + 2).trim(),
      };
    })
    .filter((i): i is AccordionItem => i !== null && i.question.length > 0);
}

@customElement('cms-accordion')
export class CmsAccordion extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  heading = '';

  @property({ type: String })
  items = '';

  private readonly uid = `acc-${++nextAccordionId}`;
  private openSet = signal<Set<number>>(new Set([0]));
  private parsedItems = signal<AccordionItem[]>([]);

  connectedCallback() {
    super.connectedCallback();
    this.syncItems();
  }

  updated(changed: Map<string, unknown>) {
    if (changed.has('items')) {
      this.syncItems();
    }
  }

  private syncItems() {
    const parsed = parseItems(this.items);
    if (parsed.length > 0) {
      this.parsedItems.set(parsed);
    }
  }

  private toggle(index: number) {
    const next = new Set(this.openSet.get());
    if (next.has(index)) {
      next.delete(index);
    } else {
      next.add(index);
    }
    this.openSet.set(next);
  }

  private toggleAll() {
    const list = this.parsedItems.get();
    const cur = this.openSet.get();
    if (cur.size >= list.length) {
      this.openSet.set(new Set());
    } else {
      this.openSet.set(new Set(list.map((_, i) => i)));
    }
  }

  render() {
    const list = this.parsedItems.get();
    if (!list.length) return html``;

    const open = this.openSet.get();
    const allOpen = open.size >= list.length;

    return html`
      <section class="cms-accordion" aria-label=${this.heading || 'Veelgestelde vragen'}>
        <div class="cms-accordion-header">
          ${this.heading ? html`<h2>${this.heading}</h2>` : html`<span></span>`}
          <button
            type="button"
            class="btn btn-secondary cms-accordion-toggle-all"
            @click=${() => this.toggleAll()}
          >
            ${allOpen ? 'Alles dichtklappen' : 'Alles openklappen'}
          </button>
        </div>
        <div class="cms-accordion-list">
          ${list.map((item, idx) => {
            const isOpen = open.has(idx);
            const panelId = `${this.uid}-panel-${idx}`;
            const btnId = `${this.uid}-btn-${idx}`;
            return html`
              <div class="cms-accordion-item ${isOpen ? 'is-open' : ''}">
                <h3 class="cms-accordion-title">
                  <button
                    id=${btnId}
                    type="button"
                    class="cms-accordion-trigger"
                    aria-expanded=${isOpen ? 'true' : 'false'}
                    aria-controls=${panelId}
                    @click=${() => this.toggle(idx)}
                  >
                    <span>${item.question}</span>
                    <span class="cms-accordion-icon" aria-hidden="true">${isOpen ? '−' : '+'}</span>
                  </button>
                </h3>
                <div
                  id=${panelId}
                  role="region"
                  aria-labelledby=${btnId}
                  class="cms-accordion-panel"
                  hidden=${isOpen ? nothing : 'until-found'}
                  @beforematch=${() => {
                    if (!this.openSet.get().has(idx)) {
                      this.toggle(idx);
                    }
                  }}
                >
                  <p>${item.answer}</p>
                </div>
              </div>
            `;
          })}
        </div>
      </section>
    `;
  }
}
