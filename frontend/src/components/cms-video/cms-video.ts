import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { SignalWatcher } from '@lit-labs/signals';

const ALLOWED_VIDEO_HOSTS = new Set([
  'youtube.com',
  'www.youtube.com',
  'm.youtube.com',
  'youtu.be',
  'youtube-nocookie.com',
  'www.youtube-nocookie.com',
]);

/**
 * Converts a YouTube watch, short, share, or embed URL into a safe HTTPS embed URL with ?mute=1.
 */
export function resolveYouTubeEmbedUrl(raw: string): string {
  const trimmed = (raw || '').trim();
  if (!trimmed) return '';

  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return '';
  }

  const host = parsed.hostname.toLowerCase();
  if (parsed.protocol !== 'https:' || !ALLOWED_VIDEO_HOSTS.has(host)) {
    return '';
  }

  let videoId = '';
  if (host === 'youtu.be') {
    videoId = parsed.pathname.replace(/^\/+/, '').split('/')[0] || '';
  } else if (parsed.pathname === '/watch') {
    videoId = parsed.searchParams.get('v') || '';
  } else if (parsed.pathname.startsWith('/embed/')) {
    videoId = parsed.pathname.slice('/embed/'.length).split('/')[0] || '';
  } else if (parsed.pathname.startsWith('/shorts/')) {
    videoId = parsed.pathname.slice('/shorts/'.length).split('/')[0] || '';
  }

  if (!/^[a-zA-Z0-9_-]{6,20}$/.test(videoId)) {
    return '';
  }

  const embedHost = host.includes('nocookie') ? 'www.youtube-nocookie.com' : 'www.youtube.com';
  return `https://${embedHost}/embed/${encodeURIComponent(videoId)}?mute=1`;
}

/**
 * Resolves a Media Library or direct HTTPS HTML5 video URL (.mp4, .webm, .ogg).
 * Accepts relative paths (e.g. /static/media_lib/.../video.mp4) and https:// URLs.
 */
export function resolveMediaVideo(raw: string): { src: string; mime: string } | null {
  const trimmed = (raw || '').trim();
  if (!trimmed) return null;

  const lower = trimmed.split(/[?#]/)[0].toLowerCase();
  let mime = '';
  if (lower.endsWith('.mp4')) mime = 'video/mp4';
  else if (lower.endsWith('.webm')) mime = 'video/webm';
  else if (lower.endsWith('.ogg') || lower.endsWith('.ogv')) mime = 'video/ogg';
  else return null;

  if (trimmed.startsWith('/') && !trimmed.startsWith('//') && !trimmed.startsWith('/\\')) {
    return { src: trimmed, mime };
  }
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === 'https:') {
      return { src: parsed.toString(), mime };
    }
  } catch {
    return null;
  }
  return null;
}

@customElement('cms-video')
export class CmsVideo extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  link = '';

  @property({ type: String })
  title = '';

  @property({ type: String })
  description = '';

  @property({ type: String })
  type: 'text' | 'card' = 'text';

  render() {
    const mediaVideo = resolveMediaVideo(this.link);
    const ytEmbedUrl = mediaVideo ? '' : resolveYouTubeEmbedUrl(this.link);
    const cleanTitle = (this.title || '').trim();
    const cleanDesc = (this.description || '').trim();
    const variant = this.type === 'card' ? 'card' : 'text';

    if (!mediaVideo && !ytEmbedUrl) {
      return html`
        <div class="cms-embed-fallback" role="status">
          Video unavailable — provide a valid YouTube URL or Media Library video (.mp4 / .webm).
        </div>
      `;
    }

    const playerTpl = mediaVideo
      ? html`
          <video
            class="cms-video-player"
            controls
            playsinline
            preload="metadata"
            aria-label=${cleanTitle || 'Video'}
          >
            <source src=${mediaVideo.src} type=${mediaVideo.mime} />
            Uw browser ondersteunt het video-element niet.
            <a href=${mediaVideo.src}>Download de video</a>.
          </video>
        `
      : html`
          <iframe
            class="cms-video-iframe"
            src=${ytEmbedUrl}
            title=${cleanTitle || 'YouTube video'}
            allow="clipboard-write; encrypted-media; fullscreen; picture-in-picture"
            loading="lazy"
            referrerpolicy="strict-origin-when-cross-origin"
          ></iframe>
        `;

    return html`
      <div class="cms-video-wrapper cms-video-variant-${variant}">
        ${variant === 'text' && cleanTitle
          ? html`<h3 class="cms-video-heading">${cleanTitle}</h3>`
          : nothing}
        <section class="cms-video-section ${variant === 'card' ? 'cms-video-card' : ''}">
          ${playerTpl}
          ${variant === 'card'
            ? html`
                <div class="cms-video-card-body">
                  ${cleanTitle
                    ? html`<div class="cms-video-card-header"><h3>${cleanTitle}</h3></div>`
                    : nothing}
                  ${cleanDesc ? html`<p class="cms-video-card-desc">${cleanDesc}</p>` : nothing}
                </div>
              `
            : nothing}
        </section>
      </div>
    `;
  }
}
