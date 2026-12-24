import { describe, expect, it } from 'vitest';
import {
  buildEntitySubmitRequest,
  deriveBaseSlug,
  deriveTargetSlug,
  extractResponseSHA,
  getFieldCategory,
} from './entity-utils';

describe('entity-utils', () => {
  it('extracts SHA from JSON body, strong ETag, weak ETag, and rejects wildcard', () => {
    expect(extractResponseSHA({ sha: ' abc123 ' }, new Response(''))).toBe('abc123');
    expect(
      extractResponseSHA({}, new Response('', { headers: { ETag: '"deadbeef"' } })),
    ).toBe('deadbeef');
    expect(
      extractResponseSHA(null, new Response('', { headers: { ETag: 'W/"cafe01"' } })),
    ).toBe('cafe01');
    expect(extractResponseSHA({}, new Response('', { headers: { ETag: '*' } }))).toBe('');
    expect(extractResponseSHA({}, new Response(''))).toBe('');
  });

  it('categorizes schema fields into metadata, content, and seo tabs', () => {
    expect(getFieldCategory({ name: 'seo', type: 'component' })).toBe('seo');
    expect(getFieldCategory({ name: 'meta', type: 'component', component: 'seo' })).toBe('seo');
    expect(getFieldCategory({ name: 'seo_title', type: 'text' })).toBe('seo');
    expect(getFieldCategory({ name: 'body', type: 'markdown' })).toBe('content');
    expect(getFieldCategory({ name: 'sections', type: 'blocks' })).toBe('content');
    expect(getFieldCategory({ name: 'title', type: 'text' })).toBe('metadata');
  });

  it('derives base and target slugs consistently', () => {
    expect(deriveBaseSlug('', 'Hello World!')).toBe('hello-world');
    expect(deriveBaseSlug('Custom_Slug-', 'Ignored')).toBe('custom-slug');
    expect(deriveTargetSlug('settings', 'site', 'en')).toBe('site');
    expect(deriveTargetSlug('page', 'about', 'en')).toBe('about-en');
    expect(deriveTargetSlug('page', 'about-en', 'en')).toBe('about-en');
    expect(
      deriveTargetSlug('page', 'about', 'en', {
        isNewEntity: false,
        loadedTargetSlug: 'about',
        lastLoadedLang: 'en',
      }),
    ).toBe('about');
    expect(
      deriveTargetSlug('page', 'about', 'fr', {
        isNewEntity: false,
        loadedTargetSlug: 'about',
        lastLoadedLang: 'en',
      }),
    ).toBe('about-fr');
    expect(
      deriveTargetSlug('page', 'about-us', 'en', {
        isNewEntity: false,
        loadedTargetSlug: 'about',
        lastLoadedLang: 'en',
      }),
    ).toBe('about-us-en');
    expect(
      deriveTargetSlug('page', 'about', 'en', {
        isNewEntity: true,
        loadedTargetSlug: 'about',
        lastLoadedLang: 'en',
      }),
    ).toBe('about-en');
  });

  it('builds CAS headers and payloads for edit, create, slug-change, and forceOverwrite', () => {
    const edit = buildEntitySubmitRequest({
      frontmatter: { title: 'A' },
      body: 'B',
      targetSlug: 'about-en',
      forceOverwrite: false,
      isNewEntity: false,
      loadedSHA: 'sha-1',
      loadedTargetSlug: 'about-en',
    });
    expect(edit.headers['If-Match']).toBe('"sha-1"');
    expect(edit.payload.expected_sha).toBe('sha-1');
    expect(edit.payload.create_only).toBeUndefined();

    const renamed = buildEntitySubmitRequest({
      frontmatter: { title: 'A' },
      body: 'B',
      targetSlug: 'about-new-en',
      forceOverwrite: false,
      isNewEntity: false,
      loadedSHA: 'sha-1',
      loadedTargetSlug: 'about-en',
    });
    expect(renamed.headers['If-None-Match']).toBe('*');
    expect(renamed.payload.create_only).toBe(true);

    const overwrite = buildEntitySubmitRequest({
      frontmatter: { title: 'A' },
      body: 'B',
      targetSlug: 'about-en',
      forceOverwrite: true,
      conflictCurrentSha: 'sha-2',
      isNewEntity: false,
      loadedSHA: 'sha-1',
      loadedTargetSlug: 'about-en',
    });
    expect(overwrite.headers['If-Match']).toBe('"sha-2"');
    expect(overwrite.payload.expected_sha).toBe('sha-2');
  });
});
