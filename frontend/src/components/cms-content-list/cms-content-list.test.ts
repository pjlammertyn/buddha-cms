import { describe, expect, it, beforeEach } from 'vitest';
import {
  searchLoadingSignal,
  searchPagefindAvailableSignal,
  searchQuerySignal,
  searchResultsSignal,
  searchSearchedSignal,
} from '../../stores/search-store';
import './cms-content-list';
import type { CmsContentList } from './cms-content-list';

describe('cms-content-list', () => {
  beforeEach(() => {
    searchQuerySignal.set('');
    searchResultsSignal.set([]);
    searchLoadingSignal.set(false);
    searchPagefindAvailableSignal.set(false);
    searchSearchedSignal.set(false);
    window.history.replaceState({}, '', '/');
  });

  it('auto-populates filter options, filters, paginates, and resets items', async () => {
    const el = document.createElement('cms-content-list') as CmsContentList;
    el.setAttribute('lang', 'en');
    el.setAttribute('page-size', '2');
    el.innerHTML = `
      <select data-filter="category"><option value="">All</option></select>
      <button type="button" data-content-list-reset hidden>Reset</button>
      <p data-content-list-status></p>
      <ul data-content-list-items>
        <li data-filter-category="security">Item 1</li>
        <li data-filter-category="cloud">Item 2</li>
        <li data-filter-category="security">Item 3</li>
      </ul>
      <div data-content-list-pager></div>
    `;
    document.body.appendChild(el);
    await el.updateComplete;

    const select = el.querySelector('select[data-filter="category"]') as HTMLSelectElement;
    const optionValues = Array.from(select.options).map((o) => o.value);
    expect(optionValues).toEqual(['', 'cloud', 'security']);

    const items = Array.from(el.querySelectorAll('li'));
    expect(items[0].hidden).toBe(false);
    expect(items[1].hidden).toBe(false);
    expect(items[2].hidden).toBe(true);
    expect(el.querySelector('[data-content-list-status]')?.textContent).toContain('3 of 3 results');
    expect(el.querySelector('[data-content-list-status]')?.textContent).toContain('Page 1 of 2');

    // Navigate to page 2
    const pager = el.querySelector('cms-pagination')!;
    pager.dispatchEvent(new CustomEvent('cms-page-change', { detail: { page: 2 }, bubbles: true }));
    await el.updateComplete;

    expect(items[0].hidden).toBe(true);
    expect(items[1].hidden).toBe(true);
    expect(items[2].hidden).toBe(false);

    // Filter by security -> 2 matching items on page 1
    select.value = 'security';
    select.dispatchEvent(new Event('change', { bubbles: true }));
    await el.updateComplete;

    expect(items[0].hidden).toBe(false);
    expect(items[1].hidden).toBe(true);
    expect(items[2].hidden).toBe(false);
    expect(el.querySelector('[data-content-list-status]')?.textContent).toContain('2 of 3 results');

    const resetBtn = el.querySelector('[data-content-list-reset]') as HTMLButtonElement;
    expect(resetBtn.hidden).toBe(false);
    resetBtn.click();
    await el.updateComplete;

    expect(select.value).toBe('');
    expect(resetBtn.hidden).toBe(true);
    expect(el.querySelector('[data-content-list-status]')?.textContent).toContain('3 of 3 results');
  });
});
