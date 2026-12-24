import { LitElement, html, nothing } from 'lit';
import { customElement } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { t } from '../stores/admin-i18n';
import './cms-presence-bar';
import {
  announcePresence,
  ensurePresenceConnected,
  getOtherPresence,
  leavePresence,
  requestLockTakeover,
  subscribeLockTaken,
  subscribeResourceUpdates,
} from '../stores/presence-store';
import type { ConflictState } from './form/entity-utils';
import type { PublicFormDef, PublicFormField, PublicFormOption } from '../components/cms-public-form/cms-public-form';

interface FormSummaryItem {
  form_id: string;
  form_title: string;
  count: number;
  latest_created_at: string;
}

interface SubmissionItem {
  id: number;
  reference_id: string;
  form_id: string;
  form_title: string;
  data: Record<string, unknown>;
  source_page?: string;
  lang?: string;
  created_at: string;
}

const FIELD_TYPES = [
  'text',
  'email',
  'tel',
  'number',
  'date',
  'textarea',
  'select',
  'radio',
  'checkbox',
];

function slugifyId(raw: string): string {
  return raw
    .toLowerCase()
    .trim()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/^-+|-+$/g, '')
    .slice(0, 64);
}

function slugifyFieldName(raw: string): string {
  let s = raw
    .toLowerCase()
    .trim()
    .replace(/[^a-z0-9_]+/g, '_')
    .replace(/^_+|_+$/g, '');
  if (!s || !/^[a-z]/.test(s)) {
    s = 'field_' + (s || '1');
  }
  return s.slice(0, 64);
}

function optionsToText(opts?: PublicFormOption[]): string {
  if (!opts || opts.length === 0) return '';
  return opts
    .map((o) => (o.value && o.label && o.value !== o.label ? `${o.value}|${o.label}` : (o.label || o.value)))
    .join('\n');
}

function parseOptionsText(raw: string): PublicFormOption[] {
  return raw
    .split(/\r?\n/)
    .map((line) => line.trim())
    .filter(Boolean)
    .map((line) => {
      const pipe = line.indexOf('|');
      if (pipe > 0) {
        const value = line.slice(0, pipe).trim();
        const label = line.slice(pipe + 1).trim() || value;
        return { value, label };
      }
      return { value: line, label: line };
    });
}

function blankForm(): PublicFormDef {
  return {
    id: '',
    title: '',
    description: '',
    submit_label: 'Verzenden',
    success_message: 'Bedankt! Uw formulier werd ontvangen.',
    require_captcha: true,
    fields: [
      { name: 'name', label: 'Naam', type: 'text', required: true },
      { name: 'email', label: 'E-mailadres', type: 'email', required: true },
    ],
  };
}

