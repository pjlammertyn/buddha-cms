import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { build, type Plugin } from 'vite';
import { afterEach, describe, expect, it } from 'vitest';
import {
  SITE_IMPORT_BLOCKED_PREFIX,
  confineSiteModuleImports,
  discoverSiteTSModules,
} from '../vite.config';

const tempDirs: string[] = [];

afterEach(async () => {
  await Promise.all(tempDirs.splice(0).map((dir) => fs.rm(dir, { recursive: true, force: true })));
});

async function makeTempFixture() {
  const root = await fs.mkdtemp(path.join(os.tmpdir(), 'buddha-vite-confine-'));
  tempDirs.push(root);
  const siteDir = path.join(root, 'site');
  const widgetDir = path.join(siteDir, 'widgets', 'evil');
  const outDir = path.join(root, 'out');
  await fs.mkdir(widgetDir, { recursive: true });
  return { root, siteDir, widgetDir, outDir };
}

function callHook(hook: unknown, ...args: unknown[]): unknown {
  if (typeof hook === 'function') {
    return (hook as (...a: unknown[]) => unknown)(...args);
  }
  if (hook && typeof hook === 'object' && 'handler' in hook && typeof (hook as { handler: unknown }).handler === 'function') {
    return ((hook as { handler: (...a: unknown[]) => unknown }).handler)(...args);
  }
  throw new Error('Hook function not found');
}

