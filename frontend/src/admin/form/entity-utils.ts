import type { SchemaField } from '../../stores/cms-store';

export interface ImageValue {
  base: string;
  widths: number[];
  alt: string;
}

export interface FileValue {
  url: string;
  filename?: string;
  mime_type?: string;
  size?: number;
  title?: string;
}

export interface ConflictState {
  message: string;
  currentSha?: string;
  lastAuthor?: string;
  lastDate?: string;
  lastMessage?: string;
}

export const COMMON_LANGUAGES: Array<{ code: string; label: string }> = [
  { code: 'nl', label: 'Nederlands (nl)' },
  { code: 'fr', label: 'Français (fr)' },
  { code: 'en', label: 'English (en)' },
  { code: 'de', label: 'Deutsch (de)' },
  { code: 'es', label: 'Español (es)' },
  { code: 'it', label: 'Italiano (it)' },
  { code: 'pt', label: 'Português (pt)' },
  { code: 'pl', label: 'Polski (pl)' },
  { code: 'tr', label: 'Türkçe (tr)' },
  { code: 'ar', label: 'العربية (ar)' },
  { code: 'uk', label: 'Українська (uk)' },
];

export const VALID_LANG_CODE_RE = /^[a-z]{2,5}(?:-[a-z0-9]{2,4})?$/;

export function extractResponseSHA(
  data: Record<string, unknown> | null | undefined,
  res: Response,
): string {
  if (data && typeof data.sha === 'string' && data.sha.trim()) {
    return data.sha.trim();
  }
  const etag = (res.headers.get('ETag') ?? '').trim();
  const withoutWeak = etag.replace(/^W\//i, '').trim();
  if (withoutWeak.length >= 2 && withoutWeak.startsWith('"') && withoutWeak.endsWith('"')) {
    return withoutWeak.slice(1, -1).trim();
  }
  return withoutWeak === '*' ? '' : withoutWeak;
}

export function getFieldCategory(field: SchemaField): 'metadata' | 'content' | 'seo' {
  if (field.name === 'seo' || field.component === 'seo' || field.name.startsWith('seo_')) {
    return 'seo';
  }
  if (field.type === 'markdown' || field.type === 'blocks') return 'content';
  return 'metadata';
}

export function deriveBaseSlug(slugInput: string, titleValue: unknown): string {
  return (slugInput || String(titleValue ?? ''))
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, '-')
    .replace(/^-|-$/g, '');
}

export function deriveTargetSlug(
  typeName: string,
  baseSlug: string,
  lang: string,
  existing?: { isNewEntity?: boolean; loadedTargetSlug?: string; lastLoadedLang?: string },
): string {
  if (typeName === 'settings' || baseSlug.endsWith(`-${lang}`)) {
    return baseSlug;
  }
  if (
    existing &&
    !existing.isNewEntity &&
    existing.loadedTargetSlug === baseSlug &&
    (!existing.lastLoadedLang || existing.lastLoadedLang.toLowerCase() === lang.toLowerCase())
  ) {
    return baseSlug;
  }
  return `${baseSlug}-${lang}`;
}

export function buildEntitySubmitRequest(opts: {
  frontmatter: Record<string, unknown>;
  body: string;
  targetSlug: string;
  forceOverwrite: boolean;
  conflictCurrentSha?: string;
  isNewEntity: boolean;
  loadedSHA: string;
  loadedTargetSlug: string;
}): { headers: Record<string, string>; payload: Record<string, unknown> } {
  const headers: Record<string, string> = { 'Content-Type': 'application/json' };
  const payload: Record<string, unknown> = {
    frontmatter: opts.frontmatter,
    body: opts.body,
  };
  if (opts.forceOverwrite) {
    const latestSha = (opts.conflictCurrentSha ?? '').trim();
    if (latestSha) {
      payload.expected_sha = latestSha;
      headers['If-Match'] = `"${latestSha}"`;
    }
  } else if (!opts.isNewEntity && opts.loadedSHA && opts.loadedTargetSlug === opts.targetSlug) {
    payload.expected_sha = opts.loadedSHA;
    headers['If-Match'] = `"${opts.loadedSHA}"`;
  } else {
    payload.create_only = true;
    headers['If-None-Match'] = '*';
  }
  return { headers, payload };
}
