import { defineConfig, type Plugin } from 'vitest/config';

function virtualSiteWidgetsStub(): Plugin {
  const VIRTUAL_ID = 'virtual:site-widgets';
  const RESOLVED_ID = '\0virtual:site-widgets';
  return {
    name: 'virtual-site-widgets-stub',
    resolveId(id) {
      if (id === VIRTUAL_ID) return RESOLVED_ID;
      return null;
    },
    load(id) {
      if (id !== RESOLVED_ID) return null;
      return [
        'export const siteComponentModules = {};',
        'export const siteWidgetModules = {};',
      ].join('\n');
    },
  };
}

export default defineConfig({
  plugins: [virtualSiteWidgetsStub()],
  oxc: {
    target: 'es2022',
    decorator: {
      legacy: true,
    },
    assumptions: {
      setPublicClassFields: true,
    },
    typescript: {
      removeClassFieldsWithoutInitializer: true,
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test-setup.ts'],
    include: ['src/**/*.test.ts', 'scripts/**/*.test.ts'],
    coverage: {
      provider: 'v8',
      reporter: ['text', 'json-summary', 'lcov'],
      reportsDirectory: './coverage',
      include: ['src/**/*.ts'],
      exclude: ['src/**/*.test.ts', 'src/test-setup.ts', 'src/vite-env.d.ts'],
      thresholds: {
        'src/stores/admin-i18n.ts': {
          statements: 70,
          lines: 75,
          functions: 90,
          branches: 65,
        },
        'src/stores/cms-store.ts': {
          statements: 90,
          lines: 90,
          functions: 90,
          branches: 75,
        },
        'src/utils/code-highlight.ts': {
          statements: 80,
          lines: 80,
          functions: 90,
          branches: 65,
        },
        'src/components/cms-markdown-renderer/cms-markdown-renderer.ts': {
          statements: 55,
          lines: 55,
          functions: 60,
          branches: 35,
        },
        'src/admin/cms-review.ts': {
          statements: 75,
          lines: 80,
          functions: 75,
          branches: 70,
        },
        'src/components/cms-content-list/cms-content-list.ts': {
          statements: 70,
          lines: 70,
          functions: 60,
          branches: 40,
        },
        'src/admin/studio/studio-snippets.ts': {
          statements: 85,
          lines: 85,
          functions: 90,
          branches: 75,
        },
        'src/admin/form/markdown-segments.ts': {
          statements: 85,
          lines: 85,
          functions: 90,
          branches: 70,
        },
        'src/admin/form/entity-utils.ts': {
          statements: 90,
          lines: 90,
          functions: 95,
          branches: 85,
        },
      },
    },
  },
});
