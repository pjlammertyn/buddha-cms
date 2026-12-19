import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';

interface CostProcedure {
  id: string;
  specialism: string;
  name: string;
  avg_stay_days: number;
}

interface CostEstimate {
  procedure: string;
  specialism: string;
  avg_stay_days: number;
  room_type: string;
  insurance: string;
  personal_share_eur: number;
  room_supplement_eur: number;
  honorarium_supplement_eur: number;
  total_estimate_eur: number;
  disclaimer: string;
}

type SupportedLang = 'en' | 'nl';

interface CostSimulatorLabels {
  sectionAria: string;
  procedureLabel: string;
  loadingProcedures: string;
  selectProcedurePlaceholder: string;
  insuranceLegend: string;
  insuranceStandard: string;
  insurancePreferential: string;
  insuranceUninsured: string;
  roomLegend: string;
  roomShared: string;
  roomSingle: string;
  calculating: string;
  calculate: string;
  reset: string;
  loadError: string;
  apiUnavailable: string;
  selectProcedureError: string;
  calcFailed: string;
  networkError: string;
  estimateHeadingPrefix: string;
  specialismLabel: string;
  avgStayLabel: string;
  outpatient: string;
  dayClinic: string;
  daySingular: string;
  daysPlural: string;
  personalShareLabel: string;
  roomSupplementLabel: string;
  honorariumSupplementLabel: string;
  totalLabel: string;
}

