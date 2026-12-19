const boundElements = new WeakSet<Element>();

type ComponentLoader = () => Promise<unknown>;

// Auto-discover built-in CMS components and site-specific components by filename stem
// (e.g. site/widgets/my-widget/my-widget.ts -> <my-widget>).
// Site components override built-in components with the same tag name.
const builtInComponentModules = import.meta.glob('./components/*/*.ts');
const siteComponentModules = import.meta.glob('../../site/components/*/*.ts');
const siteWidgetModules = import.meta.glob('../../site/widgets/*/*.ts');

const componentLoaders = new Map<string, ComponentLoader>();

function registerModules(modules: Record<string, ComponentLoader>) {
  for (const [filePath, loader] of Object.entries(modules)) {
    const match = filePath.match(/\/([a-z0-9-]+)\.ts$/i);
    if (!match) continue;
    const tag = match[1].toLowerCase();
    // Custom elements must contain a hyphen
    if (!tag.includes('-')) continue;
    componentLoaders.set(tag, loader);
  }
}

registerModules(builtInComponentModules);
registerModules(siteComponentModules);
registerModules(siteWidgetModules);

// Components with custom lazy-trigger behavior (loaded on user interaction rather than eagerly)
const DEFERRED_TAGS = new Set(['cms-search', 'site-chatbot']);

function loadComponent(tag: string): void {
  const loader = componentLoaders.get(tag);
  if (loader) {
    void loader();
  }
}

export function hydratePage(root: ParentNode = document): void {
  if (root.querySelector('cms-search[mode="page"]')) {
    loadComponent('cms-search');
  }

  const headerSearch = root.querySelector('cms-search[mode="header"]');
  if (headerSearch && !boundElements.has(headerSearch)) {
    boundElements.add(headerSearch);
    const loadHeaderSearch = () => loadComponent('cms-search');
    headerSearch.addEventListener('focusin', loadHeaderSearch, { once: true });
    headerSearch.addEventListener('pointerdown', loadHeaderSearch, { once: true });
    headerSearch.addEventListener('input', loadHeaderSearch, { once: true });
  }

  for (const [tag, loader] of componentLoaders.entries()) {
    if (DEFERRED_TAGS.has(tag)) continue;
    if (root.querySelector(tag)) {
      void loader();
    }
  }

  const chatbot = root.querySelector('site-chatbot');
  if (chatbot && !boundElements.has(chatbot)) {
    boundElements.add(chatbot);
    let shouldAutoOpen = false;
    try {
      shouldAutoOpen =
        window.sessionStorage.getItem('cms_chatbot_open_v1') === '1' ||
        Boolean(window.sessionStorage.getItem('cms_chatbot_pending_v1'));
    } catch {
      // Ignore storage access errors
    }
    if (shouldAutoOpen) {
      loadComponent('site-chatbot');
    } else {
      chatbot.addEventListener(
        'click',
        () => loadComponent('site-chatbot'),
        { once: true },
      );
    }
  }
}

hydratePage();

if (document.documentElement.dataset.clientRouter === 'true') {
  void import('./router').then(({ initRouter }) => {
    initRouter({ onAfterSwap: () => hydratePage() });
  });
}
