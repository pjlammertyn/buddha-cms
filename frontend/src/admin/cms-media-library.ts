import { LitElement, html, nothing } from 'lit';
import { customElement, property } from 'lit/decorators.js';
import { signal, SignalWatcher } from '@lit-labs/signals';
import { processImageWasm } from '../utils/image-processor';
import { t } from '../stores/admin-i18n';
import './cms-dialog';

export interface MediaUsage {
  path: string;
  kind: 'content' | 'template' | 'style';
  label: string;
  edit_url?: string;
}

export interface MediaItem {
  base: string;
  url?: string;
  kind?: 'image' | 'file';
  filename?: string;
  mime_type?: string;
  size?: number;
  widths?: number[];
  title?: string;
  description?: string;
  alt: string;
  credit?: string;
  slug: string;
  created_at: string;
}

const RASTER_IMAGE_TYPES = new Set(['image/jpeg', 'image/png', 'image/webp', 'image/gif']);
const ACCEPTED_UPLOAD_TYPES =
  'image/jpeg,image/png,image/webp,image/gif,image/svg+xml,.pdf,.doc,.docx,.xls,.xlsx,.ppt,.pptx,.odt,.ods,.odp,.txt,.csv,.rtf,.zip,.mp3,.wav,.mp4,.webm';

function isFileItem(item: MediaItem): boolean {
  return item.kind === 'file' || ((!item.widths || item.widths.length === 0) && Boolean(item.url));
}

function fileIconAndExt(item: MediaItem): { icon: string; ext: string } {
  const name = (item.filename || item.url || '').toLowerCase();
  const ext = name.includes('.') ? name.slice(name.lastIndexOf('.') + 1).toUpperCase() : 'FILE';
  if (ext === 'PDF') return { icon: '📄', ext };
  if (['DOC', 'DOCX', 'ODT', 'RTF', 'TXT'].includes(ext)) return { icon: '📝', ext };
  if (['XLS', 'XLSX', 'ODS', 'CSV'].includes(ext)) return { icon: '📊', ext };
  if (['PPT', 'PPTX', 'ODP'].includes(ext)) return { icon: '📽️', ext };
  if (ext === 'ZIP') return { icon: '📦', ext };
  if (['MP4', 'WEBM'].includes(ext)) return { icon: '🎬', ext };
  if (['MP3', 'WAV'].includes(ext)) return { icon: '🎵', ext };
  if (ext === 'SVG') return { icon: '🎨', ext };
  return { icon: '📎', ext };
}

