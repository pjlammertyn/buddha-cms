import fs from 'node:fs/promises';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const frontendDir = path.resolve(__dirname, '..');
const summaryPath = path.resolve(
  frontendDir,
  process.argv[2] || 'coverage/coverage-summary.json',
);

const GUARDED_FILES = [
  'src/stores/admin-i18n.ts',
  'src/stores/cms-store.ts',
  'src/utils/code-highlight.ts',
  'src/components/cms-markdown-renderer/cms-markdown-renderer.ts',
  'src/admin/cms-review.ts',
  'src/components/cms-content-list/cms-content-list.ts',
  'src/admin/studio/studio-snippets.ts',
  'src/admin/form/markdown-segments.ts',
  'src/admin/form/entity-utils.ts',
];

function fmtPct(metric) {
  if (!metric || typeof metric.pct !== 'number') return '—';
  return `${metric.pct.toFixed(1)}%`;
}

function findEntry(summary, relPath) {
  const normRel = relPath.replace(/\\/g, '/');
  for (const [key, val] of Object.entries(summary)) {
    if (key === 'total') continue;
    const normKey = key.replace(/\\/g, '/');
    if (normKey === normRel || normKey.endsWith(`/${normRel}`)) {
      return val;
    }
  }
  return null;
}

let raw;
try {
  raw = await fs.readFile(summaryPath, 'utf8');
} catch (err) {
  console.error(`Coverage summary not found at ${summaryPath}: ${err.message}`);
  process.exit(1);
}

const summary = JSON.parse(raw);
const total = summary.total;

const lines = [
  '### Frontend Test Coverage (Vitest V8)',
  '',
  '| Scope | Lines | Statements | Functions | Branches |',
  '| :--- | :---: | :---: | :---: | :---: |',
  `| **All files** | ${fmtPct(total?.lines)} | ${fmtPct(total?.statements)} | ${fmtPct(total?.functions)} | ${fmtPct(total?.branches)} |`,
];

for (const file of GUARDED_FILES) {
  const entry = findEntry(summary, file);
  if (!entry) continue;
  lines.push(
    `| \`${file}\` | ${fmtPct(entry.lines)} | ${fmtPct(entry.statements)} | ${fmtPct(entry.functions)} | ${fmtPct(entry.branches)} |`,
  );
}

lines.push('');
const markdown = lines.join('\n');

if (process.env.GITHUB_STEP_SUMMARY) {
  await fs.appendFile(process.env.GITHUB_STEP_SUMMARY, `${markdown}\n`, 'utf8');
} else {
  process.stdout.write(`${markdown}\n`);
}
