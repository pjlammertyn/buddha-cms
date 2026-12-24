import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import 'altcha/external';
import 'altcha/altcha.css';
import ShaWorker from 'altcha/workers/sha?worker';

const altchaGlobal =
  typeof globalThis !== 'undefined'
    ? (globalThis as unknown as { $altcha?: { algorithms: Map<string, () => Worker> } }).$altcha
    : undefined;

if (altchaGlobal && !altchaGlobal.algorithms.has('SHA-256')) {
  altchaGlobal.algorithms.set('SHA-256', () => new ShaWorker());
  altchaGlobal.algorithms.set('SHA-384', () => new ShaWorker());
  altchaGlobal.algorithms.set('SHA-512', () => new ShaWorker());
}

export interface PublicFormOption {
  value: string;
  label: string;
}

export interface PublicFormField {
  name: string;
  label: string;
  type: 'text' | 'email' | 'tel' | 'number' | 'date' | 'textarea' | 'select' | 'radio' | 'checkbox' | string;
  required?: boolean;
  placeholder?: string;
  help_text?: string;
  max_length?: number;
  options?: PublicFormOption[];
}

export interface PublicFormDef {
  id: string;
  title: string;
  description?: string;
  submit_label?: string;
  success_message?: string;
  require_captcha?: boolean;
  fields: PublicFormField[];
}

type SupportedLang = 'nl' | 'fr' | 'en';

interface PublicFormLabels {
  loading: string;
  notFound: string;
  loadError: string;
  submit: string;
  sending: string;
  selectPlaceholder: string;
  captchaRequired: string;
  sent: string;
  error: string;
  networkError: string;
  invalidField: string;
  requiredChoice: string;
  previewSubmitNotice: string;
  dialogTitle: string;
  referenceLabel: string;
  close: string;
}

const FORM_LABELS: Record<SupportedLang, PublicFormLabels> = {
  nl: {
    loading: 'Formulier laden...',
    notFound: 'Dit formulier kon niet worden gevonden.',
    loadError: 'Kon het formulier niet laden.',
    submit: 'Verzenden',
    sending: 'Verzenden...',
    selectPlaceholder: '-- Maak een keuze --',
    captchaRequired: 'Voltooi eerst de captcha-verificatie.',
    sent: 'Bedankt! Uw formulier werd ontvangen.',
    error: 'Kon het formulier niet verzenden.',
    networkError: 'Netwerkfout bij het verzenden van het formulier.',
    invalidField: 'Controleer of dit veld geldig is ingevuld.',
    requiredChoice: 'Selecteer minstens één optie.',
    previewSubmitNotice: 'Voorbeeldmodus: op de publieke site wordt deze inzending opgeslagen in SQLite via /api/forms/.',
    dialogTitle: 'Bericht verzonden',
    referenceLabel: 'Referentie',
    close: 'Sluiten',
  },
  fr: {
    loading: 'Chargement du formulaire...',
    notFound: 'Ce formulaire est introuvable.',
    loadError: 'Impossible de charger le formulaire.',
    submit: 'Envoyer',
    sending: 'Envoi en cours...',
    selectPlaceholder: '-- Sélectionner --',
    captchaRequired: 'Veuillez compléter la vérification captcha.',
    sent: 'Merci ! Votre formulaire a bien été envoyé.',
    error: 'Impossible d’envoyer le formulaire.',
    networkError: 'Erreur réseau lors de l’envoi du formulaire.',
    invalidField: 'Veuillez vérifier ce champ.',
    requiredChoice: 'Veuillez sélectionner au moins une option.',
    previewSubmitNotice: 'Mode aperçu : sur le site public, cette soumission est enregistrée dans SQLite via /api/forms/.',
    dialogTitle: 'Message envoyé',
    referenceLabel: 'Référence',
    close: 'Fermer',
  },
  en: {
    loading: 'Loading form...',
    notFound: 'This form could not be found.',
    loadError: 'Unable to load form.',
    submit: 'Submit',
    sending: 'Sending...',
    selectPlaceholder: '-- Select --',
    captchaRequired: 'Please complete the captcha verification.',
    sent: 'Thank you! Your submission has been received.',
    error: 'Unable to submit form.',
    networkError: 'Network error while submitting form.',
    invalidField: 'Please check this field.',
    requiredChoice: 'Please select at least one option.',
    previewSubmitNotice: 'Preview mode: on the live site this submission is saved to SQLite via /api/forms/.',
    dialogTitle: 'Message sent',
    referenceLabel: 'Reference',
    close: 'Close',
  },
};

