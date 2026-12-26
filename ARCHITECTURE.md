# Buddha-CMS — System Architecture

## 1. Overview
**Buddha-CMS** (*"Be zen with your website security."*) is a **Git-backed, schema-driven Jamstack CMS and static site generator** paired with a **stateless dynamic API microservice**.

The engine (`buddha-cms`) is cleanly separated from site content (e.g. `buddha-cms-example`, optionally linked as `./site` submodule for local development; set `GIT_SITE_PREFIX` if site files live under a subdirectory in Git).

- **Backend & CLI:** Go (`net/http`, `goldmark`, `goldmark-meta`, `bluemonday`, `yaml.v3`, `golang.org/x/image/draw`, `nativewebp`)
- **Frontend Components:** TypeScript, Lit (`LitElement` rendered strictly in **Light DOM**), `@lit-labs/signals`, `marked`, `dompurify`, Pagefind
- **Primary Database / Storage (Site Content Repo):** Git repository (GitHub, GitLab, or Forgejo via REST API) using a two-branch workflow (`draft` and `live`) exclusively for site content, schemas, templates, forms, and media. The `buddha-cms` engine repository itself uses standard `main` + `v*` release tags for container images.
- **Production Hosting:** Static site (`dist/`) deployed to S3-compatible object storage or SFTP, sitting behind a reverse proxy (Caddy/Nginx) that routes `/api/*` to the Go API container.

---

## 2. Repository Layout

```text
├── cmd/
│   │   ├── cms/                     # Draft-only CMS Admin API + Preview Server (reads/writes draft branch; zero site API code)
│   │   │   ├── collab_hub.go        # In-memory real-time presence, advisory soft-lock leases, takeover & SSE event hub
│   │   │   └── conflict_helpers.go  # Shared SHA resolution, 409 Conflict responses & canonical resource-key mapping
│   │   └── Dockerfile               # Isolated Draft Admin container (excludes cmd/api and internal/api)
│   ├── prerender/               # Incremental Static Site Generator CLI (executed in Live CI/CD)
│   ├── bot/                     # Isolated AI RAG Chat Bot (POST /api/chat, Hybrid BM25 + int8 RRF + anti-hallucination verifier)
│   │   └── Dockerfile           # Multi-stage static Go build into gcr.io/distroless/static-debian12:nonroot
│   └── api/                     # Stateless public Forms API (/api/health, /api/challenge, /api/forms/{id}, /api/form-results*)
│       └── Dockerfile           # Multi-stage static Go build into gcr.io/distroless/static-debian12:nonroot
├── deploy/                      # Reference container & reverse-proxy separation configs for Draft and Live
│   ├── PODMAN-DRAFT.md          # Rootless Podman Draft manual (cms-draft + api + bot + air-gapped Ollama)
│   ├── PODMAN-LIVE.md           # Rootless Podman Live Production manual + 3-tier model sizing guide
│   ├── docker-compose.draft.yml # Draft stack: Reverse Proxy + cmd/cms container + cmd/api container
│   ├── docker-compose.live.yml  # Live stack: Reverse Proxy (dist/) + cmd/api container (NO CMS container)
│   ├── docker-compose.security.yml # Live stack with cmd/bot + air-gapped Ollama (gemma3:4b + bge-m3) + CrowdSec
│   ├── nginx.draft.conf         # Splits Draft /api/(cms|admin|media|review|auth) -> cms and /api/* -> api
│   ├── nginx.live.conf          # Serves dist/ static files + routes /api/* -> api
│   └── haproxy.live.cfg         # Reference HAProxy Live config (static origin + cmd/api)
├── internal/
│   ├── auth/                    # Zero-dependency OIDC PKCE + JWKS JWT & claim-based RBAC
│   ├── api/                     # Stateless SQLite-backed Forms API handlers & submission store
│   ├── draftindex/              # Local disposable SQLite WAL + FTS5 Draft metadata, relation, media-ref & lazy body index
│   ├── forms/                   # Declarative YAML form definitions loader & validation
│   ├── gitstore/                # Provider-agnostic Git REST API client (GitHub, GitLab, Forgejo)
│   │   ├── provider.go          # Interface: GetFile, ListFiles, SaveFile (CAS expected_sha / create_only, ErrConflict), CommitBatch, CompareBranches, CreateAndMergePR, ListFileHistory, GetFileAtRef
│   │   ├── batch.go             # Write-coalescing BatchingProvider (debounce window, max delay/files/bytes, read-your-own-writes overlay, CAS, multi-author trailers, auto-flush barriers)
│   │   ├── github.go            # GitHub REST API adapter
│   │   ├── gitlab.go            # GitLab REST API adapter
│   │   └── forgejo.go           # Forgejo / Gitea REST API adapter
│   ├── content/                 # Content domain models, YAML schema/component loader, embedded settings_schema.yaml & bidirectional graph linker
│   ├── rag/                     # Zero-vector-DB RAG indexer: context enrichment, media docs, BM25, int8 embeddings & RRF
│   ├── renderer/                # Shared Go html/template + goldmark + bluemonday HTML renderer, meta generator injector & validator
│   ├── searchindex/             # Shared Pagefind custom-record manifest builder (used by cmd/cms & cmd/prerender)
│   └── media/                   # Image/file processing, media.yaml manifest & local/S3/SFTP storage backends
├── frontend/                    # Engine Light DOM Lit + @lit-labs/signals Web Components (no Shadow DOM)
│   ├── scripts/
│   │   └── build-pagefind.mjs   # Pagefind Node API custom-record index builder
│   ├── templates_admin/         # Isolated CMS Studio admin HTML templates + locales/*.json (auto-discovered)
│   └── src/
│       ├── main.ts              # Public site core & dynamic island loader (discovers frontend + site/{components,widgets})
│       ├── admin.ts             # Isolated CMS Studio bundle entry
│       ├── admin/               # Admin Studio components (cms-form, cms-review, cms-media-library, cms-studio-editor, cms-form-builder, cms-presence-bar, form/entity-merge.ts)
│       ├── stores/              # Shared @lit-labs/signals state stores (cms-store, admin-i18n, presence-store)
│       └── components/          # Built-in reusable engine components (cms-accordion, cms-public-form, cms-search, cms-search-results, cms-content-list, cms-map, cms-video, cms-podcast, cms-image, cms-file, cms-seo, site-chatbot, ...)
└── site/                        # Optional submodule / mounted site repo (100% decoupled from engine; e.g. buddha-cms-example)
    ├── schemas/                 # Declarative YAML content type schemas
    ├── templates/               # Public Go HTML templates + sibling *.css + blocks/ + search/
    ├── components/              # Site-specific HTML/YAML/CSS components
    ├── widgets/                 # Site-specific interactive Light DOM Lit islands (<tag>.ts, <tag>.yaml, <tag>.css)
    ├── forms/                   # Declarative YAML forms (<id>.yaml -> /api/forms/<id>)
    ├── styles/                  # Editable themes/light.css + themes/dark.css (OS prefers-color-scheme)
    ├── media_lib/               # Responsive WebP folders (<slug>-<hash>/) and documents
    ├── content/                 # Markdown + YAML frontmatter files, settings.yaml, permissions.yaml, rag.yaml, media.yaml (plus transient draft-only publish-schedule.yaml)
    └── static/                  # Static root assets copied verbatim into dist/static/
```

