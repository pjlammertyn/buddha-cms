import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { SignalWatcher } from '@lit-labs/signals';

interface TimeRange {
  startHour: number;
  endHour: number;
  label: string;
}

interface DayRow {
  day: string;
  ranges: TimeRange[];
  rawText: string;
}

const DEFAULT_DAYS = ['Maandag', 'Dinsdag', 'Woensdag', 'Donderdag', 'Vrijdag'];
const MIN_HOUR = 6;
const MAX_HOUR = 22;
const TOTAL_HOURS = MAX_HOUR - MIN_HOUR;

function parseHourToken(token: string): number | null {
  const clean = token
    .trim()
    .replace(/[uUh.]/gi, ':')
    .replace(/:+$/, '');
  const parts = clean.split(':').map((p) => p.trim()).filter(Boolean);
  if (!parts.length) return null;
  const h = parseInt(parts[0], 10);
  if (Number.isNaN(h) || h < 0 || h > 24) return null;
  let m = 0;
  if (parts.length > 1) {
    const parsedMin = parseInt(parts[1], 10);
    if (Number.isNaN(parsedMin) || parsedMin < 0 || parsedMin >= 60) return null;
    m = parsedMin;
  }
  return h + m / 60;
}

function parseRanges(text: string): TimeRange[] {
  const ranges: TimeRange[] = [];
  // Matches formats like: "8.30 - 12 u", "13.30 - 17 u", "18 - 19.30 u", "8u30 - 12u00", "09:00 tot 16:30", "9 - 16 u"
  const regex = /(\d{1,2}(?:[:.uUh]\d{1,2})?)\s*(?:u\b)?\s*(?:-|tot|–|—)\s*(\d{1,2}(?:[:.uUh]\d{1,2})?)/gi;
  let match: RegExpExecArray | null;
  while ((match = regex.exec(text)) !== null) {
    const start = parseHourToken(match[1]);
    const end = parseHourToken(match[2]);
    if (start !== null && end !== null && end > start) {
      ranges.push({
        startHour: Math.max(MIN_HOUR, Math.min(MAX_HOUR, start)),
        endHour: Math.max(MIN_HOUR, Math.min(MAX_HOUR, end)),
        label: match[0].trim(),
      });
    }
  }
  return ranges;
}

function parseSlotsAttribute(slotsAttr: string): DayRow[] {
  const byDay = new Map<string, string>();
  const entries = (slotsAttr || '')
    .split('|')
    .map((s) => s.trim())
    .filter(Boolean);

  for (const entry of entries) {
    const idx = entry.indexOf(':');
    if (idx <= 0) continue;
    const day = entry.slice(0, idx).trim();
    const val = entry.slice(idx + 1).trim();
    if (day) byDay.set(day.toLowerCase(), val);
  }

  return DEFAULT_DAYS.map((day) => {
    const raw = byDay.get(day.toLowerCase()) || '';
    return {
      day,
      ranges: raw ? parseRanges(raw) : [],
      rawText: raw,
    };
  });
}

@customElement('doctor-schedule')
export class DoctorSchedule extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  slots = '';

  @property({ type: String })
  heading = 'Raadplegingen';

  render() {
    const rows = parseSlotsAttribute(this.slots);
    const hours = [6, 8, 10, 12, 14, 16, 18, 20, 22];

    return html`
      <section class="doctor-schedule" aria-label=${this.heading || 'Raadplegingen'}>
        ${this.heading ? html`<h3 class="doctor-schedule-heading">${this.heading}</h3>` : ''}
        <div class="doctor-schedule-grid" role="table" aria-label=${this.heading || 'Raadplegingen'}>
          <div class="doctor-schedule-header" role="row">
            <div class="doctor-schedule-day-col" role="columnheader">Dag</div>
            <div class="doctor-schedule-axis" role="columnheader" aria-label="Uren van 06:00 tot 22:00">
              ${hours.map(
                (h) => html`<span class="doctor-schedule-tick" style="left:${((h - MIN_HOUR) / TOTAL_HOURS) * 100}%">${String(h).padStart(2, '0')}u</span>`
              )}
            </div>
            <div class="doctor-schedule-summary-col" role="columnheader">Uren</div>
          </div>
          ${rows.map(
            (row) => html`
              <div class="doctor-schedule-row" role="row">
                <div class="doctor-schedule-day-col" role="rowheader">${row.day}</div>
                <div class="doctor-schedule-track" role="cell" aria-label=${row.rawText || 'Geen raadpleging'}>
                  ${row.ranges.map((rg) => {
                    const left = ((rg.startHour - MIN_HOUR) / TOTAL_HOURS) * 100;
                    const width = ((rg.endHour - rg.startHour) / TOTAL_HOURS) * 100;
                    return html`<span
                      class="doctor-schedule-bar"
                      style="left:${left.toFixed(2)}%;width:${Math.max(width, 2).toFixed(2)}%;"
                      title="${row.day}: ${rg.label}"
                    ></span>`;
                  })}
                </div>
                <div class="doctor-schedule-summary-col" role="cell">
                  ${row.rawText ? html`<span>${row.rawText}</span>` : html`<span class="muted">—</span>`}
                </div>
              </div>
            `
          )}
        </div>
      </section>
    `;
  }
}