@customElement('cms-form-builder')
export class CmsFormBuilder extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private activeTab = signal<'builder' | 'results-live' | 'results-draft'>('builder');
  private forms = signal<PublicFormDef[]>([]);
  private selectedId = signal<string>('');
  private isNew = signal<boolean>(true);
  private draft = signal<PublicFormDef>(blankForm());
  private showPreview = signal<boolean>(false);
  private loadingForms = signal<boolean>(false);
  private saving = signal<boolean>(false);
  private builderStatus = signal<{ ok: boolean; text: string } | null>(null);
  private formSHAs = signal<Record<string, string>>({});
  private loadedSHA = signal<string>('');
  private loadedSnapshot = '';
  private conflictState = signal<ConflictState | null>(null);
  private lockDismissed = signal<boolean>(false);
  private takenOverBy = signal<string>('');
  private remoteDeleted = signal<boolean>(false);
  private presenceUnsubs: Array<() => void> = [];
  private lastAnnouncedKey = '';
  private copiedSnippet = signal<boolean>(false);
  private deleteFormOpen = signal<boolean>(false);

  // Live / Draft Results state
  private liveConfigured = signal<boolean>(false);
  private draftConfigured = signal<boolean>(false);
  private liveApiHost = signal<string>('');
  private draftApiHost = signal<string>('');
  private resultsSource = signal<'live' | 'draft'>('live');
  private resultForms = signal<FormSummaryItem[]>([]);
  private resultsItems = signal<SubmissionItem[]>([]);
  private resultsTotal = signal<number>(0);
  private resultsLimit = 25;
  private resultsOffset = signal<number>(0);
  private filterFormId = signal<string>('');
  private filterQuery = signal<string>('');
  private loadingResults = signal<boolean>(false);
  private resultsError = signal<string>('');
  private inspectItem = signal<SubmissionItem | null>(null);
  private deleteSubmissionTarget = signal<SubmissionItem | null>(null);
  private requestedFormId = '';

  connectedCallback() {
    super.connectedCallback();
    ensurePresenceConnected();
    this.presenceUnsubs.push(
      subscribeResourceUpdates((evt) => {
        if (!evt.resource.startsWith('form:')) return;
        const formId = evt.resource.slice('form:'.length);
        if (!this.isNew.get() && formId === this.selectedId.get()) {
          if (evt.deleted) {
            this.remoteDeleted.set(true);
            this.conflictState.set({
              message: t('form.remote_deleted', undefined, 'This item was deleted by another editor.'),
              lastAuthor: evt.author,
            });
            return;
          }
          if (evt.sha && evt.sha === this.loadedSHA.get()) {
            return;
          }
          if (!this.isFormDirty()) {
            void this.reloadSingleForm(formId, evt.author);
          } else {
            this.conflictState.set({
              message: t('form.conflict_body', undefined, 'This item was modified by another editor since you opened it.'),
              currentSha: evt.sha || this.conflictState.get()?.currentSha,
              lastAuthor: evt.author || this.conflictState.get()?.lastAuthor,
            });
          }
        } else {
          void this.loadForms(true);
        }
      }),
      subscribeLockTaken((evt) => {
        if (evt.resource === this.currentResourceKey()) {
          this.takenOverBy.set(evt.by_name || evt.by_email || 'Another editor');
          this.lockDismissed.set(false);
        }
      }),
    );
    const params = new URLSearchParams(window.location.search);
    const qId = (params.get('id') || '').trim();
    if (qId) {
      this.requestedFormId = qId;
      this.selectedId.set(qId);
    }
    void this.loadForms();
  }

  disconnectedCallback() {
    for (const unsub of this.presenceUnsubs) {
      unsub();
    }
    this.presenceUnsubs = [];
    leavePresence();
    super.disconnectedCallback();
  }

  private currentResourceKey(): string {
    if (this.isNew.get()) return '';
    const id = this.selectedId.get().trim();
    return id ? `form:${id}` : '';
  }

  private isFormDirty(): boolean {
    if (this.isNew.get() || !this.loadedSnapshot) return false;
    return JSON.stringify(this.draft.get()) !== this.loadedSnapshot;
  }

  private syncPresence(modeOverride?: 'viewing' | 'editing') {
    const resKey = this.currentResourceKey();
    if (!resKey) {
      if (this.lastAnnouncedKey) {
        leavePresence();
        this.lastAnnouncedKey = '';
      }
      return;
    }
    const dirty = this.isFormDirty();
    const mode: 'viewing' | 'editing' = dirty || modeOverride === 'editing' ? 'editing' : 'viewing';
    const dedupe = `${resKey}|${mode}|${dirty}`;
    if (dedupe === this.lastAnnouncedKey) return;
    this.lastAnnouncedKey = dedupe;
    void announcePresence({ resource: resKey, mode, dirty });
  }

  private async reloadSingleForm(id: string, author?: string) {
    try {
      const res = await fetch(`/api/admin/forms/${encodeURIComponent(id)}`, { cache: 'no-store' });
      if (!res.ok) return;
      const data = await res.json();
      const form = data.form as PublicFormDef;
      if (!form) return;
      const sha = typeof data.sha === 'string' ? data.sha : '';
      this.formSHAs.set({ ...this.formSHAs.get(), [id]: sha });
      this.selectExistingForm(form, sha);
      if (author) {
        this.builderStatus.set({
          ok: true,
          text: t(
            'form.remote_updated_reloaded',
            { author },
            `Updated by ${author} — reloaded latest version.`,
          ),
        });
      }
      void this.loadForms(true);
    } catch {
      // ignore reload errors
    }
  }

  private async loadForms(silent = false) {
    if (!silent) {
      this.loadingForms.set(true);
    }
    try {
      const res = await fetch('/api/admin/forms', { cache: 'no-store' });
      const data = await res.json();
      if (!res.ok) {
        if (!silent) {
          this.builderStatus.set({ ok: false, text: data.error || t('forms.load_error') });
        }
        return;
      }
      const list = (data.forms as PublicFormDef[]) || [];
      const shas = (data.shas as Record<string, string>) || {};
      this.forms.set(list);
      this.formSHAs.set(shas);
      this.liveConfigured.set(Boolean(data.live_configured));
      this.draftConfigured.set(Boolean(data.draft_configured));
      this.liveApiHost.set(data.live_api_host || '');
      this.draftApiHost.set(data.draft_api_host || '');

      if (silent) return;

      if (this.selectedId.get()) {
        const match = list.find((f) => f.id === this.selectedId.get());
        if (match) {
          this.requestedFormId = '';
          this.selectExistingForm(match, shas[match.id] || '');
        } else if (this.requestedFormId) {
          const clean = slugifyId(this.requestedFormId);
          this.requestedFormId = '';
          this.startNewForm({ ...blankForm(), id: clean });
        }
      } else if (list.length > 0 && this.isNew.get() && !this.draft.get().title) {
        this.selectExistingForm(list[0], shas[list[0].id] || '');
      }
    } catch {
      if (!silent) {
        this.builderStatus.set({ ok: false, text: t('forms.load_error') });
      }
    } finally {
      if (!silent) {
        this.loadingForms.set(false);
      }
    }
  }

  private selectExistingForm(f: PublicFormDef, shaOverride?: string) {
    const cloned = JSON.parse(JSON.stringify(f)) as PublicFormDef;
    this.selectedId.set(f.id);
    this.isNew.set(false);
    this.draft.set(cloned);
    const sha = shaOverride !== undefined ? shaOverride : (this.formSHAs.get()[f.id] || '');
    this.loadedSHA.set(sha);
    this.loadedSnapshot = JSON.stringify(cloned);
    this.conflictState.set(null);
    this.remoteDeleted.set(false);
    this.lockDismissed.set(false);
    this.takenOverBy.set('');
    this.builderStatus.set(null);
    this.lastAnnouncedKey = '';
    this.syncPresence('viewing');
    if (typeof window !== 'undefined' && window.location.pathname.startsWith('/admin/forms')) {
      window.history.replaceState(null, '', `/admin/forms/?id=${encodeURIComponent(f.id)}`);
    }
  }

  private startNewForm(preset?: PublicFormDef) {
    const next = preset ? preset : blankForm();
    this.selectedId.set('');
    this.isNew.set(true);
    this.draft.set(next);
    this.loadedSHA.set('');
    this.loadedSnapshot = '';
    this.conflictState.set(null);
    this.remoteDeleted.set(false);
    this.lockDismissed.set(false);
    this.takenOverBy.set('');
    this.lastAnnouncedKey = '';
    leavePresence();
    this.builderStatus.set(null);
  }

  private updateDraft(patch: Partial<PublicFormDef>) {
    this.draft.set({ ...this.draft.get(), ...patch });
    this.syncPresence('editing');
  }

  private updateField(idx: number, patch: Partial<PublicFormField>) {
    const cur = this.draft.get();
    const fields = [...(cur.fields || [])];
    fields[idx] = { ...fields[idx], ...patch };
    this.updateDraft({ fields });
  }

  private addField() {
    const cur = this.draft.get();
    const fields = [...(cur.fields || [])];
    const nextIdx = fields.length + 1;
    fields.push({
      name: `veld_${nextIdx}`,
      label: `${t('forms.field_default_label')} ${nextIdx}`,
      type: 'text',
      required: false,
    });
    this.updateDraft({ fields });
  }

  private moveField(idx: number, delta: number) {
    const cur = this.draft.get();
    const fields = [...(cur.fields || [])];
    const target = idx + delta;
    if (target < 0 || target >= fields.length) return;
    [fields[idx], fields[target]] = [fields[target], fields[idx]];
    this.updateDraft({ fields });
  }

  private removeField(idx: number) {
    const cur = this.draft.get();
    const fields = [...(cur.fields || [])];
    if (fields.length <= 1) return;
    fields.splice(idx, 1);
    this.updateDraft({ fields });
  }

  private async saveForm(e: Event | null, forceOverwrite = false) {
    if (e) e.preventDefault();
    const cur = this.draft.get();
    const cleanID = slugifyId(cur.id);
    if (!cleanID || cleanID.length < 2) {
      this.builderStatus.set({ ok: false, text: t('forms.invalid_id') });
      return;
    }
    this.saving.set(true);
    this.builderStatus.set(null);
    try {
      const expectedSha = forceOverwrite
        ? (this.conflictState.get()?.currentSha || '')
        : (!this.isNew.get() && this.selectedId.get() === cleanID ? this.loadedSHA.get() : '');
      const headers: Record<string, string> = { 'Content-Type': 'application/json' };
      const payload: Record<string, unknown> = { ...cur, id: cleanID };
      if (expectedSha) {
        payload.expected_sha = expectedSha;
        headers['If-Match'] = `"${expectedSha}"`;
      }
      const res = await fetch(`/api/admin/forms/${encodeURIComponent(cleanID)}`, {
        method: 'POST',
        headers,
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (res.status === 409) {
        this.conflictState.set({
          message: typeof data?.error === 'string' && data.error.trim() ? data.error : t('form.conflict_body'),
          currentSha: typeof data?.current_sha === 'string' ? data.current_sha : undefined,
          lastAuthor: typeof data?.last_author === 'string' ? data.last_author : undefined,
          lastDate: typeof data?.last_date === 'string' ? data.last_date : undefined,
          lastMessage: typeof data?.last_message === 'string' ? data.last_message : undefined,
        });
        return;
      }
      if (!res.ok || !data.ok) {
        this.builderStatus.set({ ok: false, text: data.error || t('forms.save_error') });
        return;
      }
      const savedForm = data.form as PublicFormDef;
      const newSha = typeof data.sha === 'string' ? data.sha : '';
      this.selectedId.set(cleanID);
      this.isNew.set(false);
      this.draft.set(savedForm);
      this.loadedSHA.set(newSha);
      this.loadedSnapshot = JSON.stringify(savedForm);
      this.formSHAs.set({ ...this.formSHAs.get(), [cleanID]: newSha });
      this.conflictState.set(null);
      this.remoteDeleted.set(false);
      this.lastAnnouncedKey = '';
      this.syncPresence('viewing');
      this.builderStatus.set({ ok: true, text: t('forms.saved_ok', { path: data.path }) });
      await this.loadForms(true);
    } catch {
      this.builderStatus.set({ ok: false, text: t('forms.save_error') });
    } finally {
      this.saving.set(false);
    }
  }

  private async confirmDeleteForm() {
    const id = this.selectedId.get();
    if (!id) return;
    this.deleteFormOpen.set(false);
    try {
      const res = await fetch(`/api/admin/forms/${encodeURIComponent(id)}`, { method: 'DELETE' });
      const data = await res.json();
      if (!res.ok || !data.ok) {
        this.builderStatus.set({ ok: false, text: data.error || t('forms.delete_error') });
        return;
      }
      this.selectedId.set('');
      this.isNew.set(true);
      this.draft.set(blankForm());
      this.builderStatus.set({ ok: true, text: t('forms.deleted_ok', { id }) });
      await this.loadForms();
    } catch {
      this.builderStatus.set({ ok: false, text: t('forms.delete_error') });
    }
  }

  private copyEmbedSnippet(id: string) {
    const snippet = `:::component:form\nform_id: "${id}"\n:::`;
    void navigator.clipboard?.writeText(snippet).then(() => {
      this.copiedSnippet.set(true);
      setTimeout(() => this.copiedSnippet.set(false), 1800);
    });
  }

  private switchTab(tab: 'builder' | 'results-live' | 'results-draft') {
    this.activeTab.set(tab);
    if (tab === 'results-live' || tab === 'results-draft') {
      this.resultsSource.set(tab === 'results-draft' ? 'draft' : 'live');
      this.resultsOffset.set(0);
      this.filterFormId.set('');
      this.filterQuery.set('');
      this.resultForms.set([]);
      this.resultsItems.set([]);
      this.resultsTotal.set(0);
      this.resultsError.set('');
      this.inspectItem.set(null);
      this.deleteSubmissionTarget.set(null);
      void this.loadResults();
    }
  }

  private async loadResults() {
    this.loadingResults.set(true);
    this.resultsError.set('');
    const source = this.resultsSource.get();
    try {
      const formsParams = new URLSearchParams({ source });
      const listParams = new URLSearchParams({
        source,
        limit: String(this.resultsLimit),
        offset: String(this.resultsOffset.get()),
      });
      if (this.filterFormId.get()) listParams.set('form_id', this.filterFormId.get());
      if (this.filterQuery.get()) listParams.set('q', this.filterQuery.get());

      const [formsRes, listRes] = await Promise.all([
        fetch(`/api/admin/form-results/forms?${formsParams.toString()}`),
        fetch(`/api/admin/form-results?${listParams.toString()}`),
      ]);
      if (this.resultsSource.get() !== source) return;
      const formsData = await formsRes.json();
      const listData = await listRes.json();
      if (this.resultsSource.get() !== source) return;

      if (!listRes.ok || !listData.ok) {
        this.resultsError.set(listData.error || t('forms.results_load_error'));
        this.resultsItems.set([]);
        this.resultsTotal.set(0);
        return;
      }
      if (formsRes.ok && formsData.ok) {
        this.resultForms.set((formsData.forms as FormSummaryItem[]) || []);
      }
      this.resultsItems.set((listData.items as SubmissionItem[]) || []);
      this.resultsTotal.set(Number(listData.total || 0));
    } catch {
      if (this.resultsSource.get() !== source) return;
      this.resultsError.set(t('forms.results_load_error'));
    } finally {
      if (this.resultsSource.get() === source) {
        this.loadingResults.set(false);
      }
    }
  }

  private exportURL(): string {
    const params = new URLSearchParams({ source: this.resultsSource.get() });
    if (this.filterFormId.get()) params.set('form_id', this.filterFormId.get());
    if (this.filterQuery.get()) params.set('q', this.filterQuery.get());
    return `/api/admin/form-results/export?${params.toString()}`;
  }

  private async confirmDeleteSubmission() {
    const target = this.deleteSubmissionTarget.get();
    if (!target) return;
    this.deleteSubmissionTarget.set(null);
    try {
      const res = await fetch(
        `/api/admin/form-results/${target.id}?source=${encodeURIComponent(this.resultsSource.get())}`,
        { method: 'DELETE' },
      );
      const data = await res.json();
      if (!res.ok || !data.ok) {
        this.resultsError.set(data.error || t('forms.delete_error'));
        return;
      }
      await this.loadResults();
    } catch {
      this.resultsError.set(t('forms.delete_error'));
    }
  }

  private formatSummary(data: Record<string, unknown>): string {
    const entries = Object.entries(data || {}).slice(0, 3);
    if (entries.length === 0) return '—';
    return entries
      .map(([k, v]) => `${k}: ${Array.isArray(v) ? v.join(', ') : String(v ?? '')}`)
      .join(' · ');
  }

  private renderBuilderTab() {
    const d = this.draft.get();
    const st = this.builderStatus.get();
    const forms = this.forms.get();
    const snippet = d.id ? `:::component:form\nform_id: "${slugifyId(d.id)}"\n:::` : '';

    return html`
      <div class="form-builder-grid">
        <aside class="admin-panel form-builder-sidebar">
          <div class="form-builder-sidebar-actions">
            <button type="button" class="btn btn-primary btn-sm" @click=${() => this.startNewForm()}>
              ${t('forms.new_form')}
            </button>
          </div>
          ${this.loadingForms.get()
            ? html`<p class="muted">${t('common.loading')}</p>`
            : forms.length === 0
              ? html`<p class="muted">${t('forms.empty_list')}</p>`
              : html`
                  <ul class="form-builder-list">
                    ${forms.map((f) => {
                      const others = getOtherPresence(`form:${f.id}`);
                      const isEditing = others.some((p) => p.mode === 'editing');
                      return html`
                        <li>
                          <button
                            type="button"
                            class="form-builder-item ${!this.isNew.get() && this.selectedId.get() === f.id ? 'is-active' : ''}"
                            @click=${() => this.selectExistingForm(f)}
                          >
                            <strong style="display:flex;align-items:center;gap:0.35rem;justify-content:space-between;">
                              <span>${f.title}</span>
                              ${others.length > 0
                                ? html`<span
                                    title=${others.map((o) => `${o.name} (${o.mode})`).join(', ')}
                                    style="font-size:0.68rem;padding:0.05rem 0.35rem;border-radius:999px;background:${isEditing ? '#fef3c7' : '#eff6ff'};color:${isEditing ? '#92400e' : '#1d4ed8'};"
                                  >${others.length}</span>`
                                : nothing}
                            </strong>
                            <span class="muted">${f.id}</span>
                          </button>
                        </li>
                      `;
                    })}
                  </ul>
                `}
        </aside>

        <div class="admin-panel form-builder-main">
          <form class="form-stack" @submit=${(e: Event) => this.saveForm(e)}>
            <div class="form-builder-header-row">
              <h2 style="margin:0;">${this.isNew.get() ? t('forms.heading_new') : `${t('forms.heading_edit')}: ${this.selectedId.get()}`}</h2>
              <div class="form-builder-header-btns">
                <button
                  type="button"
                  class="btn btn-secondary btn-sm"
                  @click=${() => this.showPreview.set(!this.showPreview.get())}
                >
                  ${this.showPreview.get() ? t('forms.hide_preview') : t('forms.show_preview')}
                </button>
                ${!this.isNew.get()
                  ? html`
                      <button
                        type="button"
                        class="btn btn-danger btn-sm"
                        @click=${() => this.deleteFormOpen.set(true)}
                      >
                        ${t('common.delete')}
                      </button>
                    `
                  : nothing}
              </div>
            </div>

            <cms-presence-bar
              .resource=${this.currentResourceKey()}
              .canWrite=${true}
              .lockDismissed=${this.lockDismissed.get()}
              .takenOverBy=${this.takenOverBy.get()}
              .onTakeover=${() => {
                const rk = this.currentResourceKey();
                if (!rk) return;
                void requestLockTakeover(rk).then(() => {
                  this.lockDismissed.set(true);
                  this.takenOverBy.set('');
                });
              }}
              .onDismissLock=${() => this.lockDismissed.set(true)}
              .onDismissTakenOver=${() => this.takenOverBy.set('')}
            ></cms-presence-bar>

            ${(() => {
              const conflict = this.conflictState.get();
              if (!conflict) return nothing;
              return html`
                <div class="alert alert-error cms-conflict-alert" role="alert" aria-live="assertive">
                  <p style="margin:0 0 0.35rem;font-weight:600;">&#9888;&#65039; ${t('form.conflict_title')}</p>
                  <p style="margin:0;">${conflict.message}</p>
                  ${conflict.lastAuthor || conflict.lastDate
                    ? html`<p class="muted" style="margin:0.35rem 0 0;font-size:0.875rem;">
                        ${t('form.conflict_meta', { author: conflict.lastAuthor || 'Unknown', date: conflict.lastDate || '' })}
                      </p>`
                    : nothing}
                  <div style="display:flex;gap:0.5rem;flex-wrap:wrap;margin-top:0.75rem;">
                    <button
                      type="button"
                      class="btn btn-sm btn-primary"
                      ?disabled=${this.saving.get()}
                      @click=${() => {
                        const id = this.selectedId.get();
                        if (id) void this.reloadSingleForm(id);
                      }}
                    >
                      ${t('form.conflict_reload')}
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm btn-danger"
                      ?disabled=${this.saving.get()}
                      @click=${() => void this.saveForm(null, true)}
                    >
                      ${t('form.conflict_overwrite')}
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm btn-secondary"
                      ?disabled=${this.saving.get()}
                      @click=${() => this.conflictState.set(null)}
                    >
                      ${t('form.conflict_dismiss')}
                    </button>
                  </div>
                </div>
              `;
            })()}

            ${st
              ? html`<div class="alert ${st.ok ? 'alert-success' : 'alert-error'}" role="status">${st.text}</div>`
              : nothing}

            <div class="form-builder-meta-grid">
              <div class="field-group">
                <label for="fb-title">${t('forms.field_title')}</label>
                <input
                  id="fb-title"
                  type="text"
                  required
                  .value=${d.title}
                  @input=${(e: Event) => {
                    const title = (e.target as HTMLInputElement).value;
                    if (this.isNew.get() && !this.selectedId.get()) {
                      this.updateDraft({ title, id: slugifyId(title) });
                    } else {
                      this.updateDraft({ title });
                    }
                  }}
                />
              </div>
              <div class="field-group">
                <label for="fb-id">${t('forms.field_id')}</label>
                <input
                  id="fb-id"
                  type="text"
                  required
                  pattern="^[a-z0-9][a-z0-9-]{1,63}$"
                  ?readonly=${!this.isNew.get()}
                  .value=${d.id}
                  @input=${(e: Event) => this.updateDraft({ id: slugifyId((e.target as HTMLInputElement).value) })}
                />
              </div>
              <div class="field-group" style="grid-column: 1 / -1;">
                <label for="fb-desc">${t('forms.field_description')}</label>
                <input
                  id="fb-desc"
                  type="text"
                  .value=${d.description || ''}
                  @input=${(e: Event) => this.updateDraft({ description: (e.target as HTMLInputElement).value })}
                />
              </div>
              <div class="field-group">
                <label for="fb-submit">${t('forms.field_submit_label')}</label>
                <input
                  id="fb-submit"
                  type="text"
                  .value=${d.submit_label || ''}
                  @input=${(e: Event) => this.updateDraft({ submit_label: (e.target as HTMLInputElement).value })}
                />
              </div>
              <div class="field-group">
                <label for="fb-success">${t('forms.field_success_message')}</label>
                <input
                  id="fb-success"
                  type="text"
                  .value=${d.success_message || ''}
                  @input=${(e: Event) => this.updateDraft({ success_message: (e.target as HTMLInputElement).value })}
                />
              </div>
            </div>

            <label class="form-builder-checkbox">
              <input
                type="checkbox"
                .checked=${d.require_captcha !== false}
                @change=${(e: Event) => this.updateDraft({ require_captcha: (e.target as HTMLInputElement).checked })}
              />
              <span>${t('forms.field_require_captcha')}</span>
            </label>

            ${snippet
              ? html`
                  <div class="form-builder-snippet">
                    <div>
                      <strong>${t('forms.embed_label')}</strong>
                      <pre>${snippet}</pre>
                    </div>
                    <button type="button" class="btn btn-secondary btn-sm" @click=${() => this.copyEmbedSnippet(d.id)}>
                      ${this.copiedSnippet.get() ? t('media.copied') : t('forms.copy_embed')}
                    </button>
                  </div>
                `
              : nothing}

            <div class="form-builder-fields-header">
              <h3 style="margin:0;">${t('forms.fields_heading')}</h3>
              <button type="button" class="btn btn-secondary btn-sm" @click=${() => this.addField()}>
                ${t('forms.add_field')}
              </button>
            </div>

            <div class="form-builder-fields-list">
              ${(d.fields || []).map((fld, idx) => {
                const hasOptions = fld.type === 'select' || fld.type === 'radio' || fld.type === 'checkbox';
                return html`
                  <div class="form-builder-field-card">
                    <div class="form-builder-field-top">
                      <strong>#${idx + 1} · ${fld.label || fld.name}</strong>
                      <div class="form-builder-field-actions">
                        <button type="button" class="btn btn-secondary btn-sm" ?disabled=${idx === 0} @click=${() => this.moveField(idx, -1)}>↑</button>
                        <button type="button" class="btn btn-secondary btn-sm" ?disabled=${idx === (d.fields || []).length - 1} @click=${() => this.moveField(idx, 1)}>↓</button>
                        <button type="button" class="btn btn-danger btn-sm" ?disabled=${(d.fields || []).length <= 1} @click=${() => this.removeField(idx)}>✕</button>
                      </div>
                    </div>

                    <div class="form-builder-field-grid">
                      <div class="field-group">
                        <label>${t('forms.col_field_label')}</label>
                        <input
                          type="text"
                          required
                          .value=${fld.label}
                          @input=${(e: Event) => {
                            const label = (e.target as HTMLInputElement).value;
                            const patch: Partial<PublicFormField> = { label };
                            if (fld.name.startsWith('veld_') || this.isNew.get()) {
                              patch.name = slugifyFieldName(label);
                            }
                            this.updateField(idx, patch);
                          }}
                        />
                      </div>
                      <div class="field-group">
                        <label>${t('forms.col_field_name')}</label>
                        <input
                          type="text"
                          required
                          pattern="^[a-zA-Z][a-zA-Z0-9_-]{0,63}$"
                          .value=${fld.name}
                          @input=${(e: Event) => this.updateField(idx, { name: (e.target as HTMLInputElement).value })}
                        />
                      </div>
                      <div class="field-group">
                        <label>${t('forms.col_field_type')}</label>
                        <select
                          .value=${fld.type}
                          @change=${(e: Event) => this.updateField(idx, { type: (e.target as HTMLSelectElement).value })}
                        >
                          ${FIELD_TYPES.map((ft) => html`<option value=${ft} ?selected=${fld.type === ft}>${ft}</option>`)}
                        </select>
                      </div>
                      <div class="field-group">
                        <label>${t('forms.col_field_placeholder')}</label>
                        <input
                          type="text"
                          .value=${fld.placeholder || ''}
                          @input=${(e: Event) => this.updateField(idx, { placeholder: (e.target as HTMLInputElement).value })}
                        />
                      </div>
                      <div class="field-group">
                        <label>${t('forms.col_field_help')}</label>
                        <input
                          type="text"
                          .value=${fld.help_text || ''}
                          @input=${(e: Event) => this.updateField(idx, { help_text: (e.target as HTMLInputElement).value })}
                        />
                      </div>
                      <div class="field-group">
                        <label>${t('forms.col_field_maxlen')}</label>
                        <input
                          type="number"
                          min="0"
                          max="10000"
                          .value=${fld.max_length ? String(fld.max_length) : ''}
                          @input=${(e: Event) => {
                            const n = parseInt((e.target as HTMLInputElement).value, 10);
                            this.updateField(idx, { max_length: Number.isFinite(n) && n > 0 ? n : 0 });
                          }}
                        />
                      </div>
                    </div>

                    <label class="form-builder-checkbox" style="margin-top:0.5rem;">
                      <input
                        type="checkbox"
                        .checked=${Boolean(fld.required)}
                        @change=${(e: Event) => this.updateField(idx, { required: (e.target as HTMLInputElement).checked })}
                      />
                      <span>${t('forms.col_field_required')}</span>
                    </label>

                    ${hasOptions
                      ? html`
                          <div class="field-group" style="margin-top:0.5rem;">
                            <label>${t('forms.col_field_options')}</label>
                            <textarea
                              rows="3"
                              placeholder=${t('forms.options_placeholder')}
                              .value=${optionsToText(fld.options)}
                              @input=${(e: Event) =>
                                this.updateField(idx, { options: parseOptionsText((e.target as HTMLTextAreaElement).value) })}
                            ></textarea>
                          </div>
                        `
                      : nothing}
                  </div>
                `;
              })}
            </div>

            <div>
              <button type="submit" class="btn btn-primary" ?disabled=${this.saving.get()}>
                ${this.saving.get() ? t('common.saving') : t('forms.save_draft')}
              </button>
            </div>
          </form>

          ${this.showPreview.get()
            ? html`
                <div class="form-builder-preview">
                  <h3>${t('forms.preview_heading')}</h3>
                  <cms-public-form .previewForm=${d}></cms-public-form>
                </div>
              `
            : nothing}
        </div>
      </div>

      <cms-dialog
        .open=${this.deleteFormOpen.get()}
        heading=${t('forms.confirm_delete_title')}
        size="sm"
        @close-dialog=${() => this.deleteFormOpen.set(false)}
      >
        <p>${t('forms.confirm_delete_body', { id: this.selectedId.get() })}</p>
        <div style="display:flex;gap:0.5rem;justify-content:flex-end;margin-top:1rem;">
          <button type="button" class="btn btn-secondary" @click=${() => this.deleteFormOpen.set(false)}>
            ${t('common.cancel')}
          </button>
          <button type="button" class="btn btn-danger" @click=${() => void this.confirmDeleteForm()}>
            ${t('common.delete')}
          </button>
        </div>
      </cms-dialog>
    `;
  }

  private renderResultsTab() {
    const total = this.resultsTotal.get();
    const offset = this.resultsOffset.get();
    const items = this.resultsItems.get();
    const detail = this.inspectItem.get();
    const delTarget = this.deleteSubmissionTarget.get();
    const source = this.resultsSource.get();
    const statusText =
      source === 'draft'
        ? this.draftConfigured.get()
          ? `${t('forms.draft_connected')}${this.draftApiHost.get() ? `: ${this.draftApiHost.get()}` : ''}`
          : t('forms.draft_not_configured')
        : this.liveConfigured.get()
          ? `${t('forms.live_connected')}${this.liveApiHost.get() ? `: ${this.liveApiHost.get()}` : ''}`
          : t('forms.live_not_configured');

    return html`
      <div class="admin-panel">
        <div class="form-results-toolbar">
          <div class="form-results-status">
            <span class="badge">${statusText}</span>
          </div>

          <div class="form-results-filters">
            <select
              aria-label=${t('forms.filter_form')}
              .value=${this.filterFormId.get()}
              @change=${(e: Event) => {
                this.filterFormId.set((e.target as HTMLSelectElement).value);
                this.resultsOffset.set(0);
                void this.loadResults();
              }}
            >
              <option value="">${t('forms.all_forms')}</option>
              ${this.resultForms.get().map(
                (fs) => html`<option value=${fs.form_id}>${fs.form_title || fs.form_id} (${fs.count})</option>`,
              )}
            </select>
            <input
              type="search"
              placeholder=${t('common.search_placeholder')}
              .value=${this.filterQuery.get()}
              @input=${(e: Event) => this.filterQuery.set((e.target as HTMLInputElement).value)}
              @keydown=${(e: KeyboardEvent) => {
                if (e.key === 'Enter') {
                  e.preventDefault();
                  this.resultsOffset.set(0);
                  void this.loadResults();
                }
              }}
            />
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              @click=${() => {
                this.resultsOffset.set(0);
                void this.loadResults();
              }}
            >
              ${t('forms.refresh')}
            </button>
            <a class="btn btn-primary btn-sm" href=${this.exportURL()} download>
              ${t('forms.export_csv')}
            </a>
          </div>
        </div>

        ${this.resultsError.get()
          ? html`<div class="alert alert-error" role="alert" style="margin-top:1rem;">${this.resultsError.get()}</div>`
          : nothing}

        ${this.loadingResults.get()
          ? html`<p class="muted" style="margin-top:1rem;">${t('common.loading')}</p>`
          : items.length === 0
            ? html`<p class="muted" style="margin-top:1rem;">${t('forms.results_empty')}</p>`
            : html`
                <div class="admin-table-wrap" style="margin-top:1rem;overflow-x:auto;">
                  <table class="admin-table" style="width:100%;border-collapse:collapse;">
                    <thead>
                      <tr>
                        <th>${t('forms.col_date')}</th>
                        <th>${t('forms.col_ref')}</th>
                        <th>${t('forms.col_form')}</th>
                        <th>${t('forms.col_summary')}</th>
                        <th>${t('list.col_actions')}</th>
                      </tr>
                    </thead>
                    <tbody>
                      ${items.map(
                        (item) => html`
                          <tr>
                            <td>${item.created_at}</td>
                            <td><code>${item.reference_id}</code></td>
                            <td>${item.form_title || item.form_id}</td>
                            <td>${this.formatSummary(item.data)}</td>
                            <td style="white-space:nowrap;">
                              <button type="button" class="btn btn-secondary btn-sm" @click=${() => this.inspectItem.set(item)}>
                                ${t('forms.view_btn')}
                              </button>
                              <button type="button" class="btn btn-danger btn-sm" @click=${() => this.deleteSubmissionTarget.set(item)}>
                                ${t('common.delete')}
                              </button>
                            </td>
                          </tr>
                        `,
                      )}
                    </tbody>
                  </table>
                </div>
                <div class="form-results-pagination">
                  <span class="muted">
                    ${t('common.showing_range', {
                      start: offset + 1,
                      end: Math.min(offset + items.length, total),
                      total,
                      unit: t('common.item_plural'),
                    })}
                  </span>
                  <div style="display:flex;gap:0.5rem;">
                    <button
                      type="button"
                      class="btn btn-secondary btn-sm"
                      ?disabled=${offset <= 0}
                      @click=${() => {
                        this.resultsOffset.set(Math.max(0, offset - this.resultsLimit));
                        void this.loadResults();
                      }}
                    >
                      ${t('common.prev')}
                    </button>
                    <button
                      type="button"
                      class="btn btn-secondary btn-sm"
                      ?disabled=${offset + items.length >= total}
                      @click=${() => {
                        this.resultsOffset.set(offset + this.resultsLimit);
                        void this.loadResults();
                      }}
                    >
                      ${t('common.next')}
                    </button>
                  </div>
                </div>
              `}
      </div>

      <cms-dialog
        .open=${Boolean(detail)}
        heading=${detail ? `${detail.form_title || detail.form_id} — ${detail.reference_id}` : ''}
        size="md"
        @close-dialog=${() => this.inspectItem.set(null)}
      >
        ${detail
          ? html`
              <dl class="form-result-detail-dl">
                <div><dt>${t('forms.col_ref')}</dt><dd><code>${detail.reference_id}</code></dd></div>
                <div><dt>${t('forms.col_date')}</dt><dd>${detail.created_at}</dd></div>
                ${detail.source_page ? html`<div><dt>${t('forms.col_source_page')}</dt><dd>${detail.source_page}</dd></div>` : nothing}
                ${detail.lang ? html`<div><dt>${t('forms.col_lang')}</dt><dd>${detail.lang}</dd></div>` : nothing}
                ${Object.entries(detail.data || {}).map(
                  ([k, v]) => html`
                    <div>
                      <dt>${k}</dt>
                      <dd style="white-space:pre-wrap;">${Array.isArray(v) ? v.join(', ') : String(v ?? '')}</dd>
                    </div>
                  `,
                )}
              </dl>
            `
          : nothing}
      </cms-dialog>

      <cms-dialog
        .open=${Boolean(delTarget)}
        heading=${t('forms.confirm_delete_submission_title')}
        size="sm"
        @close-dialog=${() => this.deleteSubmissionTarget.set(null)}
      >
        <p>${t('forms.confirm_delete_submission_body', { ref: delTarget?.reference_id || '' })}</p>
        <div style="display:flex;gap:0.5rem;justify-content:flex-end;margin-top:1rem;">
          <button type="button" class="btn btn-secondary" @click=${() => this.deleteSubmissionTarget.set(null)}>
            ${t('common.cancel')}
          </button>
          <button type="button" class="btn btn-danger" @click=${() => void this.confirmDeleteSubmission()}>
            ${t('common.delete')}
          </button>
        </div>
      </cms-dialog>
    `;
  }

  render() {
    const tab = this.activeTab.get();
    return html`
      <div class="form-builder-tabs" role="tablist">
        <button
          type="button"
          role="tab"
          aria-selected=${tab === 'builder' ? 'true' : 'false'}
          class="btn ${tab === 'builder' ? 'btn-primary' : 'btn-secondary'}"
          @click=${() => this.switchTab('builder')}
        >
          ${t('forms.tab_builder')}
        </button>
        <button
          type="button"
          role="tab"
          aria-selected=${tab === 'results-live' ? 'true' : 'false'}
          class="btn ${tab === 'results-live' ? 'btn-primary' : 'btn-secondary'}"
          @click=${() => this.switchTab('results-live')}
        >
          ${t('forms.tab_results')}
        </button>
        <button
          type="button"
          role="tab"
          aria-selected=${tab === 'results-draft' ? 'true' : 'false'}
          class="btn ${tab === 'results-draft' ? 'btn-primary' : 'btn-secondary'}"
          @click=${() => this.switchTab('results-draft')}
        >
          ${t('forms.tab_results_draft')}
        </button>
      </div>
      ${tab === 'builder' ? this.renderBuilderTab() : this.renderResultsTab()}
    `;
  }
}
