import { signal } from '@lit-labs/signals';
import { authSignal } from './cms-store';

export interface PresenceEntry {
  client_id: string;
  user_id: string;
  name: string;
  email?: string;
  resource: string;
  field?: string;
  mode: 'viewing' | 'editing';
  dirty?: boolean;
  since: string;
  isSameUser?: boolean;
}

export interface ResourceLock {
  resource: string;
  holder_client_id: string;
  holder_user_id: string;
  holder_name: string;
  holder_email?: string;
  acquired_at: string;
  expires_at: string;
}

export interface ResourceUpdateEvent {
  resource: string;
  sha?: string;
  author?: string;
  source: string;
  deleted?: boolean;
  updated_at: string;
}

export interface LockTakenEvent {
  resource: string;
  by_name: string;
  by_email?: string;
  by_user_id: string;
  lock: ResourceLock;
}

export interface AnnouncePresenceOptions {
  resource: string;
  field?: string;
  mode?: 'viewing' | 'editing';
  dirty?: boolean;
}

const HEARTBEAT_MS = 20_000;
const DEV_NAME_KEY = 'cms_presence_name';

export const presenceByResourceSignal = signal<Map<string, PresenceEntry[]>>(new Map());
export const lockByResourceSignal = signal<Map<string, ResourceLock>>(new Map());
export const presenceConnectedSignal = signal<boolean>(false);

let cachedClientId: string | null = null;
let cachedDevName: string | null = null;
let eventSource: EventSource | null = null;
let heartbeatTimer: number | null = null;
let lifecycleInstalled = false;
let currentAnnouncement: AnnouncePresenceOptions | null = null;

const updateListeners = new Set<(evt: ResourceUpdateEvent) => void>();
const lockTakenListeners = new Set<(evt: LockTakenEvent) => void>();

function generateId(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  return `tab-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

export function getClientId(): string {
  if (!cachedClientId) {
    cachedClientId = generateId();
  }
  return cachedClientId;
}

export function getDevDisplayName(): string {
  if (cachedDevName) return cachedDevName;
  if (typeof window !== 'undefined') {
    try {
      const existing = window.sessionStorage.getItem(DEV_NAME_KEY);
      if (existing && existing.trim()) {
        cachedDevName = existing.trim();
        return cachedDevName;
      }
      const short = getClientId().replace(/[^a-zA-Z0-9]/g, '').slice(0, 4).toLowerCase() || '1';
      const generated = `Editor #${short}`;
      window.sessionStorage.setItem(DEV_NAME_KEY, generated);
      cachedDevName = generated;
      return cachedDevName;
    } catch {
      // ignore storage errors
    }
  }
  cachedDevName = 'Editor';
  return cachedDevName;
}

function isSameAuthUser(entry: PresenceEntry): boolean {
  const auth = authSignal.get();
  if (!auth?.enabled || !auth.user) return false;
  const sub = (auth.user.sub || '').trim();
  const email = (auth.user.email || '').trim().toLowerCase();
  if (sub && entry.user_id === sub) return true;
  if (email && (entry.email || '').trim().toLowerCase() === email) return true;
  return false;
}

export function getOtherPresence(resource: string): PresenceEntry[] {
  if (!resource) return [];
  const entries = presenceByResourceSignal.get().get(resource) ?? [];
  const myId = getClientId();
  return entries
    .filter((e) => e.client_id !== myId)
    .map((e) => ({ ...e, isSameUser: isSameAuthUser(e) }));
}

export function getOtherLock(resource: string): ResourceLock | null {
  if (!resource) return null;
  const lock = lockByResourceSignal.get().get(resource);
  if (!lock) return null;
  if (lock.holder_client_id === getClientId()) return null;
  return lock;
}

