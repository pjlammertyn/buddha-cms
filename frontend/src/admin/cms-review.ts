import { LitElement, html, nothing } from 'lit';
import { customElement } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import {
  cmsRefreshCounter,
  diffSignal,
  publishScheduleSignal,
  refreshDiff,
  refreshPublishSchedule,
  type PublishSchedule,
} from '../stores/cms-store';
import { t } from '../stores/admin-i18n';
import './cms-dialog';

type UndoTarget =
  | { mode: 'file'; path: string }
  | { mode: 'all'; count: number };

function toLocalDatetimeInputValue(date: Date): string {
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}T${pad(date.getHours())}:${pad(date.getMinutes())}`;
}

function formatScheduledTime(iso: string): string {
  const parsed = new Date(iso);
  if (Number.isNaN(parsed.getTime())) return iso;
  return parsed.toLocaleString(undefined, {
    dateStyle: 'medium',
    timeStyle: 'short',
  });
}

@customElement('cms-review')
export class CmsReview extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private publishing = signal(false);
  private reverting = signal(false);
  private scheduling = signal(false);
  private confirmUndo = signal<UndoTarget | null>(null);
  private scheduleDialogOpen = signal(false);
  private scheduleDatetime = signal('');
  private scheduleTitle = signal('');
  private scheduleNote = signal('');
  private scheduleFormError = signal<string | null>(null);
  private status = signal<{ ok: boolean; text: string } | null>(null);

  async connectedCallback() {
    super.connectedCallback();
    await Promise.all([refreshDiff(), refreshPublishSchedule()]);
  }

  private async refreshAll() {
    await Promise.all([refreshDiff(), refreshPublishSchedule()]);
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
      await this.refreshAll();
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

  private openScheduleDialog(existing: PublishSchedule | null) {
    this.scheduleFormError.set(null);
    if (existing?.publish_at) {
      const parsed = new Date(existing.publish_at);
      const baseDate = !Number.isNaN(parsed.getTime()) && parsed.getTime() > Date.now()
        ? parsed
        : new Date(Date.now() + 60 * 60 * 1000);
      this.scheduleDatetime.set(toLocalDatetimeInputValue(baseDate));
    } else {
      this.scheduleDatetime.set(toLocalDatetimeInputValue(new Date(Date.now() + 60 * 60 * 1000)));
    }
    this.scheduleTitle.set(existing?.title ?? '');
    this.scheduleNote.set(existing?.body ?? '');
    this.scheduleDialogOpen.set(true);
  }

  private async onSaveSchedule(e: Event) {
    e.preventDefault();
    this.scheduleFormError.set(null);
    const raw = this.scheduleDatetime.get().trim();
    const parsed = new Date(raw);
    if (!raw || Number.isNaN(parsed.getTime()) || parsed.getTime() <= Date.now()) {
      this.scheduleFormError.set(t('review.schedule_invalid_time'));
      return;
    }

    this.scheduling.set(true);
    this.status.set(null);
    document.documentElement.classList.add('cms-is-busy');
    try {
      const res = await fetch('/api/review/schedule', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          publish_at: parsed.toISOString(),
          title: this.scheduleTitle.get().trim(),
          body: this.scheduleNote.get().trim(),
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        this.scheduleFormError.set(data.error || t('review.schedule_save_error'));
        return;
      }
      publishScheduleSignal.set(data);
      this.scheduleDialogOpen.set(false);
      this.status.set({
        ok: true,
        text: t('review.scheduled_ok', {
          when: formatScheduledTime(data.publish_at || parsed.toISOString()),
        }),
      });
    } catch {
      this.scheduleFormError.set(t('studio.network_error'));
    } finally {
      document.documentElement.classList.remove('cms-is-busy');
      this.scheduling.set(false);
    }
  }

  private async onCancelSchedule(isDismiss = false) {
    this.scheduling.set(true);
    this.status.set(null);
    document.documentElement.classList.add('cms-is-busy');
    try {
      const res = await fetch('/api/review/schedule', {
        method: 'DELETE',
      });
      const data = await res.json();
      if (!res.ok) {
        this.status.set({ ok: false, text: data.error || t('review.schedule_cancel_error') });
        return;
      }
      publishScheduleSignal.set({ active: false });
      if (!isDismiss) {
        this.status.set({ ok: true, text: t('review.schedule_cancelled_ok') });
      }
    } catch {
      this.status.set({ ok: false, text: t('studio.network_error') });
    } finally {
      document.documentElement.classList.remove('cms-is-busy');
      this.scheduling.set(false);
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
    const schedule = publishScheduleSignal.get();
    const st = this.status.get();
    const files = diff?.files ?? [];
    const undoableFiles = files.filter((f) => !this.isPermissionsPath(f.path));
    const headBranch = diff?.head_branch ?? 'Draft';
    const baseBranch = diff?.base_branch ?? 'Live';

    const isPublishing = this.publishing.get();
    const isReverting = this.reverting.get();
    const isScheduling = this.scheduling.get();
    const isBusy = isPublishing || isReverting || isScheduling;
    const busyLabel = isReverting
      ? t('review.undoing')
      : isScheduling
        ? t('review.scheduling')
        : t('review.publishing');
    const undoTarget = this.confirmUndo.get();
    const isScheduleOpen = this.scheduleDialogOpen.get();
    const scheduleErr = this.scheduleFormError.get();
    const hasActiveSchedule = Boolean(schedule?.active && schedule.publish_at);
    const hasFailedSchedule = Boolean(!schedule?.active && schedule?.status === 'failed');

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
          <button class="btn btn-secondary" type="button" ?disabled=${isBusy} @click=${() => this.refreshAll()}>${t('review.refresh')}</button>
        </div>

        ${hasActiveSchedule && schedule
          ? html`
              <div class="review-schedule-banner review-schedule-active" role="status" aria-live="polite">
                <div class="review-schedule-header">
                  <strong>${t('review.scheduled_banner_title', { when: formatScheduledTime(schedule.publish_at!) })}</strong>
                  <div class="review-schedule-actions">
                    <button
                      type="button"
                      class="btn btn-sm btn-secondary"
                      ?disabled=${isBusy}
                      @click=${() => this.openScheduleDialog(schedule)}
                    >
                      ${t('review.reschedule_btn')}
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm btn-danger"
                      ?disabled=${isBusy}
                      @click=${() => this.onCancelSchedule(false)}
                    >
                      ${t('review.cancel_schedule_btn')}
                    </button>
                  </div>
                </div>
                ${schedule.scheduled_by
                  ? html`<p class="review-schedule-meta">${t('review.scheduled_by', { user: schedule.scheduled_by })}</p>`
                  : nothing}
                ${schedule.title ? html`<p class="review-schedule-meta">${schedule.title}</p>` : nothing}
                ${schedule.body ? html`<p class="review-schedule-meta">${schedule.body}</p>` : nothing}
              </div>
            `
          : nothing}

        ${hasFailedSchedule && schedule
          ? html`
              <div class="review-schedule-banner review-schedule-failed" role="alert">
                <div class="review-schedule-header">
                  <strong>${t('review.schedule_failed_title')}</strong>
                  <div class="review-schedule-actions">
                    <button
                      type="button"
                      class="btn btn-sm btn-secondary"
                      ?disabled=${isBusy || files.length === 0}
                      @click=${() => this.openScheduleDialog(schedule)}
                    >
                      ${t('review.reschedule_btn')}
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm btn-secondary"
                      ?disabled=${isBusy}
                      @click=${() => this.onCancelSchedule(true)}
                    >
                      ${t('review.schedule_dismiss_btn')}
                    </button>
                  </div>
                </div>
                ${schedule.last_error
                  ? html`<p class="review-schedule-meta">${schedule.last_error}</p>`
                  : nothing}
              </div>
            `
          : nothing}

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
            class="btn btn-secondary"
            type="button"
            ?disabled=${isBusy || files.length === 0}
            @click=${() => this.openScheduleDialog(hasActiveSchedule ? schedule : null)}
          >
            ${hasActiveSchedule ? t('review.reschedule_btn') : t('review.schedule_btn')}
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

      ${isScheduleOpen
        ? html`
            <cms-dialog
              open
              size="sm"
              heading=${t('review.schedule_modal_title')}
              @close-dialog=${() => this.scheduleDialogOpen.set(false)}
            >
              <form class="review-schedule-form" @submit=${(e: Event) => this.onSaveSchedule(e)}>
                <div class="field-group">
                  <label for="cms-schedule-datetime">${t('review.schedule_datetime_label')}</label>
                  <input
                    id="cms-schedule-datetime"
                    type="datetime-local"
                    required
                    .value=${this.scheduleDatetime.get()}
                    @input=${(e: Event) => this.scheduleDatetime.set((e.target as HTMLInputElement).value)}
                  />
                  <small class="muted">${t('review.schedule_timezone_hint')}</small>
                </div>
                <div class="field-group">
                  <label for="cms-schedule-title">${t('review.schedule_title_label')}</label>
                  <input
                    id="cms-schedule-title"
                    type="text"
                    maxlength="200"
                    placeholder="CMS Publish: Draft -> Live"
                    .value=${this.scheduleTitle.get()}
                    @input=${(e: Event) => this.scheduleTitle.set((e.target as HTMLInputElement).value)}
                  />
                </div>
                <div class="field-group">
                  <label for="cms-schedule-note">${t('review.schedule_note_label')}</label>
                  <textarea
                    id="cms-schedule-note"
                    rows="3"
                    maxlength="4000"
                    .value=${this.scheduleNote.get()}
                    @input=${(e: Event) => this.scheduleNote.set((e.target as HTMLTextAreaElement).value)}
                  ></textarea>
                </div>
                ${scheduleErr
                  ? html`<div class="alert alert-error" role="alert">${scheduleErr}</div>`
                  : nothing}
                <div style="display:flex;justify-content:flex-end;gap:0.5rem;margin-top:1.25rem;">
                  <button
                    type="button"
                    class="btn btn-sm btn-secondary"
                    ?disabled=${isScheduling}
                    @click=${() => this.scheduleDialogOpen.set(false)}
                  >
                    ${t('common.cancel')}
                  </button>
                  <button
                    type="submit"
                    class="btn btn-sm btn-primary"
                    ?disabled=${isScheduling}
                  >
                    ${isScheduling ? t('review.scheduling') : t('review.schedule_confirm_btn')}
                  </button>
                </div>
              </form>
            </cms-dialog>
          `
        : nothing}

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
