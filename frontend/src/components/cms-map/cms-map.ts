import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { SignalWatcher } from '@lit-labs/signals';

const ALLOWED_MAP_HOSTS = new Set([
  'www.google.com',
  'maps.google.com',
  'google.com',
  'www.openstreetmap.org',
  'openstreetmap.org',
]);

/**
 * Resolves a Google Maps or OpenStreetMap URL into a safe HTTPS embed URL.
 * Supports:
 * - Google Maps embed URLs: https://www.google.com/maps/embed?pb=...
 * - OpenStreetMap embed URLs: https://www.openstreetmap.org/export/embed.html?bbox=...&layer=mapnik&marker=...
 * - OpenStreetMap share URLs: https://www.openstreetmap.org/?mlat=50.918&mlon=3.165#map=16/50.918/3.165
 */
export function resolveMapEmbedUrl(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed) return '';

  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return '';
  }

  if (parsed.protocol !== 'https:' || !ALLOWED_MAP_HOSTS.has(parsed.hostname.toLowerCase())) {
    return '';
  }

  const host = parsed.hostname.toLowerCase();

  // OpenStreetMap: pass through export/embed.html or convert share URL (#map=zoom/lat/lon or mlat/mlon)
  if (host === 'www.openstreetmap.org' || host === 'openstreetmap.org') {
    if (parsed.pathname.startsWith('/export/embed.html')) {
      return parsed.toString();
    }
    let lat = parseFloat(parsed.searchParams.get('mlat') || '');
    let lon = parseFloat(parsed.searchParams.get('mlon') || '');
    let zoom = 15;
    const hashMatch = parsed.hash.match(/#map=(\d+)\/([-0-9.]+)\/([-0-9.]+)/);
    if (hashMatch) {
      zoom = Math.min(Math.max(parseInt(hashMatch[1], 10) || 15, 1), 19);
      if (Number.isNaN(lat)) lat = parseFloat(hashMatch[2]);
      if (Number.isNaN(lon)) lon = parseFloat(hashMatch[3]);
    }
    if (!Number.isNaN(lat) && !Number.isNaN(lon)) {
      const delta = Math.max(0.002, 0.36 / Math.pow(2, zoom - 10));
      const bbox = [lon - delta, lat - delta * 0.65, lon + delta, lat + delta * 0.65]
        .map((n) => n.toFixed(6))
        .join(',');
      return `https://www.openstreetmap.org/export/embed.html?bbox=${encodeURIComponent(bbox)}&layer=mapnik&marker=${encodeURIComponent(`${lat},${lon}`)}`;
    }
    return '';
  }

  // Google Maps embed URL
  if (parsed.pathname.startsWith('/maps/embed') || parsed.pathname.startsWith('/maps/d/embed')) {
    return parsed.toString();
  }

  return '';
}

@customElement('cms-map')
export class CmsMap extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  link = '';

  @property({ type: String })
  title = 'Map view';

  @property({ type: String })
  height = '450px';

  render() {
    const embedUrl = resolveMapEmbedUrl(this.link);
    const frameTitle = (this.title || 'Map view').trim();
    const safeHeight = /^\d+(px|rem|em|vh|%)$/.test((this.height || '').trim())
      ? this.height.trim()
      : '450px';

    if (!embedUrl) {
      return html`
        <div class="cms-embed-fallback" role="status">
          Map unavailable — provide a valid Google Maps or OpenStreetMap embed URL.
        </div>
      `;
    }

    return html`
      <figure class="cms-map-figure">
        <iframe
          class="cms-map-iframe"
          src=${embedUrl}
          title=${frameTitle}
          style="height:${safeHeight};"
          allow="fullscreen"
          loading="lazy"
          referrerpolicy="no-referrer-when-downgrade"
        ></iframe>
      </figure>
    `;
  }
}