---

## 3. Core Architectural Pillars

### A. Light DOM Lit Web Components + `@lit-labs/signals`

* **No Shadow DOM:** Every `LitElement` overrides `protected createRenderRoot() { return this; }`. Global CSS styles both server-rendered HTML and client-upgraded components identically with zero style duplication or FOUC.
* **Signals Reactivity:** Components extend `SignalWatcher(LitElement)` and manage reactive state via `signal()`.
* **Progressive Enhancement & Hydration:** Go prerenders semantic HTML inside custom element tags (e.g., `<cms-markdown-renderer><div class="markdown-body">...</div></cms-markdown-renderer>`). Static pages work with zero JavaScript; when JS loads, custom elements upgrade in place and preserve `this.innerHTML` until a signal mutates.

### B. 100% Schema-Driven Engine & Bidirectional Relational Graph (Zero Hardcoded Content Types in Go)

* **100% Schema-Driven & Dynamic Discovery (Zero Hardcoded Content Types or Site Widgets):** Neither `cmd/*`, `internal/*`, `frontend/src/*`, nor `frontend/templates_admin/` hardcodes site content types, entity structs, template filenames, overview routes, custom site Lit widgets, or site stylesheet filenames. Adding a new content type, template, schema, CSS file, or custom widget under `site/` requires **zero Go or engine frontend code changes**.
* **Self-Describing Schemas (`site/schemas/*.yaml`) & Declarative Editors:** Define `name`, `label`, `folder`, `template`, optional `overview`, `sort`, `list_summary`, `singleton`/`file`, `search`, `permissions`, and `fields` (`text`, `textarea`, `boolean`, `radio`, `select`, `multiselect`, `image`, `file`, `media`, `page_link`, `markdown`, `blocks`, `component`). Optional field-level `list_editor` metadata drives multi-column structured list editors & previews dynamically in `<cms-form>` and `<cms-markdown-renderer>` with zero component-specific frontend code.
* **Dynamic Custom Lit Widget Sanitization (`renderer.New`):** Scans `frontend/src/components/*/*.ts`, `site/components/*/*.ts`, and `site/widgets/*/*.ts` for `@customElement(...)` / `customElements.define(...)`, allowlisting safe universal attributes plus schema fields and TypeScript `@property(...)` attributes in `bluemonday` while rejecting `on*`, `style`, and `srcdoc`.
* **Automatic Generator Metadata (`injectGeneratorMeta`):** Both `Draft` preview/admin pages and `Live` prerendered HTML inject `<meta name="generator" content="Buddha CMS">` into `<head>` without duplicating existing generator tags.
* **SEO Metadata, Open Graph & `/manifest.webmanifest`:** Every content type schema includes the reusable `seo` component (`schemas/components/seo.yaml`: `meta_title`, `meta_description`, `keywords`, `noindex`, `nofollow`, `canonical_url`, `short_urls`, `og_image`) with a highlighted SEO card and live Google snippet preview in `<cms-form>`. `templates/layout.html` renders `canonical`, `hreflang` alternates, `description`, `keywords`, Open Graph (`og:*`), Twitter Card (`twitter:*`), `robots` (`index, follow` / `noindex, nofollow`), `theme-color`, and `<link rel="manifest" href="/manifest.webmanifest">` (falling back to site-wide defaults in `content/settings.yaml`). Entities with `seo.noindex: true` are automatically excluded from `sitemap.xml`. Draft (`cmd/cms`) serves `Disallow: /` in `robots.txt` to prevent draft indexing, while Live (`cmd/prerender`) emits `Allow: /` plus `dist/manifest.webmanifest`.
* **Dynamic Template Discovery:** `internal/renderer.New()` automatically globs all `templates/*.html`, `templates/blocks/*.html`, `templates/search/*.html`, `templates/components/*.html`, and `templates_admin/*.html` files. Public navigation links (`NavLinks`), search scope tabs (`SearchTabs`), breadcrumbs, `sitemap.xml`, and Pagefind scopes are all derived dynamically from the loaded schemas.
* **Composable Section Blocks & Layout Presets (`content/settings.yaml` + `templates/blocks/`):** Editors can customize site-wide theme tokens (`site_title`, `accent_color`), switch entity page layouts (`sidebar` | `centered`), and compose/reorder pre-built home sections via `{{renderBlock ...}}` without writing HTML or modifying Go.
* **Generic `Entity` & Build-Time Graph Linking (`internal/content`):**
  1. **Pass 1:** Parse all `.md` files in every non-singleton schema folder into generic `*content.Entity` records (`.Field(name)`, `.Image(name)`, `.Related(name)`, `.LinkedEntities()`), sorted by `schema.Sort`.
  2. **Link Step:** Resolve all schema-declared `relation` fields forward (`entity.Relations`) and automatically populate reverse backlinks (`target.Backlinks`), failing the build immediately if any referenced ID does not exist.
  3. **Pass 2:** Render clean directory URLs (e.g. `dist/dokters/dr-jan-peeters/index.html`) using `schema.DetailTemplate()` and `schema.OverviewTemplate()` with standard SEO-friendly `<a href="...">` tags in both directions.



### C. Responsive WebP Media Pipeline (`internal/media` & Wasm)

* **Client-Side WebAssembly Conversion:** In the admin Media Library (`<cms-media-library>`), uploaded images (`JPEG`, `PNG`, `WebP`, `GIF`) are resized and encoded to **5 responsive WebP widths** (`64w`, `768w`, `1000w`, `1920w`, `2560w`, never upscaling) directly in the browser via `@jsquash/resize` and `@jsquash/webp` with a live hourglass indicator, then uploaded to `POST /api/media/upload`.
* **Automatic Schema Image Preloading (`<head>`):** Any entity with populated `type: image` schema fields automatically emits responsive `<link rel="preload" as="image" imagesrcset="..." media="..." fetchpriority="high">` tags in `<head>` across the 5 breakpoints (`max-width: 64px`, `64px–768px`, `769px–999px`, `1000px–1919px`, `min-width: 1920px`) for fast LCP.
* **Pluggable Media Storage (`-media-storage=local|s3|sftp` / `MEDIA_STORAGE`):**
  * `local` (default): writes variants directly under `media_lib/<slug>-<sha256_8>/` (`MEDIA_LOCAL_DIR=./media_lib`), served at `/static/media_lib/<slug>-<sha256_8>/` on Draft and copied to `dist/static/media_lib/` during Live prerender, committing variants + `content/media.yaml` to the `draft` branch.
  * `s3`: uploads immutable WebP variants directly to S3-compatible object storage (AWS S3, Cloudflare R2, MinIO) under prefix `media_lib` (`MEDIA_S3_PREFIX=media_lib`) via zero-SDK SigV4 HTTP PUT (`Cache-Control: public, max-age=31536000, immutable`), committing **only** lightweight metadata to `content/media.yaml` in Git.
  * `sftp`: uploads variants over native Go SSH/SFTP into `/media_lib` (`MEDIA_SFTP_REMOTE_DIR=/media_lib`), committing **only** `content/media.yaml` to Git.