function resolveLang(el: HTMLElement): SupportedLang {
  const raw = (
    el.getAttribute('lang') ||
    (typeof document !== 'undefined' ? document.documentElement.lang : '') ||
    'nl'
  )
    .toLowerCase()
    .split('-')[0];
  if (raw === 'nl' || raw === 'fr' || raw === 'en') {
    return raw;
  }
  return 'en';
}

let nextPublicFormId = 0;

@customElement('cms-public-form')
export class CmsPublicForm extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private readonly uid = `pf-${++nextPublicFormId}`;

  @property({ type: String, attribute: 'form-id' })
  formId = '';

  @property({ type: String })
  heading = '';

  @property({ attribute: false })
  previewForm: PublicFormDef | null = null;

  private formDef = signal<PublicFormDef | null>(null);
  private loading = signal(false);
  private loadError = signal('');
  private values = signal<Record<string, unknown>>({});
  private fieldErrors = signal<Record<string, string>>({});
  private website = signal(''); // Honeypot
  private altchaPayload = signal('');
  private submitting = signal(false);
  private status = signal<{ ok: boolean; text: string; ref?: string } | null>(null);
  private successDialog = signal<{ text: string; ref?: string } | null>(null);
  private loadedFormId = '';
  private hydratedPrerendered = false;
  private boundDialogFallback = new WeakSet<HTMLDialogElement>();

  private get labels(): PublicFormLabels {
    return FORM_LABELS[resolveLang(this)];
  }

  private capturePrerenderedState(): {
    fields: Record<string, unknown>;
    website: string;
    focus?: { name: string; value: string; selectionStart: number | null; selectionEnd: number | null };
  } {
    const fields: Record<string, unknown> = {};
    let website = '';
    const active = typeof document !== 'undefined' ? document.activeElement : null;
    let focus:
      | { name: string; value: string; selectionStart: number | null; selectionEnd: number | null }
      | undefined;

    const controls = Array.from(this.querySelectorAll('input, select, textarea')) as Array<
      HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement
    >;
    for (const ctrl of controls) {
      const name = ctrl.getAttribute('name') || '';
      if (!name) continue;
      if (name === 'website') {
        website = ctrl.value || '';
        continue;
      }
      if (ctrl === active && !(ctrl instanceof HTMLInputElement && (ctrl.type === 'radio' || ctrl.type === 'checkbox'))) {
        focus = {
          name,
          value: ctrl.value || '',
          selectionStart: 'selectionStart' in ctrl ? ctrl.selectionStart : null,
          selectionEnd: 'selectionEnd' in ctrl ? ctrl.selectionEnd : null,
        };
      }
      if (ctrl instanceof HTMLInputElement && ctrl.type === 'radio') {
        if (ctrl.checked) {
          fields[name] = ctrl.value;
        }
        continue;
      }
      if (ctrl instanceof HTMLInputElement && ctrl.type === 'checkbox') {
        const hasMultipleWithSameName =
          this.querySelectorAll(`input[type="checkbox"][name="${CSS.escape(name)}"]`).length > 1;
        if (hasMultipleWithSameName) {
          const prev = Array.isArray(fields[name]) ? [...(fields[name] as string[])] : [];
          if (ctrl.checked && ctrl.value) {
            prev.push(ctrl.value);
          }
          fields[name] = prev;
        } else {
          fields[name] = Boolean(ctrl.checked);
        }
        continue;
      }
      fields[name] = ctrl.value ?? '';
    }
    return { fields, website, focus };
  }

  private readEmbeddedFormDef(): PublicFormDef | null {
    const raw = this.getAttribute('data-form');
    if (!raw) return null;
    try {
      const parsed = JSON.parse(raw) as PublicFormDef;
      if (parsed && typeof parsed.id === 'string' && parsed.id.trim() !== '' && Array.isArray(parsed.fields)) {
        return parsed;
      }
    } catch {
      // Ignore malformed data-form JSON
    }
    return null;
  }

  connectedCallback() {
    let preState:
      | {
          fields: Record<string, unknown>;
          website: string;
          focus?: { name: string; value: string; selectionStart: number | null; selectionEnd: number | null };
        }
      | undefined;
    if (!this.hydratedPrerendered && this.children.length > 0) {
      preState = this.capturePrerenderedState();
      this.replaceChildren();
      this.hydratedPrerendered = true;
    }
    super.connectedCallback();
    this.syncFormSource(preState);

    if (preState?.focus) {
      const focused = preState.focus;
      void this.updateComplete.then(() => {
        const target = this.querySelector(
          `[name="${CSS.escape(focused.name)}"]`
        ) as (HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement) | null;
        if (!target) return;
        target.focus();
        if (
          focused.selectionStart !== null &&
          focused.selectionEnd !== null &&
          'setSelectionRange' in target
        ) {
          try {
            target.setSelectionRange(focused.selectionStart, focused.selectionEnd);
          } catch {
            // Ignore selection errors on unsupported input types (e.g. email/number/date)
          }
        }
      });
    }
  }

  updated(changed: Map<string, unknown>) {
    if (changed.has('previewForm') || changed.has('formId')) {
      this.syncFormSource();
    }
  }

  private syncFormSource(preState?: { fields: Record<string, unknown>; website: string }) {
    if (this.previewForm) {
      this.formDef.set(this.previewForm);
      this.loading.set(false);
      this.loadError.set('');
      this.resetValuesForForm(this.previewForm);
      return;
    }
    const embedded = this.readEmbeddedFormDef();
    if (embedded) {
      this.loadedFormId = embedded.id;
      this.formDef.set(embedded);
      this.loading.set(false);
      this.loadError.set('');
      this.status.set(null);
      this.resetValuesForForm(embedded, preState);
      return;
    }
    const id = (this.formId || '').trim();
    if (!id || id === this.loadedFormId) return;
    this.loadedFormId = id;
    this.formDef.set(null);
    this.loading.set(false);
    this.loadError.set(this.labels.notFound);
  }

  private resetValuesForForm(
    def: PublicFormDef,
    preState?: { fields: Record<string, unknown>; website: string }
  ) {
    const initial: Record<string, unknown> = {};
    for (const fld of def.fields || []) {
      const hasPre = preState && Object.prototype.hasOwnProperty.call(preState.fields, fld.name);
      const preVal = hasPre ? preState!.fields[fld.name] : undefined;
      if (fld.type === 'checkbox') {
        if (fld.options && fld.options.length > 0) {
          initial[fld.name] = Array.isArray(preVal) ? preVal : [];
        } else {
          initial[fld.name] = hasPre ? Boolean(preVal) : false;
        }
      } else {
        initial[fld.name] = hasPre && preVal !== undefined && preVal !== null ? String(preVal) : '';
      }
    }
    this.values.set(initial);
    if (preState) {
      this.website.set(preState.website || '');
    }
    this.fieldErrors.set({});
  }

  private setFieldValue(name: string, val: unknown) {
    this.values.set({ ...this.values.get(), [name]: val });
  }

  private setFieldError(name: string, msg: string) {
    const cur = { ...this.fieldErrors.get() };
    if (msg) {
      cur[name] = msg;
    } else {
      delete cur[name];
    }
    this.fieldErrors.set(cur);
  }

  private syncControlValidity(el: HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement, fieldName: string, showError: boolean) {
    if (!el.validity) return;
    if (el.validity.valid) {
      el.classList.remove('user-invalid-fallback');
      el.setAttribute('aria-invalid', 'false');
      this.setFieldError(fieldName, '');
    } else if (showError) {
      el.classList.add('user-invalid-fallback');
      el.setAttribute('aria-invalid', 'true');
      this.setFieldError(fieldName, el.validationMessage || this.labels.invalidField);
    }
  }

  private onAltchaStateChange(e: CustomEvent<{ state?: string; payload?: string }>) {
    if (e.detail?.state === 'verified' && e.detail.payload) {
      this.altchaPayload.set(e.detail.payload);
    } else {
      this.altchaPayload.set('');
    }
  }

  private resetAltcha() {
    this.altchaPayload.set('');
    const widget = this.querySelector('altcha-widget') as (HTMLElement & { reset?: () => void }) | null;
    widget?.reset?.();
  }

  private async onSubmit(e: Event) {
    e.preventDefault();
    const def = this.formDef.get();
    if (!def) return;
    const formEl = e.currentTarget as HTMLFormElement;
    const l = this.labels;

    // Validate native constraints and move focus to first invalid field
    let firstInvalid: HTMLElement | null = null;
    const nextErrors: Record<string, string> = {};
    for (const fld of def.fields) {
      if (fld.type === 'checkbox' && fld.options && fld.options.length > 0 && fld.required) {
        const arr = (this.values.get()[fld.name] as string[]) || [];
        if (arr.length === 0) {
          nextErrors[fld.name] = l.requiredChoice;
          if (!firstInvalid) {
            firstInvalid = formEl.querySelector(`input[name="${CSS.escape(fld.name)}"]`);
          }
        }
      }
    }

    const controls = Array.from(formEl.querySelectorAll('input, select, textarea')) as Array<
      HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement
    >;
    for (const ctrl of controls) {
      if (ctrl.name === 'website' || !ctrl.name) continue;
      if (!ctrl.validity.valid) {
        ctrl.classList.add('user-invalid-fallback');
        ctrl.setAttribute('aria-invalid', 'true');
        if (!nextErrors[ctrl.name]) {
          nextErrors[ctrl.name] = ctrl.validationMessage || l.invalidField;
        }
        if (!firstInvalid) {
          firstInvalid = ctrl;
        }
      } else {
        ctrl.classList.remove('user-invalid-fallback');
        ctrl.setAttribute('aria-invalid', 'false');
      }
    }

    if (Object.keys(nextErrors).length > 0) {
      this.fieldErrors.set(nextErrors);
      firstInvalid?.focus();
      return;
    }

    if (this.previewForm) {
      await this.openSuccessDialog(l.previewSubmitNotice, 'PREVIEW');
      return;
    }

    const requiresCaptcha = def.require_captcha !== false;
    if (requiresCaptcha && !this.altchaPayload.get()) {
      this.status.set({ ok: false, text: l.captchaRequired });
      return;
    }

    this.submitting.set(true);
    this.status.set(null);

    try {
      const res = await fetch(`/api/forms/${encodeURIComponent(def.id)}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          fields: this.values.get(),
          website: this.website.get(),
          altcha: this.altchaPayload.get(),
          source_page: typeof window !== 'undefined' ? window.location.pathname : '',
          lang: resolveLang(this),
        }),
      });
      const data = await res.json();
      if (res.ok && data.ok) {
        formEl.reset();
        for (const ctrl of controls) {
          ctrl.classList.remove('user-invalid-fallback');
          ctrl.setAttribute('aria-invalid', 'false');
        }
        this.resetValuesForForm(def);
        this.website.set('');
        await this.openSuccessDialog(data.message || def.success_message || l.sent, data.reference_id);
      } else {
        this.status.set({ ok: false, text: data.error || l.error });
      }
    } catch {
      this.status.set({ ok: false, text: l.networkError });
    } finally {
      this.submitting.set(false);
      if (requiresCaptcha) {
        this.resetAltcha();
      }
    }
  }

  private async openSuccessDialog(text: string, ref?: string) {
    this.status.set(null);
    this.successDialog.set({ text, ref });
    await this.updateComplete;
    const dialog = this.querySelector('dialog.cms-form-dialog') as HTMLDialogElement | null;
    if (!dialog) return;
    if (typeof window !== 'undefined' && !('closedBy' in HTMLDialogElement.prototype) && !this.boundDialogFallback.has(dialog)) {
      this.boundDialogFallback.add(dialog);
      let pressedOutside = false;
      const outside = (ev: PointerEvent) => {
        const r = dialog.getBoundingClientRect();
        return ev.clientX < r.left || ev.clientX > r.right || ev.clientY < r.top || ev.clientY > r.bottom;
      };
      dialog.addEventListener('pointerdown', (ev) => {
        pressedOutside = outside(ev);
      });
      dialog.addEventListener('pointerup', (ev) => {
        if (pressedOutside && outside(ev)) {
          dialog.close();
        }
        pressedOutside = false;
      });
    }
    if (!dialog.open && typeof dialog.showModal === 'function') {
      dialog.showModal();
    }
  }

  private onDialogClose(e: Event) {
    const dialog = e.currentTarget as HTMLDialogElement | null;
    if (dialog) {
      dialog.returnValue = '';
    }
    this.successDialog.set(null);
  }

  private renderField(fld: PublicFormField) {
    const fid = `${this.uid}-${fld.name}`;
    const hintId = fld.help_text ? `${fid}-hint` : '';
    const errId = `${fid}-err`;
    const errMsg = this.fieldErrors.get()[fld.name] || '';
    const describedBy = [hintId, errMsg ? errId : ''].filter(Boolean).join(' ') || undefined;
    const val = this.values.get()[fld.name];
    const reqMark = fld.required ? html`<span class="cms-form-req" aria-hidden="true">*</span>` : nothing;

    if (fld.type === 'radio') {
      const opts = fld.options || [];
      return html`
        <div class="field-group">
          <fieldset class="cms-form-fieldset" aria-describedby=${describedBy || nothing}>
            <legend>${fld.label}${reqMark}</legend>
            ${fld.help_text ? html`<span id=${hintId} class="cms-form-hint">${fld.help_text}</span>` : nothing}
            ${opts.map((opt, idx) => {
              const oid = `${fid}-${idx}`;
              return html`
                <div class="cms-form-choice">
                  <input
                    id=${oid}
                    type="radio"
                    name=${fld.name}
                    value=${opt.value}
                    .checked=${val === opt.value}
                    ?required=${Boolean(fld.required)}
                    aria-invalid=${errMsg ? 'true' : 'false'}
                    @change=${(e: Event) => {
                      const target = e.target as HTMLInputElement;
                      this.setFieldValue(fld.name, target.value);
                      this.syncControlValidity(target, fld.name, true);
                    }}
                  />
                  <label for=${oid}>${opt.label}</label>
                </div>
              `;
            })}
          </fieldset>
          <div id=${errId} class="cms-form-error ${errMsg ? 'is-visible' : ''}">${errMsg}</div>
        </div>
      `;
    }

    if (fld.type === 'checkbox') {
      const opts = fld.options || [];
      if (opts.length > 0) {
        const selected = Array.isArray(val) ? (val as string[]) : [];
        return html`
          <div class="field-group">
            <fieldset class="cms-form-fieldset" aria-describedby=${describedBy || nothing}>
              <legend>${fld.label}${reqMark}</legend>
              ${fld.help_text ? html`<span id=${hintId} class="cms-form-hint">${fld.help_text}</span>` : nothing}
              ${opts.map((opt, idx) => {
                const oid = `${fid}-${idx}`;
                const checked = selected.includes(opt.value);
                return html`
                  <div class="cms-form-choice">
                    <input
                      id=${oid}
                      type="checkbox"
                      name=${fld.name}
                      value=${opt.value}
                      .checked=${checked}
                      @change=${(e: Event) => {
                        const target = e.target as HTMLInputElement;
                        const cur = Array.isArray(this.values.get()[fld.name])
                          ? [...(this.values.get()[fld.name] as string[])]
                          : [];
                        const next = target.checked
                          ? Array.from(new Set([...cur, opt.value]))
                          : cur.filter((item) => item !== opt.value);
                        this.setFieldValue(fld.name, next);
                        if (next.length > 0 || !fld.required) {
                          this.setFieldError(fld.name, '');
                        }
                      }}
                    />
                    <label for=${oid}>${opt.label}</label>
                  </div>
                `;
              })}
            </fieldset>
            <div id=${errId} class="cms-form-error ${errMsg ? 'is-visible' : ''}">${errMsg}</div>
          </div>
        `;
      }

      return html`
        <div class="field-group">
          ${fld.help_text ? html`<span id=${hintId} class="cms-form-hint">${fld.help_text}</span>` : nothing}
          <div class="cms-form-choice">
            <input
              id=${fid}
              type="checkbox"
              name=${fld.name}
              .checked=${Boolean(val)}
              ?required=${Boolean(fld.required)}
              aria-invalid=${errMsg ? 'true' : 'false'}
              aria-describedby=${describedBy || nothing}
              @change=${(e: Event) => {
                const target = e.target as HTMLInputElement;
                this.setFieldValue(fld.name, target.checked);
                this.syncControlValidity(target, fld.name, true);
              }}
            />
            <label for=${fid}>${fld.label}${reqMark}</label>
          </div>
          <div id=${errId} class="cms-form-error ${errMsg ? 'is-visible' : ''}">${errMsg}</div>
        </div>
      `;
    }

    if (fld.type === 'select') {
      const opts = fld.options || [];
      return html`
        <div class="field-group">
          <label for=${fid}>${fld.label}${reqMark}</label>
          ${fld.help_text ? html`<span id=${hintId} class="cms-form-hint">${fld.help_text}</span>` : nothing}
          <select
            id=${fid}
            name=${fld.name}
            ?required=${Boolean(fld.required)}
            aria-invalid=${errMsg ? 'true' : 'false'}
            aria-describedby=${describedBy || nothing}
            .value=${typeof val === 'string' ? val : ''}
            @change=${(e: Event) => {
              const target = e.target as HTMLSelectElement;
              this.setFieldValue(fld.name, target.value);
              this.syncControlValidity(target, fld.name, true);
            }}
            @blur=${(e: Event) => this.syncControlValidity(e.target as HTMLSelectElement, fld.name, true)}
          >
            <option value="">${this.labels.selectPlaceholder}</option>
            ${opts.map((opt) => html`<option value=${opt.value}>${opt.label}</option>`)}
          </select>
          <div id=${errId} class="cms-form-error ${errMsg ? 'is-visible' : ''}">${errMsg}</div>
        </div>
      `;
    }

    if (fld.type === 'textarea') {
      return html`
        <div class="field-group">
          <label for=${fid}>${fld.label}${reqMark}</label>
          ${fld.help_text ? html`<span id=${hintId} class="cms-form-hint">${fld.help_text}</span>` : nothing}
          <textarea
            id=${fid}
            name=${fld.name}
            rows="4"
            placeholder=${fld.placeholder || nothing}
            maxlength=${fld.max_length && fld.max_length > 0 ? fld.max_length : nothing}
            ?required=${Boolean(fld.required)}
            aria-invalid=${errMsg ? 'true' : 'false'}
            aria-describedby=${describedBy || nothing}
            .value=${typeof val === 'string' ? val : ''}
            @input=${(e: Event) => {
              const target = e.target as HTMLTextAreaElement;
              this.setFieldValue(fld.name, target.value);
              if (this.fieldErrors.get()[fld.name]) {
                this.syncControlValidity(target, fld.name, false);
              }
            }}
            @blur=${(e: Event) => this.syncControlValidity(e.target as HTMLTextAreaElement, fld.name, true)}
          ></textarea>
          <div id=${errId} class="cms-form-error ${errMsg ? 'is-visible' : ''}">${errMsg}</div>
        </div>
      `;
    }

    const inputType = ['text', 'email', 'tel', 'number', 'date'].includes(fld.type) ? fld.type : 'text';
    const isIdentifier = inputType === 'email' || inputType === 'tel';
    const autoComplete =
      inputType === 'email'
        ? 'email'
        : inputType === 'tel'
          ? 'tel'
          : fld.name.toLowerCase().includes('name')
            ? 'name'
            : undefined;
    const inputMode = inputType === 'email' ? 'email' : inputType === 'tel' ? 'tel' : inputType === 'number' ? 'decimal' : undefined;

    return html`
      <div class="field-group">
        <label for=${fid}>${fld.label}${reqMark}</label>
        ${fld.help_text ? html`<span id=${hintId} class="cms-form-hint">${fld.help_text}</span>` : nothing}
        <input
          id=${fid}
          name=${fld.name}
          type=${inputType}
          inputmode=${inputMode || nothing}
          autocomplete=${autoComplete || nothing}
          autocorrect=${isIdentifier ? 'off' : nothing}
          autocapitalize=${isIdentifier ? 'none' : nothing}
          spellcheck=${isIdentifier ? 'false' : nothing}
          placeholder=${fld.placeholder || nothing}
          maxlength=${fld.max_length && fld.max_length > 0 ? fld.max_length : nothing}
          ?required=${Boolean(fld.required)}
          aria-invalid=${errMsg ? 'true' : 'false'}
          aria-describedby=${describedBy || nothing}
          .value=${typeof val === 'string' ? val : ''}
          @input=${(e: Event) => {
            const target = e.target as HTMLInputElement;
            this.setFieldValue(fld.name, target.value);
            if (this.fieldErrors.get()[fld.name]) {
              this.syncControlValidity(target, fld.name, false);
            }
          }}
          @blur=${(e: Event) => this.syncControlValidity(e.target as HTMLInputElement, fld.name, true)}
        />
        <div id=${errId} class="cms-form-error ${errMsg ? 'is-visible' : ''}">${errMsg}</div>
      </div>
    `;
  }

  render() {
    const l = this.labels;
    if (this.loading.get()) {
      return html`<p class="muted" role="status">${l.loading}</p>`;
    }
    if (this.loadError.get()) {
      return html`<div class="alert alert-error" role="alert">${this.loadError.get()}</div>`;
    }
    const def = this.formDef.get();
    if (!def) return nothing;

    const titleText = (this.heading || def.title || '').trim();
    const titleId = `${this.uid}-heading`;
    const dialogTitleId = `${this.uid}-success-title`;
    const requiresCaptcha = def.require_captcha !== false && !this.previewForm;
    const st = this.status.get();
    const dlg = this.successDialog.get();

    return html`
      <div class="cms-public-form cms-public-form-card">
        ${titleText ? html`<h2 id=${titleId}>${titleText}</h2>` : nothing}
        ${def.description ? html`<p class="cms-public-form-desc">${def.description}</p>` : nothing}
        <form
          class="form-stack"
          method="post"
          action="/api/forms/${encodeURIComponent(def.id)}"
          novalidate
          aria-labelledby=${titleText ? titleId : nothing}
          @submit=${(e: Event) => this.onSubmit(e)}
        >
          ${(def.fields || []).map((fld) => this.renderField(fld))}
          <div class="field-group honeypot" aria-hidden="true">
            <label for="${this.uid}-website">Website</label>
            <input
              id="${this.uid}-website"
              name="website"
              type="text"
              tabindex="-1"
              autocomplete="off"
              .value=${this.website.get()}
              @input=${(e: Event) => this.website.set((e.target as HTMLInputElement).value)}
            />
          </div>
          ${requiresCaptcha
            ? html`
                <div class="field-group">
                  <altcha-widget
                    challenge="/api/challenge"
                    @statechange=${(e: CustomEvent<{ state?: string; payload?: string }>) => this.onAltchaStateChange(e)}
                  ></altcha-widget>
                </div>
              `
            : nothing}
          <div>
            <button
              class="btn btn-primary"
              type="submit"
              ?disabled=${this.submitting.get()}
            >
              ${this.submitting.get() ? l.sending : (def.submit_label || l.submit)}
            </button>
          </div>
          ${st && !st.ok
            ? html`
                <div class="alert alert-error" role="alert" aria-live="assertive">
                  ${st.text}
                </div>
              `
            : nothing}
        </form>
        <dialog
          class="cms-form-dialog"
          closedby="any"
          aria-labelledby=${dialogTitleId}
          @close=${(e: Event) => this.onDialogClose(e)}
        >
          <div class="cms-form-dialog-body">
            <div class="cms-form-dialog-icon" aria-hidden="true">&#10003;</div>
            <h1 id=${dialogTitleId} class="cms-form-dialog-title">${l.dialogTitle}</h1>
            <p class="cms-form-dialog-text">${dlg?.text || ''}</p>
            ${dlg?.ref
              ? html`
                  <p class="cms-form-dialog-ref">
                    ${l.referenceLabel}: <span class="cms-form-ref">${dlg.ref}</span>
                  </p>
                `
              : nothing}
            <form method="dialog" class="cms-form-dialog-actions">
              <button type="submit" class="btn btn-primary" autofocus>${l.close}</button>
            </form>
          </div>
        </dialog>
      </div>
    `;
  }
}
