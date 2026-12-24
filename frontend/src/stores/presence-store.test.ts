import { beforeEach, describe, expect, it, vi } from 'vitest';
import { authSignal } from '../stores/cms-store';
import {
  _resetPresenceStoreForTests,
  announcePresence,
  ensurePresenceConnected,
  getClientId,
  getOtherLock,
  getOtherPresence,
  subscribeLockTaken,
  subscribeResourceUpdates,
} from './presence-store';

class FakeEventSource {
  static last: FakeEventSource | null = null;
  url: string;
  listeners = new Map<string, Array<(ev: MessageEvent) => void>>();
  closed = false;

  constructor(url: string) {
    this.url = url;
    FakeEventSource.last = this;
  }

  addEventListener(type: string, cb: (ev: MessageEvent) => void) {
    const arr = this.listeners.get(type) ?? [];
    arr.push(cb);
    this.listeners.set(type, arr);
  }

  emit(type: string, data?: unknown) {
    const ev = { data: data === undefined ? '' : JSON.stringify(data) } as MessageEvent;
    for (const cb of this.listeners.get(type) ?? []) {
      cb(ev);
    }
  }

  close() {
    this.closed = true;
  }
}

describe('presence-store', () => {
  beforeEach(() => {
    _resetPresenceStoreForTests();
    FakeEventSource.last = null;
    vi.stubGlobal('EventSource', FakeEventSource);
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(new Response(JSON.stringify({ ok: true, lock: null }), { status: 200 })),
    );
    authSignal.set({
      enabled: true,
      authenticated: true,
      user: { sub: 'alice-sub', name: 'Alice', email: 'alice@example.com' },
    });
  });

  it('tracks snapshot, filters out self, and flags same user in another tab', () => {
    ensurePresenceConnected();
    const es = FakeEventSource.last!;
    const myId = getClientId();

    es.emit('snapshot', {
      presence: {
        'entity:page/home-en': [
          { client_id: myId, user_id: 'alice-sub', name: 'Alice', resource: 'entity:page/home-en', mode: 'viewing', since: '2026-12-24T16:00:00Z' },
          { client_id: 'other-tab', user_id: 'alice-sub', name: 'Alice', resource: 'entity:page/home-en', mode: 'editing', since: '2026-12-24T16:00:00Z' },
          { client_id: 'bob-tab', user_id: 'bob-sub', name: 'Bob', resource: 'entity:page/home-en', mode: 'viewing', since: '2026-12-24T16:00:00Z' },
        ],
      },
      locks: {
        'entity:page/home-en': {
          resource: 'entity:page/home-en',
          holder_client_id: 'other-tab',
          holder_user_id: 'alice-sub',
          holder_name: 'Alice',
          acquired_at: '2026-12-24T16:00:00Z',
          expires_at: '2026-12-24T16:01:00Z',
        },
      },
    });

    const others = getOtherPresence('entity:page/home-en');
    expect(others).toHaveLength(2);
    expect(others.find((o) => o.client_id === 'other-tab')?.isSameUser).toBe(true);
    expect(others.find((o) => o.client_id === 'bob-tab')?.isSameUser).toBe(false);
    expect(getOtherLock('entity:page/home-en')?.holder_client_id).toBe('other-tab');
  });

  it('re-announces active resource on SSE open reconnect and dispatches updates/takeover', async () => {
    const fetchMock = vi.mocked(fetch);
    const updates: Array<{ resource: string; sha?: string }> = [];
    const takens: Array<{ by_name: string }> = [];
    subscribeResourceUpdates((ev) => updates.push(ev));
    subscribeLockTaken((ev) => takens.push(ev));

    await announcePresence({ resource: 'entity:page/home-en', mode: 'editing', dirty: true });
    expect(fetchMock).toHaveBeenCalledTimes(1);

    const es = FakeEventSource.last!;
    es.emit('open');
    expect(fetchMock).toHaveBeenCalledTimes(2);

    es.emit('resource_updated', { resource: 'entity:page/home-en', sha: 'sha-9', source: 'ui', updated_at: '2026-12-24T16:05:00Z' });
    expect(updates).toHaveLength(1);
    expect(updates[0].sha).toBe('sha-9');

    es.emit('lock_taken', {
      resource: 'entity:page/home-en',
      by_name: 'Bob',
      by_user_id: 'bob-sub',
      lock: {
        resource: 'entity:page/home-en',
        holder_client_id: 'bob-tab',
        holder_user_id: 'bob-sub',
        holder_name: 'Bob',
        acquired_at: '2026-12-24T16:05:00Z',
        expires_at: '2026-12-24T16:06:00Z',
      },
    });
    expect(takens).toHaveLength(1);
    expect(takens[0].by_name).toBe('Bob');
  });
});
