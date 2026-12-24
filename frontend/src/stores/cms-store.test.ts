import { describe, expect, it, vi, beforeEach } from 'vitest';
import {
  authSignal,
  componentsSignal,
  componentTemplatesSignal,
  defaultLanguageSignal,
  diffSignal,
  entitiesByTypeSignal,
  languagesSignal,
  linkablePagesSignal,
  publishScheduleSignal,
  refreshAuth,
  refreshDiff,
  refreshPublishSchedule,
  refreshSchemas,
  schemasSignal,
} from './cms-store';

describe('cms-store', () => {
  beforeEach(() => {
    authSignal.set(null);
    schemasSignal.set([]);
    componentsSignal.set([]);
    componentTemplatesSignal.set({});
    entitiesByTypeSignal.set({});
    languagesSignal.set(['nl', 'fr', 'en']);
    defaultLanguageSignal.set('nl');
    linkablePagesSignal.set([]);
    diffSignal.set(null);
    publishScheduleSignal.set(null);
  });

  it('refreshAuth updates authSignal on ok response and ignores errors', async () => {
    const authPayload = { enabled: true, authenticated: true, user: { sub: 'u1', name: 'Alice' } };
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValueOnce(new Response(JSON.stringify(authPayload), { status: 200 })),
    );
    await refreshAuth();
    expect(authSignal.get()).toEqual(authPayload);

    vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(new Response('denied', { status: 403 })));
    await refreshAuth();
    expect(authSignal.get()).toEqual(authPayload);
  });

  it('refreshSchemas populates all schema, component, entity, language, and link signals', async () => {
    const payload = {
      schemas: [{ name: 'page', folder: 'content/pages', fields: [] }],
      components: [{ name: 'hero', fields: [] }],
      component_templates: { hero: '<h1>{{.title}}</h1>' },
      entities: { page: [{ value: 'about', label: 'About', route: '/about/' }] },
      languages: ['en', 'de'],
      default_language: 'en',
      links: [{ value: '/about/', label: 'About' }],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValueOnce(new Response(JSON.stringify(payload), { status: 200 })),
    );

    await refreshSchemas();

    expect(schemasSignal.get()).toEqual(payload.schemas);
    expect(componentsSignal.get()).toEqual(payload.components);
    expect(componentTemplatesSignal.get()).toEqual(payload.component_templates);
    expect(entitiesByTypeSignal.get()).toEqual(payload.entities);
    expect(languagesSignal.get()).toEqual(['en', 'de']);
    expect(defaultLanguageSignal.get()).toBe('en');
    expect(linkablePagesSignal.get()).toEqual(payload.links);
  });

  it('refreshDiff updates diffSignal on ok response and leaves prior value on failure', async () => {
    const diffPayload = {
      base_branch: 'live',
      head_branch: 'draft',
      ahead_by: 1,
      files: [{ path: 'content/pages/about.md', status: 'modified', additions: 2, deletions: 1, patch: '+hi' }],
    };
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValueOnce(new Response(JSON.stringify(diffPayload), { status: 200 })),
    );
    await refreshDiff();
    expect(diffSignal.get()).toEqual(diffPayload);

    vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(new Response('err', { status: 500 })));
    await refreshDiff();
    expect(diffSignal.get()).toEqual(diffPayload);
  });

  it('refreshPublishSchedule updates publishScheduleSignal on ok response and leaves prior value on failure', async () => {
    const schedPayload = {
      active: true,
      status: 'scheduled' as const,
      publish_at: '2026-12-25T10:00:00Z',
      title: 'Holiday release',
    };
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValueOnce(new Response(JSON.stringify(schedPayload), { status: 200 })),
    );
    await refreshPublishSchedule();
    expect(publishScheduleSignal.get()).toEqual(schedPayload);

    vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(new Response('err', { status: 500 })));
    await refreshPublishSchedule();
    expect(publishScheduleSignal.get()).toEqual(schedPayload);
  });
});
