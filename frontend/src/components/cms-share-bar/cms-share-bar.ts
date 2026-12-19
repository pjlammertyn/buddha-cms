import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';

@customElement('cms-share-bar')
export class CmsShareBar extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  title = '';

  @property({ type: String })
  url = '';

  private copyState = signal<'idle' | 'copied' | 'failed'>('idle');
  private announcement = signal('');
  private copyTimer: number | null = null;
  private lastAnnouncement = '';

  override disconnectedCallback() {
    super.disconnectedCallback();
    if (this.copyTimer !== null) {
      window.clearTimeout(this.copyTimer);
      this.copyTimer = null;
    }
  }

  private getShareUrl(): string {
    return (this.url || (typeof window !== 'undefined' ? window.location.href : '')).trim();
  }

  private getShareTitle(): string {
    return (this.title || (typeof document !== 'undefined' ? document.title : '')).trim();
  }

  private reportCopy(ok: boolean) {
    if (this.copyTimer !== null) {
      window.clearTimeout(this.copyTimer);
      this.copyTimer = null;
    }
    this.copyState.set(ok ? 'copied' : 'failed');
    let msg = ok ? 'Link gekopieerd naar klembord.' : 'Kopiëren naar klembord mislukt.';
    if (msg === this.lastAnnouncement) {
      msg += '\u00A0';
    }
    this.lastAnnouncement = msg;
    this.announcement.set(msg);

    this.copyTimer = window.setTimeout(() => {
      this.copyTimer = null;
      this.copyState.set('idle');
      this.announcement.set('');
    }, 2500);
  }

  private async copyLink() {
    const shareUrl = this.getShareUrl();
    try {
      await navigator.clipboard.writeText(shareUrl);
      this.reportCopy(true);
    } catch {
      this.reportCopy(false);
    }
  }

  render() {
    const shareUrl = encodeURIComponent(this.getShareUrl());
    const shareTitle = encodeURIComponent(this.getShareTitle());

    return html`
      <aside class="cms-share-bar" aria-label="Deel deze pagina">
        <span class="cms-share-label">Deel deze pagina:</span>
        <div class="cms-share-actions">
          <a
            class="cms-share-btn"
            href="https://wa.me/?text=${shareTitle}%20${shareUrl}"
            target="_blank"
            rel="noopener noreferrer"
          >
            WhatsApp
          </a>
          <a
            class="cms-share-btn"
            href="https://www.facebook.com/sharer/sharer.php?u=${shareUrl}"
            target="_blank"
            rel="noopener noreferrer"
          >
            Facebook
          </a>
          <a
            class="cms-share-btn"
            href="https://www.linkedin.com/sharing/share-offsite/?url=${shareUrl}"
            target="_blank"
            rel="noopener noreferrer"
          >
            LinkedIn
          </a>
          <a
            class="cms-share-btn"
            href="mailto:?subject=${shareTitle}&body=${shareUrl}"
          >
            E-mail
          </a>
          <button
            type="button"
            class="cms-share-btn"
            @click=${() => this.copyLink()}
          >
            ${this.copyState.get() === 'copied'
              ? 'Link gekopieerd!'
              : this.copyState.get() === 'failed'
                ? 'Kopiëren mislukt'
                : 'Kopieer link'}
          </button>
          <button
            type="button"
            class="cms-share-btn"
            @click=${() => window.print()}
          >
            Afdrukken
          </button>
        </div>
        <span class="visually-hidden" role="status" aria-live="polite">
          ${this.announcement.get()}
        </span>
      </aside>
    `;
  }
}
