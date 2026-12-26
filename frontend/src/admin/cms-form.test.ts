import { describe, expect, it, vi, beforeEach } from 'vitest';
import {
  defaultLanguageSignal,
  languagesSignal,
  schemasSignal,
  type Schema,
} from '../stores/cms-store';
import { adminMessagesSignal } from '../stores/admin-i18n';
import { _resetPresenceStoreForTests } from '../stores/presence-store';
import './cms-form';
import type { CmsForm } from './cms-form';

const pageSchema: Schema = {
  name: 'page',
  label: 'Page',
  folder: 'content/pages',
  can_write: true,
  fields: [
    { name: 'lang', label: 'Language', type: 'select', required: true, options: [{ value: 'en', label: 'English' }] },
    { name: 'url', label: 'URL', type: 'text', required: true },
    { name: 'title', label: 'Title', type: 'text', required: true },
    { name: 'body', label: 'Body', type: 'markdown', required: true },
  ],
};

async function flush(el: CmsForm, ticks = 5): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise((r) => setTimeout(r, 10));
    await el.updateComplete;
  }
}

describe('cms-form optimistic concurrency', () => {
  beforeEach(() => {
    window.history.replaceState({}, '', '/admin/entities/page/edit/about?tab=all');
    schemasSignal.set([pageSchema]);
    languagesSignal.set(['en']);
    defaultLanguageSignal.set('en');
    adminMessagesSignal.set({
      'form.conflict_title': 'Conflict detected',
      'form.conflict_body': 'This document was modified by someone else.',
      'form.conflict_meta': 'Last updated by {author} on {date}',
      'form.conflict_reload': 'Reload latest version',
      'form.conflict_overwrite': 'Overwrite with my changes',
      'form.conflict_dismiss': 'Dismiss',
      'form.conflict_reloaded': 'Reloaded latest version',
      'form.raw_markdown': 'Raw Markdown',
    });
  });

  it('sends expected_sha and If-Match on edit and updates loadedSHA after save', async () => {
    const postCalls: Array<{ url: string; headers: Record<string, string>; body: Record<string, unknown> }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url === '/api/cms/schemas') {
          return new Response(JSON.stringify({ schemas: [pageSchema], languages: ['en'], default_language: 'en' }), { status: 200 });
        }
        if (url === '/api/review/diff') {
          return new Response(JSON.stringify({ base_branch: 'live', head_branch: 'draft', ahead_by: 0, files: [] }), { status: 200 });
        }
        if (url === '/api/cms/entities/page/about-en' && (!init?.method || init.method === 'GET')) {
          return new Response(
            JSON.stringify({
              frontmatter: { lang: 'en', url: '/about', title: 'About v1' },
              body: 'Body v1',
              sha: 'sha-1',
            }),
            { status: 200, headers: { ETag: '"sha-1"' } },
          );
        }
        if (url === '/api/cms/entities/page/about-en' && init?.method === 'POST') {
          postCalls.push({
            url,
            headers: (init.headers ?? {}) as Record<string, string>,
            body: JSON.parse(String(init.body)),
          });
          const nextSha = postCalls.length === 1 ? 'sha-2' : 'sha-3';
          return new Response(JSON.stringify({ path: 'content/pages/about.md', sha: nextSha }), {
            status: 200,
            headers: { ETag: `"${nextSha}"` },
          });
        }
        return new Response('{}', { status: 404 });
      }),
    );

    const el = document.createElement('cms-form') as CmsForm;
    el.setAttribute('type', 'page');
    el.setAttribute('slug', 'about');
    el.setAttribute('lang', 'en');
    document.body.appendChild(el);
    await flush(el);

    const titleInput = el.querySelector('#f-title') as HTMLInputElement;
    expect(titleInput.value).toBe('About v1');

    titleInput.value = 'About v2';
    titleInput.dispatchEvent(new Event('input', { bubbles: true }));
    await el.updateComplete;

    (el.querySelector('form') as HTMLFormElement).dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await flush(el);

    expect(postCalls[0].headers['If-Match']).toBe('"sha-1"');
    expect(postCalls[0].body.expected_sha).toBe('sha-1');

    // Second save must use updated sha-2
    titleInput.value = 'About v3';
    titleInput.dispatchEvent(new Event('input', { bubbles: true }));
    (el.querySelector('form') as HTMLFormElement).dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await flush(el);

    expect(postCalls[1].headers['If-Match']).toBe('"sha-2"');
    expect(postCalls[1].body.expected_sha).toBe('sha-2');
  });

  it('sends create_only and If-None-Match: * for new entities', async () => {
    let captured: { headers: Record<string, string>; body: Record<string, unknown> } | null = null;
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url === '/api/cms/schemas') {
          return new Response(JSON.stringify({ schemas: [pageSchema], languages: ['en'], default_language: 'en' }), { status: 200 });
        }
        if (url === '/api/review/diff') {
          return new Response(JSON.stringify({ base_branch: 'live', head_branch: 'draft', ahead_by: 0, files: [] }), { status: 200 });
        }
        if (url === '/api/admin/presence') {
          return new Response(JSON.stringify({ ok: true, lock: null }), { status: 200 });
        }
        if (init?.method === 'POST' && url.startsWith('/api/cms/entities/')) {
          captured = {
            headers: (init.headers ?? {}) as Record<string, string>,
            body: JSON.parse(String(init.body)),
          };
          return new Response(JSON.stringify({ path: 'content/pages/new-page-en.md', sha: 'sha-new' }), { status: 200 });
        }
        return new Response('{}', { status: 404 });
      }),
    );

    const el = document.createElement('cms-form') as CmsForm;
    el.setAttribute('type', 'page');
    el.setAttribute('lang', 'en');
    document.body.appendChild(el);
    await flush(el);

    const rawToggle = Array.from(el.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('Raw Markdown'),
    ) as HTMLButtonElement;
    rawToggle.click();
    await el.updateComplete;

    const urlInput = el.querySelector('#f-url') as HTMLInputElement;
    const titleInput = el.querySelector('#f-title') as HTMLInputElement;
    const bodyInput = el.querySelector('textarea#f-body') as HTMLTextAreaElement;

    urlInput.value = '/new-page';
    urlInput.dispatchEvent(new Event('input', { bubbles: true }));
    titleInput.value = 'New Page';
    titleInput.dispatchEvent(new Event('input', { bubbles: true }));
    bodyInput.value = 'Hello';
    bodyInput.dispatchEvent(new Event('input', { bubbles: true }));
    await el.updateComplete;

    (el.querySelector('form') as HTMLFormElement).dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await flush(el);

    expect(captured).not.toBeNull();
    expect(captured!.headers['If-None-Match']).toBe('*');
    expect(captured!.body.create_only).toBe(true);
    expect(captured!.body.expected_sha).toBeUndefined();
  });

  it('preserves edits on 409 Conflict and supports Dismiss, Overwrite, and Reload', async () => {
    let remoteTitle = 'About v1';
    let remoteSha = 'sha-1';
    let forceConflict = true;
    const postCalls: Array<{ headers: Record<string, string>; body: Record<string, unknown> }> = [];

    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url === '/api/cms/schemas') {
          return new Response(JSON.stringify({ schemas: [pageSchema], languages: ['en'], default_language: 'en' }), { status: 200 });
        }
        if (url === '/api/review/diff') {
          return new Response(JSON.stringify({ base_branch: 'live', head_branch: 'draft', ahead_by: 0, files: [] }), { status: 200 });
        }
        if (url === '/api/cms/entities/page/about-en' && (!init?.method || init.method === 'GET')) {
          return new Response(
            JSON.stringify({
              frontmatter: { lang: 'en', url: '/about', title: remoteTitle },
              body: 'Body v1',
              sha: remoteSha,
            }),
            { status: 200, headers: { ETag: `"${remoteSha}"` } },
          );
        }
        if (url === '/api/cms/entities/page/about-en' && init?.method === 'POST') {
          const body = JSON.parse(String(init.body));
          postCalls.push({ headers: (init.headers ?? {}) as Record<string, string>, body });
          if (forceConflict) {
            remoteTitle = 'Remote Alice Edit';
            remoteSha = 'sha-2';
            return new Response(
              JSON.stringify({
                conflict: true,
                error: 'Modified elsewhere',
                current_sha: 'sha-2',
                last_author: 'Alice',
                last_date: '2026-12-24',
              }),
              { status: 409 },
            );
          }
          remoteSha = 'sha-3';
          return new Response(JSON.stringify({ path: 'content/pages/about.md', sha: 'sha-3' }), { status: 200 });
        }
        return new Response('{}', { status: 404 });
      }),
    );

    const el = document.createElement('cms-form') as CmsForm;
    el.setAttribute('type', 'page');
    el.setAttribute('slug', 'about');
    el.setAttribute('lang', 'en');
    document.body.appendChild(el);
    await flush(el);

    const titleInput = el.querySelector('#f-title') as HTMLInputElement;
    titleInput.value = 'My Unsaved Edit';
    titleInput.dispatchEvent(new Event('input', { bubbles: true }));
    await el.updateComplete;

    // Trigger 409 conflict
    (el.querySelector('form') as HTMLFormElement).dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await flush(el);

    const alert = el.querySelector('.cms-conflict-alert');
    expect(alert).not.toBeNull();
    expect(alert?.textContent).toContain('Modified elsewhere');
    expect(alert?.textContent).toContain('Alice');
    expect((el.querySelector('#f-title') as HTMLInputElement).value).toBe('My Unsaved Edit');

    // Dismiss preserves edits and hides alert
    const dismissBtn = Array.from(el.querySelectorAll('.cms-conflict-alert button')).find((b) =>
      b.textContent?.includes('Dismiss'),
    ) as HTMLButtonElement;
    dismissBtn.click();
    await el.updateComplete;
    expect(el.querySelector('.cms-conflict-alert')).toBeNull();
    expect((el.querySelector('#f-title') as HTMLInputElement).value).toBe('My Unsaved Edit');

    // Re-trigger conflict, then Overwrite using current_sha (sha-2)
    (el.querySelector('form') as HTMLFormElement).dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await flush(el);
    forceConflict = false;
    const overwriteBtn = Array.from(el.querySelectorAll('.cms-conflict-alert button')).find((b) =>
      b.textContent?.includes('Overwrite'),
    ) as HTMLButtonElement;
    overwriteBtn.click();
    await flush(el);

    const overwriteCall = postCalls[postCalls.length - 1];
    expect(overwriteCall.headers['If-Match']).toBe('"sha-2"');
    expect(overwriteCall.body.expected_sha).toBe('sha-2');
    expect(el.querySelector('.cms-conflict-alert')).toBeNull();

    // Re-trigger conflict, then Reload latest version
    forceConflict = true;
    (el.querySelector('form') as HTMLFormElement).dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
    await flush(el);
    expect(el.querySelector('.cms-conflict-alert')).not.toBeNull();

    const reloadBtn = Array.from(el.querySelectorAll('.cms-conflict-alert button')).find((b) =>
      b.textContent?.includes('Reload'),
    ) as HTMLButtonElement;
    reloadBtn.click();
    await flush(el);

    expect(el.querySelector('.cms-conflict-alert')).toBeNull();
    expect((el.querySelector('#f-title') as HTMLInputElement).value).toBe('Remote Alice Edit');
  });

  it('auto-reloads clean forms on remote SSE update and smart-merges dirty forms', async () => {
    _resetPresenceStoreForTests();
    class FakeEventSource {
      static last: FakeEventSource | null = null;
      listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
      constructor() {
        FakeEventSource.last = this;
      }
      addEventListener(type: string, cb: (ev: MessageEvent) => void) {
        const list = this.listeners.get(type) ?? [];
        list.push(cb);
        this.listeners.set(type, list);
      }
      emit(type: string, data: unknown) {
        const ev = { data: JSON.stringify(data) } as MessageEvent;
        for (const cb of this.listeners.get(type) ?? []) cb(ev);
      }
      close() {}
    }
    vi.stubGlobal('EventSource', FakeEventSource);

    let remoteTitle = 'Initial Title';
    let remoteBody = 'Initial Body';
    let remoteSha = 'sha-1';

    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url === '/api/cms/schemas') {
          return new Response(JSON.stringify({ schemas: [pageSchema], languages: ['en'], default_language: 'en' }), { status: 200 });
        }
        if (url === '/api/admin/presence') {
          return new Response(JSON.stringify({ ok: true, lock: null }), { status: 200 });
        }
        if (url === '/api/cms/entities/page/about-en' && (!init?.method || init.method === 'GET')) {
          return new Response(
            JSON.stringify({
              frontmatter: { lang: 'en', url: '/about', title: remoteTitle },
              body: remoteBody,
              sha: remoteSha,
            }),
            { status: 200, headers: { ETag: `"${remoteSha}"` } },
          );
        }
        return new Response('{}', { status: 404 });
      }),
    );

    const el = document.createElement('cms-form') as CmsForm;
    el.setAttribute('type', 'page');
    el.setAttribute('slug', 'about');
    el.setAttribute('lang', 'en');
    document.body.appendChild(el);
    await flush(el);

    const es = FakeEventSource.last!;
    // 1. Clean form auto-reloads silently when remote update arrives
    remoteTitle = 'Remote Updated Clean';
    remoteSha = 'sha-2';
    es.emit('resource_updated', {
      resource: 'entity:page/about-en',
      sha: 'sha-2',
      author: 'Alice',
      source: 'ui',
      updated_at: '2026-12-24T16:10:00Z',
    });
    await flush(el);
    expect((el.querySelector('#f-title') as HTMLInputElement).value).toBe('Remote Updated Clean');
    expect(el.querySelector('.cms-conflict-alert')).toBeNull();

    // 2. Dirty form shows immediate conflict banner, then Smart merge combines non-overlapping body + title
    const titleInput = el.querySelector('#f-title') as HTMLInputElement;
    titleInput.value = 'Local Title Edit';
    titleInput.dispatchEvent(new Event('input', { bubbles: true }));
    await el.updateComplete;

    remoteBody = 'Remote Body Edit';
    remoteSha = 'sha-3';
    es.emit('resource_updated', {
      resource: 'entity:page/about-en',
      sha: 'sha-3',
      author: 'Bob',
      source: 'ui',
      updated_at: '2026-12-24T16:11:00Z',
    });
    await flush(el);
    expect(el.querySelector('.cms-conflict-alert')).not.toBeNull();

    const mergeBtn = el.querySelector('.cms-smart-merge-btn') as HTMLButtonElement;
    expect(mergeBtn).not.toBeNull();
    mergeBtn.click();
    await flush(el);

    expect(el.querySelector('.cms-conflict-alert')).toBeNull();
    expect((el.querySelector('#f-title') as HTMLInputElement).value).toBe('Local Title Edit');
    expect(el.bodyValue.get()).toBe('Remote Body Edit');
  });

  it('uses snapshot src URL in preview modal and opens preview_url without blob URLs', async () => {
    const openSpy = vi.spyOn(window, 'open').mockImplementation(() => null);
    const createObjURLSpy = vi.spyOn(URL, 'createObjectURL').mockImplementation(() => 'blob:should-not-happen');
    try {
      vi.stubGlobal(
        'fetch',
        vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
          if (url === '/api/cms/schemas') {
            return new Response(JSON.stringify({ schemas: [pageSchema], languages: ['en'], default_language: 'en' }), { status: 200 });
          }
          if (url === '/api/cms/entities/page/about-en' && (!init?.method || init.method === 'GET')) {
            return new Response(
              JSON.stringify({ frontmatter: { lang: 'en', url: '/about', title: 'About' }, body: 'Body', sha: 'sha-1' }),
              { status: 200 },
            );
          }
          if (url.endsWith('/preview') && init?.method === 'POST') {
            return new Response(
              JSON.stringify({
                ok: true,
                html: '<html><body><script>alert(1)</script></body></html>',
                route: '/about/',
                title: 'About',
                preview_url: 'https://preview-draft.example.com/_cms/preview/tok123',
                preview_frame_url: 'https://preview-draft.example.com/auth/preview-callback?code=c1',
              }),
              { status: 200 },
            );
          }
          return new Response('{}', { status: 404 });
        }),
      );

      const el = document.createElement('cms-form') as CmsForm;
      el.setAttribute('type', 'page');
      el.setAttribute('slug', 'about');
      el.setAttribute('lang', 'en');
      document.body.appendChild(el);
      await flush(el);

      await (el as unknown as { openLivePreview: () => Promise<void> }).openLivePreview();
      await flush(el);

      const iframe = el.querySelector('.cms-live-preview-frame') as HTMLIFrameElement;
      expect(iframe).not.toBeNull();
      expect(iframe.getAttribute('src')).toBe('https://preview-draft.example.com/auth/preview-callback?code=c1');
      expect(iframe.srcdoc).toBe('');

      (el as unknown as { openPreviewInNewTab: () => void }).openPreviewInNewTab();
      expect(openSpy).toHaveBeenCalledWith(
        'https://preview-draft.example.com/_cms/preview/tok123',
        '_blank',
        'noopener,noreferrer',
      );
      expect(createObjURLSpy).not.toHaveBeenCalled();
    } finally {
      openSpy.mockRestore();
      createObjURLSpy.mockRestore();
    }
  });

  it('sandboxes fallback srcdoc preview without allow-scripts or allow-same-origin', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockImplementation(async (url: string, init?: RequestInit) => {
        if (url === '/api/cms/schemas') {
          return new Response(JSON.stringify({ schemas: [pageSchema], languages: ['en'], default_language: 'en' }), { status: 200 });
        }
        if (url === '/api/cms/entities/page/about-en' && (!init?.method || init.method === 'GET')) {
          return new Response(
            JSON.stringify({ frontmatter: { lang: 'en', url: '/about', title: 'About' }, body: 'Body', sha: 'sha-1' }),
            { status: 200 },
          );
        }
        if (url.endsWith('/preview') && init?.method === 'POST') {
          return new Response(
            JSON.stringify({
              ok: true,
              html: '<html><body><p>Fallback</p></body></html>',
              route: '/about/',
              title: 'About',
            }),
            { status: 200 },
          );
        }
        return new Response('{}', { status: 404 });
      }),
    );

    const el = document.createElement('cms-form') as CmsForm;
    el.setAttribute('type', 'page');
    el.setAttribute('slug', 'about');
    el.setAttribute('lang', 'en');
    document.body.appendChild(el);
    await flush(el);

    await (el as unknown as { openLivePreview: () => Promise<void> }).openLivePreview();
    await flush(el);

    const iframe = el.querySelector('.cms-live-preview-frame') as HTMLIFrameElement;
    expect(iframe).not.toBeNull();
    const sandbox = iframe.getAttribute('sandbox') || '';
    expect(sandbox).not.toContain('allow-scripts');
    expect(sandbox).not.toContain('allow-same-origin');
    expect(iframe.srcdoc).toContain('Fallback');
  });
});
