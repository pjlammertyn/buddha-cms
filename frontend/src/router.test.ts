import { describe, expect, it, vi } from 'vitest';
import { clearCache, isExcludedPath, navigating, pageTitle, shouldInterceptLink } from './router';

function makeAnchor(href: string, attrs: Record<string, string> = {}): HTMLAnchorElement {
  const a = document.createElement('a');
  a.setAttribute('href', href);
  for (const [k, v] of Object.entries(attrs)) {
    a.setAttribute(k, v);
  }
  document.body.appendChild(a);
  return a;
}

describe('router', () => {
  it('excludes CMS, API, static, auth, and logout prefixes', () => {
    expect(isExcludedPath('/admin')).toBe(true);
    expect(isExcludedPath('/admin/edit/page')).toBe(true);
    expect(isExcludedPath('/api')).toBe(true);
    expect(isExcludedPath('/api/forms/contact')).toBe(true);
    expect(isExcludedPath('/static/main.js')).toBe(true);
    expect(isExcludedPath('/auth/login')).toBe(true);
    expect(isExcludedPath('/logout')).toBe(true);

    expect(isExcludedPath('/about/')).toBe(false);
    expect(isExcludedPath('/admin-guide/')).toBe(false);
    expect(isExcludedPath('/services/')).toBe(false);
  });

  it('intercepts only safe same-origin navigations', () => {
    const loc = new URL('/start/', window.location.origin) as unknown as Location;
    const expectedAbout = new URL('/about/', window.location.origin).href;

    expect(shouldInterceptLink(makeAnchor('/about/'), loc)?.href).toBe(expectedAbout);
    expect(shouldInterceptLink(makeAnchor('https://other.example/about/'), loc)).toBeNull();
    expect(shouldInterceptLink(makeAnchor('/about/', { target: '_blank' }), loc)).toBeNull();
    expect(shouldInterceptLink(makeAnchor('/file.pdf', { download: '' }), loc)).toBeNull();
    expect(shouldInterceptLink(makeAnchor('/about/', { 'data-no-router': '' }), loc)).toBeNull();
    expect(shouldInterceptLink(makeAnchor('/admin/'), loc)).toBeNull();
    expect(shouldInterceptLink(makeAnchor('/start/#section'), loc)).toBeNull();

    const wrapper = document.createElement('div');
    wrapper.setAttribute('data-no-router', '');
    const child = document.createElement('a');
    child.setAttribute('href', '/about/');
    wrapper.appendChild(child);
    document.body.appendChild(wrapper);
    expect(shouldInterceptLink(child, loc)).toBeNull();
  });

  it('supports reactive subscriptions and clearCache without throwing', () => {
    const listener = vi.fn();
    const unsub = navigating.subscribe(listener);

    navigating.set(true);
    navigating.set(true);
    navigating.set(false);
    unsub();
    navigating.set(true);
    navigating.set(false);

    expect(listener).toHaveBeenCalledTimes(2);
    expect(listener).toHaveBeenNthCalledWith(1, true);
    expect(listener).toHaveBeenNthCalledWith(2, false);

    pageTitle.set('Test Title');
    expect(pageTitle.get()).toBe('Test Title');
    expect(() => clearCache()).not.toThrow();
  });
});