* **Production Media Retrieval (`S3` & `SFTP` — No FUSE Mounts Required):**
  * **Direct CDN / Bucket Origin (Recommended for S3/R2/CloudFront):** Set `MEDIA_PUBLIC_BASE_URL=https://cdn.example.com` (or leave empty to use the bucket/endpoint URL directly). Frontmatter stores the full CDN/S3 URL (`https://cdn.example.com/media_lib/<slug>-<hash>`) so browsers fetch media directly without hitting the reverse proxy.
  * **Same-Origin Reverse Proxy `/static/media_lib/` (S3/MinIO or SFTP):** Leave `MEDIA_PUBLIC_BASE_URL` empty (for SFTP) or set `MEDIA_PUBLIC_BASE_URL=/static` (for S3) so frontmatter stores `/static/media_lib/<slug>-<hash>`.
    * *S3/MinIO:* Reverse-proxy `/static/media_lib/` over HTTP in Nginx, Caddy, or HAProxy directly to the S3 bucket's `/media_lib/` prefix with `Cache-Control: public, max-age=31536000, immutable`.
    * *SFTP:* Point `MEDIA_SFTP_REMOTE_DIR` directly at the web server's static webroot subfolder (e.g. `/var/www/site/static/media_lib`) so Nginx/Caddy serves it natively from local disk, and exclude `static/media_lib/` from CI `sync --delete` so prerender deploys never delete SFTP-uploaded media.
* **Scalable Media Manifest, Safe Deletion & Server-Side Pagination:** `content/media.yaml` is the single source of truth (cached in memory by `cmd/cms` without per-request disk scans) and served via `GET /api/media?page=1&limit=24&q=...`, paired with a dedicated Pagefind `media` search index. Deleting media (`DELETE /api/media`) scans all `content/`, `templates/`, and `styles/` files first and refuses deletion (`409 Conflict` with usage list) if still referenced anywhere.
* Frontmatter stores `{ base, widths, alt }`, rendered into `<img srcset="..." sizes="..." loading="lazy" decoding="async">`.

* **Two-Repo Pipelines (`buddha-cms` engine + standalone site repo):**
  - Engine (`buddha-cms/.github/workflows/ci-release.yml`) publishes versioned container images to `ghcr.io/pjlammertyn/buddha-cms/{cms,api,bot,prerender}`.
  - Standalone site repos (`buddha-cms-example/.github/workflows/prerender-deploy.yml`) pull `ghcr.io/.../prerender:latest` and run incremental 5-step SFTP/S3 deploys.
  - Also supports single-repo `.gitlab-ci.yml` / `.forgejo/workflows/deploy.yml` pipelines (`GIT_SITE_PREFIX`).

### D. Two-Branch Git Workflow (`draft` -> `live`) — Site Content Repository Only