function applySnapshot(data: {
  presence?: Record<string, PresenceEntry[]>;
  locks?: Record<string, ResourceLock>;
}) {
  const nextPresence = new Map<string, PresenceEntry[]>();
  if (data.presence && typeof data.presence === 'object') {
    for (const [res, entries] of Object.entries(data.presence)) {
      if (Array.isArray(entries) && entries.length > 0) {
        nextPresence.set(res, entries);
      }
    }
  }
  const nextLocks = new Map<string, ResourceLock>();
  if (data.locks && typeof data.locks === 'object') {
    for (const [res, lock] of Object.entries(data.locks)) {
      if (lock && typeof lock === 'object') {
        nextLocks.set(res, lock);
      }
    }
  }
  presenceByResourceSignal.set(nextPresence);
  lockByResourceSignal.set(nextLocks);
}

function applyPresenceEvent(data: { resource?: string; entries?: PresenceEntry[] }) {
  const res = (data.resource || '').trim();
  if (!res) return;
  const next = new Map(presenceByResourceSignal.get());
  if (Array.isArray(data.entries) && data.entries.length > 0) {
    next.set(res, data.entries);
  } else {
    next.delete(res);
  }
  presenceByResourceSignal.set(next);
}

function applyLockEvent(data: { resource?: string; lock?: ResourceLock | null }) {
  const res = (data.resource || '').trim();
  if (!res) return;
  const next = new Map(lockByResourceSignal.get());
  if (data.lock && typeof data.lock === 'object') {
    next.set(res, data.lock);
  } else {
    next.delete(res);
  }
  lockByResourceSignal.set(next);
}

function parseSSEData<T>(ev: Event): T | null {
  try {
    const raw = (ev as MessageEvent).data;
    if (typeof raw !== 'string' || !raw) return null;
    return JSON.parse(raw) as T;
  } catch {
    return null;
  }
}

function handleVisibilityChange() {
  if (typeof document !== 'undefined' && document.visibilityState === 'visible' && currentAnnouncement) {
    void sendPresenceUpdate(currentAnnouncement);
  }
}

function handlePageHide() {
  if (currentAnnouncement) {
    leavePresence(currentAnnouncement.resource, true);
  }
}

function installLifecycleHooks() {
  if (lifecycleInstalled || typeof window === 'undefined') return;
  lifecycleInstalled = true;
  document.addEventListener('visibilitychange', handleVisibilityChange);
  window.addEventListener('pagehide', handlePageHide);
}

function startHeartbeat() {
  if (heartbeatTimer !== null || typeof window === 'undefined') return;
  heartbeatTimer = window.setInterval(() => {
    if (currentAnnouncement) {
      void sendPresenceUpdate(currentAnnouncement);
    }
  }, HEARTBEAT_MS);
}

function stopHeartbeat() {
  if (heartbeatTimer !== null && typeof window !== 'undefined') {
    window.clearInterval(heartbeatTimer);
    heartbeatTimer = null;
  }
}

export function ensurePresenceConnected(): void {
  if (typeof window === 'undefined' || typeof EventSource === 'undefined') return;
  installLifecycleHooks();
  if (eventSource) return;

  const url = `/api/admin/events?client_id=${encodeURIComponent(getClientId())}`;
  const es = new EventSource(url);
  eventSource = es;

  es.addEventListener('open', () => {
    presenceConnectedSignal.set(true);
    if (currentAnnouncement) {
      void sendPresenceUpdate(currentAnnouncement);
    }
  });

  es.addEventListener('error', () => {
    presenceConnectedSignal.set(false);
  });

  es.addEventListener('snapshot', (ev) => {
    const data = parseSSEData<{
      presence?: Record<string, PresenceEntry[]>;
      locks?: Record<string, ResourceLock>;
    }>(ev);
    if (data) applySnapshot(data);
  });

  es.addEventListener('presence', (ev) => {
    const data = parseSSEData<{ resource?: string; entries?: PresenceEntry[] }>(ev);
    if (data) applyPresenceEvent(data);
  });

  es.addEventListener('lock', (ev) => {
    const data = parseSSEData<{ resource?: string; lock?: ResourceLock | null }>(ev);
    if (data) applyLockEvent(data);
  });

  es.addEventListener('lock_taken', (ev) => {
    const data = parseSSEData<LockTakenEvent>(ev);
    if (!data) return;
    if (data.lock) {
      applyLockEvent({ resource: data.resource, lock: data.lock });
    }
    for (const cb of lockTakenListeners) {
      cb(data);
    }
  });

  es.addEventListener('resource_updated', (ev) => {
    const data = parseSSEData<ResourceUpdateEvent>(ev);
    if (!data) return;
    for (const cb of updateListeners) {
      cb(data);
    }
  });
}

