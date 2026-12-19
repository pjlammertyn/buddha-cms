import { LitElement, html } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { SignalWatcher } from '@lit-labs/signals';

const ALLOWED_PODCAST_HOSTS = new Set([
  'open.spotify.com',
  'embed.podcasts.apple.com',
  'w.soundcloud.com',
]);

/**
 * Resolves a Spotify, Apple Podcasts, or SoundCloud URL into a safe HTTPS embed URL.
 * Supports:
 * - https://open.spotify.com/embed/episode/4wChEnE2sxLr3UDZBulbKW?utm_source=generator
 * - https://open.spotify.com/episode/4wChEnE2sxLr3UDZBulbKW -> automatically converted to /embed/episode/...
 * - https://open.spotify.com/show/... -> automatically converted to /embed/show/...
 */
export function resolvePodcastEmbedUrl(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed) return '';

  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return '';
  }

  const host = parsed.hostname.toLowerCase();
  if (parsed.protocol !== 'https:' || !ALLOWED_PODCAST_HOSTS.has(host)) {
    return '';
  }

  if (host === 'open.spotify.com') {
    if (parsed.pathname.startsWith('/embed/')) {
      return parsed.toString();
    }
    const match = parsed.pathname.match(/^\/(episode|show|track|playlist)\/([a-zA-Z0-9]+)/);
    if (match) {
      return `https://open.spotify.com/embed/${match[1]}/${match[2]}?utm_source=generator`;
    }
    return '';
  }

  return parsed.toString();
}

@customElement('cms-podcast')
export class CmsPodcast extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  link = '';

  @property({ type: String })
  title = 'Podcast';

  @property({ type: String })
  height = '352';

  render() {
    const embedUrl = resolvePodcastEmbedUrl(this.link);
    const frameTitle = (this.title || 'Podcast').trim();
    const numericHeight = /^\d+$/.test((this.height || '').trim()) ? this.height.trim() : '352';

    if (!embedUrl) {
      return html`
        <div class="cms-embed-fallback" role="status">
          Podcast unavailable — provide a valid Spotify, Apple Podcasts, or SoundCloud embed URL.
        </div>
      `;
    }

    return html`
      <div class="cms-podcast-wrap">
        <iframe
          class="cms-podcast-iframe"
          src=${embedUrl}
          title=${frameTitle}
          height=${numericHeight}
          allow="autoplay; clipboard-write; encrypted-media; fullscreen; picture-in-picture"
          referrerpolicy="strict-origin-when-cross-origin"
          loading="lazy"
        ></iframe>
      </div>
    `;
  }
}
