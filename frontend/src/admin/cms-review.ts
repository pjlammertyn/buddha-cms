import { LitElement, html, nothing } from 'lit';
import { customElement } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { cmsRefreshCounter, diffSignal, refreshDiff } from '../stores/cms-store';
import { t } from '../stores/admin-i18n';
import './cms-dialog';

type UndoTarget =
  | { mode: 'file'; path: string }
  | { mode: 'all'; count: number };

@customElement('cms-review')
export class CmsReview extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private publishing = signal(false);
  private reverting = signal(false);
  private confirmUndo = signal<UndoTarget | null>(null);
  private status = signal<{ ok: boolean; text: string } | null>(null);

  async connectedCallback() {
    super.connectedCallback();
    await refreshDiff();
  }

  private async onPublish() {
    this.publishing.set(true);
    this.status.set(null);
    document.documentElement.classList.add('cms-is-busy');
    try {
      const res = await fetch('/api/review/publish', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          title: 'CMS Publish: Draft -> Live',
          body: 'Approved via CMS Studio review panel.',
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.status.set({ ok: false, text: data.error || 'Publish failed.' });
        return;
      }
      await refreshDiff();
      this.status.set({
        ok: true,
        text: `${t('review.published_ok')} (PR #${data.number})`,
      });
    } catch {
      this.status.set({ ok: false, text: t('studio.network_error') });
    } finally {
      document.documentElement.classList.remove('cms-is-busy');
      this.publishing.set(false);
    }
  }

  private isPermissionsPath(filePath: string): boolean {
    const low = filePath.trim().toLowerCase();
    return low === 'site/content/permissions.yaml' || low === 'content/permissions.yaml';
  }

  private async onConfirmUndo() {
    const target = this.confirmUndo.get();
    if (!target) return;
    this.confirmUndo.set(null);
    this.reverting.set(true);
    this.status.set(null);
    document.documentElement.classList.add('cms-is-busy');
    try {
      const payload = target.mode === 'file' ? { paths: [target.path] } : { all: true };
      const res = await fetch('/api/review/revert', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (!res.ok) {
        this.status.set({ ok: false, text: data.error || 'Undo failed.' });
        return;
      }
      await refreshDiff();
      cmsRefreshCounter.set(cmsRefreshCounter.get() + 1);
      this.status.set({
        ok: true,
        text:
          target.mode === 'file'
            ? t('review.undo_file_ok', { path: target.path })
            : t('review.undo_all_ok', { count: data.count ?? target.count }),
      });
    } catch {
      this.status.set({ ok: false, text: t('studio.network_error') });
    } finally {
      document.documentElement.classList.remove('cms-is-busy');
      this.reverting.set(false);
    }
  }

  private renderPatch(patch: string) {
    const lines = patch.replace(/\r\n/g, '\n').split('\n');
    return html`<pre class="diff-patch">${lines.map((line) => {
      let cls = 'diff-line diff-line-ctx';
      if (line.startsWith('@@')) {
        cls = 'diff-line diff-line-hunk';
      } else if (line.startsWith('+++') || line.startsWith('---')) {
        cls = 'diff-line diff-line-meta';
      } else if (line.startsWith('+')) {
        cls = 'diff-line diff-line-add';
      } else if (line.startsWith('-')) {
        cls = 'diff-line diff-line-del';
      }
      return html`<span class=${cls}>${line || ' '}</span>`;
    })}</pre>`;
  }

  render() {
    const diff = diffSignal.get();
    const st = this.status.get();
    const files = diff?.files ?? [];
    const undoableFiles = files.filter((f) => !this.isPermissionsPath(f.path));
    const headBranch = diff?.head_branch ?? 'Draft';
    const baseBranch = diff?.base_branch ?? 'Live';

    const isPublishing = this.publishing.get();
    const isReverting = this.reverting.get();
    const isBusy = isPublishing || isReverting;
    const busyLabel = isReverting ? t('review.undoing') : t('review.publishing');
    const undoTarget = this.confirmUndo.get();

    return html`
      ${isBusy
        ? html`
            <div
              class="cms-publish-overlay"
              role="alertdialog"
              aria-modal="true"
              aria-busy="true"
              aria-live="assertive"
              aria-label=${busyLabel}
            >
              <div class="cms-publish-overlay-card">
                <svg
                  class="cms-spinner"
                  viewBox="0 0 48 48"
                  width="48"
                  height="48"
                  fill="none"
                  aria-hidden="true"
                >
                  <circle
                    cx="24"
                    cy="24"
                    r="19"
                    stroke="currentColor"
                    stroke-opacity="0.2"
                    stroke-width="4.5"
                  />
                  <path
                    d="M43 24a19 19 0 0 0-19-19"
                    stroke="currentColor"
                    stroke-width="4.5"
                    stroke-linecap="round"
                  />
                </svg>
                <p class="cms-publish-overlay-text">${busyLabel}</p>
              </div>
            </div>
          `
        : ''}
      <div class="form-stack" ?inert=${isBusy}>
        <div style="display:flex;justify-content:space-between;align-items:center;gap:0.5rem;">
          <h2 style="margin:0;">${t('review.title')}</h2>
          <button class="btn btn-secondary" type="button" ?disabled=${isBusy} @click=${() => refreshDiff()}>${t('review.refresh')}</button>
        </div>

        <p class="muted" style="margin:0;">
          ${files.length === 0
            ? t('review.no_changes')
            : t('review.ahead_by', {
                count: files.length,
                head: headBranch,
                base: baseBranch,
              })}
        </p>

        ${files.map(
          (f) => html`
            <div class="diff-file">
              <div class="diff-file-header">
                <div class="diff-file-meta">
                  <strong>${f.path}</strong> <span class="badge">${f.status}</span>
                </div>
                ${!this.isPermissionsPath(f.path)
                  ? html`
                      <button
                        class="btn btn-sm btn-secondary"
                        type="button"
                        ?disabled=${isBusy}
                        aria-label=${`${t('review.undo')} ${f.path}`}
                        @click=${() => this.confirmUndo.set({ mode: 'file', path: f.path })}
                      >
                        ↺ ${t('review.undo')}
                      </button>
                    `
                  : nothing}
              </div>
              ${f.patch ? this.renderPatch(f.patch) : ''}
            </div>
          `
        )}

        <div class="diff-actions">
          <button
            class="btn btn-primary"
            type="button"
            ?disabled=${isBusy || files.length === 0}
            @click=${() => this.onPublish()}
          >
            ${isPublishing ? t('review.publishing') : t('review.publish')}
          </button>
          <button
            class="btn btn-danger"
            type="button"
            ?disabled=${isBusy || undoableFiles.length === 0}
            @click=${() => this.confirmUndo.set({ mode: 'all', count: undoableFiles.length })}
          >
            ↺ ${t('review.undo_all')}
          </button>
        </div>

        ${st ? html`<div class="alert ${st.ok ? 'alert-success' : 'alert-error'}" role="status" aria-live="polite">${st.text}</div>` : ''}
      </div>

      ${undoTarget
        ? html`
            <cms-dialog
              open
              size="sm"
              heading=${t('review.confirm_undo_title')}
              @close-dialog=${() => this.confirmUndo.set(null)}
            >
              <p>
                ${undoTarget.mode === 'file'
                  ? t('review.confirm_undo_file', {
                      path: undoTarget.path,
                      head: headBranch,
                      base: baseBranch,
                    })
                  : t('review.confirm_undo_all', {
                      count: undoTarget.count,
                      head: headBranch,
                      base: baseBranch,
                    })}
              </p>
              <div style="display:flex;justify-content:flex-end;gap:0.5rem;margin-top:1.25rem;">
                <button
                  type="button"
                  class="btn btn-sm btn-secondary"
                  ?disabled=${isReverting}
                  @click=${() => this.confirmUndo.set(null)}
                >
                  ${t('common.cancel')}
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  ?disabled=${isReverting}
                  @click=${() => this.onConfirmUndo()}
                >
                  ${isReverting ? t('review.undoing') : t('review.confirm_undo_btn')}
                </button>
              </div>
            </cms-dialog>
          `
        : nothing}
    `;
  }
}
