import fs from 'node:fs/promises';
import path from 'node:path';
import process from 'node:process';

const distDir = path.resolve(process.cwd(), process.argv[2] || 'dist');
const manifestPath = path.join(distDir, '.vite', 'manifest.json');
const importMapPath = path.join(distDir, '.vite', 'importmap.json');

async function exists(filePath) {
  try {
    await fs.access(filePath);
    return true;
  } catch {
    return false;
  }
}

async function readJSON(filePath, label) {
  let raw;
  try {
    raw = await fs.readFile(filePath, 'utf8');
  } catch (err) {
    throw new Error(`Missing ${label} at ${filePath}: ${err.message}`);
  }
  try {
    return JSON.parse(raw);
  } catch (err) {
    throw new Error(`Invalid JSON in ${label} at ${filePath}: ${err.message}`);
  }
}

async function walkAssets(dir) {
  const results = [];
  const entries = await fs.readdir(dir, { withFileTypes: true });
  for (const entry of entries) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      results.push(...(await walkAssets(full)));
    } else if (entry.isFile()) {
      results.push(full);
    }
  }
  return results;
}

const errors = [];

const manifest = await readJSON(manifestPath, 'Vite manifest');
const importMap = await readJSON(importMapPath, 'import map');

const imports = importMap && typeof importMap.imports === 'object' ? importMap.imports : null;
if (!imports || Object.keys(imports).length === 0) {
  errors.push('importmap.json contains no entries in "imports".');
} else {
  for (const [spec, url] of Object.entries(imports)) {
    if (spec.includes('.test') || String(url).includes('.test-')) {
      errors.push(`Test module leaked into importmap.json: ${spec} -> ${String(url)}`);
    }
    if (!spec.startsWith('@app/')) {
      errors.push(`Unexpected import map specifier "${spec}" (expected @app/*).`);
    }
    if (typeof url !== 'string' || !url.startsWith('/static/assets/') || !url.endsWith('.js')) {
      errors.push(`Unexpected import map target for "${spec}": ${String(url)}`);
      continue;
    }
    const rel = url.slice('/static/'.length);
    const full = path.join(distDir, rel);
    if (!(await exists(full))) {
      errors.push(`Import map target missing on disk: ${spec} -> ${full}`);
    }
  }
}

if (!manifest || typeof manifest !== 'object' || Object.keys(manifest).length === 0) {
  errors.push('manifest.json contains no entries.');
} else {
  for (const [key, entry] of Object.entries(manifest)) {
    if (entry && typeof entry.file === 'string' && entry.file) {
      const full = path.join(distDir, entry.file);
      if (!(await exists(full))) {
        errors.push(`Manifest entry "${key}" points to missing file: ${full}`);
      }
    }
  }
}

const assetsDir = path.join(distDir, 'assets');
if (!(await exists(assetsDir))) {
  errors.push(`Assets directory missing: ${assetsDir}`);
} else {
  const files = await walkAssets(assetsDir);
  for (const file of files) {
    const ext = path.extname(file).toLowerCase();
    if (ext !== '.js' && ext !== '.css') continue;
    if (!(await exists(`${file}.gz`))) {
      errors.push(`Missing gzip precompressed sidecar: ${file}.gz`);
    }
    if (!(await exists(`${file}.br`))) {
      errors.push(`Missing brotli precompressed sidecar: ${file}.br`);
    }
  }
}

if (errors.length > 0) {
  console.error('Bundle verification failed:');
  for (const err of errors) {
    console.error(`  - ${err}`);
  }
  process.exit(1);
}

console.log(
  `Bundle verified: ${Object.keys(imports).length} importmap entries, ${Object.keys(manifest).length} manifest entries.`,
);
