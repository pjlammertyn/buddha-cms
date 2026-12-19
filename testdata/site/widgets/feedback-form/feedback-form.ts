import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';

type SupportedLang = 'en' | 'nl';

interface FeedbackFormLabels {
  sectionAriaDefault: string;
  anonymousLabel: string;
  firstNameLabel: string;
  lastNameLabel: string;
  phoneLabel: string;
  emailLabel: string;
  emailOptionalLabel: string;
  incidentDeptLabel: string;
  incidentDeptPlaceholder: string;
  incidentDateLabel: string;
  incidentDescLabel: string;
  incidentDescPlaceholder: string;
  complimentNameLabel: string;
  complimentDeptLabel: string;
  complimentDeptPlaceholder: string;
  complimentStaffLabel: string;
  complimentDescLabel: string;
  complimentDescPlaceholder: string;
  surveyRatingLegend: string;
  surveyRatingAria: string;
  surveyDeptLabel: string;
  surveyRecommendLabel: string;
  surveyCommentsLabel: string;
  sending: string;
  submit: string;
  successFallback: string;
  errorFallback: string;
  networkError: string;
}

const LABELS: Record<SupportedLang, FeedbackFormLabels> = {
  en: {
    sectionAriaDefault: 'Feedback form',
    anonymousLabel: 'I wish to report anonymously',
    firstNameLabel: 'First name',
    lastNameLabel: 'Last name',
    phoneLabel: 'Phone',
    emailLabel: 'Email',
    emailOptionalLabel: 'Email (optional)',
    incidentDeptLabel: 'Department or outpatient clinic',
    incidentDeptPlaceholder: 'e.g. Emergency, Cardiology...',
    incidentDateLabel: 'Date of incident',
    incidentDescLabel: 'Description of the incident (required)',
    incidentDescPlaceholder: 'Describe the event, location, and situation...',
    complimentNameLabel: 'Your name (optional)',
    complimentDeptLabel: 'Department / unit',
    complimentDeptPlaceholder: 'e.g. Maternity, Pediatrics...',
    complimentStaffLabel: 'Staff member or doctor (optional)',
    complimentDescLabel: 'Your compliment (required)',
    complimentDescPlaceholder: 'Share your positive experience...',
    surveyRatingLegend: 'Overall rating (1 = very dissatisfied, 5 = very satisfied)',
    surveyRatingAria: 'Score from 1 to 5',
    surveyDeptLabel: 'Department or unit',
    surveyRecommendLabel: 'I would recommend Zenith Medical Center to others',
    surveyCommentsLabel: 'Comments or suggestions',
    sending: 'Sending...',
    submit: 'Submit',
    successFallback: 'Thank you for your submission.',
    errorFallback: 'Submission failed.',
    networkError: 'Network error while submitting.',
  },
  nl: {
    sectionAriaDefault: 'Feedbackformulier',
    anonymousLabel: 'Ik wens anoniem te melden',
    firstNameLabel: 'Voornaam',
    lastNameLabel: 'Naam',
    phoneLabel: 'Telefoon',
    emailLabel: 'E-mail',
    emailOptionalLabel: 'E-mail (optioneel)',
    incidentDeptLabel: 'Afdeling of polikliniek',
    incidentDeptPlaceholder: 'bv. Spoedgevallen, Cardiologie...',
    incidentDateLabel: 'Datum van de feiten',
    incidentDescLabel: 'Omschrijving van het incident (verplicht)',
    incidentDescPlaceholder: 'Beschrijf de feiten, locatie en betrokken situatie...',
    complimentNameLabel: 'Uw naam (optioneel)',
    complimentDeptLabel: 'Afdeling / dienst',
    complimentDeptPlaceholder: 'bv. Materniteit, Pediatrie...',
    complimentStaffLabel: 'Medewerker of arts (optioneel)',
    complimentDescLabel: 'Uw compliment (verplicht)',
    complimentDescPlaceholder: 'Deel uw positieve ervaring...',
    surveyRatingLegend: 'Algemene beoordeling (1 = zeer ontevreden, 5 = zeer tevreden)',
    surveyRatingAria: 'Score van 1 tot 5',
    surveyDeptLabel: 'Afdeling of dienst',
    surveyRecommendLabel: 'Ik zou Zenith Medisch Centrum aanbevelen aan anderen',
    surveyCommentsLabel: 'Opmerkingen of suggesties',
    sending: 'Verzenden...',
    submit: 'Versturen',
    successFallback: 'Bedankt voor uw inzending.',
    errorFallback: 'Verzenden mislukt.',
    networkError: 'Netwerkfout tijdens het verzenden.',
  },
};

