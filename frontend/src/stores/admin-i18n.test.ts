import { describe, expect, it, beforeEach } from 'vitest';
import { adminLangSignal, adminMessagesSignal, localized, t } from './admin-i18n';

describe('admin-i18n', () => {
  beforeEach(() => {
    adminLangSignal.set('en');
    adminMessagesSignal.set({});
  });

  it('resolves messages, interpolates placeholders, and handles fallbacks', () => {
    adminMessagesSignal.set({
      'form.saved': 'Saved {path} for {lang} ({path})',
      'common.cancel': 'Cancel',
    });

    expect(t('common.cancel')).toBe('Cancel');
    expect(t('form.saved', { path: 'pages/about.md', lang: 'en' })).toBe(
      'Saved pages/about.md for en (pages/about.md)',
    );
    expect(t('missing.key', undefined, 'Fallback label')).toBe('Fallback label');
    expect(t('missing.key')).toBe('missing.key');
  });

  it('resolves localized labels according to explicit lang, signal, fallback, and preferred languages', () => {
    const map = { nl: '  Over ons  ', fr: 'À propos', en: 'About us' };

    expect(localized('Default', map, 'fr')).toBe('À propos');
    adminLangSignal.set('nl');
    expect(localized('Default', map)).toBe('Over ons');

    expect(localized('  Fallback  ', { de: 'Über uns' }, 'fr')).toBe('  Fallback  ');
    expect(localized('', { fr: 'Bonjour', nl: 'Hallo' }, 'de')).toBe('Hallo');
    expect(localized('', { es: 'Hola' }, 'de')).toBe('Hola');
    expect(localized(undefined, undefined, 'en')).toBe('');
  });
});
