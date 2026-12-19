import { LitElement } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { t } from '../stores/admin-i18n';

/**
 * Reusable Light DOM modal dialog backed by native HTML <dialog>.
 * Provides top-layer centering, blurred ::backdrop, focus trapping,
 * Escape-key and backdrop-click dismissal, and a consistent accessible header.
 */
@customElement('cms-dialog')
export class CmsDialog extends LitElement {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: Boolean, reflect: true })
  open = false;

  @property({ type: String })
  heading = '';

  @property({ type: String })
  size: 'sm' | 'md' | 'lg' | 'xl' = 'md';

  private dialogEl: HTMLDialogElement | null = null;
  private titleEl: HTMLHeadingElement | null = null;
  private bodyEl: HTMLDivElement | null = null;
  private closeBtn: HTMLButtonElement | null = null;
  private closingFromProp = false;

  private ensureStructure() {
    if (this.dialogEl) return;

    const existingChildren = Array.from(this.childNodes);

    const dialog = document.createElement('dialog');
    dialog.className = `cms-dialog cms-dialog-${this.size}`;
    dialog.setAttribute('closedby', 'any');

    const header = document.createElement('div');
    header.className = 'cms-dialog-header';

    const title = document.createElement('h3');
    title.className = 'cms-dialog-title';
    title.id = `cms-dialog-title-${Math.random().toString(36).slice(2, 8)}`;
    title.textContent = this.heading;
    if (this.heading) {
      dialog.setAttribute('aria-labelledby', title.id);
    }

    const closeBtn = document.createElement('button');
    closeBtn.type = 'button';
    closeBtn.className = 'btn btn-secondary btn-sm cms-dialog-close';
    closeBtn.textContent = `× ${t('common.close')}`;
    closeBtn.setAttribute('aria-label', t('common.close'));
    closeBtn.addEventListener('click', () => this.requestClose());

    header.append(title, closeBtn);

    const body = document.createElement('div');
    body.className = 'cms-dialog-body';
    for (const child of existingChildren) {
      body.appendChild(child);
    }

    dialog.append(header, body);

    // Sync parent state when closed natively (Escape, closedby="any", or form method="dialog")
    dialog.addEventListener('close', () => {
      if (this.closingFromProp) return;
      this.dispatchEvent(new CustomEvent('close-dialog', { bubbles: true, composed: true }));
      this.dispatchEvent(new CustomEvent('close-modal', { bubbles: true, composed: true }));
    });

    // Fallback for browsers without native closedby="any" (e.g., Safari):
    // require both pointerdown and pointerup outside the dialog bounding box so text-selection drags don't dismiss.
    if (!('closedBy' in HTMLDialogElement.prototype)) {
      const isOutside = (e: PointerEvent) => {
        const r = dialog.getBoundingClientRect();
        return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
      };
      let pressedOutside = false;
      dialog.addEventListener('pointerdown', (e) => {
        pressedOutside = isOutside(e);
      });
      dialog.addEventListener('pointerup', (e) => {
        if (pressedOutside && isOutside(e)) {
          this.requestClose();
        }
        pressedOutside = false;
      });
    }

    this.appendChild(dialog);
    this.dialogEl = dialog;
    this.titleEl = title;
    this.bodyEl = body;
    this.closeBtn = closeBtn;
  }

  private adoptLooseChildren() {
    if (!this.dialogEl || !this.bodyEl) return;
    for (const child of Array.from(this.childNodes)) {
      if (child !== this.dialogEl) {
        this.bodyEl.appendChild(child);
      }
    }
  }

  private requestClose() {
    if (this.dialogEl?.open) {
      this.dialogEl.close();
      return;
    }
    this.dispatchEvent(new CustomEvent('close-dialog', { bubbles: true, composed: true }));
    this.dispatchEvent(new CustomEvent('close-modal', { bubbles: true, composed: true }));
  }

  override connectedCallback() {
    super.connectedCallback();
    this.ensureStructure();
    this.syncState();
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    if (this.dialogEl?.open) {
      this.closingFromProp = true;
      this.dialogEl.close();
      this.closingFromProp = false;
    }
  }

  override updated() {
    this.ensureStructure();
    this.adoptLooseChildren();
    this.syncState();
  }

  private syncState() {
    if (!this.dialogEl) return;
    this.dialogEl.className = `cms-dialog cms-dialog-${this.size || 'md'}`;
    if (this.titleEl) {
      this.titleEl.textContent = this.heading || '';
      if (this.heading) {
        this.dialogEl.setAttribute('aria-labelledby', this.titleEl.id);
      } else {
        this.dialogEl.removeAttribute('aria-labelledby');
      }
    }
    if (this.closeBtn) {
      const label = t('common.close');
      this.closeBtn.textContent = `× ${label}`;
      this.closeBtn.setAttribute('aria-label', label);
    }
    if (this.open && !this.dialogEl.open) {
      this.dialogEl.showModal();
    } else if (!this.open && this.dialogEl.open) {
      this.closingFromProp = true;
      this.dialogEl.close();
      this.closingFromProp = false;
    }
  }
}
