export interface ReactiveValue<T> {
  get(): T;
  set(value: T): void;
  subscribe(listener: (value: T) => void): () => void;
}

function createReactiveValue<T>(initial: T): ReactiveValue<T> {
  let value = initial;
  const listeners = new Set<(value: T) => void>();
  return {
    get: () => value,
    set: (next: T) => {
      if (Object.is(value, next)) return;
      value = next;
      for (const listener of listeners) {
        listener(value);
      }
    },
    subscribe: (listener: (value: T) => void) => {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

export const currentUrl = createReactiveValue<URL>(new URL(location.href));
export const navigating = createReactiveValue<boolean>(false);
export const pageTitle = createReactiveValue<string>(document.title);

export interface RouterOptions {
  /** Called after the DOM swap completes so page islands can be hydrated. */
  onAfterSwap?: (url: URL) => void;
}

interface CacheEntry {
  html: string;
  finalUrl: string;
}

type DpuDocument = Document & {
  parseHTMLUnsafe?: (input: string) => Document;
  patchAll?: () => WritableStream<string>;
};

type DpuElement = Element & {
  moveBefore?: (node: Node, child: Node | null) => void;
  setHTMLUnsafe?: (html: string) => void;
};

const SEO_SELECTOR =
  'title, meta[name]:not([name=viewport]), meta[property], ' +
  'link[rel=canonical], link[rel=alternate], script[type="application/ld+json"]';

const EXCLUDED_PATH_PREFIXES = ['/admin', '/api', '/static', '/auth', '/logout'];
const MAX_CACHE_ENTRIES = 20;
const STYLESHEET_LOAD_TIMEOUT_MS = 1500;

const cache = new Map<string, CacheEntry>();
let activeController: AbortController | null = null;
let navSeq = 0;
let afterSwapCallback: ((url: URL) => void) | undefined;
let initialized = false;

export function clearCache(): void {
  cache.clear();
}

function cacheSet(key: string, entry: CacheEntry): void {
  if (cache.has(key)) {
    cache.delete(key);
  } else if (cache.size >= MAX_CACHE_ENTRIES) {
    const oldestKey = cache.keys().next().value;
    if (oldestKey !== undefined) {
      cache.delete(oldestKey);
    }
  }
  cache.set(key, entry);
}

export function isExcludedPath(pathname: string): boolean {
  return EXCLUDED_PATH_PREFIXES.some(
    (prefix) => pathname === prefix || pathname.startsWith(`${prefix}/`),
  );
}

export function shouldInterceptLink(
  anchor: HTMLAnchorElement,
  currentLocation: Location = location,
): URL | null {
  if (
    (anchor.target && anchor.target !== '_self') ||
    anchor.hasAttribute('download') ||
    anchor.hasAttribute('data-no-router') ||
    anchor.closest('[data-no-router]')
  ) {
    return null;
  }

  let url: URL;
  try {
    url = new URL(anchor.href, currentLocation.href);
  } catch {
    return null;
  }

  if (url.origin !== currentLocation.origin) return null;
  if (url.protocol !== 'http:' && url.protocol !== 'https:') return null;
  if (isExcludedPath(url.pathname)) return null;
  if (
    url.pathname === currentLocation.pathname &&
    url.search === currentLocation.search &&
    url.hash
  ) {
    return null;
  }

  return url;
}

export function parseHTMLDocument(html: string): Document {
  const docCtor = Document as unknown as {
    parseHTMLUnsafe?: (input: string) => Document;
  };
  if (typeof docCtor.parseHTMLUnsafe === 'function') {
    return docCtor.parseHTMLUnsafe(html);
  }
  return new DOMParser().parseFromString(html, 'text/html');
}

function mergeHead(nextDoc: Document): Promise<void> {
  // Sync <html> lang and theme attributes
  const nextLang = nextDoc.documentElement.getAttribute('lang');
  if (nextLang) {
    document.documentElement.setAttribute('lang', nextLang);
  }
  const nextTheme = nextDoc.documentElement.getAttribute('data-theme');
  if (nextTheme) {
    document.documentElement.setAttribute('data-theme', nextTheme);
  }

  // Replace SEO & structured data tags
  document.head.querySelectorAll(SEO_SELECTOR).forEach((el) => el.remove());
  nextDoc.head.querySelectorAll(SEO_SELECTOR).forEach((el) => {
    document.head.append(el.cloneNode(true));
  });

  // Replace template-scoped <style data-scoped> blocks
  document.head.querySelectorAll('style[data-scoped]').forEach((el) => el.remove());
  nextDoc.head.querySelectorAll('style[data-scoped]').forEach((el) => {
    document.head.append(el.cloneNode(true));
  });

  // Append any newly required stylesheets and wait briefly for them to load to avoid FOUC
  const pendingStyles: Promise<void>[] = [];
  nextDoc.head.querySelectorAll('link[rel="stylesheet"][href]').forEach((el) => {
    const href = el.getAttribute('href');
    if (!href) return;
    if (document.head.querySelector(`link[rel="stylesheet"][href="${CSS.escape(href)}"]`)) {
      return;
    }
    const copy = document.createElement('link');
    for (const attr of Array.from(el.attributes)) {
      copy.setAttribute(attr.name, attr.value);
    }
    const loaded = new Promise<void>((resolve) => {
      const timer = window.setTimeout(resolve, STYLESHEET_LOAD_TIMEOUT_MS);
      const done = () => {
        window.clearTimeout(timer);
        resolve();
      };
      copy.addEventListener('load', done, { once: true });
      copy.addEventListener('error', done, { once: true });
    });
    document.head.append(copy);
    pendingStyles.push(loaded);
  });

  // Append any new external scripts in <head>
  nextDoc.head.querySelectorAll('script[src]').forEach((el) => {
    const src = el.getAttribute('src');
    if (!src) return;
    if (document.head.querySelector(`script[src="${CSS.escape(src)}"]`)) return;
    const copy = document.createElement('script');
    for (const attr of Array.from(el.attributes)) {
      copy.setAttribute(attr.name, attr.value);
    }
    document.head.append(copy);
  });

  if (pendingStyles.length === 0) return Promise.resolve();
  return Promise.all(pendingStyles).then(() => undefined);
}

function syncBodyAttributes(nextBody: HTMLElement): void {
  for (const attr of Array.from(document.body.attributes)) {
    if (!nextBody.hasAttribute(attr.name)) {
      document.body.removeAttribute(attr.name);
    }
  }
  for (const attr of Array.from(nextBody.attributes)) {
    if (document.body.getAttribute(attr.name) !== attr.value) {
      document.body.setAttribute(attr.name, attr.value);
    }
  }
}

function stripBodyScripts(nextBody: HTMLElement): void {
  nextBody.querySelectorAll('script').forEach((s) => s.remove());
}

function collectPersistedElements(root: ParentNode): Map<string, Element> {
  const map = new Map<string, Element>();
  root.querySelectorAll('[data-persist]').forEach((el) => {
    const key = el.getAttribute('data-persist')?.trim();
    if (key && !map.has(key)) {
      map.set(key, el);
    }
  });
  return map;
}

/**
 * Attempts to patch document.body via Chrome's Declarative Partial Updates
 * (`document.patchAll()` + `<template patchfor>`) when available.
 * Returns true if the patch succeeded; otherwise false so the caller falls back.
 */
async function tryDeclarativePartialUpdate(nextBodyHTML: string): Promise<boolean> {
  const dpuDoc = document as DpuDocument;
  if (typeof dpuDoc.patchAll !== 'function') {
    return false;
  }

  const originalId = document.body.id;
  const targetId = originalId || '__cms_router_body';
  if (!originalId) {
    document.body.id = targetId;
  }

  try {
    const stream = dpuDoc.patchAll();
    const writer = stream.getWriter();
    await writer.write(`<template patchfor="${targetId}">${nextBodyHTML}</template>`);
    await writer.close();
    return true;
  } catch {
    return false;
  } finally {
    if (!originalId && document.body.id === targetId) {
      document.body.removeAttribute('id');
    }
  }
}

function replacePersistedWithSlots(
  root: ParentNode,
  keys: Set<string>,
): void {
  for (const key of keys) {
    const fresh = root.querySelector(`[data-persist="${CSS.escape(key)}"]`);
    if (fresh) {
      const slot = document.createElement('span');
      slot.hidden = true;
      slot.setAttribute('data-router-persist-slot', key);
      fresh.replaceWith(slot);
    }
  }
}

/**
 * Swaps document.body content with `nextBody` while preserving any live
 * `[data-persist]` elements across navigations.
 *
 * Strategy order:
 * 1. Atomic `moveBefore()` in-place swap when `[data-persist]` elements exist
 *    and `Element.prototype.moveBefore` is supported — keeps persisted nodes
 *    connected so custom element lifecycle, focus, animations, and iframes
 *    survive without reset.
 * 2. Declarative Partial Updates (`document.patchAll()` or `setHTMLUnsafe()`)
 *    when available.
 * 3. Standard DOM `adoptNode` + `replaceWith` fallback.
 */
async function swapBody(nextBody: HTMLElement): Promise<void> {
  stripBodyScripts(nextBody);

  const livePersisted = collectPersistedElements(document.body);
  const matchingKeys = new Set<string>();
  for (const key of livePersisted.keys()) {
    if (nextBody.querySelector(`[data-persist="${CSS.escape(key)}"]`)) {
      matchingKeys.add(key);
    }
  }

  const bodyWithMove = document.body as DpuElement;
  const supportsMoveBefore = typeof bodyWithMove.moveBefore === 'function';

  // Strategy 1: Atomic in-place swap using moveBefore() for connected persistence
  if (matchingKeys.size > 0 && supportsMoveBefore) {
    syncBodyAttributes(nextBody);

    // Replace matching [data-persist] elements in nextBody with inert slots
    // BEFORE inserting into document.body so fresh custom elements never mount.
    replacePersistedWithSlots(nextBody, matchingKeys);

    const parked = new Set<Node>();
    for (const key of matchingKeys) {
      const el = livePersisted.get(key);
      if (el) {
        bodyWithMove.moveBefore!(el, null);
        parked.add(el);
      }
    }

    // Remove all non-parked children of document.body
    for (const child of Array.from(document.body.childNodes)) {
      if (!parked.has(child)) {
        child.remove();
      }
    }

    // Insert the new body's children before the parked persisted elements
    const frag = document.createDocumentFragment();
    while (nextBody.firstChild) {
      frag.appendChild(document.adoptNode(nextBody.firstChild));
    }
    const firstParked = document.body.firstChild;
    document.body.insertBefore(frag, firstParked);

    // Atomically move each parked element into its inert slot and remove the slot
    for (const key of matchingKeys) {
      const oldEl = livePersisted.get(key);
      if (!oldEl) continue;
      const slot = document.body.querySelector(
        `[data-router-persist-slot="${CSS.escape(key)}"]`,
      );
      if (slot && slot.parentNode) {
        const parent = slot.parentNode as DpuElement;
        if (typeof parent.moveBefore === 'function') {
          parent.moveBefore(oldEl, slot);
        } else {
          slot.parentNode.insertBefore(oldEl, slot);
        }
        slot.remove();
      }
    }
    return;
  }

  // Strategy 2: Declarative Partial Updates (patchAll or setHTMLUnsafe)
  const detachedPersisted = new Map<string, Element>();
  for (const key of matchingKeys) {
    const el = livePersisted.get(key);
    if (el) {
      el.remove();
      detachedPersisted.set(key, el);
    }
  }

  if (matchingKeys.size > 0) {
    replacePersistedWithSlots(nextBody, matchingKeys);
  }

  const reattachPersisted = () => {
    for (const [key, oldEl] of detachedPersisted) {
      const slot = document.body.querySelector(
        `[data-router-persist-slot="${CSS.escape(key)}"]`,
      );
      if (slot) {
        slot.replaceWith(oldEl);
      }
    }
  };

  syncBodyAttributes(nextBody);

  const nextHTML = nextBody.innerHTML;
  if (await tryDeclarativePartialUpdate(nextHTML)) {
    reattachPersisted();
    return;
  }

  if (typeof bodyWithMove.setHTMLUnsafe === 'function') {
    bodyWithMove.setHTMLUnsafe(nextHTML);
    reattachPersisted();
    return;
  }

  // Strategy 3: Standard DOM adoptNode + replaceWith fallback
  const adoptedBody = document.adoptNode(nextBody);
  for (const [key, oldEl] of detachedPersisted) {
    const slot = adoptedBody.querySelector(
      `[data-router-persist-slot="${CSS.escape(key)}"]`,
    );
    if (slot) {
      slot.replaceWith(oldEl);
    }
  }
  document.body.replaceWith(adoptedBody);
}

function restoreScrollAndFocus(finalUrl: URL): void {
  if (finalUrl.hash) {
    const targetId = decodeURIComponent(finalUrl.hash.slice(1));
    const hashTarget = document.getElementById(targetId);
    if (hashTarget) {
      hashTarget.scrollIntoView();
      if (!hashTarget.hasAttribute('tabindex')) {
        hashTarget.setAttribute('tabindex', '-1');
      }
      hashTarget.focus({ preventScroll: true });
      return;
    }
  }

  window.scrollTo(0, 0);
  const main = document.getElementById('main-content') as HTMLElement | null;
  if (main) {
    main.focus({ preventScroll: true });
  }
}

async function load(url: URL, signal?: AbortSignal): Promise<CacheEntry | null> {
  const cached = cache.get(url.href);
  if (cached) return cached;

  const res = await fetch(url.href, {
    headers: { 'X-Nav': '1' },
    signal,
  });
  if (!res.ok) return null;
  const contentType = res.headers.get('content-type') || '';
  if (!contentType.includes('text/html')) return null;

  const html = await res.text();
  const entry: CacheEntry = { html, finalUrl: res.url || url.href };
  cacheSet(url.href, entry);
  if (entry.finalUrl !== url.href) {
    cacheSet(entry.finalUrl, entry);
  }
  return entry;
}

export async function prefetch(urlInput: string | URL): Promise<void> {
  const url = new URL(urlInput.toString(), location.href);
  if (url.origin !== location.origin || isExcludedPath(url.pathname)) return;
  if (cache.has(url.href)) return;
  try {
    await load(url);
  } catch {
    // Ignore prefetch failures
  }
}

export async function navigate(
  urlInput: string | URL,
  { push = true }: { push?: boolean } = {},
): Promise<void> {
  const url = new URL(urlInput.toString(), location.href);
  if (url.origin !== location.origin || isExcludedPath(url.pathname)) {
    location.assign(url.href);
    return;
  }

  activeController?.abort();
  const controller = new AbortController();
  activeController = controller;
  const seq = ++navSeq;

  navigating.set(true);
  try {
    const entry = await load(url, controller.signal);
    if (seq !== navSeq) return;
    if (!entry) {
      location.assign(url.href);
      return;
    }

    const doc = parseHTMLDocument(entry.html);
    if (!doc.body) {
      location.assign(url.href);
      return;
    }

    const finalUrl = new URL(entry.finalUrl, location.href);
    await mergeHead(doc);
    if (seq !== navSeq) return;

    const performSwap = async () => {
      await swapBody(doc.body);
      if (push) {
        history.pushState({}, '', finalUrl.href);
      }
      currentUrl.set(finalUrl);
      pageTitle.set(doc.title);
      afterSwapCallback?.(finalUrl);
      window.dispatchEvent(
        new CustomEvent('cms:navigate', {
          detail: { url: finalUrl, title: doc.title },
        }),
      );
    };

    const startVT = (
      document as Document & {
        startViewTransition?: (cb: () => Promise<void> | void) => {
          updateCallbackDone: Promise<void>;
          finished: Promise<void>;
        };
      }
    ).startViewTransition;

    if (typeof startVT === 'function') {
      const transition = startVT.call(document, performSwap);
      await transition.updateCallbackDone;
      transition.finished.finally(() => {
        if (seq === navSeq) {
          restoreScrollAndFocus(finalUrl);
        }
      });
    } else {
      await performSwap();
      restoreScrollAndFocus(finalUrl);
    }
  } catch (err) {
    if (controller.signal.aborted || seq !== navSeq) return;
    location.assign(url.href);
  } finally {
    if (seq === navSeq) {
      navigating.set(false);
    }
  }
}

export function initRouter(options: RouterOptions = {}): () => void {
  afterSwapCallback = options.onAfterSwap;
  if (initialized) {
    return () => {
      afterSwapCallback = undefined;
    };
  }
  initialized = true;

  const onClick = (e: MouseEvent) => {
    if (
      e.defaultPrevented ||
      e.button !== 0 ||
      e.metaKey ||
      e.ctrlKey ||
      e.shiftKey ||
      e.altKey
    ) {
      return;
    }
    const target = e.target as Element | null;
    const anchor = target?.closest?.('a[href]') as HTMLAnchorElement | null;
    if (!anchor) return;

    const url = shouldInterceptLink(anchor);
    if (!url) return;

    e.preventDefault();
    void navigate(url, { push: true });
  };

  const onPopState = () => {
    void navigate(location.href, { push: false });
  };

  const onPointerOver = (e: PointerEvent) => {
    const target = e.target as Element | null;
    const anchor = target?.closest?.('a[href]') as HTMLAnchorElement | null;
    if (!anchor) return;
    const url = shouldInterceptLink(anchor);
    if (!url) return;
    void prefetch(url);
  };

  document.addEventListener('click', onClick);
  window.addEventListener('popstate', onPopState);
  document.addEventListener('pointerover', onPointerOver, { passive: true });

  return () => {
    document.removeEventListener('click', onClick);
    window.removeEventListener('popstate', onPopState);
    document.removeEventListener('pointerover', onPointerOver);
    afterSwapCallback = undefined;
    initialized = false;
  };
}