async function sendPresenceUpdate(opts: AnnouncePresenceOptions): Promise<ResourceLock | null> {
  if (typeof fetch !== 'function') return null;
  try {
    const res = await fetch('/api/admin/presence', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        client_id: getClientId(),
        action: 'update',
        resource: opts.resource,
        field: opts.field || '',
        mode: opts.mode || (opts.dirty ? 'editing' : 'viewing'),
        dirty: Boolean(opts.dirty),
        display_name: getDevDisplayName(),
      }),
    });
    if (!res.ok) return null;
    const data = await res.json();
    const lock = (data?.lock as ResourceLock | null) ?? null;
    if (lock) {
      applyLockEvent({ resource: opts.resource, lock });
    }
    return lock;
  } catch {
    return null;
  }
}

export async function announcePresence(opts: AnnouncePresenceOptions): Promise<ResourceLock | null> {
  if (!opts.resource) return null;
  ensurePresenceConnected();
  currentAnnouncement = { ...opts };
  startHeartbeat();
  return sendPresenceUpdate(currentAnnouncement);
}

export function leavePresence(resource?: string, useBeacon = false): void {
  if (resource && currentAnnouncement && currentAnnouncement.resource !== resource) {
    return;
  }
  currentAnnouncement = null;
  stopHeartbeat();

  const body = JSON.stringify({
    client_id: getClientId(),
    action: 'leave',
    resource: resource || '',
  });

  if (useBeacon && typeof navigator !== 'undefined' && typeof navigator.sendBeacon === 'function') {
    const blob = new Blob([body], { type: 'application/json' });
    navigator.sendBeacon('/api/admin/presence', blob);
    return;
  }
  if (typeof fetch === 'function') {
    void fetch('/api/admin/presence', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body,
      keepalive: true,
    }).catch(() => {});
  }
}

export async function requestLockTakeover(resource: string): Promise<ResourceLock | null> {
  if (!resource || typeof fetch !== 'function') return null;
  ensurePresenceConnected();
  try {
    const res = await fetch('/api/admin/presence/takeover', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        client_id: getClientId(),
        resource,
        display_name: getDevDisplayName(),
      }),
    });
    if (!res.ok) return null;
    const data = await res.json();
    const lock = (data?.lock as ResourceLock | null) ?? null;
    if (lock) {
      applyLockEvent({ resource, lock });
      currentAnnouncement = {
        ...(currentAnnouncement ?? { resource }),
        resource,
        mode: 'editing',
      };
    }
    return lock;
  } catch {
    return null;
  }
}

export function subscribeResourceUpdates(cb: (evt: ResourceUpdateEvent) => void): () => void {
  updateListeners.add(cb);
  return () => {
    updateListeners.delete(cb);
  };
}

export function subscribeLockTaken(cb: (evt: LockTakenEvent) => void): () => void {
  lockTakenListeners.add(cb);
  return () => {
    lockTakenListeners.delete(cb);
  };
}

/** Test helper to reset module state between unit tests. */
export function _resetPresenceStoreForTests(): void {
  if (eventSource) {
    eventSource.close();
    eventSource = null;
  }
  stopHeartbeat();
  currentAnnouncement = null;
  cachedClientId = null;
  cachedDevName = null;
  updateListeners.clear();
  lockTakenListeners.clear();
  presenceByResourceSignal.set(new Map());
  lockByResourceSignal.set(new Map());
  presenceConnectedSignal.set(false);
}
