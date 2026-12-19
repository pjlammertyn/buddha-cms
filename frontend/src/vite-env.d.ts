/// <reference types="vite/client" />

declare module 'virtual:site-widgets' {
  export const siteComponentModules: Record<string, () => Promise<unknown>>;
  export const siteWidgetModules: Record<string, () => Promise<unknown>>;
}