function formatFileSize(bytes?: number): string {
  if (!bytes || bytes <= 0) return '';
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

interface PagefindModule {
  search: (query: string) => Promise<{
    results: Array<{ data: () => Promise<any> }>;
  }>;
}

@customElement('cms-media-library')
export class CmsMediaLibrary extends SignalWatcher(LitElement) {
  protected createRenderRoot() {
    return this;
  }

  @property({ type: String })
  mode: 'page' | 'modal' = 'page';

  @property({ type: String })
  selectedBase = '';

  @property({ type: String, attribute: 'filter-kind' })
  filterKind: '' | 'image' | 'file' = '';

  private items = signal<MediaItem[]>([]);
  private loading = signal<boolean>(false);
  private uploading = signal<boolean>(false);
  private uploadStatus = signal<string>('');
  private uploadError = signal<string>('');
  private searchQuery = signal<string>('');
  private activeKind = signal<'' | 'image' | 'file'>('');
  private page = signal<number>(1);
  private total = signal<number>(0);
  private totalPages = signal<number>(1);
  private pageSize = 24;

  private pagefind: PagefindModule | null = null;
  private pagefindLoaded = false;
  private matchedBases = signal<string[] | null>(null);
  private searchDebounce: number | null = null;

  private pendingDelete = signal<MediaItem | null>(null);
  private deleting = signal<boolean>(false);
  private inUseItem = signal<MediaItem | null>(null);
  private inUseList = signal<MediaUsage[]>([]);
  private deleteError = signal<string>('');

  private inspectedItem = signal<MediaItem | null>(null);
  private inspectorTab = signal<'details' | 'references'>('details');
  private inspectorRefs = signal<MediaUsage[]>([]);
  private inspectorRefsLoading = signal<boolean>(false);
  private refsCache = new Map<string, MediaUsage[]>();
  private refsAbort: AbortController | null = null;
  private editTitle = signal<string>('');
  private editDescription = signal<string>('');
  private editAlt = signal<string>('');
  private editCredit = signal<string>('');
  private savingMeta = signal<boolean>(false);
  private saveMetaError = signal<string>('');
  private copiedUrl = signal<boolean>(false);
  private copyResetTimer: number | null = null;
  private replacing = signal<boolean>(false);
  private replaceStatus = signal<string>('');
  private replaceError = signal<string>('');
  private replaceSuccess = signal<string>('');
  private assetVersions = signal<Record<string, number>>({});

  override connectedCallback() {
    super.connectedCallback();
    if (this.filterKind) {
      this.activeKind.set(this.filterKind);
    }
    void this.loadMedia(1);
  }

  override disconnectedCallback() {
    super.disconnectedCallback();
    if (this.searchDebounce !== null) {
      window.clearTimeout(this.searchDebounce);
      this.searchDebounce = null;
    }
    if (this.copyResetTimer !== null) {
      window.clearTimeout(this.copyResetTimer);
      this.copyResetTimer = null;
    }
    this.refsAbort?.abort();
    this.refsAbort = null;
  }

  private getAssetPublicUrl(item: MediaItem): string {
    if (isFileItem(item)) {
      return item.url || item.base;
    }
    const maxW = item.widths?.length ? item.widths[item.widths.length - 1] : 1600;
    return `${item.base}/${maxW}w.webp`;
  }

  private getAssetPreviewUrl(item: MediaItem): string {
    if (isFileItem(item)) {
      return item.url || item.base;
    }
    const w =
      item.widths?.includes(1000)
        ? 1000
        : item.widths?.includes(768)
          ? 768
          : item.widths?.[item.widths.length - 1] ?? 768;
    return `${item.base}/${w}w.webp`;
  }

  private withCacheBust(url: string, base: string): string {
    const v = this.assetVersions.get()[base];
    if (!v || !url) return url;
    return `${url}${url.includes('?') ? '&' : '?'}v=${v}`;
  }

  private async inspectItem(item: MediaItem) {
    this.inspectedItem.set(item);
    this.editTitle.set(item.title || '');
    this.editDescription.set(item.description || '');
    this.editAlt.set(item.alt || '');
    this.editCredit.set(item.credit || '');
    this.saveMetaError.set('');
    this.replaceError.set('');
    this.replaceSuccess.set('');
    this.copiedUrl.set(false);

    const targetBase = item.base;
    const cached = this.refsCache.get(targetBase);
    if (cached) {
      this.refsAbort?.abort();
      this.refsAbort = null;
      this.inspectorRefs.set(cached);
      this.inspectorRefsLoading.set(false);
      return;
    }

    this.refsAbort?.abort();
    const controller = new AbortController();
    this.refsAbort = controller;
    this.inspectorRefs.set([]);
    this.inspectorRefsLoading.set(true);

    try {
      const res = await fetch(`/api/media/references?base=${encodeURIComponent(targetBase)}`, {
        signal: controller.signal,
      });
      if (res.ok && this.inspectedItem.get()?.base === targetBase) {
        const data = await res.json();
        const usages = Array.isArray(data.usages) ? (data.usages as MediaUsage[]) : [];
        this.refsCache.set(targetBase, usages);
        this.inspectorRefs.set(usages);
      }
    } catch (err) {
      if ((err as { name?: string })?.name !== 'AbortError') {
        console.error('Failed to load media references:', err);
      }
    } finally {
      if (this.inspectedItem.get()?.base === targetBase && !controller.signal.aborted) {
        this.inspectorRefsLoading.set(false);
      }
    }
  }

  private triggerReplacePicker() {
    this.querySelector<HTMLInputElement>('#mi-replace-file-input')?.click();
  }

  private async handleReplaceFile(e: Event, item: MediaItem) {
    const input = e.target as HTMLInputElement;
    const file = input.files?.[0];
    input.value = '';
    if (!file) return;

    this.replaceError.set('');
    this.replaceSuccess.set('');

    const isFile = isFileItem(item);
    if (!isFile) {
      if (!RASTER_IMAGE_TYPES.has(file.type.toLowerCase())) {
        this.replaceError.set(t('media.replace_wrong_type_image'));
        return;
      }
    } else {
      const existingName = (item.filename || item.url || '').trim();
      const existingExt = existingName.includes('.')
        ? existingName.slice(existingName.lastIndexOf('.')).toLowerCase()
        : '';
      const newExt = file.name.includes('.')
        ? file.name.slice(file.name.lastIndexOf('.')).toLowerCase()
        : '';
      if (existingExt && newExt !== existingExt) {
        this.replaceError.set(t('media.replace_wrong_ext', { ext: existingExt }));
        return;
      }
    }

    this.replacing.set(true);
    try {
      const fd = new FormData();
      fd.append('base', item.base);
      if (!isFile) {
        this.replaceStatus.set('Initializing WebAssembly resizing...');
        const processed = await processImageWasm(file, item.slug, (msg) => {
          this.replaceStatus.set(msg);
        });
        this.replaceStatus.set('Uploading responsive WebP variants...');
        for (const variant of processed.variants) {
          fd.append(`variant_${variant.width}w`, variant.blob, variant.filename);
        }
      } else {
        this.replaceStatus.set(`Bestand "${file.name}" uploaden...`);
        fd.append('file', file, file.name);
      }

      const res = await fetch('/api/media/replace', {
        method: 'POST',
        body: fd,
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        throw new Error(data.error || res.statusText || 'Replace failed');
      }

      const updated = (data.item || item) as MediaItem;
      this.assetVersions.set({
        ...this.assetVersions.get(),
        [updated.base]: Date.now(),
      });
      this.inspectedItem.set(updated);
      this.items.set(this.items.get().map((it) => (it.base === updated.base ? updated : it)));
      this.replaceSuccess.set(t('media.replace_success'));
    } catch (err: any) {
      this.replaceError.set(t('media.replace_error', { error: err?.message || String(err) }));
    } finally {
      this.replacing.set(false);
      this.replaceStatus.set('');
    }
  }

  private isInspectorDirty(): boolean {
    const item = this.inspectedItem.get();
    if (!item) return false;
    return (
      this.editTitle.get().trim() !== (item.title || '').trim() ||
      this.editDescription.get().trim() !== (item.description || '').trim() ||
      this.editAlt.get().trim() !== (item.alt || '').trim() ||
      this.editCredit.get().trim() !== (item.credit || '').trim()
    );
  }

  private async saveInspectorMeta(e: Event) {
    e.preventDefault();
    const item = this.inspectedItem.get();
    if (!item || !this.isInspectorDirty()) return;

    this.savingMeta.set(true);
    this.saveMetaError.set('');
    try {
      const res = await fetch('/api/media', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          base: item.base,
          title: this.editTitle.get().trim(),
          description: this.editDescription.get().trim(),
          alt: this.editAlt.get().trim(),
          credit: this.editCredit.get().trim(),
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        this.saveMetaError.set(data.error || res.statusText || t('media.save_error'));
        return;
      }
      const updated = (data.item || {
        ...item,
        title: this.editTitle.get().trim(),
        description: this.editDescription.get().trim(),
        alt: this.editAlt.get().trim(),
        credit: this.editCredit.get().trim(),
      }) as MediaItem;

      this.inspectedItem.set(updated);
      this.editTitle.set(updated.title || '');
      this.editDescription.set(updated.description || '');
      this.editAlt.set(updated.alt || '');
      this.editCredit.set(updated.credit || '');
      this.items.set(this.items.get().map((it) => (it.base === updated.base ? updated : it)));
    } catch (err: any) {
      this.saveMetaError.set(err?.message || t('media.save_error'));
    } finally {
      this.savingMeta.set(false);
    }
  }

  private async copyAssetUrl(item: MediaItem) {
    const relUrl = this.getAssetPublicUrl(item);
    try {
      await navigator.clipboard.writeText(relUrl);
      this.copiedUrl.set(true);
      if (this.copyResetTimer !== null) window.clearTimeout(this.copyResetTimer);
      this.copyResetTimer = window.setTimeout(() => {
        this.copiedUrl.set(false);
        this.copyResetTimer = null;
      }, 2000);
    } catch {
      // Fallback for non-HTTPS contexts
      window.prompt(t('media.copy_url'), relUrl);
    }
  }

  private formatUploadedDate(iso?: string): string {
    if (!iso) return '—';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    return d.toLocaleDateString();
  }

  private async loadMedia(targetPage = this.page.get()) {
    this.loading.set(true);
    try {
      const params = new URLSearchParams({
        page: String(targetPage),
        limit: String(this.pageSize),
      });
      const effectiveKind = this.filterKind || this.activeKind.get();
      if (effectiveKind) {
        params.set('kind', effectiveKind);
      }
      const bases = this.matchedBases.get();
      const q = this.searchQuery.get().trim();
      if (bases !== null) {
        if (bases.length === 0) {
          this.items.set([]);
          this.page.set(1);
          this.total.set(0);
          this.totalPages.set(1);
          return;
        }
        params.set('bases', bases.join(','));
      } else if (q) {
        params.set('q', q);
      }

      const res = await fetch(`/api/media?${params.toString()}`);
      if (res.ok) {
        const data = await res.json();
        let loadedItems: MediaItem[] = [];
        if (Array.isArray(data)) {
          loadedItems = data;
          this.items.set(data);
          this.total.set(data.length);
          this.totalPages.set(1);
        } else {
          loadedItems = Array.isArray(data.items) ? data.items : [];
          this.items.set(loadedItems);
          this.page.set(Number(data.page) || 1);
          this.total.set(Number(data.total) || 0);
          this.totalPages.set(Math.max(1, Number(data.total_pages) || 1));
        }
        if (this.mode === 'page' && this.inspectedItem.get() === null && loadedItems.length > 0) {
          void this.inspectItem(loadedItems[0]);
        }
      }
    } catch (err) {
      console.error('Failed to load media items:', err);
    } finally {
      this.loading.set(false);
    }
  }

  private goToPage(targetPage: number) {
    const clamped = Math.max(1, Math.min(targetPage, this.totalPages.get()));
    this.page.set(clamped);
    void this.loadMedia(clamped);
  }

  private async ensurePagefind() {
    if (this.pagefindLoaded) return;
    try {
      const pagefindUrl = '/pagefind/media/pagefind.js';
      const mod = (await import(/* @vite-ignore */ pagefindUrl)) as PagefindModule;
      this.pagefind = mod;
      this.pagefindLoaded = true;
    } catch (_) {
      this.pagefindLoaded = true; // Fallback to server-side query filtering
    }
  }

  private handleSearchInput(e: Event) {
    const val = (e.target as HTMLInputElement).value;
    this.searchQuery.set(val);
    this.page.set(1);

    if (this.searchDebounce) {
      window.clearTimeout(this.searchDebounce);
    }
    this.searchDebounce = window.setTimeout(async () => {
      if (!val.trim()) {
        this.matchedBases.set(null);
        await this.loadMedia(1);
        return;
      }

      await this.ensurePagefind();
      if (this.pagefind) {
        try {
          const search = await this.pagefind.search(val);
          if (search?.results) {
            const top = await Promise.all(search.results.slice(0, 100).map((r) => r.data()));
            const bases: string[] = [];
            for (const rec of top) {
              const b = rec.meta?.base || rec.raw_url || rec.url;
              if (b) bases.push(String(b).trim().replace(/\/$/, ''));
            }
            this.matchedBases.set(bases);
            await this.loadMedia(1);
            return;
          }
        } catch (err) {
          console.warn('Pagefind media search fallback to server filter:', err);
        }
      }

      this.matchedBases.set(null);
      await this.loadMedia(1);
    }, 150);
  }

  private async handleUpload(e: Event) {
    e.preventDefault();
    const form = e.target as HTMLFormElement;
    const fileInput = form.querySelector<HTMLInputElement>('input[type="file"]');
    const altInput = form.querySelector<HTMLInputElement>('input[name="alt"]');
    const slugInput = form.querySelector<HTMLInputElement>('input[name="slug"]');

    if (!fileInput || !fileInput.files || fileInput.files.length === 0) {
      return;
    }

    const file = fileInput.files[0];
    const alt = altInput?.value.trim() || '';
    const slug = slugInput?.value.trim() || '';

    this.uploading.set(true);

    try {
      const fd = new FormData();
      const isRaster = RASTER_IMAGE_TYPES.has(file.type.toLowerCase());

      if (isRaster) {
        this.uploadStatus.set('Initializing WebAssembly resizing...');
        // 1. Process raster image client-side using WebAssembly (@jsquash/resize & @jsquash/webp)
        const processed = await processImageWasm(file, slug, (msg) => {
          this.uploadStatus.set(msg);
        });

        this.uploadStatus.set('Uploading responsive WebP variants...');
        fd.append('slug', processed.slug);
        fd.append('alt', alt || processed.slug);
        for (const variant of processed.variants) {
          fd.append(`variant_${variant.width}w`, variant.blob, variant.filename);
        }
      } else {
        // 2. Upload document / non-image file directly (PDF, DOCX, XLSX, ZIP, SVG, etc.)
        this.uploadStatus.set(`Bestand "${file.name}" uploaden...`);
        fd.append('file', file, file.name);
        if (slug) fd.append('slug', slug);
        fd.append('alt', alt || file.name.replace(/\.[^.]+$/, ''));
      }

      const res = await fetch('/api/media/upload', {
        method: 'POST',
        body: fd,
      });

      if (!res.ok) {
        const err = await res.json().catch(() => ({ error: 'Upload failed' }));
        throw new Error(err.error || 'Upload failed');
      }

      const uploadedItem: MediaItem = await res.json();
      this.uploadError.set('');
      this.uploadStatus.set('Upload complete!');

      form.reset();
      await this.loadMedia(1);

      if (this.mode === 'modal') {
        this.selectItem(uploadedItem);
      }
    } catch (err: any) {
      this.uploadError.set(`Upload error: ${err.message || String(err)}`);
    } finally {
      this.uploading.set(false);
      this.uploadStatus.set('');
    }
  }

  private selectItem(item: MediaItem) {
    this.selectedBase = item.url || item.base;
    const detail = {
      kind: isFileItem(item) ? 'file' : 'image',
      base: item.base,
      url: item.url || (item.widths?.length ? `${item.base}/${item.widths.includes(768) ? 768 : item.widths.includes(800) ? 800 : item.widths[item.widths.length - 1]}w.webp` : ''),
      filename: item.filename || '',
      mime_type: item.mime_type || '',
      size: item.size || 0,
      widths: item.widths || [],
      alt: item.alt || item.filename || item.slug,
      slug: item.slug,
    };
    this.dispatchEvent(new CustomEvent('select-media', { detail, bubbles: true, composed: true }));
    this.dispatchEvent(new CustomEvent('select-image', { detail, bubbles: true, composed: true }));
  }

  private closeModal() {
    this.dispatchEvent(
      new CustomEvent('close-modal', {
        bubbles: true,
        composed: true,
      })
    );
  }

  private requestDelete(item: MediaItem) {
    this.deleteError.set('');
    this.inUseItem.set(null);
    this.inUseList.set([]);
    this.pendingDelete.set(item);
  }

  private async confirmDelete() {
    const item = this.pendingDelete.get();
    if (!item) return;

    this.deleting.set(true);
    this.deleteError.set('');
    try {
      const res = await fetch(`/api/media?base=${encodeURIComponent(item.base)}`, {
        method: 'DELETE',
      });
      const data = await res.json().catch(() => ({}));

      if (res.status === 409 && data.in_use && Array.isArray(data.usages)) {
        this.pendingDelete.set(null);
        this.inUseItem.set(item);
        this.inUseList.set(data.usages as MediaUsage[]);
        return;
      }

      if (!res.ok) {
        this.deleteError.set(t('media.delete_error', { error: data.error || res.statusText }));
        return;
      }

      if (this.inspectedItem.get()?.base === item.base) {
        this.inspectedItem.set(null);
      }
      this.pendingDelete.set(null);
      await this.loadMedia(this.page.get());
    } catch (err: any) {
      this.deleteError.set(t('media.delete_error', { error: err?.message || String(err) }));
    } finally {
      this.deleting.set(false);
    }
  }

  private usageKindLabel(kind: MediaUsage['kind']): string {
    if (kind === 'template') return t('media.usage_template');
    if (kind === 'style') return t('media.usage_style');
    return t('media.usage_content');
  }

  private renderEmptyInspectorPane() {
    return html`
      <aside class="media-inspector is-empty" aria-label=${t('media.inspector_aria')}>
        <div class="media-inspector-header">
          <h4 class="media-inspector-filename">${t('media.inspector_aria')}</h4>
        </div>
        <div class="media-inspector-empty">
          <p>${t('media.inspector_empty')}</p>
        </div>
      </aside>
    `;
  }

  private renderInspectorPane(item: MediaItem) {
    const isFile = isFileItem(item);
    const docInfo = isFile ? fileIconAndExt(item) : null;
    const publicUrl = this.getAssetPublicUrl(item);
    const previewUrl = this.withCacheBust(this.getAssetPreviewUrl(item), item.base);
    const displayName = item.filename || item.slug;
    const tab = this.inspectorTab.get();
    const refs = this.inspectorRefs.get();
    const refsLoading = this.inspectorRefsLoading.get();
    const dirty = this.isInspectorDirty();
    const saving = this.savingMeta.get();
    const replacing = this.replacing.get();
    const existingExt =
      isFile && displayName.includes('.')
        ? displayName.slice(displayName.lastIndexOf('.')).toLowerCase()
        : '';
    const replaceAccept = !isFile
      ? 'image/jpeg,image/png,image/webp,image/gif'
      : existingExt || ACCEPTED_UPLOAD_TYPES;
    const maxWidth = item.widths?.length ? `${item.widths[item.widths.length - 1]}w` : '';
    const formatBadge = isFile ? docInfo?.ext || 'FILE' : 'WEBP';
    const metaParts = [formatBadge, maxWidth, formatFileSize(item.size)].filter(Boolean);
    const assetId = item.base.replace(/\/+$/, '').split('/').pop() || item.slug;

    return html`
      <aside class="media-inspector" aria-label=${t('media.inspector_aria')}>
        <div class="media-inspector-header">
          <h4 class="media-inspector-filename" title=${displayName}>${displayName}</h4>
          <div class="media-inspector-header-actions">
            <button
              type="button"
              class="media-inspector-icon-btn is-danger"
              title=${t('media.delete')}
              aria-label=${t('media.delete')}
              @click=${() => this.requestDelete(item)}
            >
              <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <polyline points="3 6 5 6 21 6"></polyline>
                <path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"></path>
                <path d="M10 11v6"></path>
                <path d="M14 11v6"></path>
                <path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"></path>
              </svg>
            </button>
          </div>
        </div>

        <div class="media-inspector-preview">
          ${isFile && docInfo
            ? item.mime_type === 'image/svg+xml' && item.url
              ? html`<img src=${this.withCacheBust(item.url, item.base)} alt=${item.alt || item.slug} class="media-inspector-img is-contain" />`
              : html`
                  <div class="media-inspector-doc">
                    <span class="media-doc-icon" aria-hidden="true">${docInfo.icon}</span>
                    <span class="badge media-doc-ext">${docInfo.ext}</span>
                    ${item.size ? html`<small class="muted">${formatFileSize(item.size)}</small>` : nothing}
                  </div>
                `
            : html`<img src=${previewUrl} alt=${item.alt || item.slug} class="media-inspector-img" />`}
        </div>

        <div class="media-inspector-tabs" role="tablist" aria-label=${t('media.inspector_aria')}>
          <button
            type="button"
            role="tab"
            class="media-inspector-tab ${tab === 'details' ? 'is-active' : ''}"
            aria-selected=${tab === 'details' ? 'true' : 'false'}
            @click=${() => this.inspectorTab.set('details')}
          >
            ${t('media.inspector_tab_details')}
          </button>
          <button
            type="button"
            role="tab"
            class="media-inspector-tab ${tab === 'references' ? 'is-active' : ''}"
            aria-selected=${tab === 'references' ? 'true' : 'false'}
            @click=${() => this.inspectorTab.set('references')}
          >
            ${t('media.inspector_tab_references')} (${refsLoading ? '…' : refs.length})
          </button>
        </div>

        ${tab === 'details'
          ? html`
              <form class="media-inspector-form" @submit=${(e: Event) => void this.saveInspectorMeta(e)}>
                <div class="media-inspector-scroll">
                  <div class="media-inspector-summary">
                    <strong>${displayName}</strong>
                    <span class="muted">${metaParts.join(' · ')}</span>
                  </div>

                  <div class="media-inspector-quick-actions">
                    <a class="btn btn-sm btn-secondary media-inspector-action-btn" href=${publicUrl} download=${displayName} target="_blank" rel="noopener">
                      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                        <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"></path>
                        <polyline points="7 10 12 15 17 10"></polyline>
                        <line x1="12" y1="15" x2="12" y2="3"></line>
                      </svg>
                      <span>${t('media.download')}</span>
                    </a>
                    <button
                      type="button"
                      class="btn btn-sm btn-secondary media-inspector-action-btn"
                      @click=${() => void this.copyAssetUrl(item)}
                    >
                      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                        <path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"></path>
                        <path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"></path>
                      </svg>
                      <span>${this.copiedUrl.get() ? t('media.copied') : t('media.copy_url')}</span>
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm btn-secondary media-inspector-action-btn media-inspector-replace-btn"
                      ?disabled=${replacing}
                      @click=${() => this.triggerReplacePicker()}
                    >
                      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                        <path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"></path>
                        <polyline points="17 8 12 3 7 8"></polyline>
                        <line x1="12" y1="3" x2="12" y2="15"></line>
                      </svg>
                      <span>${replacing ? t('media.replacing') : isFile ? t('media.replace_file') : t('media.replace_image')}</span>
                    </button>
                    <input
                      id="mi-replace-file-input"
                      type="file"
                      hidden
                      accept=${replaceAccept}
                      ?disabled=${replacing}
                      @change=${(e: Event) => void this.handleReplaceFile(e, item)}
                    />
                  </div>

                  ${replacing
                    ? html`
                        <div class="media-wasm-progress alert alert-info media-inspector-replace-status" role="status" aria-live="polite">
                          <span class="media-hourglass" aria-hidden="true">⌛</span>
                          <strong>${this.replaceStatus.get() || t('media.replacing')}</strong>
                        </div>
                      `
                    : nothing}
                  ${this.replaceError.get()
                    ? html`<div class="alert alert-error media-inspector-replace-status" role="alert">${this.replaceError.get()}</div>`
                    : nothing}
                  ${this.replaceSuccess.get()
                    ? html`<div class="alert alert-success media-inspector-replace-status" role="status">${this.replaceSuccess.get()}</div>`
                    : nothing}

                  ${this.saveMetaError.get()
                    ? html`<div class="alert alert-error" role="alert" style="font-size:0.84rem;padding:0.5rem 0.7rem;">${this.saveMetaError.get()}</div>`
                    : nothing}

                  <div class="media-inspector-fields">
                    <div class="media-inspector-field">
                      <label for="mi-filename">${t('media.field_filename')}</label>
                      <input id="mi-filename" type="text" readonly .value=${displayName} />
                    </div>

                    <div class="media-inspector-field">
                      <label for="mi-title">${t('media.field_title')}</label>
                      <input
                        id="mi-title"
                        type="text"
                        placeholder=${t('media.field_title_placeholder')}
                        .value=${this.editTitle.get()}
                        @input=${(e: Event) => this.editTitle.set((e.target as HTMLInputElement).value)}
                      />
                    </div>

                    <div class="media-inspector-field">
                      <label for="mi-description">${t('media.field_description')}</label>
                      <textarea
                        id="mi-description"
                        rows="3"
                        placeholder=${t('media.field_description_placeholder')}
                        .value=${this.editDescription.get()}
                        @input=${(e: Event) => this.editDescription.set((e.target as HTMLTextAreaElement).value)}
                      ></textarea>
                    </div>

                    <div class="media-inspector-field">
                      <label for="mi-alt">${t('media.field_alt_text')}</label>
                      <input
                        id="mi-alt"
                        type="text"
                        placeholder=${t('media.field_alt_placeholder')}
                        .value=${this.editAlt.get()}
                        @input=${(e: Event) => this.editAlt.set((e.target as HTMLInputElement).value)}
                      />
                    </div>

                    <div class="media-inspector-field">
                      <label for="mi-credit">${t('media.field_credit')}</label>
                      <input
                        id="mi-credit"
                        type="text"
                        placeholder=${t('media.field_credit_placeholder')}
                        .value=${this.editCredit.get()}
                        @input=${(e: Event) => this.editCredit.set((e.target as HTMLInputElement).value)}
                      />
                    </div>
                  </div>

                  <details class="media-inspector-info" open>
                    <summary>${t('media.file_information')}</summary>
                    <dl class="media-inspector-dl">
                      <div>
                        <dt>${t('media.info_type')}</dt>
                        <dd>${item.mime_type || (isFile ? 'application/octet-stream' : 'image/webp')}</dd>
                      </div>
                      ${item.size
                        ? html`
                            <div>
                              <dt>${t('media.info_size')}</dt>
                              <dd>${formatFileSize(item.size)}</dd>
                            </div>
                          `
                        : nothing}
                      ${!isFile && item.widths?.length
                        ? html`
                            <div>
                              <dt>${t('media.info_variants')}</dt>
                              <dd>${item.widths.map((w) => `${w}w`).join(', ')}</dd>
                            </div>
                          `
                        : nothing}
                      <div>
                        <dt>${t('media.info_uploaded')}</dt>
                        <dd>${this.formatUploadedDate(item.created_at)}</dd>
                      </div>
                      <div>
                        <dt>${t('media.info_asset_id')}</dt>
                        <dd class="media-inspector-mono" title=${assetId}>${assetId}</dd>
                      </div>
                    </dl>
                  </details>
                </div>

                <div class="media-inspector-footer">
                  <button
                    type="submit"
                    class="btn ${dirty ? 'btn-primary' : 'btn-secondary'} media-inspector-save-btn"
                    ?disabled=${!dirty || saving}
                  >
                    ${saving ? t('common.saving') : dirty ? t('media.save_changes') : t('media.saved')}
                  </button>
                </div>
              </form>
            `
          : html`
              <div class="media-inspector-scroll media-inspector-refs">
                ${refsLoading
                  ? html`<p class="muted" style="margin:0.5rem 0;">${t('common.loading')}</p>`
                  : refs.length === 0
                    ? html`
                        <div class="media-inspector-refs-empty">
                          <p class="muted" style="margin:0;">${t('media.no_references')}</p>
                        </div>
                      `
                    : html`
                        <ul class="media-inspector-refs-list">
                          ${refs.map(
                            (u) => html`
                              <li class="media-inspector-ref-item">
                                <div class="media-inspector-ref-main">
                                  ${u.edit_url
                                    ? html`<a class="media-inspector-ref-link" href=${u.edit_url}>${u.label}</a>`
                                    : html`<span class="media-inspector-ref-link">${u.label}</span>`}
                                  <span class="media-inspector-ref-path muted">${u.path}</span>
                                </div>
                                <span class="badge">${this.usageKindLabel(u.kind)}</span>
                              </li>
                            `
                          )}
                        </ul>
                      `}
              </div>
            `}
      </aside>
    `;
  }

  render() {
    const pageItems = this.items.get();
    const total = this.total.get();
    const totalPages = this.totalPages.get();
    const currentPage = this.page.get();
    const query = this.searchQuery.get().trim();
    const inspected = this.mode === 'page' ? this.inspectedItem.get() : null;

    return html`
      <div class="cms-media-library ${this.mode === 'modal' ? 'cms-media-modal-body' : ''}">
        ${this.mode === 'modal'
          ? html`
              <div class="cms-media-modal-header">
                <h3>${t('media.title')}</h3>
                <button type="button" class="btn btn-secondary btn-sm" @click=${this.closeModal} aria-label=${t('common.close')}>
                  &times; ${t('common.close')}
                </button>
              </div>
            `
          : nothing}

        <!-- Upload Box with Hourglass Spinner -->
        <div class="media-upload-card">
          <h4>${t('media.upload_heading')}</h4>

          <form class="media-upload-form" @submit=${this.handleUpload}>
            <div class="media-upload-row">
              <div class="form-group">
                <label for="media-upload-file">${t('media.field_file')}</label>
                <input
                  id="media-upload-file"
                  type="file"
                  name="file"
                  accept=${this.filterKind === 'image' ? 'image/jpeg,image/png,image/webp,image/gif' : ACCEPTED_UPLOAD_TYPES}
                  required
                  ?disabled=${this.uploading.get()}
                />
              </div>

              <div class="form-group">
                <label for="media-upload-alt">${t('media.field_alt')}</label>
                <input
                  id="media-upload-alt"
                  type="text"
                  name="alt"
                  placeholder=${t('media.field_alt_placeholder')}
                  ?disabled=${this.uploading.get()}
                />
              </div>

              <div class="form-group">
                <label for="media-upload-slug">${t('media.field_slug')}</label>
                <input
                  id="media-upload-slug"
                  type="text"
                  name="slug"
                  placeholder=${t('media.field_slug_placeholder')}
                  ?disabled=${this.uploading.get()}
                />
              </div>

              <div class="media-upload-actions">
                <button type="submit" class="btn btn-primary" ?disabled=${this.uploading.get()}>
                  ${this.uploading.get() ? t('media.processing') : t('media.upload_btn')}
                </button>
              </div>
            </div>

            ${this.uploadError.get()
              ? html`
                  <div class="alert alert-error" role="alert" style="margin-top:0.75rem;">
                    ${this.uploadError.get()}
                  </div>
                `
              : nothing}

            ${this.uploading.get()
              ? html`
                  <div class="media-wasm-progress alert alert-info" role="status" aria-live="polite">
                    <span class="media-hourglass" aria-hidden="true">⌛</span>
                    <strong>${this.uploadStatus.get() || t('media.processing')}</strong>
                  </div>
                `
              : nothing}
          </form>
        </div>

        <!-- Filter Tabs & Search Bar with Dedicated Pagefind Index -->
        <div class="media-search-bar">
          ${!this.filterKind
            ? html`
                <div class="media-kind-tabs" role="tablist" aria-label=${t('media.title')}>
                  ${(
                    [
                      ['', t('media.tab_all')],
                      ['image', t('media.tab_images')],
                      ['file', t('media.tab_files')],
                    ] as const
                  ).map(
                    ([k, lbl]) => html`
                      <button
                        type="button"
                        role="tab"
                        aria-selected=${this.activeKind.get() === k ? 'true' : 'false'}
                        class="admin-lang-tab ${this.activeKind.get() === k ? 'active' : ''}"
                        @click=${() => {
                          this.activeKind.set(k);
                          this.page.set(1);
                          void this.loadMedia(1);
                        }}
                      >
                        ${lbl}
                      </button>
                    `
                  )}
                </div>
              `
            : nothing}
          <input
            type="search"
            class="media-search-input"
            placeholder=${t('media.search_placeholder')}
            aria-label=${t('media.search_placeholder')}
            .value=${this.searchQuery.get()}
            @focus=${this.ensurePagefind}
            @input=${this.handleSearchInput}
          />
          <span class="media-count muted" aria-live="polite">
            ${total} ${total === 1 ? t('common.item_singular') : t('common.item_plural')}
            ${query ? ` ${t('media.filtered_by', { query })}` : ''}
          </span>
        </div>

        <!-- Media Gallery Grid + Side Inspector Pane -->
        <div class="media-workspace ${this.mode === 'page' ? 'has-inspector' : ''}">
          <div class="media-workspace-main">
            ${this.loading.get()
              ? html`<p class="muted">${t('media.loading')}</p>`
              : pageItems.length === 0
                ? html`
                    <div class="media-empty alert alert-secondary">
                      <p>${query ? t('media.empty_query', { query }) : t('media.empty')}</p>
                    </div>
                  `
                : html`
                    <div class="media-grid">
                      ${pageItems.map((item) => {
                        const isFile = isFileItem(item);
                        const isSelected =
                          this.mode === 'modal'
                            ? this.selectedBase === item.base || (Boolean(item.url) && this.selectedBase === item.url)
                            : inspected?.base === item.base;
                        const thumbWidth = item.widths?.includes(768)
                          ? 768
                          : item.widths?.includes(400)
                            ? 400
                            : item.widths?.find((w) => w >= 200) ?? item.widths?.[item.widths.length - 1] ?? 768;
                        const thumbUrl = this.withCacheBust(`${item.base}/${thumbWidth}w.webp`, item.base);
                        const docInfo = isFile ? fileIconAndExt(item) : null;
                        return html`
                          <div
                            class="media-card ${isSelected ? 'selected' : ''}"
                            role="button"
                            tabindex="0"
                            @click=${() => (this.mode === 'modal' ? this.selectItem(item) : void this.inspectItem(item))}
                            @keydown=${(e: KeyboardEvent) => {
                              if (e.key === 'Enter' || e.key === ' ') {
                                e.preventDefault();
                                if (this.mode === 'modal') this.selectItem(item);
                                else void this.inspectItem(item);
                              }
                            }}
                          >
                            <div class="media-thumb-wrap">
                              ${isFile && docInfo
                                ? item.mime_type === 'image/svg+xml' && item.url
                                  ? html`<img class="media-thumb" src=${this.withCacheBust(item.url, item.base)} alt=${item.alt || item.slug} loading="lazy" style="object-fit:contain;padding:1rem;" />`
                                  : html`
                                      <div class="media-doc-thumb">
                                        <span class="media-doc-icon" aria-hidden="true">${docInfo.icon}</span>
                                        <span class="badge media-doc-ext">${docInfo.ext}</span>
                                        ${item.size ? html`<small class="muted">${formatFileSize(item.size)}</small>` : nothing}
                                      </div>
                                    `
                                : html`<img class="media-thumb" src=${thumbUrl} alt=${item.alt || item.slug} loading="lazy" />`}
                              ${this.mode === 'modal' && isSelected
                                ? html`<span class="media-selected-badge">✓ ${t('media.selected')}</span>`
                                : nothing}
                            </div>
                            <div class="media-info">
                              <strong class="media-slug" title=${item.filename || item.slug}>${item.filename || item.slug}</strong>
                              <p class="media-alt muted" title=${item.title || item.alt}>${item.title || item.alt || 'Geen omschrijving'}</p>
                              <div class="media-widths-row">
                                ${isFile
                                  ? html`<span class="badge media-width-badge">${docInfo?.ext || 'FILE'}</span>`
                                  : (item.widths || [400]).map(
                                      (w) => html`<span class="badge media-width-badge">${w}w</span>`
                                    )}
                              </div>
                            </div>
                            ${this.mode === 'modal'
                              ? html`
                                  <div class="media-actions">
                                    <button
                                      type="button"
                                      class="btn btn-sm ${isSelected ? 'btn-primary' : 'btn-secondary'}"
                                      @click=${(e: Event) => {
                                        e.stopPropagation();
                                        this.selectItem(item);
                                      }}
                                    >
                                      ${isSelected ? 'Geselecteerd' : isFile ? 'Kies Bestand' : 'Kies Afbeelding'}
                                    </button>
                                  </div>
                                `
                              : nothing}
                          </div>
                        `;
                      })}
                    </div>

                    ${totalPages > 1
                      ? html`
                          <nav class="media-pagination" aria-label="Media pagination">
                            <button
                              type="button"
                              class="pagination-btn"
                              ?disabled=${currentPage <= 1}
                              @click=${() => this.goToPage(currentPage - 1)}
                            >
                              &larr; ${t('common.prev')}
                            </button>
                            <span class="pagination-info muted">
                              ${t('common.page_of', { page: currentPage, total: totalPages })}
                            </span>
                            <button
                              type="button"
                              class="pagination-btn"
                              ?disabled=${currentPage >= totalPages}
                              @click=${() => this.goToPage(currentPage + 1)}
                            >
                              ${t('common.next')} &rarr;
                            </button>
                          </nav>
                        `
                      : nothing}
                  `}
          </div>

          ${this.mode === 'page'
            ? inspected
              ? this.renderInspectorPane(inspected)
              : this.renderEmptyInspectorPane()
            : nothing}
        </div>

        <!-- Confirm Delete Dialog -->
        <cms-dialog
          .open=${this.pendingDelete.get() !== null}
          heading=${t('media.confirm_delete_title')}
          size="sm"
          @close-dialog=${() => {
            if (!this.deleting.get()) {
              this.pendingDelete.set(null);
              this.deleteError.set('');
            }
          }}
        >
          ${this.pendingDelete.get()
            ? html`
                <p style="margin-top:0;">
                  ${t('media.confirm_delete_body', {
                    name: this.pendingDelete.get()!.filename || this.pendingDelete.get()!.alt || this.pendingDelete.get()!.slug,
                  })}
                </p>
                ${this.deleteError.get()
                  ? html`<div class="alert alert-error" role="alert" style="margin-bottom:1rem;">${this.deleteError.get()}</div>`
                  : nothing}
                <div style="display:flex;justify-content:flex-end;gap:0.6rem;margin-top:1.25rem;">
                  <button
                    type="button"
                    class="btn btn-secondary"
                    autofocus
                    ?disabled=${this.deleting.get()}
                    @click=${() => {
                      this.pendingDelete.set(null);
                      this.deleteError.set('');
                    }}
                  >
                    ${t('common.cancel')}
                  </button>
                  <button
                    type="button"
                    class="btn btn-danger"
                    ?disabled=${this.deleting.get()}
                    @click=${() => void this.confirmDelete()}
                  >
                    ${this.deleting.get() ? t('common.deleting') : t('common.delete')}
                  </button>
                </div>
              `
            : nothing}
        </cms-dialog>

        <!-- Media In Use Warning Dialog -->
        <cms-dialog
          .open=${this.inUseItem.get() !== null}
          heading=${t('media.in_use_title')}
          size="md"
          @close-dialog=${() => {
            this.inUseItem.set(null);
            this.inUseList.set([]);
          }}
        >
          ${this.inUseItem.get()
            ? html`
                <p style="margin-top:0;">
                  ${t('media.in_use_body', {
                    name: this.inUseItem.get()!.filename || this.inUseItem.get()!.alt || this.inUseItem.get()!.slug,
                  })}
                </p>
                <ul class="cms-link-picker-list" style="margin:1rem 0;">
                  ${this.inUseList.get().map(
                    (u) => html`
                      <li
                        style="display:flex;align-items:center;justify-content:space-between;gap:0.75rem;padding:0.65rem 0.85rem;border:1px solid var(--border);border-radius:var(--radius);background:var(--surface);"
                      >
                        <div style="min-width:0;">
                          <div style="font-weight:600;">
                            ${u.edit_url
                              ? html`<a href=${u.edit_url}>${u.label}</a>`
                              : u.label}
                          </div>
                          <div class="muted" style="font-size:0.8rem;font-family:monospace;">${u.path}</div>
                        </div>
                        <span class="badge">${this.usageKindLabel(u.kind)}</span>
                      </li>
                    `
                  )}
                </ul>
                <div style="display:flex;justify-content:flex-end;margin-top:1rem;">
                  <button
                    type="button"
                    class="btn btn-primary"
                    @click=${() => {
                      this.inUseItem.set(null);
                      this.inUseList.set([]);
                    }}
                  >
                    ${t('common.close')}
                  </button>
                </div>
              `
            : nothing}
        </cms-dialog>
      </div>
    `;
  }
}