const LABELS: Record<SupportedLang, CostSimulatorLabels> = {
  en: {
    sectionAria: 'Cost estimator',
    procedureLabel: 'Choose your procedure or examination',
    loadingProcedures: 'Loading procedures...',
    selectProcedurePlaceholder: '— Select a procedure —',
    insuranceLegend: 'Insurance coverage',
    insuranceStandard: 'Standard coverage',
    insurancePreferential: 'Preferential reimbursement',
    insuranceUninsured: 'Uninsured / self-pay',
    roomLegend: 'Room choice',
    roomShared: 'Shared room (no room supplement)',
    roomSingle: 'Private room (with room & physician fee supplements)',
    calculating: 'Calculating...',
    calculate: 'Calculate estimate',
    reset: 'Reset',
    loadError: 'Unable to load the list of procedures.',
    apiUnavailable: 'The cost estimator API is currently unavailable.',
    selectProcedureError: 'Please select a procedure first.',
    calcFailed: 'Calculation failed.',
    networkError: 'Network error while calculating the cost estimate.',
    estimateHeadingPrefix: 'Estimate for',
    specialismLabel: 'Specialism',
    avgStayLabel: 'Average stay',
    outpatient: 'Outpatient',
    dayClinic: 'Day clinic',
    daySingular: 'day',
    daysPlural: 'days',
    personalShareLabel: 'Personal share (co-pay)',
    roomSupplementLabel: 'Room supplement',
    honorariumSupplementLabel: 'Physician fee supplement',
    totalLabel: 'Estimated patient out-of-pocket total',
  },
  nl: {
    sectionAria: 'Kostprijssimulator',
    procedureLabel: 'Kies uw ingreep of onderzoek',
    loadingProcedures: 'Ingrepen laden...',
    selectProcedurePlaceholder: '— Selecteer een ingreep —',
    insuranceLegend: 'Verzekerbaarheid (ziekenfonds)',
    insuranceStandard: 'Gewoon verzekerd',
    insurancePreferential: 'Verhoogde tegemoetkoming',
    insuranceUninsured: 'Niet verzekerd',
    roomLegend: 'Kamerkeuze',
    roomShared: 'Tweepersoonskamer (geen kamersupplement)',
    roomSingle: 'Eenpersoonskamer (met kamer- en ereloonsupplement)',
    calculating: 'Berekenen...',
    calculate: 'Bereken kostprijs',
    reset: 'Opnieuw instellen',
    loadError: 'Kon de lijst met ingrepen niet laden.',
    apiUnavailable: 'De kostprijssimulator API is momenteel niet bereikbaar.',
    selectProcedureError: 'Selecteer eerst een ingreep.',
    calcFailed: 'Berekening mislukt.',
    networkError: 'Netwerkfout tijdens het berekenen van de kostprijs.',
    estimateHeadingPrefix: 'Raming voor',
    specialismLabel: 'Specialisme',
    avgStayLabel: 'Gemiddeld verblijf',
    outpatient: 'Ambulant',
    dayClinic: 'Dagziekenhuis',
    daySingular: 'dag',
    daysPlural: 'dagen',
    personalShareLabel: 'Persoonlijk aandeel (remgeld)',
    roomSupplementLabel: 'Kamersupplement',
    honorariumSupplementLabel: 'Ereloonsupplement',
    totalLabel: 'Geraamd bedrag ten laste van de patiënt',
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

function formatEUR(val: number, lang: SupportedLang): string {
  return new Intl.NumberFormat(lang === 'nl' ? 'nl-BE' : 'en-IE', {
    style: 'currency',
    currency: 'EUR',
  }).format(val);
}

let nextCostSimId = 0;

@customElement('cost-simulator')
export class CostSimulator extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  private readonly uid = `cs-${++nextCostSimId}`;

  @property({ type: String })
  heading = '';

  private procedures = signal<CostProcedure[]>([]);
  private loadingCatalog = signal(true);
  private selectedProcedure = signal('');
  private roomType = signal<'shared' | 'single'>('shared');
  private insurance = signal<'standard' | 'preferential' | 'uninsured'>('standard');
  private submitting = signal(false);
  private error = signal('');
  private result = signal<CostEstimate | null>(null);

  private get activeLang(): SupportedLang {
    return resolveLang(this);
  }

  connectedCallback() {
    super.connectedCallback();
    void this.loadCatalog();
  }

  private async loadCatalog() {
    const lang = this.activeLang;
    const l = LABELS[lang];
    this.loadingCatalog.set(true);
    this.error.set('');
    try {
      const res = await fetch(`/api/cost-estimates?lang=${lang}`, {
        headers: { 'Accept-Language': lang },
      });
      const data = await res.json();
      if (res.ok && data.ok && Array.isArray(data.procedures)) {
        this.procedures.set(data.procedures);
      } else {
        this.error.set(l.loadError);
      }
    } catch {
      this.error.set(l.apiUnavailable);
    } finally {
      this.loadingCatalog.set(false);
    }
  }

  private async calculate(e: Event) {
    e.preventDefault();
    const lang = this.activeLang;
    const l = LABELS[lang];
    const proc = this.selectedProcedure.get();
    if (!proc) {
      this.error.set(l.selectProcedureError);
      return;
    }
    this.submitting.set(true);
    this.error.set('');
    try {
      const res = await fetch(`/api/cost-estimates/calculate?lang=${lang}`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'Accept-Language': lang,
        },
        body: JSON.stringify({
          procedure: proc,
          room_type: this.roomType.get(),
          insurance: this.insurance.get(),
        }),
      });
      const data = await res.json();
      if (res.ok && data.ok && data.estimate) {
        this.result.set(data.estimate);
      } else {
        this.result.set(null);
        this.error.set(data.error || l.calcFailed);
      }
    } catch {
      this.result.set(null);
      this.error.set(l.networkError);
    } finally {
      this.submitting.set(false);
    }
  }

  private resetForm() {
    this.selectedProcedure.set('');
    this.roomType.set('shared');
    this.insurance.set('standard');
    this.result.set(null);
    this.error.set('');
  }

  private formatStay(days: number, l: CostSimulatorLabels): string {
    if (days === 0) return l.outpatient;
    if (days === 0.5) return l.dayClinic;
    return `${days} ${days === 1 ? l.daySingular : l.daysPlural}`;
  }

  render() {
    const lang = this.activeLang;
    const l = LABELS[lang];
    const procs = this.procedures.get();
    const grouped = new Map<string, CostProcedure[]>();
    for (const p of procs) {
      const list = grouped.get(p.specialism) || [];
      list.push(p);
      grouped.set(p.specialism, list);
    }

    const est = this.result.get();
    const err = this.error.get();

    return html`
      <section class="cost-simulator" aria-label=${l.sectionAria}>
        ${this.heading ? html`<h2>${this.heading}</h2>` : null}
        <form class="form-stack" @submit=${(e: Event) => this.calculate(e)}>
          <div class="field-group">
            <label for="${this.uid}-procedure">${l.procedureLabel}</label>
            <select
              id="${this.uid}-procedure"
              name="procedure"
              required
              ?disabled=${this.loadingCatalog.get()}
              .value=${this.selectedProcedure.get()}
              @change=${(e: Event) => this.selectedProcedure.set((e.target as HTMLSelectElement).value)}
            >
              <option value="">
                ${this.loadingCatalog.get() ? l.loadingProcedures : l.selectProcedurePlaceholder}
              </option>
              ${Array.from(grouped.entries()).map(
                ([spec, list]) => html`
                  <optgroup label=${spec}>
                    ${list.map((p) => html`<option value=${p.id}>${p.name}</option>`)}
                  </optgroup>
                `
              )}
            </select>
          </div>

          <fieldset class="cs-fieldset">
            <legend>${l.insuranceLegend}</legend>
            <div class="cs-radio-group">
              <label class="cs-radio">
                <input
                  type="radio"
                  name="${this.uid}-insurance"
                  value="standard"
                  .checked=${this.insurance.get() === 'standard'}
                  @change=${() => this.insurance.set('standard')}
                />
                <span>${l.insuranceStandard}</span>
              </label>
              <label class="cs-radio">
                <input
                  type="radio"
                  name="${this.uid}-insurance"
                  value="preferential"
                  .checked=${this.insurance.get() === 'preferential'}
                  @change=${() => this.insurance.set('preferential')}
                />
                <span>${l.insurancePreferential}</span>
              </label>
              <label class="cs-radio">
                <input
                  type="radio"
                  name="${this.uid}-insurance"
                  value="uninsured"
                  .checked=${this.insurance.get() === 'uninsured'}
                  @change=${() => this.insurance.set('uninsured')}
                />
                <span>${l.insuranceUninsured}</span>
              </label>
            </div>
          </fieldset>

          <fieldset class="cs-fieldset">
            <legend>${l.roomLegend}</legend>
            <div class="cs-radio-group">
              <label class="cs-radio">
                <input
                  type="radio"
                  name="${this.uid}-room"
                  value="shared"
                  .checked=${this.roomType.get() === 'shared'}
                  @change=${() => this.roomType.set('shared')}
                />
                <span>${l.roomShared}</span>
              </label>
              <label class="cs-radio">
                <input
                  type="radio"
                  name="${this.uid}-room"
                  value="single"
                  .checked=${this.roomType.get() === 'single'}
                  @change=${() => this.roomType.set('single')}
                />
                <span>${l.roomSingle}</span>
              </label>
            </div>
          </fieldset>

          <div class="cs-actions">
            <button class="btn btn-primary" type="submit" ?disabled=${this.submitting.get() || this.loadingCatalog.get()}>
              ${this.submitting.get() ? l.calculating : l.calculate}
            </button>
            <button class="btn btn-secondary" type="button" @click=${() => this.resetForm()}>
              ${l.reset}
            </button>
          </div>
        </form>

        ${err ? html`<div class="alert alert-error" role="alert">${err}</div>` : ''}
        <div class="cs-result-region" aria-live="polite">
          ${est
            ? html`
                <div class="cs-result-card">
                  <h3>${l.estimateHeadingPrefix} ${est.procedure}</h3>
                  <p class="muted">
                    ${l.specialismLabel}: <strong>${est.specialism}</strong> &middot; ${l.avgStayLabel}:
                    <strong>${this.formatStay(est.avg_stay_days, l)}</strong>
                  </p>
                  <dl class="cs-breakdown">
                    <div>
                      <dt>${l.personalShareLabel}</dt>
                      <dd>${formatEUR(est.personal_share_eur, lang)}</dd>
                    </div>
                    <div>
                      <dt>${l.roomSupplementLabel}</dt>
                      <dd>${formatEUR(est.room_supplement_eur, lang)}</dd>
                    </div>
                    <div>
                      <dt>${l.honorariumSupplementLabel}</dt>
                      <dd>${formatEUR(est.honorarium_supplement_eur, lang)}</dd>
                    </div>
                    <div class="cs-total">
                      <dt>${l.totalLabel}</dt>
                      <dd>${formatEUR(est.total_estimate_eur, lang)}</dd>
                    </div>
                  </dl>
                  <p class="cs-disclaimer muted">${est.disclaimer}</p>
                </div>
              `
            : ''}
        </div>
      </section>
    `;
  }
}
