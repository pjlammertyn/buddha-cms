# Contributing to Buddha-CMS

Thank you for helping improve **Buddha-CMS**! Before opening a pull request, please review the architectural invariants and verification steps below.

---

## 1. Core Design Invariants

1. **100% Site-Agnostic Engine:**
   - **Never** hardcode site-specific content types, entity names, custom Lit widget tags, route paths, or brand styling from a `/site` folder anywhere in Go (`cmd/`, `internal/`) or engine frontend code (`frontend/src/`, `frontend/templates_admin/`).
   - Adding a new schema, template, CSS file, or custom widget in a site repository must work automatically with **zero** changes to `buddha-cms`.
2. **Light DOM Lit + `@lit-labs/signals`:**
   - Components must override `protected createRenderRoot() { return this; }` (no Shadow DOM) so global and per-component CSS cascade cleanly across SSR HTML and hydrated islands with zero flicker or layout shift (`CLS = 0`).
3. **Zero External JS on Static Pages:**
   - Keep purely static public pages at **0 KB** external JS; defer interactive global widgets (`<cms-search mode="header">`, `<site-chatbot>`) until interaction, and keep admin bundles isolated in `frontend/src/admin.ts`.
4. **Go / Rust First Build Tooling:**
   - Heavy build and compression work belongs in Go goroutines or Rust (`pagefind`). Avoid unnecessary Node/runtime dependencies.
5. **Security Fail-Closed Defaults:**
   - Preserve `bluemonday` sanitization, CSRF/origin checks, RBAC fail-closed checks, IP/secret guards on `/api/form-results*`, and decompression/path-containment bounds.

---

## 2. Development Setup

See [DEVELOPMENT.md](DEVELOPMENT.md) for local setup, Varlock encrypted `.env` files, and VS Code / Zed debugging configurations, and [ARCHITECTURE.md](ARCHITECTURE.md) for system design details.

```sh
# 1. Install frontend dependencies
cd frontend && npm ci && cd ..

# 2. (Optional) Initialize the example site submodule for full integration testing
git submodule update --init --recursive
```

Note that CI runs `go test -race ./...` and `npm run build` **without** requiring `./site` (unit tests use synthetic `t.TempDir()` fixtures alongside optional real-site integration checks when `testdata/site` or `./site` is present).

---

## 3. Required Checks Before Opening a Pull Request

Run all checks locally before committing:

```sh
# Format and vet Go code
gofmt -w .
go vet ./...

# Run full Go test suite
go test -race -count=1 ./...

# Type-check, run unit tests with coverage thresholds, build, and verify the frontend bundle
cd frontend && npm run typecheck && npm run test:coverage && npm run build && npm run verify:bundle && cd ..

# Run Playwright E2E tests against real cmd/cms, cmd/api, and cmd/prerender (first time: npx playwright install --with-deps chromium)
cd e2e && npm ci && npm test && cd ..
```

If `./site` is linked locally, also verify static prerendering:

```sh
go run ./cmd/prerender -site ./site -frontend ./frontend/dist -out ./dist -pagefind -rag
```

---

## 4. Pull Request Guidelines

- Keep PRs focused and include unit tests (`*_test.go`) covering new behavior, edge cases, and security boundaries.
- **Frontend test-on-touch coverage ratchet:** PRs modifying `frontend/src/` (especially the large components `cms-form.ts`, `cms-studio-editor.ts`, `cms-media-library.ts`, `cms-form-builder.ts`, `cms-public-form.ts`, or `router.ts`) should add Vitest unit/component tests (extracting pure helpers where helpful) or Playwright E2E coverage for the changed behavior, and must keep the per-file coverage thresholds in `frontend/vitest.config.ts` green.
- Do not commit plaintext secrets, local `.env.*` files, `dist/`, or site-specific customer content into `buddha-cms`.
- Update relevant documentation ([README.md](README.md), [DEVELOPMENT.md](DEVELOPMENT.md), [DEPLOY.md](DEPLOY.md), [SITE_AUTHORING.md](SITE_AUTHORING.md), [ARCHITECTURE.md](ARCHITECTURE.md)) when behavior or environment variables change.
