# Local Development Guide

This guide walks through starting the frontend bundle, CMS preview server (`cmd/cms`), stateless Forms API (`cmd/api`), AI RAG bot (`cmd/bot`), and static prerenderer (`cmd/prerender`) locally. For site content & widget authoring see [SITE_AUTHORING.md](SITE_AUTHORING.md); for production/staging deployments see [DEPLOY.md](DEPLOY.md).

---

## 1. One-Time Setup

1. Clone with the example site submodule (or link your own site repo at `./site`) and install frontend dependencies:
   ```sh
   git submodule update --init --recursive
   cd frontend
   npm ci
   ```
   > **Tip — Try a minimal starter first:** You can skip `./site` and run immediately against the built-in starters ([`starters/README.md`](starters/README.md)): `go run ./cmd/cms -site ./starters/company` or `go run ./cmd/cms -site ./starters/docs`.
2. Copy the per-service environment templates as needed — [`.env.draft.cms.example`](.env.draft.cms.example), [`.env.draft.api.example`](.env.draft.api.example), [`.env.draft.bot.example`](.env.draft.bot.example), [`.env.draft.llm.example`](.env.draft.llm.example), [`.env.live.api.example`](.env.live.api.example), [`.env.live.bot.example`](.env.live.bot.example), and [`.env.live.llm.example`](.env.live.llm.example) — into local `.env.dev` / `.env.draft` / `.env.live` files.
   - Out of the box, local development works with **zero external services**:
     - Without `GIT_PROVIDER` / `GIT_TOKEN`, `cmd/cms` runs in **local filesystem dev mode**, reading and writing `./site/content` (and `./site/static`) directly on disk while keeping a `live` baseline snapshot in memory for Review Diff (`draft` -> `live` always refers to your **site content repository**, whereas `buddha-cms` engine development targets `main`; set `GIT_PROVIDER=memory` for ephemeral in-memory mode).
     - OIDC login (e.g. Microsoft Entra ID) is gated behind `-oidc` / `OIDC_ENABLED=true` (disabled by default in local dev). When enabled, claim-based allow/deny access for Media Library, Forms, Templates, Widgets, Schemas, Site CSS, Publish, and specific content types is controlled via `site/content/permissions.yaml` and `site/schemas/*.yaml` (**fails closed** when `permissions.yaml` is missing or omits an `allow:` map).
   - To connect a real Git repository or OIDC provider, fill in the variables in `.env.draft` (see [README.md](README.md#environment-variables)).

### Encrypted Environment Variables (Varlock)

Secrets (such as `ALTCHA_HMAC_SECRET`, `GIT_TOKEN`, `OIDC_CLIENT_SECRET`, `OIDC_SESSION_SECRET`, `MEDIA_S3_SECRET_KEY`, `MEDIA_SFTP_PASSWORD`, `MEDIA_SFTP_KEY`, and `LLM_API_KEY`) are managed and encrypted locally with **Varlock** so plaintext secrets do not sit on disk or in AI context windows.

1. **Install Varlock:**
   - **Windows (PowerShell, requires Node.js 22+):**
     ```powershell
     npm install -g varlock
     ```
   - **macOS / Linux:**
     ```sh
     brew install dmno-dev/tap/varlock
     # or
     curl -sSfL https://varlock.dev/install.sh | sh -s
     ```
2. **Schema (`.env.schema`):**
   - [`.env.schema`](.env.schema) is checked into Git and defines `# @defaultSensitive=false`, `# @currentEnv=$APP_ENV`, `APP_ENV=dev`, and `# @sensitive` on secret keys.
3. **Encrypt your local `.env*` files in-place:**
   - **Windows (PowerShell):**
     ```powershell
     varlock encrypt --file .env
     $env:APP_ENV = "dev"; varlock encrypt --file .env.dev
     $env:APP_ENV = "draft"; varlock encrypt --file .env.draft
     $env:APP_ENV = "live"; varlock encrypt --file .env.live
     Remove-Item Env:APP_ENV
     ```
   - **macOS / Linux (Bash / zsh):**
     ```sh
     varlock encrypt --file .env
     APP_ENV=dev varlock encrypt --file .env.dev
     APP_ENV=draft varlock encrypt --file .env.draft
     APP_ENV=live varlock encrypt --file .env.live
     ```
   - To add or rotate a single secret without writing plaintext to disk, run `varlock encrypt --key GIT_TOKEN` and paste the output `varlock("local:...")` line into the target `.env*` file.
   - `varlock("local:...")` binds ciphertexts to your local machine (Windows TPM / macOS Secure Enclave / Linux Secret Service). Keep `.env`, `.env.dev`, `.env.draft`, and `.env.live` out of Git — only commit [`.env.schema`](.env.schema).
4. **Switching `APP_ENV` (`dev` / `draft` / `live`) in Development:**
   - **Persistent local default (CLI + VS Code `F5` + Tasks):** Put `APP_ENV=draft` (or `dev` / `live`) in `.env` (git-ignored), or run the VS Code task **`Varlock: Switch APP_ENV`** (`Ctrl+Shift+P` -> `Tasks: Run Task` -> **`Varlock: Switch APP_ENV`**). `.env` only needs `APP_ENV=<env>` (plus any optional shared local defaults like `LIGHTHOUSE_*`), while environment-specific values stay in `.env.dev`, `.env.draft`, and `.env.live`; **`Varlock: Switch APP_ENV`** only updates the `APP_ENV=...` line and preserves any other variables in `.env`. Varlock loads `.env.schema` -> `.env` -> `.env.local` -> `.env.<APP_ENV>` (later wins, with process env highest).
   - **One-off CLI override (highest precedence):**
     - PowerShell: `$env:APP_ENV = "draft"; varlock run -- go run ./cmd/cms -dev`
     - Bash / zsh: `APP_ENV=draft varlock run -- go run ./cmd/cms -dev`
   - **Note:** Because `.env.schema` declares `# @currentEnv=$APP_ENV`, Varlock ignores `--env` CLI flags in favor of `$APP_ENV` — always switch via `.env` or the `APP_ENV` environment variable.
   - **Useful inspection commands:** `varlock load` (validate & show masked summary), `varlock reveal` (inspect decrypted values), and `varlock lock` (clear active decryption cache).

#### Adding & Encrypting New Environment Variables

1. **Declare the variable in [`.env.schema`](.env.schema)** (checked into Git):
   - For a non-sensitive setting, add an optional `# @type=...` decorator (`port`, `boolean`, `url`, `number`, `email`, `enum(...)`) and default value.
   - For a secret variable, add `# @sensitive` directly above the key and leave its value empty in `.env.schema`:
     ```env
     # API token for external service
     # @sensitive
     MY_NEW_SECRET=
     ```
   - *(Optional: also document it in [`.env.example`](.env.example).)*
2. **Add and encrypt the value in your local `.env*` file(s)** (choose either):
   - **Without writing plaintext to disk (recommended):**
     ```sh
     varlock encrypt --key MY_NEW_SECRET
     ```
     Paste the secret at the hidden prompt, then copy the generated `MY_NEW_SECRET=varlock("local:...")` line into `.env.dev`, `.env.draft`, and/or `.env.live`.
   - **Encrypting plaintext lines already added to a file in-place:**
     Add `MY_NEW_SECRET=your-secret` to `.env.draft` (or `.env.dev` / `.env.live`), then run with the matching `APP_ENV`:
     - PowerShell: `$env:APP_ENV = "draft"; varlock encrypt --file .env.draft; Remove-Item Env:APP_ENV`
     - Bash / zsh: `APP_ENV=draft varlock encrypt --file .env.draft`
     *(Varlock only encrypts files in the currently loaded env graph and only keys tagged `# @sensitive` in `.env.schema`.)*
3. **Verify:** Run `varlock load` (or the VS Code task **`Varlock: Validate Env (load)`**) to confirm the new key validates and sensitive keys display masked.

### Media Storage Strategy (`dev` -> `draft` -> `live` in Site Content Repo)

Splitting `MEDIA_STORAGE` per environment gives a clean, stateless workflow on your **site content repository** (`GIT_REPO` / `./site`) with **zero impact on production** while editors draft content and upload media (`buddha-cms` engine code remains on `main`):

| Environment | Env file | `MEDIA_STORAGE` | Behavior |
| :--- | :--- | :--- | :--- |
| **Local Dev** | `.env.dev` | `local` | Writes uploads directly to `./site/media_lib` on local disk — fast iteration with zero external services and no Git commits. |
| **Draft (`draft`)** | `.env.draft` | `git` | Commits uploaded WebP variants, documents, and `content/media.yaml` atomically to the **site content repo's** `draft` branch via the Git provider API. The `cmd/cms` container stays 100% stateless (no persistent volume needed), every upload is reviewable in the site repo's `draft` -> `live` diff, and **nothing touches `live` storage** until approved and merged. |
| **Live (`live`)** | `.env.live` / CI/CD | `sftp` *(or `s3`)* | When `draft` is merged into `live` in the **site content repo**, its CI/CD pipeline uploads only changed/deleted `media_lib/` files to the production SFTP server (or S3 bucket) in Step 3 right after HTML goes live, keeping `dist/static/media_lib/` excluded from HTML job artifacts. |

> **Performance note for large `media_lib/` libraries:** Using `MEDIA_STORAGE=git` on `draft` works very well for small-to-medium media libraries, but **Git is not optimized for very large binary stores**. If `media_lib/` grows to hundreds of megabytes or gigabytes (e.g. many high-res images, large PDFs, or videos), Git repository size, clone/fetch times, CI checkout duration, and Git API latency will increase over time because Git retains historical binary blobs in `.git/objects`. Once media volume becomes large, switch `draft` directly to `MEDIA_STORAGE=s3` or `MEDIA_STORAGE=sftp` (writing to a draft prefix/bucket or directly to CDN storage) so Git tracks only the lightweight `content/media.yaml` manifest.

### Testing an External Site Locally (`.env.dev` + VS Code)

To run and debug a separate site repository outside `./site` (for example `../my-other-site`):

1. Ensure `APP_ENV=dev` in `.env` (or run **`Tasks: Run Task` -> `Varlock: Switch APP_ENV`**).
2. Set the site paths and local form-results allowlist in `.env.dev`:
   ```dotenv
   SITE_DIR=../my-other-site
   FORMS_DIR=../my-other-site/forms
   FORM_DB_PATH=../my-other-site/data/forms.db
   GIT_PROVIDER=
   FORM_RESULTS_ALLOWED_IPS=127.0.0.1/32,::1/128
   ```
   - **`SITE_DIR`** is read automatically by `cmd/cms`, `cmd/prerender`, and Vite (**`Build Frontend (Vite)`** / **`Watch Frontend (Vite)`** run via `varlock run`), so custom Light DOM Lit `.ts` widgets in `<SITE_DIR>/widgets/*/*.ts` and `<SITE_DIR>/components/*/*.ts` are bundled automatically.
   - **`GIT_PROVIDER=`** (empty) keeps `cmd/cms` in local filesystem dev mode reading and writing `<SITE_DIR>` directly on disk.
   - **`FORM_RESULTS_ALLOWED_IPS=127.0.0.1/32,::1/128`** (along with `FORM_RESULTS_SECRET` and `SITE_API_URL=http://127.0.0.1:8081`) lets local Draft `cmd/cms` query `/api/form-results*` on local `cmd/api` (that endpoint fails closed when either the IP allowlist or secret is empty).
   - `MEDIA_LOCAL_DIR` defaults automatically to `<SITE_DIR>/media_lib` when left empty.
3. For a quick one-off CLI override without editing `.env.dev`:
   ```sh
   SITE_DIR=../my-other-site npm --prefix frontend run build
   SITE_DIR=../my-other-site varlock run -- go run ./cmd/cms -dev
   ```

---

## 2. Build or Watch the Frontend (`frontend/`)

`cmd/cms` and `cmd/prerender` serve the compiled Light DOM Lit + CSS bundle from `frontend/dist/`.

- **With VS Code:** You do **not** need to build manually before debugging—the Go launch configurations in [`.vscode/launch.json`](.vscode/launch.json) automatically run the **`Build Frontend (Vite)`** `preLaunchTask` when you click the **Start Debugging** button (`F5`).
- **Watch mode (recommended while editing `.ts` or `.css`):**
  - **VS Code Task:** Open Command Palette (`Ctrl+Shift+P`) -> `Tasks: Run Task` -> **`Watch Frontend (Vite)`**.
  - **CLI:**
    ```sh
    cd frontend
    npx vite build --watch
    ```

### Updating Frontend Packages (`frontend/package.json`)

From inside `frontend/`:

1. **Check available updates** (`Wanted` = within your `^` range; `Latest` = newest release including major bumps):
   ```sh
   cd frontend
   npm outdated
   ```
2. **Update packages** (pick one):
   - **Safe updates only (minor/patch within `^` ranges):**
     Plain `npm update` only updates `package-lock.json` and `node_modules`. Pass `--save` (or `-S`) to also rewrite `package.json`:
     ```sh
     npm update --save --dry-run   # optional preview
     npm update --save
     ```
   - **Single package to latest (including major version):**
     ```sh
     npm install <pkg>@latest
     ```
   - **All packages to absolute latest (including major versions + updating `package.json`):**
     ```sh
     npx npm-check-updates -u
     npm install
     ```
     *(Or approve major bumps interactively: `npx npm-check-updates -i`)*
   - **Production `dependencies` only (keep `devDependencies` like `vite`/`typescript` pinned):**
     ```sh
     npx npm-check-updates -u --dep prod
     npm install
     ```
3. **Verify & audit before committing:**
   ```sh
   npm run typecheck && npm run test:coverage && npm run build && npm run verify:bundle
   npm audit --omit=dev --audit-level=high
   ```
   After any major version bump (especially `vite`, `marked`, or `typescript`), also smoke-test `cmd/prerender` against a starter or `./site`. Always commit **`frontend/package.json`** and **`frontend/package-lock.json`** together because CI runs `npm ci`.

### Updating Go Modules (`go.mod`)

From the repository root:

1. **Check available updates** (direct dependencies):
   ```sh
   go list -u -m -f '{{if and (not .Indirect) .Update}}{{.Path}} {{.Version}} -> {{.Update.Version}}{{end}}' all
   ```
2. **Update modules** (pick one):
   - **Patch releases only:** `go get -u=patch ./...`
   - **Minor & patch updates:** `go get -u ./...`
   - **Single module:** `go get <module>@latest` *(major `v2+` bumps require updating `<module>/vN` import paths in `.go` files first)*
3. **Tidy, verify, and audit before committing:**
   ```sh
   go mod tidy && go vet ./... && go test -race ./...
   go run golang.org/x/vuln/cmd/govulncheck@latest ./...
   ```
   Always commit **`go.mod`** and **`go.sum`** together.

---

## 3. Start the CMS & Draft Preview (`cmd/cms`)

- **With VS Code Debug button (`F5`):**
  1. Open the **Run and Debug** panel (`Ctrl+Shift+D`).
  2. Select **`Debug CMS + Draft Preview (cmd/cms)`** (or **`Debug Full Stack (CMS + Chrome)`** to also attach Chrome to `frontend/` TypeScript source maps).
  3. Click the green **Start Debugging** play button (`F5`). This runs **`Prepare CMS Debug (Varlock + Vite)`** (starting **`Watch Frontend (Vite)`** and a memory-only `varlock run -- dlv dap --listen=127.0.0.1:2345` debugger server with zero plaintext secrets on disk) and launches `cmd/cms` on `http://localhost:8080`.
- **With CLI:**
  ```sh
  varlock run -- go run ./cmd/cms -dev
  ```
  *(Pass `-dev` or set `DEV_RELOAD=true` to automatically reload templates, Vite asset manifest, and media manifest on change. Draft Pagefind search indexes rebuild automatically in the background after saves/uploads; disable with `-pagefind-auto=false`. Draft metadata, relations, media refs, and lazy Markdown bodies use a local disposable SQLite WAL + FTS5 index configured via `-draft-index-db` / `DRAFT_INDEX_DB` — default `<tmp>/buddha-cms-draft-index.db`, set `off` to disable — enabling fast FTS5 admin lists and warm restarts. `cmd/cms` shuts down gracefully on `SIGINT`/`SIGTERM`, draining HTTP, background rebuilds, and closing the index.)*

Open in your browser:
- **Draft Preview:** `http://localhost:8080/`
- **CMS Studio:** `http://localhost:8080/admin/`

In CMS Studio you can:
- Browse **Content Types** (`/admin/content-types/`) with live debounced search & pagination (plus live **who's editing/viewing** badges and auto-refresh on remote changes), and edit any schema-defined content type plus **Site Settings & Layout**. Saves support optimistic concurrency control across **Entities**, **Studio** (schemas, templates, components, CSS), and **Forms**: `GET` returns `sha` (and `ETag` with `Cache-Control: no-store`), and `POST` accepts `expected_sha` / `If-Match` (plus `create_only` / `If-None-Match: *` for new entities), returning `409 Conflict` with `current_sha`, `last_author`, `last_date`, and `last_message` on concurrent edits. Real-time presence over SSE (`/api/admin/events`) shows active viewers/editors, an advisory soft-lock banner with **Take over** / **Edit anyway**, automatic reload when a clean editor receives a remote save, and an immediate conflict banner when dirty. In `<cms-form>`, conflicts preserve unsaved edits and show **Smart merge** (3-way auto-merge of non-overlapping frontmatter/body fields), **Reload latest version**, **Overwrite with my changes**, and **Dismiss** actions. When OIDC is disabled in local dev, each browser tab gets a fallback `Editor #<id>` label so multi-tab testing works out of the box (and same-user multi-tab sessions display *"Another tab"* when OIDC is enabled). Adding a new content type, template, schema, stylesheet, or custom widget requires **zero Go or engine code changes** — only adding declarative files under `site/schemas/`, `site/templates/`, `site/components/`, `site/widgets/`, `site/forms/`, `site/styles/`, and `site/content/`. See [SITE_AUTHORING.md](SITE_AUTHORING.md).
- Manage images (client-side WebAssembly WebP conversion) and documents (PDF, DOCX, XLSX, ...) in the **Media Library** (`/admin/media/`).
- Edit public **Templates** (`/admin/templates/`, with drag-and-drop fields & live AST schema-field validation with exact line numbers and typo suggestions), **Content Type Schema's** (`/admin/schemas/`, which auto-scaffold missing starter detail/overview templates on save), and **Site CSS** (`/admin/css/`, editable `styles/themes/light.css` and `styles/themes/dark.css`, applied automatically via browser/OS `prefers-color-scheme`). When backed by a Git provider (`github`, `gitlab`, `forgejo`, or `memory`), every template, schema, CSS, and content editor includes a **Version History & Diff** modal (`<cms-file-history>`) to inspect older revisions, compare line-by-line diffs between any two commits, and restore a previous version to `Draft`.
- Inspect the `Live..Draft` diff and merge `Draft -> Live`.

---

## 4. Start the Stateless Site API (`cmd/api`)

For security and separation of concerns, `cmd/cms` (Draft-only Admin API) and `cmd/api` (public generic Forms API `/api/forms/{id}`, `/api/challenge`, `/api/health`) are completely separate services and run in separate containers. Domain-specific APIs such as `/api/cost-estimates*` live in the standalone `buddha-cms-example-api` repository (run alongside `cmd/api` on its own port behind the reverse proxy). See [DEPLOY.md](DEPLOY.md) for full topology details.

- **With Docker Compose (Draft with Nginx reverse proxy):**
  ```sh
  docker compose -f deploy/docker-compose.draft.yml up --build
  ```
  Nginx splits `/api/(cms|admin|media|review|auth)/*` and `/admin/*` to the `cms` container (`cmd/cms:8080`) and public `/api/*` form endpoints (`/api/forms/*`, `/api/challenge`, `/api/health`) to the `api` container (`cmd/api:8081`).
- **With VS Code Debug button (`F5`) / CLI (without Docker):**
  1. Choose **`Debug Draft Stack (CMS + Site API)`** (or **`Debug Full Stack (CMS + Site API + Chrome)`**) in Run & Debug (`Ctrl+Shift+D`) to launch `cmd/cms` on `127.0.0.1:8081` (with `SITE_API_URL=http://127.0.0.1:8082`) and `cmd/api` on `127.0.0.1:8082` side-by-side with full Go breakpoints in both services.
  2. Or from CLI, start `PORT=8082 varlock run -- go run ./cmd/api` (PowerShell: `$env:PORT = "8082"; varlock run -- go run ./cmd/api`) and set `SITE_API_URL=http://127.0.0.1:8082` in `.env.draft` (or pass `-site-api-url`).

For **Live** (static `dist/` + `cmd/api` behind Nginx/HAProxy, with **no** CMS container):
```sh
varlock run -- go run ./cmd/prerender -site ./site -frontend ./frontend/dist -out ./dist -pagefind
docker compose -f deploy/docker-compose.live.yml up --build
```

---

## 5. Test Static Prerendering & Search (`cmd/prerender`)

- **With VS Code Debug button (`F5`):**
  1. Open **Run and Debug** (`Ctrl+Shift+D`).
  2. Select **`Debug Prerender CLI (cmd/prerender)`** and click **Start Debugging** (`F5`). This builds `frontend/` and runs `cmd/prerender` into `./dist` with breakpoints enabled.
  3. To debug an incremental build, temporarily add `"-changed", "content/doctors/dr-jan-peeters.md"` to `"args"` in [`.vscode/launch.json`](.vscode/launch.json).
- **With CLI (including Pagefind custom-record search indexes):**
  ```sh
  cd frontend && npm run build
  cd ..
  varlock run -- go run ./cmd/prerender -site ./site -frontend ./frontend/dist -out ./dist -pagefind
  ```
  To test incremental prerendering from the CLI:
  ```sh
  varlock run -- go run ./cmd/prerender -site ./site -frontend ./frontend/dist -out ./dist -changed content/doctors/dr-elena-vance-en.md -pagefind
  ```
- **Testing Static Asset Delta Updates Locally (Import Maps & RFC 9842 `dcz`):**
  1. Build the frontend and inspect `frontend/dist/.vite/importmap.json` (maps `@app/<chunk>` to independent `/static/assets/<chunk>-<hex8>.js` URLs).
  2. Run a first prerender into `./dist`, edit `site/styles/custom.css` (or rebuild `frontend/`), and run `cmd/prerender -task=html` a second time into the same `./dist`:
     ```sh
     go run ./cmd/prerender -task=html -site ./site -frontend ./frontend/dist -out ./dist
     ```
  3. Inspect `dist/static/assets/deltas.json` and the generated `*.dcz.<dictHash8>` sidecars (only emitted when strictly smaller than `.br`). Run with `-prune-assets-days 14` to verify expired >14-day base files and their `.dcz.*` sidecars are pruned together while active assets stay intact.

---

## 6. IDE Debugging

- **VS Code:** Open Run & Debug (`Ctrl+Shift+D`) and press **`F5`** (requires `dlv` on `PATH`, e.g. via VS Code's `Go: Install/Update Tools` -> `dlv` or `go install github.com/go-delve/delve/cmd/dlv@latest`):
  - Run **`Tasks: Run Task`** -> **`Varlock: Switch APP_ENV`** (or edit `APP_ENV` in `.env`) to choose `dev`, `draft`, or `live` before debugging. Every Go debug configuration launches a background `varlock run -- dlv dap --listen=127.0.0.1:<port>` task (`2345` CMS, `2346` API, `2347` Bot, `2348` Prerender) and attaches VS Code to it — decrypted secrets stay **in memory only** and never touch disk. When debugging stops, `dlv dap` exits cleanly so the next `F5` picks up any `APP_ENV` or secret changes. Program output appears in VS Code's **Debug Console**.
  - **Debug Draft Stack (CMS + Site API + Chat Bot)** — launches `cmd/cms`, `cmd/api`, and `cmd/bot` together.
  - **Debug Full Stack (CMS + Site API + Chat Bot + Chrome)** — launches `cmd/cms`, `cmd/api`, `cmd/bot`, and attaches Chrome to `http://127.0.0.1:8081`.
  - **Debug CMS + Draft Preview (`cmd/cms`)** — runs **`Prepare CMS Debug (Varlock + Vite)`** and launches `cmd/cms` via Delve DAP on `:2345`.
  - **Debug Site API (`cmd/api`)** — runs **`Varlock: Delve DAP (API :2346)`** and launches `cmd/api` on `PORT=8081`.
  - **Debug Prerender: HTML Only (`cmd/prerender`)** — runs **`Prepare Prerender Debug (Varlock + Vite)`** and steps through static site generation via Delve DAP on `:2348`.
- **Zed:** Run `task: spawn` -> **Build Frontend (Vite)** (or **Watch Frontend (Vite)**), then press **`F4`** (`debugger: start`) and choose a Delve scenario from [`.zed/debug.json`](.zed/debug.json).

---

## 7. Performance & Per-Component CSS Rules

> **The 1-Rule CSS Guide:** Edit `styles/themes/light.css` (shared layout + light palette) and `styles/themes/dark.css` (dark overrides applied via browser/OS `prefers-color-scheme: dark`) in `/admin/css/`. Only touch per-component CSS when creating a new component.

When adding a new Light DOM Lit component or template block:
- Put site component/widget CSS alongside the component (`site/components/<name>/<name>.css` or `site/widgets/<tag>/<tag>.css`, or legacy `site/styles/components/<tag>.css` — never bloat `site/styles/custom.css`). Both `cmd/cms` (dev reload) and `cmd/prerender` (hashed `/static/assets/comp-<tag>-<hash>.css` + `.gz`/`.br`) discover and load it automatically **only on pages where the component appears**.
- Server-render semantic HTML for non-interactive components (or fallback HTML with `this.replaceChildren()` on mount for interactive components) and set explicit `width`/`height` on all `<img>` tags so `CLS = 0`.
- Keep pure static pages at 0 KB external JS by lazy-loading click-triggered widgets (like `<site-chatbot>` and `<cms-search mode="header">`).
- **Opt-in Client Router (`-client-router` / `CLIENT_ROUTER_ENABLED=true`, default disabled):** Enables `frontend/src/router.ts` (zero-dependency body-swapping router with hover prefetch, View Transitions, Declarative Partial Updates progressive enhancement, and `moveBefore()` state preservation). Mark persistent widgets with `data-persist="<key>"` (already set on `<site-chatbot data-persist="chat">`) and opt out links with `data-no-router`.
- Verify WCAG 2.1 AA contrast (`>= 4.5:1`) and ensure any `aria-label` on a button with visible text contains that visible text (WCAG 2.5.3).

---

## 8. Site-Wide Lighthouse Audits (`cmd/lighthouse`)

Audit every URL listed in a site's `sitemap.xml` (supports both `<urlset>` and nested `<sitemapindex>`) using Google Lighthouse and generate an interactive, sortable HTML summary dashboard (`lighthouse-report/index.html`) with links to each page's full Lighthouse report (`lighthouse-report/reports/*.report.html`).

Configure the default target URL, output directory, and parallel worker count in `.env` (see [`.env.example`](.env.example)):

```env
LIGHTHOUSE_URL=https://www.example.com
LIGHTHOUSE_OUT_DIR=./lighthouse-report
LIGHTHOUSE_CONCURRENCY=2
```

```sh
# Audit all URLs from LIGHTHOUSE_URL in .env (mobile preset -> ./lighthouse-report)
varlock run -- go run ./cmd/lighthouse

# Quick check on the first 5 pages
varlock run -- go run ./cmd/lighthouse -limit 5

# Override preset, concurrency, target URL, or filter by path substring
varlock run -- go run ./cmd/lighthouse -preset desktop -concurrency 3 -filter /over-ons/

# Resume an interrupted run (skips URLs that already have saved reports)
varlock run -- go run ./cmd/lighthouse -resume
```

### Auditing a Different Site (e.g. Old Production Site)

Pass `-sitemap` (or a positional `sitemap.xml` URL) and `-out` so you don't overwrite your default `./lighthouse-report` folder — `LIGHTHOUSE_URL` in `.env` is ignored when `-sitemap` is passed explicitly:

```sh
# Audit another site's sitemap.xml into a separate report folder
varlock run -- go run ./cmd/lighthouse -preset mobile -sitemap https://www.example.com/sitemap.xml -out ./lighthouse-report-old

# Or pass the sitemap.xml URL positionally
varlock run -- go run ./cmd/lighthouse -preset mobile -out ./lighthouse-report-old https://www.example.com/sitemap.xml
```

- **VS Code Tasks:** Run via `Tasks: Run Task` (defined in [`.vscode/tasks.json`](.vscode/tasks.json), wrapped with `varlock run --`):
  - **`Lighthouse: Audit Sitemap (Mobile)`** / **`(Desktop)`** / **`(Resume)`** — reads `LIGHTHOUSE_URL`, `LIGHTHOUSE_OUT_DIR`, and `LIGHTHOUSE_CONCURRENCY` from `.env`.
  - **`Lighthouse: Audit Custom Sitemap (Mobile)`** — prompts for any `sitemap.xml` URL (e.g. `https://www.example.com/sitemap.xml`) and destination folder (e.g. `./lighthouse-report-old`).
- **Host rewriting:** If `sitemap.xml` contains `<loc>` URLs for another domain (e.g. `www.` instead of `wwwlive.`), `cmd/lighthouse` automatically rewrites them to match `LIGHTHOUSE_URL` / `-url` (pass `-keep-sitemap-host` to disable). To generate `sitemap.xml` with the exact environment domain directly in CI/CD, set `SITE_URL_DRAFT` / `SITE_URL_LIVE` in your pipeline variables.
- **Parallelism note:** Each worker launches its own isolated headless Chrome/Edge instance (separate DevTools port and temp profile). Use `LIGHTHOUSE_CONCURRENCY=1` for the most consistent **Performance** scores on busy machines, or `2`–`3` for faster site-wide audits.
- **Prerequisites:** Local Chrome/Edge (auto-detected) and Node.js (`lighthouse` on `PATH` or auto-fetched via `npx --yes lighthouse`).
- **Report features:** Displays live terminal progress + ETA, writes `lighthouse-report/summary.json` and `lighthouse-report/index.html` incrementally after every page, supports **ASC/DESC sorting** on **Performance**, **Accessibility**, **Best Practices**, **SEO**, **LCP**, **CLS**, and **Size**, includes quick filters (`Any < 90`, `Perf < 90`, `A11y < 90`, `Errors`) + CSV export, and links each row directly to its full Lighthouse HTML report.

---

## 9. AI Bot Hybrid Retrieval & Future Optimizations

The RAG pipeline (`internal/rag`, `cmd/prerender -task=rag`, and `cmd/bot`) uses two zero-external-vector-DB layers:

1. **Deterministic Schema-Driven Context Enrichment (Zero LLM cost):**
   - Entity chunks automatically prepend `[<SchemaLabel> | <RelatedType>: <Title1>, <Title2>]` (derived from `schemas/*.yaml` + `Relations`/`Backlinks`) before `<Title> — <Heading>: <passage>`.
   - Referenced `media_lib` documents (`.pdf`, `.docx`, `.xlsx`, `.pptx`, `.txt`, `.csv`) prepend `[Document | Gerelateerd: <ReferencingPages>]`.
2. **Optional Hybrid Retrieval (BM25 + `int8` Embeddings + RRF):**
   - Set `RAG_EMBED_API_URL` (e.g. Ollama `http://127.0.0.1:11434/api/embed` or OpenAI-compatible `/v1/embeddings`) and `RAG_EMBED_MODEL`:
     - **Multilingual models:** `bge-m3` (default — ~1.2 GB weights / ~1.5–1.8 GB runtime RAM, 8,192-token context, best Dutch/medical retrieval on 8 GB hosts alongside `gemma3:4b`); lower-RAM alternatives: `paraphrase-multilingual` (~560 MB weights / ~1 GB RAM, 512 tokens) or `multilingual-e5-small` / `paraphrase-multilingual-MiniLM` (~300–450 MB RAM, 512 tokens).
   - At build time (`cmd/prerender -task=rag`), chunk embeddings are quantized to `int8` and cached by `sha256(model + text)` in `RAG_EMBED_CACHE_PATH` (default `./dist/rag/embed-cache.json`) so incremental rebuilds only embed changed chunks.
   - At runtime (`cmd/bot`), an in-memory cosine scan over ~2,000 chunks takes ~1–2 ms and is fused with BM25 via Reciprocal Rank Fusion (RRF). If `RAG_EMBED_API_URL` is unset or times out, `cmd/bot` falls back cleanly to BM25-only.
   - See [Model Sizing & Hardware Comparison (3 Server Tiers)](deploy/PODMAN-LIVE.md#model-sizing--hardware-comparison-3-server-tiers) for RAM/VRAM usage, CPU/GPU load, expected reply latency, and recommended chat + embedding sweet spots across small CPU-only (8–9 GB) and medium/large GPU servers.

> **Note (CI/CD):** To build Hybrid Retrieval (`BM25 + quantized int8 embeddings + RRF`) in CI/CD (`build_rag_index`), the **CI/CD runner must be able to connect to Ollama (`/api/embed`) or an OpenAI-compatible `/v1/embeddings` endpoint** running the exact same `RAG_EMBED_MODEL` as `cmd/bot`.
> - Typical CI/CD overhead with `.cache/rag/embed-cache.json` (`bge-m3`): **+2 to 6 min** cold / **+2 to 10 s** incremental on CPU (`< 1 s` incremental on GPU); see [Expected CI/CD Build Time Impact](deploy/PODMAN-LIVE.md#expected-cicd-build-time-impact-step-5-build_rag_index).

### Future AI Bot Optimization: LLM-Per-Chunk Contextual Summaries

LLM-generated per-chunk contextual summaries (Anthropic-style Contextual Retrieval) are intentionally **skipped by default**: generating one short summary per chunk (~1,500–2,500 chunks) on a low-RAM CPU-only host would add hours to a cold build for minimal gain on structured CMS pages that already carry `[SchemaLabel | Related: ...]` and `Title — Heading:` prefixes.

Consider adding it later **only** if evaluation shows real retrieval misses inside **long, unstructured PDF brochures** where dense embeddings + structural prefixes still lose passage context. To implement it safely:
- Generate summaries **only for `document` chunks** (not short structured entities), keyed by `sha256(model + prompt + chunk_text)` in a persistent build cache so unchanged PDFs incur zero LLM calls.
- Run the summarization pass against a fast CI/build-time LLM endpoint rather than the low-RAM runtime container.

---

## 10. Verification Before Committing

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request.

```sh
gofmt -w .
go vet ./...
go test -count=1 ./...
cd frontend && npm run typecheck && npm run test:coverage && npm run build && npm run verify:bundle
cd e2e && npm ci && npx playwright install chromium && npm test
```
