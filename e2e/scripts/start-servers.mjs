import { spawn } from 'node:child_process';
import fs from 'node:fs/promises';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, '..', '..');

const CMS_PORT = 18080;
const API_PORT = 18081;
const LIVE_PORT = 18082;
const LIVE_ROUTER_PORT = 18083;

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.webp': 'image/webp',
  '.ico': 'image/x-icon',
  '.wasm': 'application/wasm',
  '.xml': 'application/xml; charset=utf-8',
  '.txt': 'text/plain; charset=utf-8',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
};

function runCommand(cmd, args, opts = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(cmd, args, {
      stdio: 'inherit',
      ...opts,
    });
    child.on('error', reject);
    child.on('exit', (code) => {
      if (code === 0) resolve();
      else reject(new Error(`${cmd} ${args.join(' ')} exited with code ${code}`));
    });
  });
}

function startStaticServer(rootDir, port) {
  return new Promise((resolve, reject) => {
    const server = http.createServer(async (req, res) => {
      try {
        const reqUrl = new URL(req.url || '/', `http://127.0.0.1:${port}`);
        let rel = decodeURIComponent(reqUrl.pathname);
        if (rel.includes('\0')) {
          res.writeHead(400).end('Bad request');
          return;
        }
        let target = path.join(rootDir, rel);
        if (!target.startsWith(rootDir)) {
          res.writeHead(403).end('Forbidden');
          return;
        }
        let stat;
        try {
          stat = await fs.stat(target);
        } catch {
          res.writeHead(404).end('Not found');
          return;
        }
        if (stat.isDirectory()) {
          target = path.join(target, 'index.html');
          try {
            stat = await fs.stat(target);
          } catch {
            res.writeHead(404).end('Not found');
            return;
          }
        }
        const ext = path.extname(target).toLowerCase();
        const data = await fs.readFile(target);
        res.writeHead(200, {
          'Content-Type': MIME_TYPES[ext] || 'application/octet-stream',
          'Content-Length': data.length,
        });
        res.end(data);
      } catch (err) {
        res.writeHead(500).end(String(err));
      }
    });
    server.on('error', reject);
    server.listen(port, '127.0.0.1', () => resolve(server));
  });
}

async function waitForUrl(url, timeoutMs = 30_000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const res = await fetch(url);
      if (res.ok) return;
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 150));
  }
  throw new Error(`Timed out waiting for ${url}`);
}

const tmpDir = await fs.mkdtemp(path.join(os.tmpdir(), 'buddha-e2e-'));
const siteDir = path.join(tmpDir, 'site');
const binDir = path.join(tmpDir, 'bin');
const liveDir = path.join(tmpDir, 'dist-live');
const liveRouterDir = path.join(tmpDir, 'dist-live-router');
const frontendDist = path.join(repoRoot, 'frontend', 'dist');

const children = [];
const servers = [];
let cleanedUp = false;

async function cleanup() {
  if (cleanedUp) return;
  cleanedUp = true;
  for (const child of children) {
    if (!child.killed) child.kill('SIGTERM');
  }
  for (const srv of servers) {
    srv.close();
  }
  await new Promise((r) => setTimeout(r, 250));
  for (const child of children) {
    if (child.exitCode === null) child.kill('SIGKILL');
  }
  await fs.rm(tmpDir, { recursive: true, force: true }).catch(() => {});
}

process.on('SIGINT', async () => {
  await cleanup();
  process.exit(0);
});
process.on('SIGTERM', async () => {
  await cleanup();
  process.exit(0);
});
process.on('exit', () => {
  for (const child of children) {
    if (child.exitCode === null) child.kill('SIGKILL');
  }
});

try {
  for (const rel of ['.vite/manifest.json', '.vite/importmap.json']) {
    const reqPath = path.join(frontendDist, rel);
    try {
      await fs.access(reqPath);
    } catch {
      throw new Error(
        `Missing required frontend metadata file ${reqPath}. Run "cd frontend && npm run build" first (and in CI ensure actions/upload-artifact uses include-hidden-files: true).`,
      );
    }
  }
  await fs.cp(path.join(repoRoot, 'starters', 'company'), siteDir, { recursive: true });
  await fs.mkdir(binDir, { recursive: true });

  console.log('[e2e] Building cmd/cms, cmd/api, cmd/prerender...');
  const cmsBin = path.join(binDir, 'cms');
  const apiBin = path.join(binDir, 'api');
  const prerenderBin = path.join(binDir, 'prerender');

  await runCommand('go', ['build', '-o', cmsBin, './cmd/cms'], { cwd: repoRoot });
  await runCommand('go', ['build', '-o', apiBin, './cmd/api'], { cwd: repoRoot });
  await runCommand('go', ['build', '-o', prerenderBin, './cmd/prerender'], { cwd: repoRoot });

  console.log('[e2e] Prerendering Live MPA and client-router fixtures...');
  await runCommand(
    prerenderBin,
    ['-site', siteDir, '-frontend', frontendDist, '-out', liveDir, '-base-url', `http://127.0.0.1:${LIVE_PORT}`],
    { cwd: repoRoot },
  );
  await runCommand(
    prerenderBin,
    [
      '-site',
      siteDir,
      '-frontend',
      frontendDist,
      '-out',
      liveRouterDir,
      '-base-url',
      `http://127.0.0.1:${LIVE_ROUTER_PORT}`,
      '-client-router',
    ],
    { cwd: repoRoot },
  );

  servers.push(await startStaticServer(liveDir, LIVE_PORT));
  servers.push(await startStaticServer(liveRouterDir, LIVE_ROUTER_PORT));

  const apiProc = spawn(apiBin, [], {
    cwd: repoRoot,
    env: {
      ...process.env,
      HOST: '127.0.0.1',
      PORT: String(API_PORT),
      ALTCHA_HMAC_SECRET: 'e2e-test-hmac-secret-do-not-use-in-prod',
      FORM_DB_PATH: path.join(tmpDir, 'forms.db'),
      FORMS_STORAGE: 'local',
      FORMS_DIR: path.join(siteDir, 'forms'),
    },
    stdio: 'inherit',
  });
  children.push(apiProc);

  const cmsProc = spawn(
    cmsBin,
    [
      '-site',
      siteDir,
      '-site-api-url',
      `http://127.0.0.1:${API_PORT}`,
      '-pagefind-auto=false',
      '-draft-index-db',
      path.join(tmpDir, 'draft-index.db'),
      '-ai-bot=false',
    ],
    {
      cwd: repoRoot,
      env: {
        ...process.env,
        HOST: '127.0.0.1',
        PORT: String(CMS_PORT),
        GIT_PROVIDER: 'local',
        SITE_URL: `http://127.0.0.1:${CMS_PORT}`,
      },
      stdio: 'inherit',
    },
  );
  children.push(cmsProc);

  await Promise.all([
    waitForUrl(`http://127.0.0.1:${CMS_PORT}/admin/`),
    waitForUrl(`http://127.0.0.1:${API_PORT}/api/health`),
    waitForUrl(`http://127.0.0.1:${LIVE_PORT}/`),
    waitForUrl(`http://127.0.0.1:${LIVE_ROUTER_PORT}/`),
  ]);

  console.log(
    `[e2e] Ready: cms=:${CMS_PORT} api=:${API_PORT} live=:${LIVE_PORT} live-router=:${LIVE_ROUTER_PORT}`,
  );
  // Keep alive until Playwright stops webServer
  await new Promise(() => {});
} catch (err) {
  console.error('[e2e] Startup failed:', err);
  await cleanup();
  process.exit(1);
}
