import { LitElement, html } from 'lit';
import { customElement } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';

interface LightboxSlide {
  src: string;
  alt: string;
}

@customElement('cms-lightbox')
export class CmsLightbox extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private open = signal(false);
  private slides = signal<LightboxSlide[]>([]);
  private activeIndex = signal(0);
  private pressedOutside = false;

  private onDocClick = (e: Event) => {
    const target = e.target as HTMLElement | null;
    if (!target) return;
    const img = target.closest(
      '.entity-media img, .markdown-body img, img[data-lightbox]'
    ) as HTMLImageElement | null;
    if (!img || img.classList.contains('brand-logo') || img.closest('.cms-lightbox-modal')) return;

    const allImgs = Array.from(
      document.querySelectorAll<HTMLImageElement>(
        '.entity-media img, .markdown-body img, img[data-lightbox]'
      )
    ).filter((el) => !el.classList.contains('brand-logo') && !el.closest('.cms-lightbox-modal'));

    const list: LightboxSlide[] = allImgs.map((el) => ({
      src: el.currentSrc || el.src,
      alt: el.alt || 'Afbeelding',
    }));
    const idx = Math.max(0, allImgs.indexOf(img));
    this.slides.set(list);
    this.activeIndex.set(idx);
    this.open.set(true);
    void this.updateComplete.then(() => {
      const dialog = this.querySelector<HTMLDialogElement>('dialog.cms-lightbox-dialog');
      if (dialog && !dialog.open) {
        dialog.showModal();
      }
    });
  };

  private onDialogKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'ArrowRight') {
      e.preventDefault();
      this.step(1);
    } else if (e.key === 'ArrowLeft') {
      e.preventDefault();
      this.step(-1);
    }
  };

  private isOutsideDialog(e: PointerEvent, dialog: HTMLDialogElement): boolean {
    const r = dialog.getBoundingClientRect();
    return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
  }

  connectedCallback() {
    super.connectedCallback();
    document.addEventListener('click', this.onDocClick);
  }

  disconnectedCallback() {
    super.disconnectedCallback();
    document.removeEventListener('click', this.onDocClick);
    const dialog = this.querySelector<HTMLDialogElement>('dialog.cms-lightbox-dialog');
    if (dialog?.open) {
      dialog.close();
    }
  }

  private closeModal() {
    const dialog = this.querySelector<HTMLDialogElement>('dialog.cms-lightbox-dialog');
    if (dialog?.open) {
      dialog.close();
    } else {
      this.open.set(false);
    }
  }

  private step(delta: number) {
    const total = this.slides.get().length;
    if (total <= 1) return;
    const next = (this.activeIndex.get() + delta + total) % total;
    this.activeIndex.set(next);
  }

  render() {
    if (!this.open.get()) return html``;
    const list = this.slides.get();
    const idx = this.activeIndex.get();
    const current = list[idx];
    if (!current) return html``;

    return html`
      <dialog
        class="cms-lightbox-dialog"
        closedby="any"
        aria-label=${current.alt}
        @close=${() => this.open.set(false)}
        @keydown=${this.onDialogKeyDown}
        @pointerdown=${(e: PointerEvent) => {
          if (!('closedBy' in HTMLDialogElement.prototype)) {
            this.pressedOutside = this.isOutsideDialog(e, e.currentTarget as HTMLDialogElement);
          }
        }}
        @pointerup=${(e: PointerEvent) => {
          if (!('closedBy' in HTMLDialogElement.prototype)) {
            const dialog = e.currentTarget as HTMLDialogElement;
            if (this.pressedOutside && this.isOutsideDialog(e, dialog)) {
              dialog.close();
            }
            this.pressedOutside = false;
          }
        }}
      >
        <div class="cms-lightbox-modal">
          <button
            type="button"
            class="cms-lightbox-close"
            aria-label="Sluiten"
            autofocus
            @click=${() => this.closeModal()}
          >
            &times;
          </button>
          <figure class="cms-lightbox-figure">
            <img class="cms-lightbox-img" src=${current.src} alt=${current.alt} decoding="async" />
            <figcaption class="cms-lightbox-caption" aria-live="polite">
              <span>${current.alt}</span>
              ${list.length > 1 ? html`<span class="muted">${idx + 1} / ${list.length}</span>` : ''}
            </figcaption>
          </figure>
          ${list.length > 1
            ? html`
                <div class="cms-lightbox-controls">
                  <button type="button" class="btn btn-secondary" @click=${() => this.step(-1)} aria-label="Vorige afbeelding">
                    &larr; Vorige
                  </button>
                  <button type="button" class="btn btn-secondary" @click=${() => this.step(1)} aria-label="Volgende afbeelding">
                    Volgende &rarr;
                  </button>
                </div>
              `
            : ''}
        </div>
      </dialog>
    `;
  }
}
