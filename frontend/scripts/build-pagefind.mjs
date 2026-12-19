import fs from 'node:fs/promises';
import path from 'node:path';
import * as pagefind from 'pagefind';

async function readStdin() {
  const chunks = [];
  for await (const chunk of process.stdin) {
    chunks.push(chunk);
  }
  return Buffer.concat(chunks).toString('utf8');
}

async function main() {
  const raw = (await readStdin()).trim();
  if (!raw) {
    throw new Error('Expected JSON manifest on stdin');
  }

  const manifest = JSON.parse(raw);
  const scopes = Array.isArray(manifest.scopes) ? manifest.scopes : [];

  try {
    for (const scope of scopes) {
      const records = Array.isArray(scope.records) ? scope.records : [];
      if (records.length === 0) {
        continue;
      }

      const { index, errors: createErrors } = await pagefind.createIndex({
        forceLanguage: scope.lang,
      });
      if (createErrors?.length || !index) {
        throw new Error(`createIndex(${scope.name}) failed: ${(createErrors || []).join('; ')}`);
      }

      try {
        for (const rec of records) {
          const { errors: addErrors } = await index.addCustomRecord({
            url: rec.url,
            content: rec.content,
            language: rec.language || scope.lang,
            meta: rec.meta,
            filters: rec.filters,
            sort: rec.sort,
          });
          if (addErrors?.length) {
            throw new Error(`addCustomRecord(${scope.name}, ${rec.url}) failed: ${addErrors.join('; ')}`);
          }
        }

        if (typeof scope.name !== 'string' || !/^[a-z0-9][a-z0-9_-]*$/.test(scope.name)) {
          throw new Error(`Invalid scope name: ${scope.name}`);
        }
        const outputPath = path.resolve(scope.output);
        if (
          path.basename(outputPath) !== scope.name ||
          path.basename(path.dirname(outputPath)) !== 'pagefind'
        ) {
          throw new Error(`Unsafe Pagefind output path refused: ${outputPath}`);
        }
        await fs.rm(outputPath, { recursive: true, force: true });

        const { errors: writeErrors } = await index.writeFiles({ outputPath });
        if (writeErrors?.length) {
          throw new Error(`writeFiles(${scope.name}) failed: ${writeErrors.join('; ')}`);
        }

        console.log(`pagefind (${scope.name}): indexed ${records.length} custom records -> ${scope.output}`);
      } finally {
        await index.deleteIndex();
      }
    }
  } finally {
    await pagefind.close();
  }
}

main().catch((err) => {
  console.error(err instanceof Error ? err.message : String(err));
  process.exit(1);
});
