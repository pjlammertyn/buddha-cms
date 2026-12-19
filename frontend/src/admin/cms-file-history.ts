import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { t } from '../stores/admin-i18n';
import './cms-dialog';

interface FileCommit {
  sha: string;
  short: string;
  message: string;
  author: string;
  email?: string;
  date: string;
  url?: string;
}

interface DiffLine {
  type: 'context' | 'add' | 'del';
  old_line?: number;
  new_line?: number;
  text: string;
}

interface FileDiffResult {
  path: string;
  from_ref: string;
  to_ref: string;
  additions: number;
  deletions: number;
  lines: DiffLine[];
}

function formatCommitDate(iso: string): string {
  if (!iso) return '';
  try {
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleString(undefined, {
      year: 'numeric',
      month: 'short',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    });
  } catch {
    return iso;
  }
}

@customElement('cms-file-history')
export class CmsFileHistory extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  path = '';

  @property({ type: Boolean })
  readonly = false;

  private supported = signal<boolean | null>(null);
  private open = signal(false);
  private loading = signal(false);
  private commits = signal<FileCommit[]>([]);
  private error = signal('');

  private fromRef = signal('');
  private toRef = signal('current');
  private viewMode = signal<'diff' | 'preview'>('diff');

  private diffResult = signal<FileDiffResult | null>(null);
  private previewContent = signal('');
  private loadingView = signal(false);

  private confirmRestoreRef = signal<FileCommit | null>(null);
  private restoring = signal(false);

  private lastLoadedPath = '';

  override updated() {
    if (this.path && this.path !== this.lastLoadedPath) {
      this.lastLoadedPath = this.path;
      this.open.set(false);
      this.diffResult.set(null);
      this.previewContent.set('');
      this.error.set('');
      void this.loadHistory();
    }
  }

  public async refresh() {
    if (this.path) {
      await this.loadHistory();
    }
  }

  private async loadHistory() {
    if (!this.path) return;
    this.loading.set(true);
    this.error.set('');
    try {
      const res = await fetch(`/api/admin/history?path=${encodeURIComponent(this.path)}&limit=30`);
      if (!res.ok) {
        this.supported.set(false);
        return;
      }
      const data = await res.json();
      this.supported.set(Boolean(data.supported));
      const list: FileCommit[] = Array.isArray(data.commits) ? data.commits : [];
      this.commits.set(list);
      if (list.length > 0) {
        // Default: compare previous commit (or latest if only 1) against current Draft
        const defaultFrom = list.length > 1 ? list[1].sha : list[0].sha;
        this.fromRef.set(defaultFrom);
        this.toRef.set('current');
        if (this.open.get()) {
          void this.loadActiveView();
        }
      }
    } catch {
      this.supported.set(false);
    } finally {
      this.loading.set(false);
    }
  }

  private toggleOpen() {
    const next = !this.open.get();
    this.open.set(next);
    if (next) {
      void this.loadHistory().then(() => {
        if (this.fromRef.get()) {
          void this.loadActiveView();
        }
      });
    }
  }

  private async loadActiveView() {
    const from = this.fromRef.get();
    if (!this.path || !from) return;
    this.loadingView.set(true);
    this.error.set('');
    try {
      if (this.viewMode.get() === 'diff') {
        const to = this.toRef.get() || 'current';
        const res = await fetch(
          `/api/admin/history/diff?path=${encodeURIComponent(this.path)}&from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`
        );
        const data = await res.json();
        if (!res.ok) {
          this.error.set(data.error || t('history.load_error'));
          return;
        }
        this.diffResult.set(data);
      } else {
        const res = await fetch(
          `/api/admin/history/version?path=${encodeURIComponent(this.path)}&ref=${encodeURIComponent(from)}`
        );
        const data = await res.json();
        if (!res.ok) {
          this.error.set(data.error || t('history.load_error'));
          return;
        }
        this.previewContent.set(data.content ?? '');
      }
    } catch {
      this.error.set(t('history.load_error'));
    } finally {
      this.loadingView.set(false);
    }
  }

  private async executeRestore() {
    const target = this.confirmRestoreRef.get();
    if (!target || !this.path) return;
    this.restoring.set(true);
    this.error.set('');
    try {
      const res = await fetch('/api/admin/history/restore', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: this.path, ref: target.sha }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.error.set(data.error || t('history.restore_error'));
        this.confirmRestoreRef.set(null);
        return;
      }
      this.confirmRestoreRef.set(null);
      this.open.set(false);
      this.dispatchEvent(
        new CustomEvent('file-restored', {
          detail: { path: this.path, ref: target.sha, short: target.short, content: data.content ?? '' },
          bubbles: true,
          composed: true,
        })
      );
      void this.loadHistory();
    } catch {
      this.error.set(t('history.restore_error'));
      this.confirmRestoreRef.set(null);
    } finally {
      this.restoring.set(false);
    }
  }

  render() {
    if (!this.path || this.supported.get() !== true) {
      return nothing;
    }

    const list = this.commits.get();
    const isOpen = this.open.get();
    const mode = this.viewMode.get();
    const from = this.fromRef.get();
    const to = this.toRef.get();
    const diff = this.diffResult.get();
    const restoreTarget = this.confirmRestoreRef.get();
    const selectedCommit = list.find((c) => c.sha === from);

    return html`
      <span class="cms-history-trigger-wrap">
        <button
          type="button"
          class="btn btn-sm btn-secondary"
          aria-expanded=${isOpen ? 'true' : 'false'}
          @click=${() => this.toggleOpen()}
        >
          <span aria-hidden="true">🕒</span> ${t('history.button_label')} ${list.length > 0 ? `(${list.length})` : ''}
        </button>
      </span>

      ${isOpen
        ? html`
            <cms-dialog
              open
              size="lg"
              heading=${t('history.modal_title', { path: this.path })}
              @close-dialog=${() => this.open.set(false)}
            >
              <p class="muted" style="margin:0 0 0.75rem;font-size:0.82rem;">${t('history.modal_subtitle')}</p>

              ${this.error.get()
                ? html`<div class="alert alert-error" role="alert" style="margin:0 0 0.75rem;">${this.error.get()}</div>`
                : nothing}

              ${this.loading.get()
                ? html`<p class="muted" style="padding:1.25rem;">${t('common.loading')}</p>`
                : list.length === 0
                  ? html`<p class="muted" style="padding:1.25rem;">${t('history.empty')}</p>`
                  : html`
                      <div class="cms-history-body">
                        <aside class="cms-history-commits" aria-label=${t('history.commits_list_aria')}>
                          ${list.map(
                            (c) => html`
                              <button
                                type="button"
                                class="cms-history-commit-btn ${from === c.sha ? 'active' : ''}"
                                aria-current=${from === c.sha ? 'true' : nothing}
                                @click=${() => {
                                  this.fromRef.set(c.sha);
                                  void this.loadActiveView();
                                }}
                              >
                                <div class="cms-history-commit-top">
                                  <code class="cms-history-sha">${c.short}</code>
                                  <span class="cms-history-date">${formatCommitDate(c.date)}</span>
                                </div>
                                <div class="cms-history-msg">${c.message}</div>
                                <div class="cms-history-author">${c.author}</div>
                              </button>
                            `
                          )}
                        </aside>

                          <div class="cms-history-viewer">
                            <div class="cms-history-controls">
                              <div class="cms-history-tabs" role="tablist">
                                <button
                                  type="button"
                                  role="tab"
                                  aria-selected=${mode === 'diff' ? 'true' : 'false'}
                                  class="btn btn-sm ${mode === 'diff' ? 'btn-primary' : 'btn-secondary'}"
                                  @click=${() => {
                                    this.viewMode.set('diff');
                                    void this.loadActiveView();
                                  }}
                                >
                                  ${t('history.tab_diff')}
                                </button>
                                <button
                                  type="button"
                                  role="tab"
                                  aria-selected=${mode === 'preview' ? 'true' : 'false'}
                                  class="btn btn-sm ${mode === 'preview' ? 'btn-primary' : 'btn-secondary'}"
                                  @click=${() => {
                                    this.viewMode.set('preview');
                                    void this.loadActiveView();
                                  }}
                                >
                                  ${t('history.tab_preview')}
                                </button>
                              </div>

                              ${mode === 'diff'
                                ? html`
                                    <div class="cms-history-compare-bar">
                                      <label>
                                        <span>${t('history.compare_from')}:</span>
                                        <select
                                          .value=${from}
                                          @change=${(e: Event) => {
                                            this.fromRef.set((e.target as HTMLSelectElement).value);
                                            void this.loadActiveView();
                                          }}
                                        >
                                          ${list.map(
                                            (c) => html`<option value=${c.sha}>${c.short} — ${c.message.slice(0, 42)}</option>`
                                          )}
                                        </select>
                                      </label>
                                      <label>
                                        <span>${t('history.compare_to')}:</span>
                                        <select
                                          .value=${to}
                                          @change=${(e: Event) => {
                                            this.toRef.set((e.target as HTMLSelectElement).value);
                                            void this.loadActiveView();
                                          }}
                                        >
                                          <option value="current">${t('history.current_draft')}</option>
                                          ${list.map(
                                            (c) => html`<option value=${c.sha}>${c.short} — ${c.message.slice(0, 42)}</option>`
                                          )}
                                        </select>
                                      </label>
                                    </div>
                                  `
                                : nothing}

                              ${!this.readonly && selectedCommit
                                ? html`
                                    <button
                                      type="button"
                                      class="btn btn-sm btn-primary"
                                      ?disabled=${this.restoring.get()}
                                      @click=${() => this.confirmRestoreRef.set(selectedCommit)}
                                    >
                                      ↺ ${t('history.restore_version', { ref: selectedCommit.short })}
                                    </button>
                                  `
                                : nothing}
                            </div>

                            ${this.loadingView.get()
                              ? html`<p class="muted" style="padding:1rem;">${t('common.loading')}</p>`
                              : mode === 'diff' && diff
                                ? html`
                                    <div class="cms-history-diff-summary">
                                      <span class="diff-stat-add">+${diff.additions}</span>
                                      <span class="diff-stat-del">-${diff.deletions}</span>
                                      ${diff.additions === 0 && diff.deletions === 0
                                        ? html`<span class="muted">${t('history.no_diff')}</span>`
                                        : nothing}
                                    </div>
                                    <div class="cms-history-diff-table" role="region" aria-label=${t('history.tab_diff')}>
                                      ${(diff.lines || []).map(
                                        (ln) => html`
                                          <div class="cms-diff-row cms-diff-${ln.type}">
                                            <span class="cms-diff-ln">${ln.old_line || ''}</span>
                                            <span class="cms-diff-ln">${ln.new_line || ''}</span>
                                            <span class="cms-diff-sign">${ln.type === 'add' ? '+' : ln.type === 'del' ? '-' : ' '}</span>
                                            <span class="cms-diff-text">${ln.text}</span>
                                          </div>
                                        `
                                      )}
                                    </div>
                                  `
                                : html`
                                    <pre class="cms-history-preview-code"><code>${this.previewContent.get()}</code></pre>
                                  `}
                          </div>
                        </div>
                      `}
            </cms-dialog>
          `
        : nothing}

      ${restoreTarget
        ? html`
            <cms-dialog
              open
              size="sm"
              heading=${t('history.confirm_restore_title')}
              @close-dialog=${() => this.confirmRestoreRef.set(null)}
            >
              <p>
                ${t('history.confirm_restore_body', {
                  path: this.path,
                  ref: restoreTarget.short,
                })}
              </p>
              <p class="muted" style="font-size:0.85rem;margin-top:0.4rem;">
                <strong>${restoreTarget.message}</strong> (${restoreTarget.author} · ${formatCommitDate(restoreTarget.date)})
              </p>
              <div style="display:flex;justify-content:flex-end;gap:0.5rem;margin-top:1.25rem;">
                <button
                  type="button"
                  class="btn btn-sm btn-secondary"
                  ?disabled=${this.restoring.get()}
                  @click=${() => this.confirmRestoreRef.set(null)}
                >
                  ${t('common.cancel')}
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  ?disabled=${this.restoring.get()}
                  @click=${() => this.executeRestore()}
                >
                  ${this.restoring.get() ? t('common.saving') : t('history.confirm_restore_btn')}
                </button>
              </div>
            </cms-dialog>
          `
        : nothing}
    `;
  }
}