function resolveLang(el: HTMLElement): SupportedLang {
  const raw = (
    el.getAttribute('lang') ||
    (typeof document !== 'undefined' ? document.documentElement.lang : '') ||
    'en'
  )
    .toLowerCase()
    .split('-')[0];
  return raw === 'nl' ? 'nl' : 'en';
}

let nextFeedbackFormId = 0;

@customElement('feedback-form')
export class FeedbackForm extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private readonly uid = `fb-${++nextFeedbackFormId}`;

  @property({ type: String })
  mode: 'incident' | 'compliment' | 'survey' = 'incident';

  @property({ type: String, attribute: 'survey-id' })
  surveyId = 'tevredenheid';

  @property({ type: String })
  heading = '';

  // Shared fields
  private firstName = signal('');
  private lastName = signal('');
  private phone = signal('');
  private email = signal('');
  private department = signal('');
  private staffMember = signal('');
  private incidentDate = signal('');
  private description = signal('');
  private anonymous = signal(false);
  private rating = signal(5);
  private recommend = signal(true);
  private website = signal(''); // Honeypot

  private submitting = signal(false);
  private status = signal<{ ok: boolean; text: string } | null>(null);

  private get activeLang(): SupportedLang {
    return resolveLang(this);
  }

  private async onSubmit(e: Event) {
    e.preventDefault();
    const lang = this.activeLang;
    const l = LABELS[lang];
    this.submitting.set(true);
    this.status.set(null);

    let endpoint = '/api/feedback/incident';
    let payload: Record<string, unknown> = {};

    if (this.mode === 'incident') {
      endpoint = `/api/feedback/incident?lang=${lang}`;
      payload = {
        anonymous: this.anonymous.get(),
        first_name: this.anonymous.get() ? '' : this.firstName.get(),
        last_name: this.anonymous.get() ? '' : this.lastName.get(),
        phone: this.anonymous.get() ? '' : this.phone.get(),
        email: this.anonymous.get() ? '' : this.email.get(),
        department: this.department.get(),
        incident_date: this.incidentDate.get(),
        description: this.description.get(),
        website: this.website.get(),
      };
    } else if (this.mode === 'compliment') {
      endpoint = `/api/feedback/compliment?lang=${lang}`;
      payload = {
        name: this.firstName.get(),
        email: this.email.get(),
        department: this.department.get(),
        staff_member: this.staffMember.get(),
        message: this.description.get(),
        website: this.website.get(),
      };
    } else {
      const id = (this.surveyId || 'tevredenheid').trim();
      endpoint = `/api/surveys/${encodeURIComponent(id)}?lang=${lang}`;
      payload = {
        rating: this.rating.get(),
        department: this.department.get(),
        recommend: this.recommend.get(),
        comments: this.description.get(),
        email: this.email.get(),
        website: this.website.get(),
      };
    }

    try {
      const res = await fetch(endpoint, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Accept-Language': lang,
        },
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (res.ok && data.ok) {
        this.status.set({ ok: true, text: data.message || l.successFallback });
        this.description.set('');
        this.staffMember.set('');
        this.incidentDate.set('');
      } else {
        this.status.set({ ok: false, text: data.error || l.errorFallback });
      }
    } catch {
      this.status.set({ ok: false, text: l.networkError });
    } finally {
      this.submitting.set(false);
    }
  }

  render() {
    const l = LABELS[this.activeLang];
    const st = this.status.get();
    const isAnon = this.anonymous.get();

    return html`
      <section class="cms-feedback-form" aria-label=${this.heading || l.sectionAriaDefault}>
        ${this.heading ? html`<h2>${this.heading}</h2>` : ''}
        <form class="form-stack" @submit=${(e: Event) => this.onSubmit(e)}>
          ${this.mode === 'incident'
            ? html`
                <label class="cs-radio">
                  <input
                    type="checkbox"
                    .checked=${isAnon}
                    @change=${(e: Event) => this.anonymous.set((e.target as HTMLInputElement).checked)}
                  />
                  <span>${l.anonymousLabel}</span>
                </label>
                ${!isAnon
                  ? html`
                      <div class="fb-row">
                        <div class="field-group">
                          <label for="${this.uid}-fname">${l.firstNameLabel}</label>
                          <input id="${this.uid}-fname" name="first_name" type="text" autocomplete="given-name" .value=${this.firstName.get()} @input=${(e: Event) => this.firstName.set((e.target as HTMLInputElement).value)} />
                        </div>
                        <div class="field-group">
                          <label for="${this.uid}-lname">${l.lastNameLabel}</label>
                          <input id="${this.uid}-lname" name="last_name" type="text" autocomplete="family-name" .value=${this.lastName.get()} @input=${(e: Event) => this.lastName.set((e.target as HTMLInputElement).value)} />
                        </div>
                      </div>
                      <div class="fb-row">
                        <div class="field-group">
                          <label for="${this.uid}-phone">${l.phoneLabel}</label>
                          <input id="${this.uid}-phone" name="phone" type="tel" inputmode="tel" autocomplete="tel" .value=${this.phone.get()} @input=${(e: Event) => this.phone.set((e.target as HTMLInputElement).value)} />
                        </div>
                        <div class="field-group">
                          <label for="${this.uid}-email">${l.emailLabel}</label>
                          <input id="${this.uid}-email" name="email" type="email" inputmode="email" autocomplete="email" .value=${this.email.get()} @input=${(e: Event) => this.email.set((e.target as HTMLInputElement).value)} />
                        </div>
                      </div>
                    `
                  : ''}
                <div class="fb-row">
                  <div class="field-group">
                    <label for="${this.uid}-dept">${l.incidentDeptLabel}</label>
                    <input id="${this.uid}-dept" name="department" type="text" placeholder=${l.incidentDeptPlaceholder} .value=${this.department.get()} @input=${(e: Event) => this.department.set((e.target as HTMLInputElement).value)} />
                  </div>
                  <div class="field-group">
                    <label for="${this.uid}-date">${l.incidentDateLabel}</label>
                    <input id="${this.uid}-date" name="incident_date" type="date" .value=${this.incidentDate.get()} @input=${(e: Event) => this.incidentDate.set((e.target as HTMLInputElement).value)} />
                  </div>
                </div>
                <div class="field-group">
                  <label for="${this.uid}-desc">${l.incidentDescLabel}</label>
                  <textarea id="${this.uid}-desc" name="description" rows="5" required placeholder=${l.incidentDescPlaceholder} .value=${this.description.get()} @input=${(e: Event) => this.description.set((e.target as HTMLTextAreaElement).value)}></textarea>
                </div>
              `
            : this.mode === 'compliment'
            ? html`
                <div class="fb-row">
                  <div class="field-group">
                    <label for="${this.uid}-name">${l.complimentNameLabel}</label>
                    <input id="${this.uid}-name" name="name" type="text" autocomplete="name" .value=${this.firstName.get()} @input=${(e: Event) => this.firstName.set((e.target as HTMLInputElement).value)} />
                  </div>
                  <div class="field-group">
                    <label for="${this.uid}-email">${l.emailOptionalLabel}</label>
                    <input id="${this.uid}-email" name="email" type="email" inputmode="email" autocomplete="email" .value=${this.email.get()} @input=${(e: Event) => this.email.set((e.target as HTMLInputElement).value)} />
                  </div>
                </div>
                <div class="fb-row">
                  <div class="field-group">
                    <label for="${this.uid}-dept">${l.complimentDeptLabel}</label>
                    <input id="${this.uid}-dept" name="department" type="text" placeholder=${l.complimentDeptPlaceholder} .value=${this.department.get()} @input=${(e: Event) => this.department.set((e.target as HTMLInputElement).value)} />
                  </div>
                  <div class="field-group">
                    <label for="${this.uid}-staff">${l.complimentStaffLabel}</label>
                    <input id="${this.uid}-staff" name="staff_member" type="text" .value=${this.staffMember.get()} @input=${(e: Event) => this.staffMember.set((e.target as HTMLInputElement).value)} />
                  </div>
                </div>
                <div class="field-group">
                  <label for="${this.uid}-desc">${l.complimentDescLabel}</label>
                  <textarea id="${this.uid}-desc" name="description" rows="4" required placeholder=${l.complimentDescPlaceholder} .value=${this.description.get()} @input=${(e: Event) => this.description.set((e.target as HTMLTextAreaElement).value)}></textarea>
                </div>
              `
            : html`
                <fieldset class="cs-fieldset">
                  <legend>${l.surveyRatingLegend}</legend>
                  <div
                    class="fb-rating-group"
                    role="radiogroup"
                    aria-label=${l.surveyRatingAria}
                    @keydown=${(e: KeyboardEvent) => {
                      const cur = this.rating.get();
                      let next = cur;
                      if (e.key === 'ArrowRight' || e.key === 'ArrowDown') {
                        next = cur >= 5 ? 1 : cur + 1;
                      } else if (e.key === 'ArrowLeft' || e.key === 'ArrowUp') {
                        next = cur <= 1 ? 5 : cur - 1;
                      } else {
                        return;
                      }
                      e.preventDefault();
                      this.rating.set(next);
                      const group = e.currentTarget as HTMLElement;
                      requestAnimationFrame(() => {
                        group.querySelector<HTMLButtonElement>(`[data-rating="${next}"]`)?.focus();
                      });
                    }}
                  >
                    ${[1, 2, 3, 4, 5].map(
                      (n) => html`
                        <button
                          type="button"
                          role="radio"
                          data-rating=${n}
                          class="fb-rating-btn ${this.rating.get() === n ? 'active' : ''}"
                          aria-checked=${this.rating.get() === n ? 'true' : 'false'}
                          tabindex=${this.rating.get() === n ? '0' : '-1'}
                          @click=${() => this.rating.set(n)}
                        >
                          ${n}
                        </button>
                      `
                    )}
                  </div>
                </fieldset>
                <div class="field-group">
                  <label for="${this.uid}-dept">${l.surveyDeptLabel}</label>
                  <input id="${this.uid}-dept" name="department" type="text" .value=${this.department.get()} @input=${(e: Event) => this.department.set((e.target as HTMLInputElement).value)} />
                </div>
                <label class="cs-radio">
                  <input
                    type="checkbox"
                    name="recommend"
                    .checked=${this.recommend.get()}
                    @change=${(e: Event) => this.recommend.set((e.target as HTMLInputElement).checked)}
                  />
                  <span>${l.surveyRecommendLabel}</span>
                </label>
                <div class="field-group">
                  <label for="${this.uid}-desc">${l.surveyCommentsLabel}</label>
                  <textarea id="${this.uid}-desc" name="description" rows="4" .value=${this.description.get()} @input=${(e: Event) => this.description.set((e.target as HTMLTextAreaElement).value)}></textarea>
                </div>
                <div class="field-group">
                  <label for="${this.uid}-email">${l.emailOptionalLabel}</label>
                  <input id="${this.uid}-email" name="email" type="email" inputmode="email" autocomplete="email" .value=${this.email.get()} @input=${(e: Event) => this.email.set((e.target as HTMLInputElement).value)} />
                </div>
              `}

          <div class="field-group honeypot" aria-hidden="true">
            <label for="${this.uid}-website">Website</label>
            <input id="${this.uid}-website" name="website" type="text" tabindex="-1" autocomplete="off" .value=${this.website.get()} @input=${(e: Event) => this.website.set((e.target as HTMLInputElement).value)} />
          </div>

          <div>
            <button class="btn btn-primary" type="submit" ?disabled=${this.submitting.get()}>
              ${this.submitting.get() ? l.sending : l.submit}
            </button>
          </div>
          ${st
            ? html`<div class="alert ${st.ok ? 'alert-success' : 'alert-error'}" role=${st.ok ? 'status' : 'alert'} aria-live=${st.ok ? 'polite' : 'assertive'}>${st.text}</div>`
            : ''}
        </form>
      </section>
    `;
  }
}
