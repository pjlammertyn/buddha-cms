import { defineConfig, type Plugin } from 'vite';
import crypto from 'node:crypto';
import fsSync from 'node:fs';
import fs from 'node:fs/promises';
import { builtinModules } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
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

export const SITE_IMPORT_BLOCKED_PREFIX = '[buddha-cms security]';

const JS_OR_TS_EXT_RE = /\.[cm]?[jt]sx?$/i;
const CSS_EXT_RE = /\.(?:css|scss|sass|less|styl|pcss|postcss)$/i;
const IMPORT_META_RE = /\bimport\s*\.\s*meta\b/;

const NODE_BUILTINS = new Set<string>();
for (const mod of builtinModules) {
  NODE_BUILTINS.add(mod);
  NODE_BUILTINS.add(mod.startsWith('node:') ? mod.slice(5) : `node:${mod}`);
}

export interface AllowedBuildRoots {
  frontendSrc: string;
  frontendNodeModules: string;
  siteComponents: string;
  siteWidgets: string;
}

function realpathOrResolve(targetPath: string): string {
  const abs = path.resolve(targetPath);
  try {
    return fsSync.realpathSync(abs);
  } catch {
    return abs;
  }
}

export function createAllowedBuildRoots(
  frontendRoot: string,
  siteDir: string,
): AllowedBuildRoots {
  return {
    frontendSrc: realpathOrResolve(path.join(frontendRoot, 'src')),
    frontendNodeModules: realpathOrResolve(path.join(frontendRoot, 'node_modules')),
    siteComponents: realpathOrResolve(path.join(siteDir, 'components')),
    siteWidgets: realpathOrResolve(path.join(siteDir, 'widgets')),
  };
}

export function isWithinRoot(candidatePath: string, root: string): boolean {
  const normRoot = realpathOrResolve(root);
  const normCandidate = realpathOrResolve(candidatePath);
  const rel =
    process.platform === 'win32'
      ? path.relative(normRoot.toLowerCase(), normCandidate.toLowerCase())
      : path.relative(normRoot, normCandidate);
  return rel === '' || (!rel.startsWith('..') && !path.isAbsolute(rel));
}

function stripQueryAndHash(raw: string): string {
  const hashIdx = raw.indexOf('#');
  const noHash = hashIdx >= 0 ? raw.slice(0, hashIdx) : raw;
  const queryIdx = noHash.indexOf('?');
  return queryIdx >= 0 ? noHash.slice(0, queryIdx) : noHash;
}

export function extractFilePathFromModuleId(rawId: string): string | null {
  if (!rawId || rawId.startsWith('\0')) return null;
  let cleaned = stripQueryAndHash(rawId);
  if (/^file:/i.test(cleaned)) {
    try {
      cleaned = fileURLToPath(cleaned);
    } catch {
      throw new Error(`${SITE_IMPORT_BLOCKED_PREFIX} Invalid file: URL in import: ${rawId}`);
    }
  } else if (cleaned.startsWith('/@fs/')) {
    cleaned = cleaned.slice('/@fs'.length);
    if (/^\/[A-Za-z]:\//.test(cleaned)) {
      cleaned = cleaned.slice(1);
    }
  }
  try {
    cleaned = decodeURIComponent(cleaned);
  } catch {
    throw new Error(`${SITE_IMPORT_BLOCKED_PREFIX} Malformed percent-encoding in import: ${rawId}`);
  }
  return path.isAbsolute(cleaned) ? cleaned : null;
}

export function isNodeBuiltinSpecifier(spec: string): boolean {
  const clean = stripQueryAndHash(spec).trim();
  if (!clean) return false;
  if (/^node:/i.test(clean)) return true;
  if (NODE_BUILTINS.has(clean)) return true;
  const head = clean.split('/')[0];
  return NODE_BUILTINS.has(head);
}

function isSiteModulePath(id: string, roots: AllowedBuildRoots): boolean {
  const filePath = extractFilePathFromModuleId(id);
  if (!filePath) return false;
  return (
    isWithinRoot(filePath, roots.siteComponents) ||
    isWithinRoot(filePath, roots.siteWidgets)
  );
}

export function isAllowedBuildFilePath(filePath: string, roots: AllowedBuildRoots): boolean {
  return (
    isWithinRoot(filePath, roots.frontendSrc) ||
    isWithinRoot(filePath, roots.frontendNodeModules) ||
    isWithinRoot(filePath, roots.siteComponents) ||
    isWithinRoot(filePath, roots.siteWidgets)
  );
}

