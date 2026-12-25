import { beforeEach, describe, expect, it } from 'vitest';
import {
  searchLoadingSignal,
  searchQuerySignal,
  searchResultsSignal,
  searchSearchedSignal,
  searchTotalResultsSignal,
} from '../../stores/search-store';
import './cms-search-results';
import { sanitizeResultUrl, type CmsSearchResults } from './cms-search-results';

describe('cms-search-results', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
    searchQuerySignal.set('');
    searchResultsSignal.set([]);
    searchTotalResultsSignal.set(0);
    searchLoadingSignal.set(false);
    searchSearchedSignal.set(false);
  });

  it('sanitizeResultUrl allows only safe relative and http(s) URLs', () => {
    expect(sanitizeResultUrl('/nl/contact/')).toBe('/nl/contact/');
    expect(sanitizeResultUrl('https://example.com/a')).toBe('https://example.com/a');
    expect(sanitizeResultUrl('http://example.com/b')).toBe('http://example.com/b');

    expect(sanitizeResultUrl('javascript:alert(1)')).toBe('#');
    expect(sanitizeResultUrl('JAVASCRIPT:alert(1)')).toBe('#');
    expect(sanitizeResultUrl('data:text/html,<script>alert(1)</script>')).toBe('#');
    expect(sanitizeResultUrl('vbscript:msgbox(1)')).toBe('#');
    expect(sanitizeResultUrl('//evil.example/x')).toBe('#');
    expect(sanitizeResultUrl('/\\evil.example/x')).toBe('#');
    expect(sanitizeResultUrl('')).toBe('#');
  });

  it('sanitizes custom template URL and excerpt while preserving mark tags', async () => {
    const el = document.createElement('cms-search-results') as CmsSearchResults;
    el.innerHTML = `
      <template slot="result">
        <li class="custom-card">
          <a class="result-link" href="\${url}">\${title}</a>
          <p class="excerpt">\${excerpt}</p>
        </li>
      </template>
    `;

    searchQuerySignal.set('ok');
    searchSearchedSignal.set(true);
    searchTotalResultsSignal.set(1);
    searchResultsSignal.set([
      {
        url: 'javascript:alert(1)',
        meta: { title: 'Test <img src=x onerror=alert(1)>' },
        excerpt: '<img src=x onerror=alert(1)><mark>ok</mark>',
      },
    ]);

    document.body.appendChild(el);
    await el.updateComplete;

    const link = el.querySelector('a.result-link') as HTMLAnchorElement;
    expect(link).not.toBeNull();
    expect(link.getAttribute('href')).toBe('#');
    expect(el.querySelector('img[onerror]')).toBeNull();
    expect(el.querySelector('.excerpt mark')?.textContent).toBe('ok');
  });
});
