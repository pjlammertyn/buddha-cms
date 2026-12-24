import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { SignalWatcher } from '@lit-labs/signals';
import { t } from '../stores/admin-i18n';
import {
  getOtherLock,
  getOtherPresence,
  type PresenceEntry,
} from '../stores/presence-store';

function avatarInitials(name: string): string {
  const parts = (name || '?').trim().split(/\s+/).filter(Boolean);
  if (parts.length >= 2) {
    return (parts[0][0] + parts[1][0]).toUpperCase();
  }
  return (parts[0] || '?').slice(0, 2).toUpperCase();
}

function avatarColor(seed: string): string {
  const palette = [
    '#2563eb',
    '#059669',
    '#d97706',
    '#7c3aed',
    '#db2777',
    '#0891b2',
    '#4f46e5',
  ];
  let hash = 0;
  for (let i = 0; i < seed.length; i++) {
    hash = (hash * 31 + seed.charCodeAt(i)) | 0;
  }
  return palette[Math.abs(hash) % palette.length];
}

function entryTooltip(entry: PresenceEntry): string {
  const who = entry.isSameUser
    ? `${entry.name} (${t('collab.other_tab', undefined, 'another tab')})`
    : entry.name;
  const action =
    entry.mode === 'editing'
      ? t('collab.editing', undefined, 'editing')
      : t('collab.viewing', undefined, 'viewing');
  return entry.field ? `${who} — ${action} (${entry.field})` : `${who} — ${action}`;
}

@customElement('cms-presence-bar')
export class CmsPresenceBar extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  resource = '';

  @property({ type: Boolean })
  canWrite = true;

  @property({ type: Boolean })
  lockDismissed = false;

  @property({ type: String })
  takenOverBy = '';

  @property({ attribute: false })
  onTakeover?: () => void;

  @property({ attribute: false })
  onDismissLock?: () => void;

  @property({ attribute: false })
  onDismissTakenOver?: () => void;

  override render() {
    if (!this.resource) return nothing;
    const others = getOtherPresence(this.resource);
    const otherLock = getOtherLock(this.resource);
    const showLockBanner = Boolean(otherLock && !this.lockDismissed);
    const showTakenOver = Boolean(this.takenOverBy);

    if (others.length === 0 && !showLockBanner && !showTakenOver) {
      return nothing;
    }

    return html`
      <div class="cms-presence-container" style="display:flex;flex-direction:column;gap:0.5rem;margin-bottom:0.85rem;">
        ${others.length > 0
          ? html`
              <div
                class="cms-presence-strip"
                style="display:flex;align-items:center;gap:0.5rem;flex-wrap:wrap;font-size:0.8125rem;color:var(--text-muted,#4b5563);"
              >
                <div style="display:flex;align-items:center;gap:0.35rem;flex-wrap:wrap;">
                  ${others.map((entry) => {
                    const bg = avatarColor(entry.user_id || entry.name);
                    const isEditing = entry.mode === 'editing';
                    return html`
                      <span
                        class="cms-presence-chip"
                        title=${entryTooltip(entry)}
                        style="display:inline-flex;align-items:center;gap:0.35rem;padding:0.15rem 0.55rem 0.15rem 0.2rem;border-radius:999px;background:var(--surface-2,#f3f4f6);border:1px solid ${isEditing ? 'rgba(217,119,6,0.45)' : 'var(--border,#d1d5db)'};"
                      >
                        <span
                          style="width:1.35rem;height:1.35rem;border-radius:999px;background:${bg};color:#fff;font-size:0.65rem;font-weight:700;display:inline-flex;align-items:center;justify-content:center;"
                        >${avatarInitials(entry.name)}</span>
                        <span style="font-weight:500;">${entry.isSameUser ? t('collab.other_tab_short', undefined, 'Another tab') : entry.name}</span>
                        <span style="font-size:0.72rem;opacity:0.8;">
                          ${isEditing ? t('collab.editing', undefined, 'editing') : t('collab.viewing', undefined, 'viewing')}
                        </span>
                      </span>
                    `;
                  })}
                </div>
              </div>
            `
          : nothing}

        ${showLockBanner && otherLock
          ? html`
              <div
                class="alert alert-warning cms-soft-lock-banner"
                role="status"
                style="display:flex;align-items:center;justify-content:space-between;gap:0.75rem;flex-wrap:wrap;padding:0.6rem 0.85rem;border-radius:8px;"
              >
                <span>
                  <strong>${t('collab.locked_by', { name: otherLock.holder_name }, `${otherLock.holder_name} is currently editing this item.`)}</strong>
                </span>
                <div style="display:flex;gap:0.5rem;flex-wrap:wrap;">
                  ${this.canWrite
                    ? html`
                        <button
                          type="button"
                          class="btn btn-sm btn-primary"
                          @click=${() => this.onTakeover?.()}
                        >
                          ${t('collab.take_over', undefined, 'Take over')}
                        </button>
                      `
                    : nothing}
                  <button
                    type="button"
                    class="btn btn-sm btn-secondary"
                    @click=${() => this.onDismissLock?.()}
                  >
                    ${t('collab.edit_anyway', undefined, 'Edit anyway')}
                  </button>
                </div>
              </div>
            `
          : nothing}

        ${showTakenOver
          ? html`
              <div
                class="alert alert-warning cms-lock-taken-banner"
                role="alert"
                style="display:flex;align-items:center;justify-content:space-between;gap:0.75rem;flex-wrap:wrap;padding:0.6rem 0.85rem;border-radius:8px;"
              >
                <span>
                  ${t('collab.lock_taken_by', { name: this.takenOverBy }, `${this.takenOverBy} took over editing this item.`)}
                </span>
                <button
                  type="button"
                  class="btn btn-sm btn-secondary"
                  @click=${() => this.onDismissTakenOver?.()}
                >
                  ${t('form.conflict_dismiss', undefined, 'Dismiss')}
                </button>
              </div>
            `
          : nothing}
      </div>
    `;
  }
}
