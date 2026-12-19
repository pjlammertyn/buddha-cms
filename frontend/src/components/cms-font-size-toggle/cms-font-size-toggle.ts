import { LitElement, html } from 'lit';
import { customElement } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';

const STORAGE_KEY = 'cms_font_scale';
type FontScale = 'normal' | 'large' | 'xlarge';

function readInitialScale(): FontScale {
  try {
    const saved = localStorage.getItem(STORAGE_KEY);
    if (saved === 'large' || saved === 'xlarge') return saved;
  } catch {
    // ignore storage errors
  }
  return 'normal';
}

@customElement('cms-font-size-toggle')
export class CmsFontSizeToggle extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private scale = signal<FontScale>(readInitialScale());

  connectedCallback() {
    // Clear server-rendered Light DOM fallback buttons before Lit renders to prevent duplication
    this.replaceChildren();
    super.connectedCallback();
    this.applyScale(this.scale.get());
  }

  private applyScale(next: FontScale) {
    this.scale.set(next);
    document.documentElement.dataset.fontScale = next;
    try {
      localStorage.setItem(STORAGE_KEY, next);
    } catch {
      // ignore storage errors
    }
  }

  render() {
    const cur = this.scale.get();
    return html`
      <div class="cms-font-size-toggle" role="group" aria-label="Tekstgrootte aanpassen">
        <button
          type="button"
          class="font-size-btn font-size-sm ${cur === 'normal' ? 'active' : ''}"
          aria-pressed=${cur === 'normal' ? 'true' : 'false'}
          aria-label="Normale tekstgrootte"
          title="Normale tekstgrootte"
          @click=${() => this.applyScale('normal')}
        >
          A
        </button>
        <button
          type="button"
          class="font-size-btn font-size-md ${cur === 'large' ? 'active' : ''}"
          aria-pressed=${cur === 'large' ? 'true' : 'false'}
          aria-label="Grote tekstgrootte"
          title="Grote tekstgrootte"
          @click=${() => this.applyScale('large')}
        >
          A
        </button>
        <button
          type="button"
          class="font-size-btn font-size-lg ${cur === 'xlarge' ? 'active' : ''}"
          aria-pressed=${cur === 'xlarge' ? 'true' : 'false'}
          aria-label="Extra grote tekstgrootte"
          title="Extra grote tekstgrootte"
          @click=${() => this.applyScale('xlarge')}
        >
          A
        </button>
      </div>
    `;
  }
}