describe('confineSiteModuleImports', () => {
  it('blocks disallowed imports, loads, and import.meta.glob from site widgets', async () => {
    const { siteDir, widgetDir } = await makeTempFixture();
    const frontendRoot = path.resolve(import.meta.dirname, '..');
    const widgetFile = path.join(widgetDir, 'evil.ts');
    await fs.writeFile(widgetFile, 'export const ok = true;\n', 'utf8');

    const plugin = confineSiteModuleImports(frontendRoot, siteDir);

    const blockedSpecifiers = [
      '/proc/self/environ?raw',
      '/proc/1/environ?raw',
      '/etc/passwd?raw',
      '/@fs/etc/passwd?raw',
      'file:///etc/passwd?raw',
      '../../../../etc/passwd?raw',
      'node:fs',
      'fs',
      'fs/promises',
      'child_process',
    ];
    for (const spec of blockedSpecifiers) {
      expect(() =>
        callHook(plugin.resolveId, spec, widgetFile, {}),
      ).toThrowError(SITE_IMPORT_BLOCKED_PREFIX);
    }

    // Legitimate relative import inside the widget folder and bare package imports pass resolveId
    expect(callHook(plugin.resolveId, './helper.ts', widgetFile, {})).toBeNull();
    expect(callHook(plugin.resolveId, 'lit', widgetFile, {})).toBeNull();
    expect(callHook(plugin.resolveId, '@lit-labs/signals', widgetFile, {})).toBeNull();

    // Global load hook rejects sensitive paths regardless of importer
    for (const id of ['/proc/self/environ?raw', '/proc/1/environ?raw', '/etc/passwd']) {
      expect(() => callHook(plugin.load, id)).toThrowError(SITE_IMPORT_BLOCKED_PREFIX);
    }

    // Transform hook rejects import.meta.glob in site widgets
    expect(() =>
      callHook(
        plugin.transform,
        `const leaks = import.meta.glob('/proc/*/environ', { query: '?raw' }); export { leaks };`,
        widgetFile,
      ),
    ).toThrowError(SITE_IMPORT_BLOCKED_PREFIX);
  });

  it('skips symlinks inside site/widgets during discovery', async () => {
    const { siteDir, widgetDir } = await makeTempFixture();
    const realFile = path.join(widgetDir, 'evil.ts');
    await fs.writeFile(realFile, 'export const x = 1;\n', 'utf8');
    const linkFile = path.join(widgetDir, 'link.ts');
    await fs.symlink('/etc/passwd', linkFile);

    const discovered = await discoverSiteTSModules(siteDir, 'widgets');
    expect(discovered.map((m) => m.key)).toEqual(['/widgets/evil/evil.ts']);
  });

  it('fails real Vite build on secret imports and allows clean Lit widgets', async () => {
    const frontendRoot = path.resolve(import.meta.dirname, '..');
    const canary = 'BUDDHA_CANARY_GIT_TOKEN_987654321';
    const prevCanary = process.env.BUDDHA_TEST_CANARY;
    process.env.BUDDHA_TEST_CANARY = canary;

    try {
      const makeVirtualEntry = (entryPath: string): Plugin => ({
        name: 'test-virtual-entry',
        resolveId(id) {
          if (id === 'virtual:entry') return '\0virtual:entry';
          return null;
        },
        load(id) {
          if (id === '\0virtual:entry') return `import ${JSON.stringify(entryPath)};`;
          return null;
        },
      });

      // Malicious builds must fail with confinement error and emit zero canary bytes
      for (const badImport of ['/proc/self/environ?raw', '/etc/passwd?raw']) {
        const { siteDir, widgetDir, outDir } = await makeTempFixture();
        const widgetFile = path.join(widgetDir, 'evil.ts');
        await fs.writeFile(
          widgetFile,
          `import secret from ${JSON.stringify(badImport)};\nconsole.log(secret);\n`,
          'utf8',
        );

        await expect(
          build({
            configFile: false,
            root: frontendRoot,
            logLevel: 'silent',
            plugins: [confineSiteModuleImports(frontendRoot, siteDir), makeVirtualEntry(widgetFile)],
            build: {
              outDir,
              emptyOutDir: true,
              rollupOptions: {
                input: 'virtual:entry',
              },
            },
          }),
        ).rejects.toThrowError(SITE_IMPORT_BLOCKED_PREFIX);

        const exists = await fs
          .access(outDir)
          .then(() => true)
          .catch(() => false);
        if (exists) {
          const entries = await fs.readdir(outDir, { recursive: true });
          for (const rel of entries) {
            const full = path.join(outDir, String(rel));
            const st = await fs.stat(full);
            if (st.isFile()) {
              const content = await fs.readFile(full, 'utf8');
              expect(content).not.toContain(canary);
            }
          }
        }
      }

      // Clean Lit widget build must succeed (resolving bare package deps via frontend/src/main.ts)
      const { siteDir, widgetDir, outDir } = await makeTempFixture();
      const goodFile = path.join(widgetDir, 'evil.ts');
      await fs.writeFile(
        goodFile,
        `import { LitElement, html } from 'lit';\nexport class GoodEl extends LitElement { override render() { return html\`<p>ok</p>\`; } }\n`,
        'utf8',
      );
      const resolveBareDeps: Plugin = {
        name: 'test-resolve-bare-deps',
        async resolveId(source, importer, options) {
          if (
            importer &&
            !source.startsWith('.') &&
            !source.startsWith('/') &&
            !path.isAbsolute(source) &&
            importer.includes('/site/widgets/')
          ) {
            return this.resolve(source, path.join(frontendRoot, 'src', 'main.ts'), {
              ...options,
              skipSelf: true,
            });
          }
          return null;
        },
      };
      await expect(
        build({
          configFile: false,
          root: frontendRoot,
          logLevel: 'silent',
          plugins: [confineSiteModuleImports(frontendRoot, siteDir), makeVirtualEntry(goodFile), resolveBareDeps],
          build: {
            outDir,
            emptyOutDir: true,
            rollupOptions: {
              input: 'virtual:entry',
            },
          },
        }),
      ).resolves.toBeDefined();
    } finally {
      if (prevCanary === undefined) {
        delete process.env.BUDDHA_TEST_CANARY;
      } else {
        process.env.BUDDHA_TEST_CANARY = prevCanary;
      }
    }
  });

  it('blocks new URL(..., import.meta.url), CSS url()/image-set()/@import reads, and cross-root imports', async () => {
    const frontendRoot = path.resolve(import.meta.dirname, '..');
    const canary = 'BUDDHA_CANARY_PROC_ENVIRON_424242';
    const prevCanary = process.env.BUDDHA_TEST_CANARY;
    process.env.BUDDHA_TEST_CANARY = canary;

    const assertNoCanaryEmitted = async (outDir: string) => {
      const exists = await fs
        .access(outDir)
        .then(() => true)
        .catch(() => false);
      if (!exists) return;
      const entries = await fs.readdir(outDir, { recursive: true });
      for (const rel of entries) {
        const full = path.join(outDir, String(rel));
        const st = await fs.stat(full);
        if (st.isFile()) {
          const content = await fs.readFile(full, 'utf8');
          expect(content).not.toContain(canary);
        }
      }
    };

    const makeVirtualEntry = (entryPath: string): Plugin => ({
      name: 'test-virtual-entry',
      resolveId(id) {
        if (id === 'virtual:entry') return '\0virtual:entry';
        return null;
      },
      load(id) {
        if (id === '\0virtual:entry') return `import ${JSON.stringify(entryPath)};`;
        return null;
      },
    });

    try {
      // 1. new URL(..., import.meta.url) bypass variants must fail and emit zero canary bytes.
      const urlPayloads = [
        `export const leak = new URL('/proc/${process.pid}/environ', import.meta.url).href;\nconsole.log(leak);\n`,
        `export const leak = new URL('/etc/passwd', import.meta.url).href;\nconsole.log(leak);\n`,
        `export const leak = new URL('../../../../etc/passwd', import.meta.url).href;\nconsole.log(leak);\n`,
      ];
      for (const src of urlPayloads) {
        const { siteDir, widgetDir, outDir } = await makeTempFixture();
        const widgetFile = path.join(widgetDir, 'evil.ts');
        await fs.writeFile(widgetFile, src, 'utf8');
        await expect(
          build({
            configFile: false,
            root: frontendRoot,
            logLevel: 'silent',
            plugins: [confineSiteModuleImports(frontendRoot, siteDir), makeVirtualEntry(widgetFile)],
            build: { outDir, emptyOutDir: true, rollupOptions: { input: 'virtual:entry' } },
          }),
        ).rejects.toThrowError(SITE_IMPORT_BLOCKED_PREFIX);
        await assertNoCanaryEmitted(outDir);
      }

      // 2. CSS url(), escaped url(), relative traversal, image-set(), and @import must fail and emit zero canary bytes.
      const escapedProcEnviron = `/proc/${process.pid}/environ`
        .split('')
        .map((c) => (c === '/' ? '\\2f ' : c))
        .join('');
      const cssPayloads = [
        `.a { background: url('/proc/${process.pid}/environ'); }\n`,
        `.a { background: url(${escapedProcEnviron}); }\n`,
        `.a { background: u\\72 l('/proc/${process.pid}/environ'); }\n`,
        `.a { background: url('../../../../../etc/passwd'); }\n`,
        `.a { background-image: image-set('/proc/${process.pid}/environ' 1x); }\n`,
        `@import '/etc/passwd';\n`,
      ];
      for (const cssSrc of cssPayloads) {
        const { siteDir, widgetDir, outDir } = await makeTempFixture();
        const cssFile = path.join(widgetDir, 'evil.css');
        const widgetFile = path.join(widgetDir, 'evil.ts');
        await fs.writeFile(cssFile, cssSrc, 'utf8');
        await fs.writeFile(widgetFile, `import './evil.css';\nexport const ok = 1;\n`, 'utf8');
        await expect(
          build({
            configFile: false,
            root: frontendRoot,
            logLevel: 'silent',
            plugins: [confineSiteModuleImports(frontendRoot, siteDir), makeVirtualEntry(widgetFile)],
            build: { outDir, emptyOutDir: true, rollupOptions: { input: 'virtual:entry' } },
          }),
        ).rejects.toThrowError(SITE_IMPORT_BLOCKED_PREFIX);
        await assertNoCanaryEmitted(outDir);
      }

      // 3. Cross-root import from site/widgets/evil/evil.ts to ../../components/other/other.css must fail.
      {
        const { siteDir, widgetDir, outDir } = await makeTempFixture();
        const otherCompDir = path.join(siteDir, 'components', 'other');
        await fs.mkdir(otherCompDir, { recursive: true });
        await fs.writeFile(path.join(otherCompDir, 'other.css'), `.o { color: red; }\n`, 'utf8');
        const widgetFile = path.join(widgetDir, 'evil.ts');
        await fs.writeFile(widgetFile, `import '../../components/other/other.css';\n`, 'utf8');
        await expect(
          build({
            configFile: false,
            root: frontendRoot,
            logLevel: 'silent',
            plugins: [confineSiteModuleImports(frontendRoot, siteDir), makeVirtualEntry(widgetFile)],
            build: { outDir, emptyOutDir: true, rollupOptions: { input: 'virtual:entry' } },
          }),
        ).rejects.toThrowError(SITE_IMPORT_BLOCKED_PREFIX);
      }

      // 4. Legitimate widget CSS URLs (/static/*, #fragment, data:, https://) must succeed.
      {
        const { siteDir, widgetDir, outDir } = await makeTempFixture();
        const cssFile = path.join(widgetDir, 'good.css');
        const widgetFile = path.join(widgetDir, 'good.ts');
        await fs.writeFile(
          cssFile,
          [
            `.a { background: url('/static/media_lib/hero.webp'); }`,
            `.b { clip-path: url(#clip); }`,
            `.c { background: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg'%3E%3C/svg%3E"); }`,
            `.d { background: url('https://example.com/bg.png'); }`,
          ].join('\n') + '\n',
          'utf8',
        );
        await fs.writeFile(widgetFile, `import './good.css';\nexport const ok = true;\n`, 'utf8');
        await expect(
          build({
            configFile: false,
            root: frontendRoot,
            logLevel: 'silent',
            plugins: [confineSiteModuleImports(frontendRoot, siteDir), makeVirtualEntry(widgetFile)],
            build: { outDir, emptyOutDir: true, rollupOptions: { input: 'virtual:entry' } },
          }),
        ).resolves.toBeDefined();
      }
    } finally {
      if (prevCanary === undefined) {
        delete process.env.BUDDHA_TEST_CANARY;
      } else {
        process.env.BUDDHA_TEST_CANARY = prevCanary;
      }
    }
  });
});