function isJSOrTSFile(filePath: string): boolean {
  return JS_OR_TS_EXT_RE.test(filePath);
}

function isCSSFile(filePath: string): boolean {
  return CSS_EXT_RE.test(filePath);
}

function stripCSSComments(code: string): string {
  return code.replace(/\/\*[\s\S]*?\*\//g, '');
}

function unescapeCSS(code: string): string {
  return code
    .replace(/\\(?:\r\n|\r|\n|\f)/g, '')
    .replace(/\\([0-9a-fA-F]{1,6})[ \t\r\n\f]?/g, (_match, hex: string) => {
      const cp = Number.parseInt(hex, 16);
      if (!Number.isFinite(cp) || cp < 0 || cp > 0x10ffff) {
        return '\0';
      }
      return String.fromCodePoint(cp);
    })
    .replace(/\\([^\r\n\f])/g, '$1');
}

function extractImageSetBodies(css: string): string[] {
  const bodies: string[] = [];
  const startRe = /(?:-webkit-)?image-set\s*\(/gi;
  let match: RegExpExecArray | null;
  while ((match = startRe.exec(css)) !== null) {
    let depth = 1;
    let i = match.index + match[0].length;
    const bodyStart = i;
    let quote: string | null = null;
    while (i < css.length && depth > 0) {
      const ch = css[i];
      if (quote) {
        if (ch === '\\') {
          i += 2;
          continue;
        }
        if (ch === quote) quote = null;
      } else {
        if (ch === '"' || ch === "'") quote = ch;
        else if (ch === '(') depth++;
        else if (ch === ')') depth--;
      }
      i++;
    }
    bodies.push(css.slice(bodyStart, depth === 0 ? i - 1 : i));
  }
  return bodies;
}

function validateCSSRef(
  rawRef: string,
  kind: 'url' | 'image-set' | 'import',
  cssFilePath: string,
  ownerRoot: string,
): void {
  const trimmed = rawRef.trim();
  if (!trimmed) return;

  if (
    trimmed.includes('\\') ||
    trimmed.includes('\0') ||
    /%2e%2e|%2f|%5c/i.test(trimmed) ||
    /^file:/i.test(trimmed) ||
    trimmed.startsWith('/@fs/')
  ) {
    throw new Error(
      `${SITE_IMPORT_BLOCKED_PREFIX} Disallowed CSS ${kind} reference in site widget/component: ${rawRef}`,
    );
  }

  const noQuery = stripQueryAndHash(trimmed);
  if (kind === 'url' || kind === 'image-set') {
    if (
      trimmed.startsWith('#') ||
      /^data:/i.test(trimmed) ||
      /^https?:\/\//i.test(trimmed)
    ) {
      return;
    }
  } else if (
    trimmed.startsWith('#') ||
    /^data:/i.test(trimmed) ||
    /^https?:\/\//i.test(trimmed) ||
    trimmed.startsWith('//') ||
    noQuery.startsWith('/') ||
    path.isAbsolute(noQuery)
  ) {
    throw new Error(
      `${SITE_IMPORT_BLOCKED_PREFIX} Disallowed CSS @import target in site widget/component: ${rawRef}`,
    );
  }

  if (trimmed.startsWith('//')) {
    throw new Error(
      `${SITE_IMPORT_BLOCKED_PREFIX} Protocol-relative CSS ${kind} reference is forbidden: ${rawRef}`,
    );
  }

  let decoded: string;
  try {
    decoded = decodeURIComponent(noQuery);
  } catch {
    throw new Error(
      `${SITE_IMPORT_BLOCKED_PREFIX} Malformed percent-encoding in CSS ${kind} reference: ${rawRef}`,
    );
  }

  if (
    decoded.includes('\\') ||
    decoded.includes('\0') ||
    /^file:/i.test(decoded) ||
    decoded.startsWith('/@fs/')
  ) {
    throw new Error(
      `${SITE_IMPORT_BLOCKED_PREFIX} Disallowed CSS ${kind} reference in site widget/component: ${rawRef}`,
    );
  }

  if (decoded.startsWith('/')) {
    const norm = path.posix.normalize(decoded);
    const hasDotDot = decoded.split('/').includes('..') || norm.split('/').includes('..');
    if (
      hasDotDot ||
      (!norm.startsWith('/static/') && !norm.startsWith('/styles/')) ||
      fsSync.existsSync(decoded) ||
      fsSync.existsSync(norm)
    ) {
      throw new Error(
        `${SITE_IMPORT_BLOCKED_PREFIX} Blocked CSS ${kind} root-relative path in site widget/component: ${rawRef}`,
      );
    }
    return;
  }

  if (path.isAbsolute(decoded)) {
    throw new Error(
      `${SITE_IMPORT_BLOCKED_PREFIX} Blocked absolute CSS ${kind} path in site widget/component: ${rawRef}`,
    );
  }

  const resolved = path.resolve(path.dirname(cssFilePath), decoded);
  if (!isWithinRoot(resolved, ownerRoot)) {
    throw new Error(
      `${SITE_IMPORT_BLOCKED_PREFIX} CSS ${kind} reference escapes site root: ${rawRef}`,
    );
  }
}

export function validateSiteCSSAssets(
  code: string,
  cssFilePath: string,
  ownerRoot: string,
): void {
  const stripped = stripCSSComments(code);
  const views = [stripped];
  const unescaped = unescapeCSS(stripped);
  if (unescaped !== stripped) {
    views.push(unescaped);
  }

  const urlRe = /\burl\s*\(\s*(?:'([^']*)'|"([^"]*)"|([^)'"\s]+))\s*\)/gi;
  const importRe =
    /@import\s+(?:url\s*\(\s*(?:'([^']*)'|"([^"]*)"|([^)'"\s]+))\s*\)|'([^']*)'|"([^"]*)")/gi;
  const quotedRe = /'([^']*)'|"([^"]*)"/g;

  for (const view of views) {
    let m: RegExpExecArray | null;
    urlRe.lastIndex = 0;
    while ((m = urlRe.exec(view)) !== null) {
      const ref = m[1] ?? m[2] ?? m[3] ?? '';
      validateCSSRef(ref, 'url', cssFilePath, ownerRoot);
    }
    importRe.lastIndex = 0;
    while ((m = importRe.exec(view)) !== null) {
      const ref = m[1] ?? m[2] ?? m[3] ?? m[4] ?? m[5] ?? '';
      validateCSSRef(ref, 'import', cssFilePath, ownerRoot);
    }
    for (const body of extractImageSetBodies(view)) {
      quotedRe.lastIndex = 0;
      while ((m = quotedRe.exec(body)) !== null) {
        const ref = m[1] ?? m[2] ?? '';
        validateCSSRef(ref, 'image-set', cssFilePath, ownerRoot);
      }
    }
  }
}

export function confineSiteModuleImports(
  frontendRoot?: string,
  siteDir?: string,
): Plugin {
  const roots = createAllowedBuildRoots(
    frontendRoot ?? process.cwd(),
    siteDir ?? resolvedSiteDir,
  );
  return {
    name: 'confine-site-module-imports',
    enforce: 'pre',
    resolveId(source, importer) {
      if (!source || source.startsWith('\0')) return null;

      let decodedClean: string;
      const rawClean = stripQueryAndHash(source);
      try {
        decodedClean = decodeURIComponent(rawClean);
      } catch {
        throw new Error(
          `${SITE_IMPORT_BLOCKED_PREFIX} Malformed percent-encoding in import: ${source}`,
        );
      }

      const importerPath = importer ? extractFilePathFromModuleId(importer) : null;
      const fromSite = Boolean(importerPath && isSiteModulePath(importerPath, roots));

      if (fromSite && importerPath) {
        if (isNodeBuiltinSpecifier(decodedClean)) {
          throw new Error(
            `${SITE_IMPORT_BLOCKED_PREFIX} Node built-in imports are forbidden in site widgets/components: ${source}`,
          );
        }
        if (
          /^file:/i.test(decodedClean) ||
          decodedClean.startsWith('/@fs/') ||
          decodedClean.includes('\\') ||
          decodedClean.includes('\0')
        ) {
          throw new Error(
            `${SITE_IMPORT_BLOCKED_PREFIX} Disallowed import scheme or path syntax in site widget/component: ${source}`,
          );
        }
        const ownerRoot = isWithinRoot(importerPath, roots.siteWidgets)
          ? roots.siteWidgets
          : roots.siteComponents;
        if (isJSOrTSFile(importerPath)) {
          if (decodedClean.startsWith('/') || path.isAbsolute(decodedClean)) {
            throw new Error(
              `${SITE_IMPORT_BLOCKED_PREFIX} Absolute imports are forbidden in site widgets/components: ${source}`,
            );
          }
          if (decodedClean.startsWith('.')) {
            const target = path.resolve(path.dirname(importerPath), decodedClean);
            if (!isWithinRoot(target, ownerRoot)) {
              throw new Error(
                `${SITE_IMPORT_BLOCKED_PREFIX} Relative import escapes site root: ${source}`,
              );
            }
          }
        } else if (isCSSFile(importerPath) && decodedClean.startsWith('.')) {
          const target = path.resolve(path.dirname(importerPath), decodedClean);
          if (!isWithinRoot(target, ownerRoot)) {
            throw new Error(
              `${SITE_IMPORT_BLOCKED_PREFIX} Relative CSS import escapes site root: ${source}`,
            );
          }
        }
      }

      const isExplicitFSProtocol = /^file:/i.test(rawClean) || rawClean.startsWith('/@fs/');
      const sourceFilePath = extractFilePathFromModuleId(source);
      if (sourceFilePath) {
        const importerIsCSS = Boolean(importerPath && isCSSFile(importerPath));
        const shouldCheck =
          isExplicitFSProtocol ||
          !importerIsCSS ||
          fsSync.existsSync(sourceFilePath);
        if (shouldCheck && !isAllowedBuildFilePath(sourceFilePath, roots)) {
          throw new Error(
            `${SITE_IMPORT_BLOCKED_PREFIX} Blocked import outside allowed frontend/site roots: ${source}`,
          );
        }
      }

      return null;
    },
    load(id) {
      if (!id || id.startsWith('\0')) return null;
      const filePath = extractFilePathFromModuleId(id);
      if (filePath && !isAllowedBuildFilePath(filePath, roots)) {
        throw new Error(
          `${SITE_IMPORT_BLOCKED_PREFIX} Blocked module load outside allowed frontend/site roots: ${id}`,
        );
      }
      return null;
    },
    transform(code, id) {
      if (!isSiteModulePath(id, roots)) return null;
      const filePath = extractFilePathFromModuleId(id);
      if (!filePath) return null;
      if (isJSOrTSFile(filePath) && IMPORT_META_RE.test(code)) {
        throw new Error(
          `${SITE_IMPORT_BLOCKED_PREFIX} import.meta is forbidden in site widgets/components: ${id}`,
        );
      }
      if (isCSSFile(filePath)) {
        const ownerRoot = isWithinRoot(filePath, roots.siteWidgets)
          ? roots.siteWidgets
          : roots.siteComponents;
        validateSiteCSSAssets(code, filePath, ownerRoot);
      }
      return null;
    },
  };
}

export async function discoverSiteTSModules(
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
    if (entry.isSymbolicLink() || !entry.isDirectory()) continue;
    const compDir = path.join(targetDir, entry.name);
    if (!isWithinRoot(compDir, targetDir)) continue;
    let files;
    try {
      files = await fs.readdir(compDir, { withFileTypes: true });
    } catch {
      continue;
    }
    for (const file of files) {
      if (file.isSymbolicLink() || !file.isFile()) continue;
      if (!file.name.endsWith('.ts') || file.name.endsWith('.d.ts') || file.name.endsWith('.test.ts')) {
        continue;
      }
      const absPath = path.join(compDir, file.name);
      if (!isWithinRoot(absPath, targetDir)) continue;
      results.push({
        key: `/${subDir}/${entry.name}/${file.name}`,
        absPath: absPath.replace(/\\/g, '/'),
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
  const roots = createAllowedBuildRoots(process.cwd(), resolvedSiteDir);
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
        const resolved = await this.resolve(source, frontendEntry, { ...options, skipSelf: true });
        if (resolved && !resolved.id.startsWith('\0')) {
          const resolvedPath = extractFilePathFromModuleId(resolved.id);
          if (resolvedPath && !isAllowedBuildFilePath(resolvedPath, roots)) {
            throw new Error(
              `${SITE_IMPORT_BLOCKED_PREFIX} Blocked dependency resolution outside allowed frontend/site roots: ${source} -> ${resolved.id}`,
            );
          }
        }
        return resolved;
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
  plugins: [
    confineSiteModuleImports(),
    siteWidgetsVirtualModule(),
    resolveSiteComponentDeps(),
    stableImportMapAndPrecompress(),
  ],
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
