import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';
import { applyStableImportMap } from '../vite.config';

const tempDirs: string[] = [];

afterEach(async () => {
  await Promise.all(tempDirs.splice(0).map((dir) => fs.rm(dir, { recursive: true, force: true })));
});

describe('applyStableImportMap', () => {
  it('rewrites chunk imports to @app/* specifiers while preserving worker entries', async () => {
    const tmpDir = await fs.mkdtemp(path.join(os.tmpdir(), 'buddha-importmap-'));
    tempDirs.push(tmpDir);

    const assetsDir = path.join(tmpDir, 'assets');
    const viteMetaDir = path.join(tmpDir, '.vite');
    await fs.mkdir(assetsDir, { recursive: true });
    await fs.mkdir(viteMetaDir, { recursive: true });

    const sharedOld = 'lit-runtime-1111aaaa.js';
    const mainOld = 'main-2222bbbb.js';
    const workerOld = 'sha-3333cccc.js';

    await fs.writeFile(path.join(assetsDir, sharedOld), 'export const x = 1;\n', 'utf8');
    await fs.writeFile(
      path.join(assetsDir, mainOld),
      `import { x } from "./${sharedOld}";\nconsole.log(x);\n`,
      'utf8',
    );
    const workerSrc = 'self.onmessage = () => postMessage("ok");\n';
    await fs.writeFile(path.join(assetsDir, workerOld), workerSrc, 'utf8');

    const manifest = {
      'src/main.ts': { file: `assets/${mainOld}`, isEntry: true },
      _lit: { file: `assets/${sharedOld}` },
      'worker.ts': { file: `assets/${workerOld}`, isWorker: true },
    };
    await fs.writeFile(path.join(viteMetaDir, 'manifest.json'), JSON.stringify(manifest), 'utf8');

    await applyStableImportMap(tmpDir, '/static/');

    const importMap = JSON.parse(await fs.readFile(path.join(viteMetaDir, 'importmap.json'), 'utf8'));
    expect(Object.keys(importMap.imports)).toEqual(['@app/lit-runtime', '@app/main']);

    for (const url of Object.values(importMap.imports) as string[]) {
      expect(url.startsWith('/static/assets/')).toBe(true);
      const diskPath = path.join(tmpDir, url.slice('/static/'.length));
      await expect(fs.access(diskPath)).resolves.toBeUndefined();
    }

    const updatedManifest = JSON.parse(await fs.readFile(path.join(viteMetaDir, 'manifest.json'), 'utf8'));
    const newMainPath = path.join(tmpDir, updatedManifest['src/main.ts'].file);
    const newMainSrc = await fs.readFile(newMainPath, 'utf8');
    expect(newMainSrc).toContain('from "@app/lit-runtime"');
    expect(newMainSrc).not.toContain(sharedOld);

    // Worker must stay completely untouched
    expect(updatedManifest['worker.ts'].file).toBe(`assets/${workerOld}`);
    expect(await fs.readFile(path.join(assetsDir, workerOld), 'utf8')).toBe(workerSrc);
  });
});
