import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { t } from '../stores/admin-i18n';

/**
 * Reusable Light DOM debounced search textbox with an integrated clear button.
 * Dispatches `search-change` with `{ detail: { value: string } }` after `debounce` ms,
 * or immediately when cleared or submitted via Enter.
 */
@customElement('cms-search-input')
export class CmsSearchInput extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  name = 'q';

  @property({ type: String })
  value = '';

  @property({ type: String })
  placeholder = '';

  @property({ type: String })
  label = '';

  @property({ type: Number })
  debounce = 300;

  private query = signal('');
  private timer: number | null = null;

  override willUpdate(changed: Map<PropertyKey, unknown>) {
    if (changed.has('value') && this.value !== this.query.get()) {
      this.query.set(this.value || '');
    }
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
      this.timer = null;
    }
  }

  private emitChange(val: string) {
    this.dispatchEvent(
      new CustomEvent<{ value: string }>('search-change', {
        detail: { value: val },
        bubbles: true,
        composed: true,
      })
    );
  }

  private handleInput(e: Event) {
    const val = (e.target as HTMLInputElement).value;
    this.query.set(val);
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
    }
    const delay = Number.isFinite(this.debounce) && this.debounce >= 0 ? this.debounce : 300;
    this.timer = window.setTimeout(() => {
      this.timer = null;
      this.emitChange(this.query.get());
    }, delay);
  }

  private handleKeyDown(e: KeyboardEvent) {
    if (e.key === 'Escape') {
      if (this.query.get()) {
        e.preventDefault();
        this.clear();
      }
      return;
    }
    if (e.key === 'Enter') {
      e.preventDefault();
      if (e.isComposing || e.keyCode === 229) {
        return;
      }
      if (this.timer !== null) {
        window.clearTimeout(this.timer);
        this.timer = null;
      }
      this.emitChange(this.query.get());
    }
  }

  public clear() {
    if (this.timer !== null) {
      window.clearTimeout(this.timer);
      this.timer = null;
    }
    this.query.set('');
    this.value = '';
    this.emitChange('');
    const input = this.querySelector('input') as HTMLInputElement | null;
    if (input) {
      input.focus();
    }
  }

  render() {
    const val = this.query.get();
    const ph = this.placeholder || t('common.search_placeholder');
    const clearLabel = t('common.clear_filter');
    return html`
      <div class="cms-search-input-wrap">
        <input
          type="text"
          role="searchbox"
          enterkeyhint="search"
          class="cms-search-input-field"
          name=${this.name}
          placeholder=${ph}
          aria-label=${this.label || ph}
          autocomplete="off"
          .value=${val}
          @input=${this.handleInput}
          @keydown=${this.handleKeyDown}
        />
        ${val
          ? html`
              <button
                type="button"
                class="cms-search-clear-btn"
                title=${clearLabel}
                aria-label=${clearLabel}
                @click=${() => this.clear()}
              >
                &times;
              </button>
            `
          : nothing}
      </div>
    `;
  }
}