> **Scope Note:** The **Two-Branch Git Workflow (`draft` -> `live`) applies exclusively to the site content repository** (e.g. `buddha-cms-example` or your organization's site repo configured via `GIT_REPO`). The **`buddha-cms` engine repository** itself does **not** use `draft`/`live` branches — it uses standard `main` + `v*` release tags to publish versioned container images (`cms`, `api`, `bot`, `prerender`) to GHCR.

1. **Authoring on `draft` (`cmd/cms`, site content repository):**
* Stateless CMS backend reads/writes Markdown files, schemas, templates, forms, and WebP assets directly via the Git provider API against the **site content repository's `draft` branch**.
* `cmd/cms` also serves a live `Draft` preview website using `internal/content` and `internal/renderer`, fetching `.md` files from the site repo's `draft` branch so editors see changes immediately.
* **Incremental `O(deg)` Validation, CoW Graph Patching & Diff-Based Git Sync:** Saves parse only the changed entity (`ParseEntityFile`), run single-entity referential integrity and route uniqueness checks (`ValidateEntityUpsert`), and patch the in-memory `SiteData` graph copy-on-write (`WithUpsertedEntity` / `WithDeletedEntity`). Background polling (`GIT_SYNC_INTERVAL_SEC`) calls `CompareBranches(prevSHA, headSHA)` (handling renames via `DiffFile.PreviousPath`) to apply diffs incrementally, falling back automatically to a full reload on errors, empty diffs, `>= 250` changed files, schema changes, or renames lacking `PreviousPath`.
* **Batched Git Commits (`internal/gitstore/batch.go`):** Wraps remote Git providers (`github`, `gitlab`, `forgejo`) as `SitePrefixProvider -> BatchingProvider -> remoteProvider` (controlled via `GIT_COMMIT_BATCH_WINDOW_SEC`, default `5s`; `GIT_COMMIT_BATCH_MAX_DELAY_SEC`, default `30s`; `GIT_COMMIT_BATCH_MAX_FILES`, default `25`; `GIT_COMMIT_BATCH_MAX_BYTES`, default `4 MiB`; set window to `0` to disable). Coalesces rapid edits across CMS/MCP saves into single atomic multi-file commits with bounded-parallel blob/check execution (`commitBatchConcurrency = 6`) and `Co-authored-by:` multi-author trailers, preserves read-your-own-writes consistency (`GetFile` / `ListFiles` overlay `pending` and `inflight` buffers) and CAS semantics across pre/post-flush SHA formats, collapses create-then-delete edits within the same window to a no-op, retries failed flushes with exponential backoff while preserving newer writes, auto-flushes before `CompareBranches` / `CreateAndMergePR` / pending-path `ListFileHistory` / forced `POST /api/admin/sync` / graceful `Shutdown`, and exposes `GET /api/admin/commits/status` and `POST /api/admin/commits/flush`. Schema creation (`POST /api/admin/schemas/{name}`) also batches the schema YAML and missing starter templates into a single `CommitBatch` call.
* **Local Disposable SQLite WAL + FTS5 Draft Index (`internal/draftindex`, `-draft-index-db` / `DRAFT_INDEX_DB`):** Enabled by default at `<tmp>/buddha-cms-draft-index.db` (set `off` / `none` / `false` to disable). Keeps raw Markdown bodies on disk (`entity_bodies`) and drops `draftCacheFiles` from RAM; `handleRoute` and `rebuildSearchScopes` hydrate bodies lazily on demand. Serves SQLite/FTS5 paginated admin entity lists, indexed `FindMediaUsages` and `FindIncomingReferences`, and zero-crawl warm restarts with diff resume across container restarts via persisted `last_synced_sha`.
* **Optimistic Concurrency Control (`expected_sha` / `If-Match`) & Conflict UI:** `GET /api/cms/entities/{type}/{slug}` returns `sha`, `ETag`, and `Cache-Control: no-store`. `POST` accepts `expected_sha` / `If-Match` (and `create_only` / `If-None-Match: *` for new entries or slug changes) and enforces atomic CAS across all `gitstore` providers (`ErrConflict` -> HTTP `409 Conflict` with `current_sha`, `expected_sha`, `last_author`, `last_date`, `last_message`). The same optional `expected_sha` / `If-Match` CAS contract extends to Studio **Schemas**, **Templates** (HTML + optional `expected_css_sha`), **Components/Widgets**, **CSS**, and **Forms** (`internal/forms` adds `ErrConflict` and `FormContentSHA` for both Git and non-Git storage). `<cms-form>` preserves unsaved edits on `409` and displays a conflict banner with **Smart merge** (pure 3-way field/body merge in `frontend/src/admin/form/entity-merge.ts` that auto-merges non-overlapping changes while preserving local edits on conflicting fields), **Reload latest version**, **Overwrite with my changes**, and **Dismiss** actions; Studio and Form Builder expose matching Reload / Overwrite / Dismiss banners. MCP `get_content` returns `sha` and `save_content` supports optional `expected_sha`.
* **Real-Time Presence, Advisory Soft Locks & Live Invalidation (SSE):** `cmd/cms/collab_hub.go` provides an in-memory collaboration hub (zero external dependencies) exposed behind `requireAPI` at `GET /api/admin/events` (SSE stream with `WriteTimeout` cleared via `http.NewResponseController` and `X-Accel-Buffering: no`), `POST /api/admin/presence` (update/leave, including `pagehide` `sendBeacon`), and `POST /api/admin/presence/takeover` (write-permission-checked lock transfer). Every editable resource uses a canonical key: `entity:<type>/<slug>`, `studio:schema/<name>`, `studio:template/<repoPath>`, `studio:component/<repoPath>`, `studio:css/<repoPath>`, and `form:<id>`. Outbound SSE events (`snapshot`, `presence`, `lock`, `lock_taken`, `resource_updated`) are filtered per subscriber using read permissions (`checkSchemaAccessByClaims` for `entity:*`). Advisory locks carry a 45s TTL with background reaping and immediate disconnect cleanup, and never hard-block HTTP saves — `expected_sha` remains authoritative. Every write path (UI saves/deletes, MCP, version restore, review revert, and incremental `git-sync`) broadcasts `resource_updated`; `presence-store.ts` drives live badges in `<cms-entity-list>`, `<cms-presence-bar>`, Studio, and Form Builder, silently auto-reloading clean editors and surfacing the conflict banner immediately for dirty editors.
* **Graceful Shutdown (`SIGINT` / `SIGTERM`):** `cmd/cms` handles `SIGINT` / `SIGTERM` with a 30-second shutdown timeout, closing `collabHub` first so active SSE streams exit immediately, draining in-flight HTTP requests, waiting for active Pagefind/Vite/git-sync/publish-scheduler background tasks, and closing `draftIndex` cleanly.


2. **In-CMS Review & Promotion (`draft` -> `live` in the site content repository):**
* Reviewers view the unified diff between `live` and `draft` in the site content repository inside the CMS (`GET /api/review/diff`).
* Undoing pending changes (`POST /api/review/revert`) reverts a single file or all pending CMS-managed changes on the site repo's `draft` branch back to `live` (deleting `draft`-only additions, while keeping `permissions.yaml` and `publish-schedule.yaml` protected).
* Approving (`POST /api/review/publish`) clears any active scheduled publish (restoring it if the merge fails), creates a Pull/Merge Request (`draft` -> `live`) in the site content repository via the Git API, and merges it into the protected `live` branch.
* **Scheduled Publishing (`GET`/`POST`/`DELETE /api/review/schedule`):** Reviewers with `publish` permission can schedule, reschedule, or cancel a future `draft` -> `live` PR merge from `<cms-review>` (local timezone picker stored as UTC RFC3339). State is persisted statelessly in Git on `draft` at `site/content/publish-schedule.yaml` (excluded from `/api/review/diff` and protected from singleton schemas, review revert, and file history). A background scheduler loop in `cmd/cms` (15s poll interval with immediate wake on save; 60s remote cache refresh) deletes `publish-schedule.yaml` before executing `CreateAndMergePR` so `live` never receives it, attributes the merge to the scheduling OIDC user, clears the schedule automatically when no pending CMS changes remain, and persists `status: failed` with `last_error` without infinite retries on merge errors.



### E. Incremental CI/CD Pipeline & Static Search

#### Engine Repository (`buddha-cms` — `main` & `v*` Tags)
The engine repository uses a standard single-branch release workflow (no `draft`/`live` branches needed):
* [`.github/workflows/ci-release.yml`](.github/workflows/ci-release.yml) runs `go test -race ./...` and the base `frontend` Vite build on `main` pushes, PRs, and `v*` tags.
* On `main` and `v*` release tags, it builds and pushes versioned container images to **GitHub Container Registry**: `ghcr.io/pjlammertyn/buddha-cms/{cms,api,bot,prerender}` (`latest` on `main`, semver tags on `v*`).

#### Site Content Repository — Pushing to `draft` / Pull Requests (Validation Dry-Run)
Pushes to the **site content repository's `draft` branch** (or pull requests targeting `live`) require **zero engine container rebuilds** (`cmd/cms` reads `draft` live via the Git API). Instead, the site repo's workflow (e.g. `buddha-cms-example/.github/workflows/prerender-deploy.yml`) runs a dry-run build/validation inside `ghcr.io/pjlammertyn/buddha-cms/prerender:latest` to verify content, schemas, templates, relational links, and custom site widgets before merge.

#### Site Content Repository — Merging `draft` -> `live` (Ordered 5-Step Immediate-Deploy Pipeline)
Merging `draft` -> `live` in the **site content repository** runs five strictly ordered, change-gated stages inside `ghcr.io/pjlammertyn/buddha-cms/prerender:latest` so approved content changes go live on the hosted site as fast as possible (each step uploads immediately to SFTP/S3 before the next step starts; all SFTP/S3 uploads are restricted to `draft` -> `live` merges):

1. **Step 1 — Build Frontend (Vite + Site Widgets) -> Immediate Upload:**
* Runs only if `widgets/`/`components/` or engine `frontend/` changed (or `FULL_REBUILD=true`).
* Compiles the engine frontend together with site-specific `widgets/*/*.ts` and `components/*/*.ts` via `/app/build-frontend.sh`, and uploads hashed JS/CSS assets immediately to SFTP (`$SFTP_REMOTE_DIR/static`) or S3 (`s3://$S3_BUCKET/static`, without `--delete`, immutable cache headers) **before Step 2** so newly rendered HTML never 404s.

2. **Step 2 — Incremental HTML Prerender (`-task=html`) -> Immediate Upload:**
* Runs only if `content/`, `schemas/`, `templates/`, `styles/`, `static/`, `forms/`, or frontend assets changed (or `FULL_REBUILD=true`).
* Restores cached `dist/`, passes `git diff --name-only HEAD~1 HEAD` changed/deleted paths to `cmd/prerender -task=html`, expands the dirty set across `entity.LinkedEntities()`, merges the active theme CSS + `styles/custom.css` into a content-hashed stylesheet (`dist/static/media_lib/` excluded from the artifact), exports `forms/*.yaml` (`deploy_forms_s3` / `deploy_forms_sftp`), and precomputes RFC 9842 `.dcz.<dictHash8>` byte-level deltas (`dist/static/assets/deltas.json`) against retained prior asset versions in `dist/static/assets/`.
* Scheduled/manual `cleanup_old_assets` runs `cmd/prerender -prune-assets-days $ASSET_RETENTION_DAYS` (default `14` days) to prune unreferenced old hashed assets together with any `.dcz.*` deltas whose source dictionary expired, keeping active manifest assets and `< 14d` deltas intact.
* Uploads changed/deleted HTML & theme CSS immediately to SFTP (`lftp mirror --reverse --only-newer --delete`) or S3 (`aws s3 sync --delete`) **before Step 3** so the updated pages are live in seconds.

3. **Step 3 — Upload `media_lib/` Changes (only when `MEDIA_STORAGE == "git"`):**
* Runs after Step 2 only when `MEDIA_STORAGE=git` and `media_lib/**/*` changed (or `FULL_REBUILD=true`).
* Syncs changed/deleted files from `./media_lib` directly to SFTP (`$SFTP_REMOTE_DIR/static/media_lib`) or S3 (`s3://$S3_BUCKET/static/media_lib`).

4. **Step 4 — Incremental Pagefind Index (`-task=pagefind`) -> Immediate Upload:**
* Runs after Step 3 only when `content/`, `schemas/`, or `media_lib/` changed (or `FULL_REBUILD=true`).
* Rebuilds only dirty global, scoped per-language, and media Pagefind indexes via `internal/searchindex` + `frontend/scripts/build-pagefind.mjs` and uploads `dist/pagefind/` immediately to SFTP/S3 **before Step 5**.

5. **Step 5 — RAG Bot Index (`-task=rag`) -> Immediate Upload:**
* Runs after Step 4 when `content/`, `schemas/`, or `media_lib/` changed (or `FULL_REBUILD=true`) and `AI_BOT_ENABLED_LIVE=true`.
* Generates `dist/rag/index.json` with deterministic schema/relation/document context enrichment (`[SchemaLabel | Related: ...]`, `[Document | Gerelateerd: ...]`). When `RAG_EMBED_API_URL` is configured (`RAG_EMBED_MODEL=bge-m3` by default), also embeds chunks as L2-normalized `int8` vectors cached by chunk SHA-256 in `.cache/rag/embed-cache.json` (kept out of `dist/rag/`), then uploads `dist/rag/` immediately to SFTP/S3.
* **CI/CD Runner Connectivity Note:** Enabling Hybrid Retrieval in CI/CD requires the **CI/CD runner to be able to connect to Ollama (`/api/embed`) or an OpenAI-compatible `/v1/embeddings` endpoint** running the exact same `RAG_EMBED_MODEL` as `cmd/bot` (air-gapped `cms-llm-live` cannot be reached from CI runners; leave `RAG_EMBED_API_URL` empty in CI for BM25-only indexing).

*(Legacy / Self-Hosted Monorepo Option: If you combine engine + site in a single GitLab or Forgejo repository using `.gitlab-ci.yml` or `.forgejo/workflows/deploy.yml` with `GIT_SITE_PREFIX=site`, container builds can optionally run alongside the site pipeline.)*



### F. Draft vs. Live Runtime Topology & Strict API Separation

For security and separation of concerns, the **Draft-only Admin API (`cmd/cms`)** and the **dynamic public Site API (`cmd/api`)** are completely decoupled at both the code and container levels:

* **Zero Shared Attack Surface:** `cmd/cms` never imports `internal/api` and does not serve public dynamic site endpoints (`/api/forms/{id}`, `/api/challenge`, `/api/health`). Conversely, `cmd/api` is a `CGO_ENABLED=0` distroless container that has **zero** CMS code, **zero** Git provider tokens, and **zero** OIDC admin secrets.
* **Generic Form Builder & Live -> Draft Results Bridge:** Editors design generic forms in Draft Admin (`/admin/forms/`, stored in `site/forms/<id>.yaml` such as `contact.yaml`, `feedback.yaml`, `surveys.yaml`, and exported by `cmd/prerender` to `dist/forms/<id>.json`) and embed them via `:::component:form`. Public submissions (`POST /api/forms/{id}`) are validated and persisted to SQLite (`FORM_DB_PATH`) inside `cmd/api`. Because Live has no admin container, Live `cmd/api` exposes `/api/form-results*` fail-closed behind **both** a strict IP allowlist (`FORM_RESULTS_ALLOWED_IPS`) and a shared secret (`FORM_RESULTS_SECRET`), which Draft `cmd/cms` queries server-side using `LIVE_API_URL` and `LIVE_API_SECRET`. Custom site APIs (such as `/api/cost-estimates*`) are split into their own standalone service repo (`buddha-cms-example-api`).
* **Separate Containers in Draft (`deploy/docker-compose.draft.yml`):** Draft runs `cmd/cms` (port `8080`) and `cmd/api` (port `8081`) as **two separate containers** behind a reverse proxy (Nginx/HAProxy):
  * `/api/cms/*`, `/api/admin/*`, `/api/media*`, `/api/review/*`, `/api/auth/*`, `/admin/*`, `/auth/*`, and live preview `/*` -> **`cms:8080`**
  * Public generic forms & health endpoints (`/api/forms/{id}`, `/api/challenge`, `/api/health`) -> **`api:8081`**
* **Dual-Origin & Single-Origin Draft Isolation (`CMS_ADMIN_HOST` / `CMS_PREVIEW_HOST`):** In dual-origin mode (recommended when delegating `widgets` to non-publishers), a reverse proxy routes separate Admin (`admin-draft.example.com`) and Preview (`preview-draft.example.com`) hostnames to the same `cmd/cms` backend. `enforceOriginSeparation` returns `404` for Admin/Auth/CMS API routes on the Preview host (except `GET /auth/preview-callback`) and `302`-redirects `GET`/`HEAD` preview routes off the Admin host, while `/_cms/preview/*` is restricted to the Preview host. With `DRAFT_PREVIEW_PUBLIC=false`, in-app OIDC preview auth uses `/auth/preview-handoff` → `/auth/preview-callback` to mint a claims-free, preview-only `__Host-cms_preview_session` cookie (rejected on all `/admin/*` and `/api/*` routes, revoked on logout), and Visual Edit links target `https://<CMS_ADMIN_HOST>/admin/...`. In single-origin mode (both hostnames unset), Draft preview enforces a strict per-request nonce CSP (stamping nonces only on exact engine-generated scripts, never hashing template `<script>` tags) and `cmd/cms` both refuses startup on non-publisher `widgets` grants and enforces at permission-check time that `widgets` requires `publish` unless `CMS_ALLOW_SINGLE_ORIGIN_AUTH=true`. Admin inline/new-tab previews load owner-scoped `/_cms/preview/{token}` snapshots instead of same-origin `srcdoc`/`blob:` URLs.
* **No Admin Container in Live (`deploy/docker-compose.live.yml`):** Production **never deploys `cmd/cms`**. A reverse proxy (Nginx or HAProxy; see `deploy/nginx.live.conf` and `deploy/haproxy.live.cfg`) serves pre-rendered static content (`dist/` from local disk, S3, or SFTP) and routes only `/api/*` to the stateless `cmd/api` container. Even if an attacker probes `/admin/` or `/api/cms/*` in Live production, those endpoints do not exist anywhere in the production network.

* **Isolated AI RAG Chat Bot (`cmd/bot:8082`) & LLM Runtime (`deploy/docker-compose.security.yml` / [`deploy/PODMAN-LIVE.md`](deploy/PODMAN-LIVE.md)):** The public AI assistant runs in its own distroless container (`cmd/bot`, port `8082`, `POST /api/chat`, `GET /api/chat/health`), reading the pre-built RAG index (`dist/rag/index.json`) read-only and calling an OpenAI/Ollama-compatible LLM backend (**Ollama**, **llama.cpp**, **vLLM**, or external API) over an isolated `ai-internal` Docker/Podman network with no host ports exposed. At build time (`cmd/prerender -task=rag`), chunks are deterministically enriched with schema labels, related entities, and referencing documents (`[SchemaLabel | Related: ...]`), and optionally augmented with `int8`-quantized dense embeddings (`RAG_EMBED_MODEL=bge-m3` by default) cached by chunk SHA-256 (`dist/rag/embed-cache.json` locally; `.cache/rag/embed-cache.json` in CI/CD). At runtime, `cmd/bot` fuses BM25 + cosine similarity via Reciprocal Rank Fusion (RRF) when `RAG_EMBED_API_URL` is configured (with `OLLAMA_MAX_LOADED_MODELS=2` on Ollama so chat + embedding models stay warm simultaneously — note CI runners must connect to a runner-reachable Ollama/embedding endpoint with matching `RAG_EMBED_MODEL` rather than air-gapped `cms-llm-live`), or falls back gracefully to BM25-only. See [Model Sizing & Hardware Comparison (3 Server Tiers)](deploy/PODMAN-LIVE.md#model-sizing--hardware-comparison-3-server-tiers) for RAM/VRAM budgets and sweet spots (`gemma3:4b` + `bge-m3` on 8–9 GB CPU servers).

#### Draft — Admin API, Site API & AI Bot in separate containers

```mermaid
flowchart TD
    Proxy["Reverse Proxy (Nginx / HAProxy / Caddy)"]

    Proxy -->|"/*, /admin/*, /auth/*, /api/(cms|admin|media|review|auth|mcp)/*"| CMS["CMS Container (cmd/cms:8080) - Draft-only Admin & Preview"]
    Proxy -->|"/api/forms/*, /api/challenge, /api/health (Public Forms API)"| API["Site API Container (cmd/api:8081) - Distroless"]
    Proxy -->|"/api/chat, /api/chat/health"| Bot["AI RAG Bot Container (cmd/bot:8082) - Distroless, Hybrid BM25 + int8 RRF RAG"]

    CMS -->|"(Site Repo: draft / live)"| Git["Site Content Git Repo (GitLab / GitHub / Forgejo)"]
    Bot -->|"OpenAI / Ollama API (ai-internal network)"| LLM["LLM Runtime (Ollama / llama.cpp / vLLM / OpenAI API)"]
    Bot -.->|"Read-only"| RAGIndex["RAG Index (dist/rag/index.json)"]
```

#### Live (Production) — Static content, Site API & AI Bot only (NO CMS/Admin container)

```mermaid
flowchart TD
    Proxy["Reverse Proxy (Nginx / HAProxy / Caddy)"]

    Proxy -->|"/* (Static HTML, WebP, Pagefind)"| Static["Static Origin (S3 Bucket / SFTP / dist/)"]
    Proxy -->|"/api/* (Public dynamic Site API only)"| API["Site API Container (cmd/api:8081) - Distroless"]
    Proxy -->|"/api/chat, /api/chat/health (Rate-limited)"| Bot["AI RAG Bot Container (cmd/bot:8082) - Distroless, Hybrid BM25 + int8 RRF RAG"]

    Bot -->|"OpenAI / Ollama API (ai-internal network, no host ports)"| LLM["LLM Runtime (Ollama / llama.cpp / vLLM / OpenAI API)"]
    Bot -.->|"Read-only"| RAGIndex["RAG Index (dist/rag/index.json)"]
```

### G. Hybrid Islands Architecture & Asset Loading

To keep public content pages fast and cache-friendly without sacrificing interactivity, frontend components follow a **hybrid Islands Architecture** using Vite ESM code splitting:

* **True 0 KB External JS on Pure Static Pages:** Pages without eager islands (`<cms-public-form>`, `<cms-search-results>`, `<cms-pagination>`, `<cms-markdown-renderer>`, `<cms-search mode="page">`, `<cms-map>`, `<cms-video>`, `<cms-podcast>`) ship **zero external JS bundles** (`main.js` and `lit-runtime.js` are not downloaded or preloaded). `<cms-search mode="header">` prerenders a fully functional zero-JS `<form action="..." method="GET">` and upgrades lazily via a ~220-byte inline `import()` listener only on first `focusin`, `pointerdown`, or `input` — preserving focus and typed characters seamlessly.
* **DOM-Scanned Dynamic Islands:** Pages that include interactive islands (`<cms-public-form>`, `<cms-search-results>`, `<cms-pagination>`, `<cms-markdown-renderer>`, `<cms-search mode="page">`, `<cms-map>`, `<cms-video>`, `<cms-podcast>`) load `main.js` + `<link rel="modulepreload">` hints and dynamically `import()` only the islands present in the DOM. Heavy dependencies (`marked`, `dompurify`) are never downloaded on static Live pages.
* **Scoped Styles in Go Templates (`internal/renderer/scoped_css.go`):** Each template under `site/templates/` can have a sibling `.css` file (e.g. `doctor.css`, `blocks/hero.css`, `header.css`, `search/global.css`), and inline `<style scoped>...</style>` blocks inside HTML remain supported. At render time, Go computes a deterministic `data-s-<hash8>` scope attribute when the rendered HTML fragment is non-empty, injects it onto the fragment's HTML elements, rewrites CSS selectors (preserving `@media`/`@supports`/`@container`/`@layer`, `@keyframes`, pseudo-classes/elements, and `:global(...)`), deduplicates, and hoists all scoped CSS into `<head>`.
* **Per-Component CSS Splitting (`styles/components/<tag>.css`) & Core Web Vitals (`CLS = 0`):**
  * Optional Light DOM Lit component stylesheets live in `styles/components/<element-tag>.css` (e.g. `doctor-schedule.css`, `cms-accordion.css`, `cms-video.css`, `cost-simulator.css`, `feedback-form.css`, `cms-content-list.css`, `cms-pagination.css`, `cms-lightbox.css`, `cms-share-bar.css`, `cms-quick-actions.css`, `site-chatbot.css`) rather than bloating `styles/custom.css`.
  * `internal/renderer` discovers `styles/components/*.css` dynamically (zero hardcoded component names in Go) and emits `<link rel="stylesheet">` **only on pages whose rendered HTML contains that component**. During `cmd/prerender`, each component CSS file is content-hashed and precompressed (`.gz` + `.br`) into `/static/assets/comp-<name>-<hash8>.css` for immutable caching.
  * Global click-triggered widgets (like `<site-chatbot>`) keep only their trigger button (`.chatbot-fab`) in `styles/custom.css` and inject `styles/components/site-chatbot.css` lazily via `data-chatbot-css` on first click.
  * Non-interactive components (like `quick_actions`) render directly as semantic Go HTML (`templates/components/quick_actions.html`) with 0 KB JS and `CLS = 0`; all `<img>` elements emit explicit `width`/`height` attributes matching their intrinsic aspect ratio.
* **Isolated Admin Studio Entry (`admin.js`):** CMS authoring islands (`<cms-form>`, `<cms-review>`, `<cms-media-library>`, `<cms-studio-editor>`, `<cms-search-input>`, `<cms-entity-list>`) and client-side WebAssembly image processing (`@jsquash/resize`, `@jsquash/webp`) are isolated in `frontend/src/admin.ts` and loaded exclusively on `/admin/*` routes.
* **Zero First-Paint Flicker:** Lazy-loaded islands must never cause layout shift or flash empty content over server-rendered HTML; Go prerenders semantic HTML inside island tags (e.g., `<cms-markdown-renderer>`) and components preserve `this.innerHTML` until client state updates.
* **Waterfall Avoidance & Caching Strategy:**
  * Emit `<link rel="modulepreload">` hints in `<head>` for entry/island modules known at render time so the browser fetches them in parallel with HTML parsing.
  * **Hashed Assets (`/static/assets/*`):** Serve content-hashed `.js`, `.css`, and `.wasm` files (precompressed into `.gz` and `.br` during build) with `Cache-Control: public, max-age=31536000, immutable`.
  * **HTML Pages (`/*.html`):** Because HTML URLs are stable/unhashed (e.g., `/dokters/dr-jan-peeters/`), never mark them `immutable` on the client. Instead, serve minified + precompressed `.html.br`/`.html.gz` with:
    * **Browser + Reverse Proxy (`SWR` + `ETag`):** `Cache-Control: public, max-age=300, stale-while-revalidate=604800, stale-if-error=604800` + strong `ETag`. Returning visitors get 0ms instant disk-cache loads while the browser revalidates silently in the background (`304 Not Modified` when unchanged).
    * **CDN / Edge Layer:** `s-maxage=31536000` paired with targeted CDN cache purges only for the dirty routes computed by `cmd/prerender`.
    * **Zero-Latency Navigation:** By default, pairs with `<script type="speculationrules">` (`eagerness: "moderate"`) so hovered links prerender before click.
* **Build-Time Static Asset Delta Updates (Import Maps & RFC 9842 `dcz`):**
  * **File-Level Deltas via Import Maps (`frontend/vite.config.ts` & `internal/renderer/assets.go`):** Vite builds use `hashCharacters: 'hex'`, strip JS chunk hashes from `__vite__mapDeps` (`modulePreload.resolveDependencies` keeps `.css` preloads), rewrite intra-bundle `.js` imports to `@app/<logical-name>` specifiers, re-hash each chunk independently by its own content, and emit `.vite/importmap.json` (leaving standalone Web Workers such as Altcha's `sha-*.js` untouched). `internal/renderer` emits a route-scoped `<script type="importmap">` before `<link rel="modulepreload">` and `<script type="module">` (public pages exclude admin chunks; pure static pages only map lazy widget deps so unchanged `lit-runtime` / vendor chunks never cascade-invalidate).
  * **Byte-Level Deltas via RFC 9842 Compression Dictionaries (`cmd/prerender/deltas.go`):** Using pure-Go `github.com/klauspost/compress/zstd` (`WithEncoderDictRaw(0, dictBytes)`), `cmd/prerender` builds `.dcz.<dictHash8>` sidecars (8-byte Zstd skippable frame magic `5e 2a 4d 18 20 00 00 00` + 32-byte dictionary SHA-256 + raw-dictionary Zstd stream) for each active hashed `.js`/`.css` file against up to `5` retained prior versions of the same asset family in `dist/static/assets/`, skipping any delta larger than standalone `.br` (or raw) and writing `dist/static/assets/deltas.json`.
  * **Zero-Regression Serving (`deploy/nginx.live.conf` & `deploy/Caddyfile.live`):** Content-hashed JS/CSS responses emit `Vary: Accept-Encoding, Available-Dictionary` and `Use-As-Dictionary: match="/static/assets/<family>-*.<ext>", id="<hash8>"`. When a supporting browser (Chrome/Edge 130+, Firefox 161+) sends `Accept-Encoding: ..., dcz`, `Available-Dictionary: :<sha256>:`, and `Dictionary-ID: "<hash8>"` and the matching `.dcz.<hash8>` sidecar exists, the proxy serves it with `Content-Encoding: dcz` and the real JS/CSS `Content-Type`. Unsupported browsers (e.g. Safari) and first-time visitors omit those headers and receive standard `.br`/`.gz` with zero extra round-trips or JS overhead.
  * **Safe 14-Day `cleanup_old_assets` Pruning (`-prune-assets-days`):** `pruneStaleHashedAssets` never removes active manifest/CSS assets (regardless of age) or `deltas.json`. When an unreferenced prior version exceeds `ASSET_RETENTION_DAYS` (14 days), Pass 2 deletes any `.dcz.<dictHash8>` delta referencing that pruned dictionary (or an expired inactive target) and `generateAssetDeltas` refreshes `deltas.json`. Returning visitors whose cached dictionary was pruned >14 days later transparently fall back to full `.br`/`.gz` downloads with zero 404s.
* **Opt-In Client-Side Router (`CLIENT_ROUTER_ENABLED=true` / `-client-router`, disabled by default):** When enabled on `cmd/cms` or `cmd/prerender`, `templates/layout.html` emits `data-client-router="true"` (and omits MPA `speculationrules` to avoid unused prerenders) and dynamically loads `frontend/src/router.ts` (zero-dependency ~2.8 kB gzip chunk; does not pull in `lit-runtime` on static pages). On navigation it merges `<head>` SEO/scoped CSS/stylesheets, hydrates newly present islands via `hydratePage()`, and swaps `<body>` using `Element.prototype.moveBefore()` for atomic `[data-persist]` preservation (e.g., `<site-chatbot data-persist="chat">`), Declarative Partial Updates (`document.patchAll()` / `setHTMLUnsafe()`) when available, View Transitions, and focus routing to `#main-content`. Add `data-no-router` to opt individual links out.

### H. Build Performance & Native Tooling

* **Incremental-Only Rebuild, Minify & Compress:** `cmd/prerender` MUST only render, minify, and precompress (`.gz` + `.br`) routes whose `.md` source or bidirectionally linked entities changed. Unchanged pages are never rewritten or re-compressed.
* **Go / Rust First, Node.js Last Resort:** Heavy build steps MUST use fast native Go (parallel goroutine worker pools with `compress/gzip` + pure-Go `github.com/andybalholm/brotli` for HTML) or Rust-based tools (Pagefind for search indexing). Node.js scripts are only permitted as a last resort when no native Go or Rust tool covers the step.
* **Skip Already-Compressed Formats:** Never precompress raster images (`.webp`, `.png`, `.jpg`, `.gif`, `.ico`).

### I. Security Architecture & Hardening Controls

* **XSS-Safe Rendering & Media Serving:** `internal/renderer` returns hoisted `<style>` CSS from trusted components out-of-band after `bluemonday` and escapes `</style`, strips author-supplied `data-cms-*` attributes, and injects visual-edit metadata via per-render nonces paired with `/admin/` prefix validation in `visual_edit.go`. Media uploads enforce server-derived MIME types, WebP RIFF/dimension checks, strict `encoding/xml` allowlist SVG validation (`ValidateSVG`), and sandboxed CSP (`default-src 'none'; style-src 'unsafe-inline'; sandbox`) + `nosniff` headers on `/static/media_lib/` across **both Draft and Live** reverse proxies.
* **Schema, Git, & Template Containment:** `ParseSchema` validates schema/field names and keeps targets within `content/` (blocking `permissions.yaml`/`media.yaml`/`publish-schedule.yaml` and non-`settings` singletons targeting `settings.yaml`), `handleAdminSaveSchema` rejects duplicate singleton files and collection folders, `settings.Languages` and Pagefind scope paths are strictly contained before cleanup, CSS studio/MCP writes canonicalize paths and run `renderer.ValidateCSS`, MCP `delete_content` checks relational references, `POST /api/admin/history/restore` enforces content/file RBAC and `ValidateTemplate`, and `internal/gitstore` escapes path segments per-segment.
* **Authentication, CSRF, Preview Auth & RBAC Fail-Closed:** Browser sessions use revocable in-memory server-side sessions (single-instance; restarts require re-login) backed by compact HKDF-SHA256-signed `sid` cookies (preventing >4 KB Entra ID group-claim drops) with claim allowlisting (`OIDC_ALLOWED_CLAIMS`). `cms_session` and `cms_oidc_tx` use separate HKDF-SHA256-derived keys with verified `typ` claims, non-empty `sub`, constant-time `state`/`nonce` checks, and `no-store` auth headers. MCP Bearer tokens are accepted **strictly on `POST /api/mcp`** (rejected on `/api/review/publish` and all other routes), reject browser ID tokens, and validate access-token `aud`/`scope` (`OIDC_MCP_AUDIENCE`, `OIDC_MCP_REQUIRED_SCOPE`). OIDC/lang cookies enable `Secure` behind HTTPS reverse proxies, canonical origins ignore `X-Forwarded-Host`, logout requires `POST /auth/logout` (`405` on `GET`), `/auth` is excluded from client prefetching/`speculationrules`, Draft preview pages and assets require an OIDC session by default (`DRAFT_PREVIEW_PUBLIC=false`, `private, no-store`; set **"Assignment required = Yes"** on Entra ID to restrict tenant users) alongside private-network allowlists in bundled Draft proxies, all services emit security headers and reject non-JSON payloads (`415`) on JSON endpoints, `cmd/cms` verifies `Sec-Fetch-Site`/`Origin` (including scheme downgrade) on mutations and sets `http.Server` timeouts, `handleGetSchemas` deep-copies cached schema slices and filters `entities`, `links`, and relation options to readable schemas, `/api/cms/schemas` / `/api/cms/entities/*` / `/admin/entities/*` / `/admin/settings/` require an assigned role, `checkSchemaAccess` / `checkSchemaAccessByClaims` evaluate `content_types` by canonical `sc.Name`, `AdminPermissions.AllowSection` / `ClaimRule.Allowed` / `AllowContentTypeAccess` fail closed when `permissions.yaml` is missing, omits an `allow` map, or neither `permissions.yaml` nor the schema defines a rule for a content type (alongside `checkSchemaAccess` / `requireAnySectionAPI` / `resolveMCPContentSchema`), `Schema.CanWrite` denies writes by default when `permissions.write` is omitted or empty, all `cmd/cms` `500` responses log details server-side and return generic errors, and a dedicated `widgets` permission gates `.ts` widget edits.
* **Widget Build Isolation & Confinement:** When `OIDC_ENABLED=true`, `cmd/cms` **refuses in-process Vite builds** and requires the isolated, secret-less `cmd/widget-builder` sidecar (`WIDGET_BUILDER_URL`, `network_mode: "none"` / `Network=none`, Unix socket IPC) — or `WIDGET_BUILD_ENABLED=false` to disable automatic builds. Pre-save validation and Vite/Rolldown confinement (`import.meta`, CSS `url()`/`@import`/`image-set()`, cross-root imports) act as defense-in-depth only, not the security boundary.
* **Decompression Bounds, Transport Verification & Rate-Limit Resilience:** `media.ProcessImage` checks pixel bounds (`<= 20000` px / `<= 100 MP`) before decoding, `internal/rag` bounds ZIP (`<= 16 MiB` uncompressed, `<= 200` entries) and PDF text extraction, `SFTPStorage` and CI pipelines require SSH host key verification + Buildah TLS verification by default, and `cmd/api`/`cmd/bot` validate client IP forwarding headers against `TRUSTED_PROXIES` (loopback-only default, fail-closed on invalid input; ignoring `CF-Connecting-IP` by default unless `TRUST_CF_CONNECTING_IP=true`, with bundled proxies stripping `CF-Connecting-IP` and Caddy overwriting `X-Real-IP`) with bounded-memory limiters, pre-secret rate limiting on `/api/form-results*`, and canonical-signature ALTCHA `ReplayStore` tracking (`VerifyAndClaimAltcha`).
