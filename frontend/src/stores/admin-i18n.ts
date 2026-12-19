import { signal } from '@lit-labs/signals';

function readInitialMessages(): Record<string, string> {
  if (typeof document === 'undefined') return {};
  const el = document.getElementById('admin-i18n-data');
  if (!el || !el.textContent) return {};
  try {
    const parsed = JSON.parse(el.textContent);
    if (parsed && typeof parsed === 'object') {
      return parsed as Record<string, string>;
    }
  } catch {
    // ignore malformed script JSON
  }
  return {};
}

function readInitialLang(): string {
  if (typeof document === 'undefined') return 'nl';
  return (document.documentElement.lang || 'nl').toLowerCase();
}

export const adminLangSignal = signal<string>(readInitialLang());
export const adminMessagesSignal = signal<Record<string, string>>(readInitialMessages());

/**
 * Translates an admin UI key from the active locales/admin/<lang>.json bundle,
 * substituting `{name}` placeholders and falling back to `fallback` or `key`.
 */
export function t(key: string, params?: Record<string, string | number>, fallback?: string): string {
  const dict = adminMessagesSignal.get();
  let msg = dict[key] ?? fallback ?? key;
  if (params) {
    for (const [k, v] of Object.entries(params)) {
      msg = msg.split(`{${k}}`).join(String(v));
    }
  }
  return msg;
}

/**
 * Resolves a localized string from an optional language map (`{ nl, fr, en }`)
 * using the active admin UI language, falling back to `fallback`.
 */
export function localized(
  fallback: string | undefined,
  map?: Record<string, string>,
  lang?: string
): string {
  const code = (lang || adminLangSignal.get() || 'nl').trim().toLowerCase();
  if (map && code && map[code]?.trim()) {
    return map[code].trim();
  }
  if (fallback && fallback.trim()) {
    return fallback;
  }
  if (map) {
    for (const pref of ['en', 'nl', 'fr']) {
      if (map[pref]?.trim()) return map[pref].trim();
    }
    for (const val of Object.values(map)) {
      if (val?.trim()) return val.trim();
    }
  }
  return '';
}
