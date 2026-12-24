import { defineConfig, type Plugin } from 'vite';
import crypto from 'node:crypto';
import fs from 'node:fs/promises';
import path from 'node:path';
import { brotliCompressSync, constants as zlibConstants, gzipSync } from 'node:zlib';

const COMPRESSIBLE_EXTS = new Set(['.js', '.css', '.wasm', '.svg', '.html', '.json']);
const IMPORT_SPECIFIER_RE = /(from\s*|import\s*\(\s*|import\s*)(['"`])\.\/([^'"`/]+\.js)\2/g;

export async function applyStableImportMap(outDir: string, base: string): Promise<void> {
  const targetDir = path.resolve(outDir);
  const manifestPath = path.join(targetDir, '.vite', 'manifest.json');
  let rawManifest: string;
  try {
    rawManifest = await fs.readFile(manifestPath, 'utf8');
  } catch {
    return;
  }

  const manifest = JSON.parse(rawManifest) as Record<
    string,
    { file?: string; [key: string]: unknown }
  >;

  // Only rewrite ES module chunks tracked in .vite/manifest.json (leaves standalone Web Workers
  // such as altcha's sha-*.js untouched at the URL referenced by new Worker(...)).
  const jsNameSet = new Set<string>();
  for (const entry of Object.values(manifest)) {
    if (entry.isWorker || entry.isWorkerEntry) continue;
    if (entry.file && entry.file.startsWith('assets/') && entry.file.endsWith('.js')) {
      jsNameSet.add(path.posix.basename(entry.file));
    }
  }
  const jsNames = Array.from(jsNameSet).sort();
  if (jsNames.length === 0) return;

  const assetsDir = path.join(targetDir, 'assets');
  const usedLogical = new Set<string>();
  const oldBaseToSpec = new Map<string, string>();
  const oldBaseToLogical = new Map<string, string>();
  for (const oldBase of jsNames) {
    let stem = oldBase.replace(/-[0-9a-f]{8,}\.js$/i, '').replace(/\.js$/i, '');
    if (!stem) stem = 'chunk';
    let logical = stem;
    let idx = 2;
    while (usedLogical.has(logical)) {
      logical = `${stem}-${idx++}`;
    }
    usedLogical.add(logical);
    oldBaseToSpec.set(oldBase, `@app/${logical}`);
    oldBaseToLogical.set(oldBase, logical);
  }

  const staged: Array<{
    oldPath: string;
    newPath: string;
    oldFile: string;
    newFile: string;
    spec: string;
    rewritten: string;
  }> = [];

  for (const oldBase of jsNames) {
    const oldPath = path.join(assetsDir, oldBase);
    const source = await fs.readFile(oldPath, 'utf8');
    const rewritten = source.replace(
      IMPORT_SPECIFIER_RE,
      (full, prefix: string, _quote: string, depBase: string) => {
        const spec = oldBaseToSpec.get(depBase);
        return spec ? `${prefix}"${spec}"` : full;
      },
    );
    const logical = oldBaseToLogical.get(oldBase)!;
    const spec = oldBaseToSpec.get(oldBase)!;
    const newHash = crypto.createHash('sha256').update(rewritten).digest('hex').slice(0, 8);
    const newBase = `${logical}-${newHash}.js`;
    staged.push({
      oldPath,
      newPath: path.join(assetsDir, newBase),
      oldFile: `assets/${oldBase}`,
      newFile: `assets/${newBase}`,
      spec,
      rewritten,
    });
  }

  const newPathSet = new Set(staged.map((s) => s.newPath));
  await Promise.all(staged.map((s) => fs.writeFile(s.newPath, s.rewritten, 'utf8')));
  await Promise.all(
    staged
      .filter((s) => !newPathSet.has(s.oldPath))
      .map((s) => fs.unlink(s.oldPath).catch(() => undefined)),
  );

  const oldFileToNewFile = new Map(staged.map((s) => [s.oldFile, s.newFile]));
  for (const entry of Object.values(manifest)) {
    if (entry.file) {
      const updated = oldFileToNewFile.get(entry.file);
      if (updated) entry.file = updated;
    }
  }
  await fs.writeFile(manifestPath, `${JSON.stringify(manifest, null, 2)}\n`, 'utf8');

  const normBase = base.endsWith('/') ? base : `${base}/`;
  const sortedImports: Record<string, string> = {};
  for (const s of [...staged].sort((a, b) => a.spec.localeCompare(b.spec))) {
    sortedImports[s.spec] = `${normBase}${s.newFile}`;
  }
  const importMapPath = path.join(targetDir, '.vite', 'importmap.json');
  await fs.writeFile(
    importMapPath,
    `${JSON.stringify({ imports: sortedImports }, null, 2)}\n`,
    'utf8',
  );
}

function stableImportMapAndPrecompress(): Plugin {
  let outDir = 'dist';
  let base = '/static/';
  let isWatch = false;
  let buildStartMs = 0;
  return {
    name: 'stable-importmap-and-precompress',
    configResolved(config) {
      outDir = config.build.outDir;
      base = config.base;
      isWatch = Boolean(config.build.watch);
    },
    buildStart() {
      buildStartMs = Date.now();
      console.log(`[vite] ${isWatch ? 'watch ' : ''}build started (outDir=${outDir})...`);
    },
    async closeBundle() {
      // Run import-map rewriting strictly before precompression because Vite executes
      // separate closeBundle hooks in parallel.
      await applyStableImportMap(outDir, base);

      const bundleMs = Date.now() - buildStartMs;
      if (isWatch) {
        console.log(
          `[vite] watch bundle ready in ${bundleMs}ms (skipping gzip/brotli precompression in watch mode)`,
        );
        return;
      }
      const compressStartMs = Date.now();
      let count = 0;
      const targetDir = path.resolve(outDir);
      async function walk(dir: string) {
        const entries = await fs.readdir(dir, { withFileTypes: true });
        for (const entry of entries) {
          const fullPath = path.join(dir, entry.name);
          if (entry.isDirectory()) {
            if (entry.name === '.vite') continue;
            await walk(fullPath);
            continue;
          }
          const ext = path.extname(entry.name).toLowerCase();
          if (!COMPRESSIBLE_EXTS.has(ext)) continue;

          const data = await fs.readFile(fullPath);
          const gz = gzipSync(data, { level: zlibConstants.Z_BEST_COMPRESSION });
          const br = brotliCompressSync(data, {
            params: {
              [zlibConstants.BROTLI_PARAM_QUALITY]: zlibConstants.BROTLI_MAX_QUALITY,
            },
          });
          await Promise.all([
            fs.writeFile(`${fullPath}.gz`, gz),
            fs.writeFile(`${fullPath}.br`, br),
          ]);
          count++;
        }
      }
      await walk(targetDir);
      console.log(
        `[vite] precompressed ${count} asset(s) (.gz + .br) in ${Date.now() - compressStartMs}ms (total ${Date.now() - buildStartMs}ms)`,
      );
    },
  };
}

const repoRoot = path.resolve(process.cwd(), '..');
const rawSiteDir = (process.env.SITE_DIR || '').trim() || './site';
const resolvedSiteDir = path.isAbsolute(rawSiteDir)
  ? path.resolve(rawSiteDir)
  : path.resolve(repoRoot, rawSiteDir);
const normSiteDir = resolvedSiteDir.replace(/\\/g, '/').replace(/\/+$/, '');
const normSiteDirLower = normSiteDir.toLowerCase();

async function discoverSiteTSModules(
  baseDir: string,
  subDir: 'components' | 'widgets',
): Promise<Array<{ key: string; absPath: string }>> {
  const targetDir = path.join(baseDir, subDir);
  let entries;
  try {
    entries = await fs.readdir(targetDir, { withFileTypes: true });
  } catch {
    return [];
  }
  const results: Array<{ key: string; absPath: string }> = [];
  for (const entry of entries) {
    if (!entry.isDirectory()) continue;
    const compDir = path.join(targetDir, entry.name);
    let files;
    try {
      files = await fs.readdir(compDir, { withFileTypes: true });
    } catch {
      continue;
    }
    for (const file of files) {
      if (!file.isFile()) continue;
      if (!file.name.endsWith('.ts') || file.name.endsWith('.d.ts') || file.name.endsWith('.test.ts')) {
        continue;
      }
      results.push({
        key: `/${subDir}/${entry.name}/${file.name}`,
        absPath: path.join(compDir, file.name).replace(/\\/g, '/'),
      });
    }
  }
  results.sort((a, b) => a.key.localeCompare(b.key));
  return results;
}

function siteWidgetsVirtualModule(): Plugin {
  const VIRTUAL_ID = 'virtual:site-widgets';
  const RESOLVED_VIRTUAL_ID = '\0virtual:site-widgets';
  return {
    name: 'site-widgets-virtual-module',
    resolveId(id) {
      if (id === VIRTUAL_ID) return RESOLVED_VIRTUAL_ID;
      return null;
    },
    async load(id) {
      if (id !== RESOLVED_VIRTUAL_ID) return null;
      for (const subDir of ['components', 'widgets'] as const) {
        const dirPath = path.join(resolvedSiteDir, subDir);
        try {
          await fs.stat(dirPath);
          this.addWatchFile(dirPath);
        } catch {
          // Optional directory may not exist
        }
      }
      const components = await discoverSiteTSModules(resolvedSiteDir, 'components');
      const widgets = await discoverSiteTSModules(resolvedSiteDir, 'widgets');
      for (const mod of [...components, ...widgets]) {
        this.addWatchFile(mod.absPath);
      }
      const toMapLiteral = (items: Array<{ key: string; absPath: string }>) =>
        items
          .map((item) => `  ${JSON.stringify(item.key)}: () => import(${JSON.stringify(item.absPath)}),`)
          .join('\n');
      return [
        `export const siteComponentModules = {\n${toMapLiteral(components)}\n};`,
        `export const siteWidgetModules = {\n${toMapLiteral(widgets)}\n};`,
      ].join('\n\n');
    },
  };
}

function resolveSiteComponentDeps(): Plugin {
  const frontendEntry = path.resolve(process.cwd(), 'src', 'main.ts');
  return {
    name: 'resolve-site-component-deps',
    async resolveId(source, importer, options) {
      const normImporter = importer ? importer.replace(/\\/g, '/') : '';
      const normImporterLower = normImporter.toLowerCase();
      if (
        normImporter &&
        !source.startsWith('.') &&
        !source.startsWith('/') &&
        !path.isAbsolute(source) &&
        (normImporterLower.startsWith(`${normSiteDirLower}/components/`) ||
          normImporterLower.startsWith(`${normSiteDirLower}/widgets/`) ||
          normImporterLower.includes('/site/components/') ||
          normImporterLower.includes('/site/widgets/'))
      ) {
        return this.resolve(source, frontendEntry, { ...options, skipSelf: true });
      }
      return null;
    },
  };
}

export default defineConfig({
  base: '/static/',
  server: {
    fs: {
      allow: ['..', resolvedSiteDir],
    },
  },
  plugins: [siteWidgetsVirtualModule(), resolveSiteComponentDeps(), stableImportMapAndPrecompress()],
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
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    cssCodeSplit: true,
    manifest: true,
    modulePreload: {
      polyfill: false,
      // Keep CSS loading for dynamic chunks (e.g. cms-public-form.css) while removing
      // JS chunk hashes from __vite__mapDeps so parent chunks never embed child JS hashes.
      resolveDependencies: (_filename, deps) => deps.filter((d) => d.endsWith('.css')),
    },
    rollupOptions: {
      input: {
        main: 'src/main.ts',
        admin: 'src/admin.ts',
      },
      output: {
        hashCharacters: 'hex',
        entryFileNames: 'assets/[name]-[hash].js',
        chunkFileNames: 'assets/[name]-[hash].js',
        assetFileNames: 'assets/[name]-[hash][extname]',
        manualChunks(id) {
          const norm = id.replace(/\\/g, '/');
          if (
            norm.includes('/node_modules/lit/') ||
            norm.includes('/node_modules/lit-html/') ||
            norm.includes('/node_modules/lit-element/') ||
            norm.includes('/node_modules/@lit/') ||
            norm.includes('/node_modules/@lit-labs/') ||
            norm.includes('/node_modules/signal-polyfill/')
          ) {
            return 'lit-runtime';
          }
        },
      },
    },
  },
});
