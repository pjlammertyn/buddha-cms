<p align="center">
  <img src="docs/buddha-cms-logo.png" alt="Buddha CMS — Be zen with your website security." width="280" />
</p>

# Buddha-CMS

**Be zen with your website security.**

A Git-backed, **100% schema-driven** Jamstack CMS and static site generator built with **Go** and **Light DOM Lit + `@lit-labs/signals`**, licensed under the [MIT License](LICENSE).

Adding a new content type, template, overview page, scoped search index, stylesheet, or custom Lit widget requires **zero Go or engine code changes** — only declarative files in your site repository (`schemas/`, `templates/`, `components/`, `widgets/`, `forms/`, `styles/`, and `content/`). Most sites only ever edit **YAML schemas + `styles/custom.css`**; custom Go templates and Lit widgets are optional escape hatches when you need bespoke layouts or interactive apps.

## Try It in 30 Seconds (Zero Config)

No Git tokens, no OIDC setup, no `.env` files required — preloaded with [`starters/company/`](starters/company/):

```sh
docker run --rm -p 127.0.0.1:8080:8080 ghcr.io/pjlammertyn/buddha-cms/demo:latest
```

Open **`http://localhost:8080/`** to browse the preview, hover any section and click **Edit content**, or open **`http://localhost:8080/admin/`** to inspect CMS Studio and `Draft -> Live` diffs.

## Start Tiny, Scale to Enterprise (3 Tiers)

Adopt only the pieces you need — every advanced security and AI feature is strictly opt-in:

| Tier | Setup Time | What Runs | Good For |
| :--- | :---: | :--- | :--- |
| **Level 1 — Minimal** | ~5 min | Single `cmd/cms` container ([`deploy/docker-compose.minimal.yml`](deploy/docker-compose.minimal.yml) or `demo:latest`) + static build (`cmd/prerender`) | Evaluating, small docs/company sites, local editing. No Forms API, no AI bot, no CrowdSec, no `.dcz`. |
| **Level 2 — Standard** | ~30 min | `cmd/cms` (`Draft`) + `cmd/api` (YAML forms + SQLite) + Pagefind search + Git `draft -> live` CI/CD + digest-pinned images (`@sha256:...`, never `:latest`) | Production team sites needing review approvals, contact/feedback forms, and search. |
| **Level 3 — Hardened Enterprise** | Rootless Podman only | **No Docker Compose.** Separate on-prem Draft server (Nginx/HAProxy TLS) + public Live VPS (Nginx static + TLS + routing), systemd Quadlets, digest-pinned images (`@sha256:...`, never `:latest`), OIDC PKCE/RBAC, dual-origin isolation, air-gapped RAG bot (`cmd/bot`), CrowdSec & RFC 9842 `.dcz` ([`PODMAN.md`](deploy/PODMAN.md)) | Hospitals, governments, universities, and regulated corporate IT teams. |

## Ready-to-Use Starter Kits

Skip building templates from scratch — fork one of three starters (see [`starters/README.md`](starters/README.md)):

- **[`starters/company/`](starters/company/)** — *Solstice Studio*: clean company/organization starter (`page`, `service`, `article`, `contact` form, zero custom Lit widgets).
- **[`starters/docs/`](starters/docs/)** — *Atlas Docs*: documentation & changelog starter (`page`, `guide`, `changelog`, scoped Pagefind search, `feedback` form, zero custom Lit widgets).
- **[`buddha-cms-example`](https://github.com/pjlammertyn/buddha-cms-example)** — *Zenith Medical Center*: full bilingual (`en`/`nl`) hospital reference site with custom Lit widgets (`doctor-schedule`, `cost-simulator`).

> **The 1-Rule CSS Guide:** Edit **`styles/themes/light.css`** (shared layout + light palette) and **`styles/themes/dark.css`** (dark palette overrides, applied automatically via browser/OS `prefers-color-scheme: dark`) directly in `/admin/css/`. Only add per-component CSS if you build a new component.

## Documentation

| Guide | Covers |
| :--- | :--- |
| **[DEVELOPMENT.md](DEVELOPMENT.md)** | Local setup, Varlock encrypted `.env*`, Vite watch mode, VS Code / Zed debugging, and Lighthouse audits |
| **[SITE_AUTHORING.md](SITE_AUTHORING.md)** | Schemas, visual editing, HTML components, custom Light DOM Lit widgets (`site/widgets/`), YAML forms, themes, and RBAC |
| **[DEPLOY.md](DEPLOY.md)** | Docker Compose & Podman Draft/Live deployment, GHCR images, 5-step CI/CD prerendering, storage backends, and Live->Draft form results |
| **[ARCHITECTURE.md](ARCHITECTURE.md)** | System architecture, site-content Git two-branch workflow (`draft` -> `live`), Islands hydration, asset deltas (`dcz`), and security controls |
| **[SECURITY.md](SECURITY.md)** | Security posture, hardening controls, and private vulnerability reporting |
| **[CONTRIBUTING.md](CONTRIBUTING.md)** | Design invariants, local checks, and PR guidelines |
| **[deploy/PODMAN.md](deploy/PODMAN.md)** / **[DRAFT](deploy/PODMAN-DRAFT.md)** / **[LIVE](deploy/PODMAN-LIVE.md)** | Level 3 Rootless Podman only: separate on-prem Draft (Nginx/HAProxy) & Live VPS (Nginx TLS + static + routing), Quadlets + AI sizing |

## Live Visual Editing (Staging Preview)

Hover any entity region, home block, or Markdown component on the `Draft` preview to edit content, metadata, SEO, or templates directly — zero visual-edit bytes are ever emitted in `Live`:

![Draft Live Visual Editing](docs/visual-editing.png)

## Repository Architecture

Buddha-CMS splits the reusable CMS engine cleanly from your website content and any domain-specific APIs:

1. **[`buddha-cms`](https://github.com/pjlammertyn/buddha-cms) (Engine — this repository):** Go services (`cmd/cms`, `cmd/api`, `cmd/bot`, `cmd/prerender`, `cmd/lighthouse`), Admin Studio templates (`frontend/templates_admin/`), built-in core Lit components (`frontend/src/`), starter kits (`starters/company/`, `starters/docs/`), Dockerfiles, deployment configs, and [`.github/workflows/ci-release.yml`](.github/workflows/ci-release.yml) publishing container images to **GitHub Container Registry (`ghcr.io/pjlammertyn/buddha-cms/{cms,api,bot,prerender,demo}:latest`)**.
2. **[`buddha-cms-example`](https://github.com/pjlammertyn/buddha-cms-example) (Example Site Content — optional `./site` submodule):** A complete bilingual (`en`/`nl`) fictive hospital demo (*Zenith Medical Center*) with schemas, templates, custom CSS, YAML forms (`contact`, `feedback`, `surveys`), free-to-use stock media, custom Light DOM widgets (`doctor-schedule`, `cost-simulator`), and its own container-based prerender CI/CD workflow using `ghcr.io/pjlammertyn/buddha-cms/prerender:latest`.
3. **`buddha-cms-example-api` (Optional Domain API):** Standalone companion Go microservice implementing site-specific `/api/cost-estimates*` endpoints so `buddha-cms/cmd/api` stays strictly generic (`/api/health`, `/api/challenge`, `/api/forms/{id}`, `/api/form-results*`).

> **Branching Model (`draft -> live` is for Site Content Only):**
> - **`buddha-cms` (Engine):** Uses a standard single-branch release workflow (`main` + `v*` tags -> `.github/workflows/ci-release.yml` publishing GHCR images). It does **not** use `draft`/`live` branches.
> - **Site Content Repository (e.g. `buddha-cms-example`):** Uses the **Two-Branch Git Workflow (`draft` -> `live`)** — `cmd/cms` authors drafts on the site repo's `draft` branch, and merging `draft -> live` triggers the 5-step static prerender deploy.

For local development, link the example site (or your own site repo) at `./site`:

```sh
git clone --recurse-submodules https://github.com/pjlammertyn/buddha-cms.git
# Or link manually:
git submodule add https://github.com/pjlammertyn/buddha-cms-example.git site
```

See [DEVELOPMENT.md](DEVELOPMENT.md), [SITE_AUTHORING.md](SITE_AUTHORING.md), [DEPLOY.md](DEPLOY.md), and [ARCHITECTURE.md](ARCHITECTURE.md) to get started.

## Prerequisites

- **Go** 1.24+
- **Node.js** 20+ / **npm**
- **VS Code** with the **Go** (`golang.go`) extension, or **Zed** with Delve (`dlv`) installed for debugging

First-time setup:

```sh
cd frontend && npm ci
```

## Environment Variables

Per-service environment templates are provided in [`.env.draft.cms.example`](.env.draft.cms.example), [`.env.draft.api.example`](.env.draft.api.example), [`.env.draft.bot.example`](.env.draft.bot.example), [`.env.draft.llm.example`](.env.draft.llm.example), [`.env.live.api.example`](.env.live.api.example), [`.env.live.bot.example`](.env.live.bot.example), and [`.env.live.llm.example`](.env.live.llm.example) (plus [`.env.schema`](.env.schema) for `varlock`). VS Code launch configurations load the service `.env.*` files automatically.

| Variable | Service | Default | Description |
| :--- | :--- | :--- | :--- |
| `HOST` | `cmd/cms`, `cmd/api`, `cmd/bot` | *(empty — all interfaces)* | Bind address (set to `localhost` for local development; leave empty or `0.0.0.0` in containers). |
| `PORT` | `cmd/cms`, `cmd/api`, `cmd/bot` | `8080` (`cms`), `8081` (`api`), `8082` (`bot`) | HTTP listen port. |
| `SITE_DIR` | `cmd/cms` | `./site` | Site root directory containing `content/`, `schemas/`, `forms/`, `templates/`, `styles/`, `components/`, `widgets/`, `static/`, `media_lib/`. |
| `SITE_URL` | `cmd/cms`, `cmd/prerender` | *(from `site/content/settings.yaml`)* | Public base URL override (e.g. `https://www.example.com`) used for `sitemap.xml`, `robots.txt`, canonical/OG URLs, and OIDC / RFC 9728 canonical origin. |
| `CMS_ADMIN_HOST` | `cmd/cms` | *(optional — recommended with OIDC)* | Admin hostname (flag `-admin-host`) to separate Admin/Auth/CMS API routes from Draft preview on the same `cmd/cms` service behind a reverse proxy. Both `CMS_ADMIN_HOST` and `CMS_PREVIEW_HOST` must be set to distinct hostnames (dual-origin, required if `widgets` is granted to non-publishers unless `CMS_ALLOW_SINGLE_ORIGIN_AUTH=true`) or both left unset (single-origin with strict Draft nonce CSP). |
| `CMS_PREVIEW_HOST` | `cmd/cms` | *(optional — recommended with OIDC)* | Draft preview hostname (flag `-preview-host`). When distinct from `CMS_ADMIN_HOST`, `/admin`, `/auth` (except `GET /auth/preview-callback`), and CMS APIs return `404` on preview, while `GET`/`HEAD` preview routes `302`-redirect off the Admin host. Supports native in-app OIDC preview auth (`DRAFT_PREVIEW_PUBLIC=false` via `__Host-cms_preview_session`) and cross-origin Visual Edit links. |
| `DRAFT_PREVIEW_PUBLIC` | `cmd/cms` | `false` | Opt-out (`true`) to allow unauthenticated access to Draft preview routes (`/`, `/pagefind/`, `/static/`, `/styles/`, `/sitemap.xml`, `/manifest.webmanifest`) when `OIDC_ENABLED=true`. Only enable when access is enforced at the reverse proxy (e.g. dual-origin mode). |
| `TRUSTED_PROXIES` | `cmd/api`, `cmd/bot`, `cmd/cms` | `127.0.0.0/8,::1/128` | Comma-separated reverse-proxy CIDRs/IPs trusted for `X-Real-IP` / right-to-left `X-Forwarded-For` (`none` disables proxy header trust; invalid entries fail closed). Set explicitly to your proxy IP/CIDR when behind Docker Compose or a remote proxy. |
| `TRUST_CF_CONNECTING_IP` | `cmd/api`, `cmd/bot` | `false` | Opt-in (`true`/`1`) to honor `CF-Connecting-IP` from peers in `TRUSTED_PROXIES`. Bundled proxies strip this header; only enable when behind Cloudflare with origin ingress restricted to Cloudflare IPs. |
| `ALTCHA_HMAC_SECRET` | `cmd/api` | *(required, `>= 32` chars)* | HMAC secret used to sign and verify ALTCHA proof-of-work challenges (`GET /api/challenge`, `POST /api/forms/{id}`). |
| `CORS_ALLOWED_ORIGIN` | `cmd/api` | *(empty — same-origin)* | Optional allowed `Origin` header for cross-origin API requests. |
| `FORM_DB_PATH` | `cmd/api` | `./site/data/forms.db` | Path to the SQLite database storing form submissions (`POST /api/forms/{id}`). In read-only containers mount a writable volume (e.g. `/data/db/forms.db`). |
| `FORMS_STORAGE` | `cmd/cms`, `cmd/api` | `local` *(auto `git` in Draft `cmd/api` when `GIT_PROVIDER`+`GIT_TOKEN` set)* | Form definition (`<id>.yaml`) storage backend: `local`, `git` (stores/reads `site/forms/` directly in the Git repo with zero local disk writes), `s3`, or `sftp`. |
| `FORMS_DIR` | `cmd/cms`, `cmd/api` | `./site/forms` | Directory with form definition YAML files (`<id>.yaml`) when `FORMS_STORAGE=local`. In Live containers, CI (`deploy_forms_sftp`) uploads them and you mount that folder read-only into `cms-api` (e.g. `FORMS_DIR=/site/forms`). |
| `FORMS_SYNC_INTERVAL_SEC` | `cmd/api` | `30` | Cache refresh TTL in seconds when `cmd/api` reads forms from a remote `FORMS_STORAGE` (`git`, `s3`, or `sftp`). |
| `FORMS_S3_*` | `cmd/cms`, `cmd/api` | *(falls back to `S3_*`/`AWS_*`, prefix `forms`)* | S3 settings when `FORMS_STORAGE=s3`: `FORMS_S3_BUCKET`, `FORMS_S3_REGION`, `FORMS_S3_ENDPOINT`, `FORMS_S3_ACCESS_KEY`, `FORMS_S3_SECRET_KEY`, `FORMS_S3_PREFIX`. |
| `FORMS_SFTP_*` | `cmd/cms`, `cmd/api` | *(falls back to `SFTP_*`, dir `/forms`)* | SFTP settings when `FORMS_STORAGE=sftp`: `FORMS_SFTP_HOST`, `FORMS_SFTP_PORT`, `FORMS_SFTP_USER`, `FORMS_SFTP_PASSWORD`, `FORMS_SFTP_KEY`, `FORMS_SFTP_REMOTE_DIR`, `FORMS_SFTP_KNOWN_HOSTS`, `FORMS_SFTP_HOST_KEY`, `FORMS_SFTP_INSECURE_IGNORE_HOST_KEY` (host-key verification required by default). |
| `FORM_RESULTS_ALLOWED_IPS` | `cmd/api` | *(empty — fail-closed)* | Comma-separated IP/CIDR allowlist allowed to read/delete `/api/form-results*` (e.g. Draft `cmd/cms` egress IP). Fail-closed when empty. |
| `FORM_RESULTS_SECRET` | `cmd/api`, `cmd/cms` *(fallback)* | *(empty — fail-closed; `>= 32` chars when set)* | Shared secret required on `/api/form-results*` via `Authorization: Bearer` or `X-Form-Results-Secret`. Fail-closed when empty. |
| `LIVE_API_URL` | `cmd/cms` | *(empty)* | Base URL of the Live `cmd/api` service used by Draft Admin (`"Submissions (Live)"` / `"Inzendingen (Live)"`) to read production form results. |
| `LIVE_API_SECRET` | `cmd/cms` | *(falls back to `FORM_RESULTS_SECRET`)* | Shared secret sent by Draft Admin to Live `cmd/api` (must match Live `FORM_RESULTS_SECRET`). |
| `DRAFT_API_SECRET` | `cmd/cms` | *(falls back to `FORM_RESULTS_SECRET`)* | Shared secret sent by Draft Admin to Draft `cmd/api` for `"Submissions (Draft)"` / `"Inzendingen (Concept)"` (must match Draft `FORM_RESULTS_SECRET`). |
| `SITE_API_URL` | `cmd/cms` | *(empty)* | Base URL of the separate `cmd/api` process (e.g. `http://127.0.0.1:8081`), used by Draft Admin for `"Submissions (Draft)"` / `"Inzendingen (Concept)"` and for local dev `/api/*` proxying without a reverse proxy. |
| `BOT_API_URL` | `cmd/cms` | *(empty)* | Optional base URL of the separate `cmd/bot` process (e.g. `http://127.0.0.1:8082`) for local dev without a reverse proxy. |
| `AI_BOT_ENABLED` | `cmd/cms`, `cmd/prerender` | `true` | Set to `false` to hide the `<site-chatbot>` widget in rendered HTML (Draft preview or Live static pages). |
| `CLIENT_ROUTER_ENABLED` | `cmd/cms`, `cmd/prerender` | `false` | Set to `true` (or pass `-client-router`) to enable the opt-in client-side SPA router (`frontend/src/router.ts`) that replaces `<body>` on navigation, preserves `[data-persist]` elements (e.g. `<site-chatbot data-persist="chat">`), and progressively uses `moveBefore()`, Declarative Partial Updates, and View Transitions. |
| `WIDGET_BUILD_ENABLED` | `cmd/cms` | `true` | Set to `false` (or pass `-widget-build=false`) to disable automatic Vite builds when saving custom TypeScript widgets under `site/widgets/`. |
| `WIDGET_BUILDER_URL` | `cmd/cms` | *(empty — refused under OIDC)* | Endpoint for the isolated, secret-less `cmd/widget-builder` sidecar (e.g. `unix:///run/cms-builder/builder.sock` or `http://widget-builder:8083`). **Required** when `OIDC_ENABLED=true` (in-process Vite builds are refused under OIDC unless `WIDGET_BUILD_ENABLED=false`). |
| `WIDGET_BUILDER_TOKEN` | `cmd/cms`, `cmd/widget-builder` | *(empty)* | Optional Bearer token sent to `WIDGET_BUILDER_URL` when using HTTP instead of a permissioned Unix socket. |
| `RAG_INDEX_PATH` | `cmd/bot` | `./dist/rag/index.json` | Path to the prebuilt RAG index generated by `cmd/prerender -task=rag`. |
| `RAG_EMBED_API_URL` | `cmd/prerender`, `cmd/bot` | *(empty)* | Optional OpenAI (`/v1/embeddings`) or Ollama (`/api/embed`) endpoint for Hybrid Retrieval (BM25 + quantized `int8` embeddings + RRF). Leave empty for BM25-only. |
| `RAG_EMBED_MODEL` | `cmd/prerender`, `cmd/bot` | `bge-m3` | Multilingual embedding model (`bge-m3` default — best Dutch/medical retrieval on 8 GB hosts alongside `gemma3:4b`; lower-RAM options: `paraphrase-multilingual`, `multilingual-e5-small`, `paraphrase-multilingual-MiniLM`). |
| `RAG_EMBED_API_KEY` | `cmd/prerender`, `cmd/bot` | *(empty)* | Optional Bearer token for the embedding endpoint (falls back to `LLM_API_KEY`). |
| `RAG_EMBED_CACHE_PATH` | `cmd/prerender` | `./dist/rag/embed-cache.json` | SHA-256 chunk embedding cache reused across incremental prerender builds. |
| `RAG_EMBED_TIMEOUT_SEC` | `cmd/prerender`, `cmd/bot` | `5` *(bot)* / `60` *(build)* | HTTP timeout in seconds for embedding API calls (on query timeout/error, `cmd/bot` falls back to BM25). |
| `LLM_API_URL` | `cmd/bot` | `http://127.0.0.1:11434/v1/chat/completions` | OpenAI-compatible chat completions endpoint (e.g. local Ollama or `llama.cpp` server). |
| `LLM_MODEL` | `cmd/bot` | `qwen2.5:7b` | Local Ollama/OpenAI chat model (`gemma3:4b` is the sweet spot on 8–9 GB CPU hosts with `bge-m3`; see [3-Tier Model & Server Comparison](deploy/PODMAN-LIVE.md#model-sizing--hardware-comparison-3-server-tiers) for GPU/CPU sizing). |
| `LLM_API_KEY` | `cmd/bot`, `cmd/prerender` | *(empty)* | Optional Bearer token for hosted/authenticated OpenAI-compatible LLM endpoints (also fallback for `RAG_EMBED_API_KEY`). |
| `LLM_TIMEOUT_SEC` | `cmd/bot` | `120` | Upstream LLM request timeout in seconds (raise on CPU-only hosts to avoid `Client.Timeout exceeded` fallbacks). |
| `LLM_KEEP_ALIVE` | `cmd/bot`, `cmd/prerender` | `-1` | Ollama model keep-alive sent on startup warm-up and native `/api/chat` requests (`-1` keeps the model permanently loaded in RAM/VRAM; set e.g. `10m` to allow unloading). Also set `OLLAMA_KEEP_ALIVE=-1` on the Ollama container. |
| `LLM_THINK` | `cmd/bot` | `false` | Set to `true` to keep internal chain-of-thought reasoning enabled on thinking models (`qwen3.5`, `qwen4`, `gemma4`, `deepseek-r1`, `gpt-oss`). Leaving `false` disables reasoning (`think: false` / `reasoning_effort: "none"`) and strips `<think>` blocks for faster, concise RAG replies. |
| `BOT_SITE_NAME`, `BOT_CONTACT_PHONE`, `BOT_CONTACT_URL`, `BOT_EMERGENCY_NUMBER`, `BOT_ALLOWED_PHONES` | `cmd/bot` | *(from `content/rag.yaml` `bot:`)* | Optional runtime overrides for the AI bot persona, contact phone/link, emergency number, and verified allowed phone numbers. |
| `BOT_MAX_CONCURRENT` | `cmd/bot` | `2` | Maximum concurrent LLM requests (protects CPU/RAM from overload). |
| `BOT_RATE_LIMIT_PER_MIN` | `cmd/bot` | `5` | Per-IP requests per minute on `POST /api/chat`. |
| `BOT_CACHE_TTL_MIN` | `cmd/bot` | `30` | In-memory response cache TTL in minutes for identical RAG queries. |
| `GIT_PROVIDER` | `cmd/cms`, Draft `cmd/api` | *(empty)* | Git provider adapter: `github`, `gitlab`, `forgejo`, `local`, or `memory`. If `GIT_PROVIDER` or `GIT_TOKEN` is empty, `cmd/cms` runs in local filesystem dev mode (reading/writing `./site/content` directly). In Draft `cmd/api`, setting `GIT_PROVIDER` + `GIT_TOKEN` automatically enables Git-backed form loading (`site/forms/*.yaml`). |
| `GIT_BASE_URL` | `cmd/cms`, Draft `cmd/api` | *(provider default)* | Custom API base URL (required for `forgejo` and self-hosted `gitlab`; defaults to `https://api.github.com` / `https://gitlab.com`). |
| `GIT_TOKEN` | `cmd/cms`, Draft `cmd/api` | *(empty)* | Repository API token. **`cmd/cms`:** read/commit on `draft` + merge `draft -> live` (GitLab: `Maintainer`, scopes `api` + `write_repository`; Forgejo: `write:repository`; GitHub: Fine-grained PAT `Contents: RW` + `Pull requests: RW`). **Draft `cmd/api`:** a read-only repo token suffices (`read_api` / `Contents: Read`). Never set in Live. |
| `GIT_OWNER` | `cmd/cms`, Draft `cmd/api` | *(empty)* | GitHub/Forgejo owner or GitLab group/namespace. |
| `GIT_REPO` | `cmd/cms`, Draft `cmd/api` | *(empty)* | Target site repository name (e.g. `buddha-cms-example`). |
| `GIT_SITE_PREFIX` | `cmd/cms`, Draft `cmd/api` | *(empty)* | Optional subdirectory prefix inside the remote Git repository when site files are nested (leave empty for standalone site repos like `buddha-cms-example`; set `site` for monorepos). |
| `GIT_AUTHOR_NAME` | `cmd/cms` | `CMS Bot` | Fallback Git commit author name when no OIDC user name is present. |
| `GIT_AUTHOR_EMAIL` | `cmd/cms` | `cms@example.com` | Fallback Git commit author email when no OIDC user email is present. |
| `GIT_DRAFT_BRANCH` | `cmd/cms`, Draft `cmd/api` | `draft` | Draft branch of the **site content repository** (`GIT_REPO`) used for CMS authoring, preview, and Draft `cmd/api` form loading. |
| `GIT_LIVE_BRANCH` | `cmd/cms` | `live` | Protected production branch of the **site content repository** (`GIT_REPO`) promoted via pull/merge request. |
| `GIT_SYNC_INTERVAL_SEC` | `cmd/cms` | `30` | Background Git polling interval in seconds for remote Git providers (`0` disables polling; `POST /api/admin/sync` triggers immediate sync). |
| `GIT_COMMIT_BATCH_WINDOW_SEC` | `cmd/cms` | `5` | Debounce window (seconds or Go duration like `500ms`) for coalescing rapid remote Git writes into atomic multi-file commits (`0`/`off`/`false` disables batching). |
| `GIT_COMMIT_BATCH_MAX_DELAY_SEC` | `cmd/cms` | `30` | Maximum delay from the earliest unflushed edit before forcing a batched Git commit. |
| `GIT_COMMIT_BATCH_MAX_FILES` | `cmd/cms` | `25` | Distinct pending file count threshold triggering an immediate background batched Git commit. |
| `GIT_COMMIT_BATCH_MAX_BYTES` | `cmd/cms` | `4194304` | Pending payload byte threshold (4 MiB) triggering an immediate background batched Git commit. |
| `OIDC_ENABLED` | `cmd/cms` | `false` | Feature flag to enable OIDC login & claim-based RBAC (or pass `-oidc`). When `false`, CMS Admin runs without login even if `OIDC_*` variables are present. |
| `OIDC_ISSUER` | `cmd/cms` | *(empty)* | OIDC issuer URL (e.g. Microsoft Entra ID `https://login.microsoftonline.com/<tenant-id>/v2.0`, authentik, GitLab, Forgejo). Required when `-oidc` / `OIDC_ENABLED=true`. |
| `OIDC_CLIENT_ID` | `cmd/cms` | *(empty)* | OIDC client/application ID. |
| `OIDC_CLIENT_SECRET` | `cmd/cms` | *(empty)* | OIDC client secret (optional for public PKCE clients). |
| `OIDC_REDIRECT_URL` | `cmd/cms` | `http(s)://<host>/auth/callback` | Explicit OIDC callback URL (e.g. `http://localhost:8080/auth/callback`). |
| `OIDC_SCOPES` | `cmd/cms` | `openid profile email` | Space-separated OIDC scopes requested during login. |
| `OIDC_MCP_AUDIENCE` | `cmd/cms` | *(`<SITE_URL>/api/mcp`)* | Comma/space-separated allowed `aud` values for `/api/mcp` OAuth 2.0 Bearer access tokens (browser ID tokens are rejected). |
| `OIDC_MCP_REQUIRED_SCOPE` | `cmd/cms` | *(empty)* | Optional space-separated scope(s) required in `scp` or `scope` on `/api/mcp` Bearer access tokens. |
| `OIDC_MCP_SCOPES` | `cmd/cms` | *(`OIDC_MCP_REQUIRED_SCOPE` or `OIDC_SCOPES`)* | Optional scopes advertised in `/.well-known/oauth-protected-resource`. |
| `OIDC_ALLOWED_CLAIMS` | `cmd/cms` | *(empty)* | Optional extra JWT claim keys retained in server-side sessions beyond the default allowlist (`roles`, `groups`, `email`, `preferred_username`, `upn`, `name`, `sub`, `oid`, `tid`, `scp`, `scope`). |
| `OIDC_SESSION_SECRET` | `cmd/cms` | *(ephemeral random key)* | Secret used to derive per-cookie HKDF-SHA256 signing keys for compact `sid` (`cms_session`) and OIDC transaction (`cms_oidc_tx`) cookies. Sessions are stored in memory inside `cmd/cms` (revoked on `POST /auth/logout` and cleared on restart). |
| `DEV_RELOAD` | `cmd/cms` | `false` | Set `true` (or pass `-dev`) to live-reload templates, Vite manifest, and media manifest on change. |
| `PAGEFIND_AUTO_REBUILD` | `cmd/cms` | `true` | Automatically rebuild dirty Pagefind scopes in the background on Draft saves/deletes/uploads (`-pagefind-auto`). |
| `PAGEFIND_OUT_DIR` | `cmd/cms` | `./dist` | Output directory containing `pagefind/` indexes served by `cmd/cms` (`-pagefind-out`). |
| `MEDIA_STORAGE` | `cmd/cms` | `local` | Media upload storage backend: `local`, `git` (stores `site/media_lib` directly in the Git repo with zero local disk writes), `s3`, or `sftp`. |
| `MEDIA_LOCAL_DIR` / `MEDIA_PUBLIC_BASE_URL` | `cmd/cms` | `./site/media_lib` / *(empty)* | Local upload directory (for `MEDIA_STORAGE=local`) and optional public base URL prefix for `s3`/`sftp` media (e.g. `https://cdn.example.com`). |
| `MEDIA_S3_*` | `cmd/cms`, `cmd/prerender` | *(prefix `media_lib`, region `us-east-1`)* | S3 settings when `MEDIA_STORAGE=s3` or `MEDIA_UPLOAD_TARGET=s3`: `MEDIA_S3_BUCKET`, `MEDIA_S3_REGION`, `MEDIA_S3_ENDPOINT`, `MEDIA_S3_ACCESS_KEY`, `MEDIA_S3_SECRET_KEY`, `MEDIA_S3_PREFIX`. |
| `MEDIA_SFTP_*` | `cmd/cms`, `cmd/prerender` | *(dir `/media_lib`, port `22`)* | SFTP settings when `MEDIA_STORAGE=sftp` or `MEDIA_UPLOAD_TARGET=sftp`: `MEDIA_SFTP_HOST`, `MEDIA_SFTP_PORT`, `MEDIA_SFTP_USER`, `MEDIA_SFTP_PASSWORD`, `MEDIA_SFTP_KEY`, `MEDIA_SFTP_REMOTE_DIR`, `MEDIA_SFTP_KNOWN_HOSTS`, `MEDIA_SFTP_HOST_KEY`, `MEDIA_SFTP_INSECURE_IGNORE_HOST_KEY` (host-key verification required by default). |
| `MEDIA_UPLOAD_TARGET` | `cmd/prerender` | *(empty)* | Optional direct incremental upload target (`s3` or `sftp`) so `cmd/prerender` uploads **only changed/deleted** `media_lib/` files directly next to prerendered files in S3 (`static/media_lib/`) or SFTP (`$SFTP_REMOTE_DIR/static/media_lib/`). |
| `LIGHTHOUSE_URL` | `cmd/lighthouse` | *(from `.env`)* | Base site URL whose `/sitemap.xml` is audited by `cmd/lighthouse` (overridable via `-url` / `-sitemap`). |
| `LIGHTHOUSE_OUT_DIR` | `cmd/lighthouse` | `./lighthouse-report` | Destination directory where `cmd/lighthouse` saves `index.html`, `summary.json`, and `reports/` (overridable via `-out`). |
| `LIGHTHOUSE_CONCURRENCY` | `cmd/lighthouse` | `1` | Number of parallel Lighthouse workers (`1` = sequential / most accurate Performance scores; `2`–`3` = faster multi-core runs; overridable via `-concurrency`). |
| `CHROME_PATH` | `cmd/lighthouse` | *(auto-detected)* | Optional explicit path to a Chrome/Chromium executable for headless Lighthouse runs. |
| `OLLAMA_*` | `cms-llm-*` (Ollama) | *(see `.env.*.llm.example`)* | Ollama runtime memory/concurrency knobs: `OLLAMA_NUM_PARALLEL=1`, `OLLAMA_MAX_LOADED_MODELS=2`, `OLLAMA_MAX_QUEUE=4`, `OLLAMA_KEEP_ALIVE=-1`. |

### CI/CD Pipeline Variables (GitLab CI, Forgejo Actions & GitHub Actions)

Configure these in **GitHub (`Settings -> Secrets and variables -> Actions`)**, **Forgejo (`Settings -> Actions -> Secrets / Variables`)**, or **GitLab (`Settings -> CI/CD -> Variables`)**:

- **Engine CI/CD ([`.github/workflows/ci-release.yml`](.github/workflows/ci-release.yml) — `main` & `v*` tags):** Runs `go test -race ./...` and `frontend` build, then builds and pushes `cms`, `api`, `bot`, and `prerender` images to **GitHub Container Registry (`ghcr.io`)** using `GITHUB_TOKEN` (`packages: write`) — zero extra registry secrets required!
- **Site Prerender CI/CD (`draft` -> `live` in your site content repo, e.g. `buddha-cms-example/.github/workflows/prerender-deploy.yml`):** Validates PRs/`draft` inside `ghcr.io/pjlammertyn/buddha-cms/prerender:latest` and runs the 5-step incremental SFTP/S3 deploy below when merging `draft` -> `live`. The `draft` / `live` scopes in the table below configure this **site content repository** pipeline.
- **Optional Self-Hosted Container Registry (Forgejo Actions):** Only needed if you self-host engine container builds/mirrors (`FORGEJO_REGISTRY`, Secret `REGISTRY_TOKEN` with `write:package` scope, optional `REGISTRY_USER`).

| Variable | Scope | Default | Flags (GitLab) | Description |
| :--- | :--- | :--- | :--- | :--- |
| `DEPLOY_TARGET` | `live` | `sftp` | — | Production upload target: `sftp` or `s3`. |
| `MEDIA_STORAGE_DRAFT` | `draft` & `live` | `git` | — | Media storage backend baked into `cms-draft` (`git` default). When set to `git`, Step 3 syncs changed `media_lib/` files on `draft` -> `live` merges. |
| `MEDIA_STORAGE_LIVE` | `live` | `sftp` | — | Production media storage target (`sftp` or `s3`) used by Step 3 when `MEDIA_STORAGE_DRAFT=git`. |
| `FORMS_STORAGE_DRAFT` | `draft` | `git` | — | Form definitions storage backend baked into `cms-draft` (`git` default — stores `site/forms/*.yaml` in Git with zero local disk writes). |
| `FORMS_S3_PREFIX` | `live` (`s3`) | `forms` | Protected | Target S3 key prefix where `deploy_forms_s3` uploads `site/forms/*.yaml` form definitions. |
| `AI_BOT_ENABLED_DRAFT` | `draft` | `true` | — | Enable/disable the AI bot widget in `cms-draft` and the `build_draft_bot_container` CI job (`true`/`false`). |
| `AI_BOT_ENABLED_LIVE` | `live` | `true` | — | Enable/disable `<site-chatbot>` in Live HTML (`prerender_html`), Step 5 RAG index/upload, and `build_live_bot_container` (`true`/`false`). |
| `RAG_EMBED_API_URL` | `live` | *(empty — BM25-only)* | Protected | Optional OpenAI (`/v1/embeddings`) or Ollama (`/api/embed`) endpoint reachable by CI runners to enable Hybrid RAG Retrieval in Step 5 (`build_rag_index`). |
| `RAG_EMBED_MODEL` | `live` | `bge-m3` | — | Multilingual embedding model used during `build_rag_index`; must match `RAG_EMBED_MODEL` on `cms-bot-live` at runtime. |
| `RAG_EMBED_API_KEY` | `live` | *(empty)* | **Masked**, Protected | Optional Bearer token for `RAG_EMBED_API_URL` (omit for unauthenticated local/internal Ollama endpoints). |
| `RAG_EMBED_TIMEOUT_SEC` | `live` | `120` | — | HTTP timeout in seconds per embedding batch during `build_rag_index` (SHA-256 chunk vectors are cached in `.cache/rag/embed-cache.json`). |
| `SITE_URL_DRAFT` | `draft` | *(empty — `content/settings.yaml` / request host)* | — | Public base URL for Draft `sitemap.xml` and `robots.txt` (passed as `SITE_URL`, e.g. `https://wwwdraft.example.com`). |
| `SITE_URL_LIVE` | `live` | *(empty — `content/settings.yaml`)* | — | Public base URL for Live `sitemap.xml`, `robots.txt`, and canonical/OG URLs during `prerender_html` (passed as `SITE_URL`, e.g. `https://www.example.com`). |
| `DRAFT_BRANCH` / `LIVE_BRANCH` | `draft` & `live` | `draft` / `live` | — | Draft and live production branch names of the **site content repository**. |
| `ASSET_RETENTION_DAYS` | `live` (cleanup) | `14` | — | Days before scheduled cleanup prunes unreferenced hashed JS/CSS assets and expired `.dcz.<dictHash8>` delta sidecars (active manifest assets are always preserved). |
| `SFTP_HOST` | `live` (`sftp`) | *(dummy)* | Protected | SFTP server hostname or IP. |
| `SFTP_PORT` | `live` (`sftp`) | `22` | Protected | SFTP port. |
| `SFTP_USER` | `live` (`sftp`) | *(dummy)* | Protected | SFTP username. |
| `SFTP_REMOTE_DIR` | `live` (`sftp`) | *(dummy)* | Protected | Remote webroot path (e.g. `/var/www/html`). |
| `SFTP_REMOTE_FORMS_DIR` | `live` (`sftp`) | `$SFTP_REMOTE_DIR/forms` | Protected | Remote directory where `deploy_forms_sftp` uploads the `site/forms/*.yaml` form definitions. Mount this folder read-only into `cms-api` and point `FORMS_DIR` at it. |
| `SFTP_SSH_KEY` | `live` (`sftp`) | *(empty)* | **Variable or File**, **Masked & hidden**, Protected *(uncheck Expand)* | Recommended: Ed25519 private SSH key for SFTP deploy over SSH port 22 (auto-detects raw PEM or base64-encoded content in both `Variable` and `File` types; overrides `SFTP_PASSWORD`). |
| `SFTP_PASSWORD` | `live` (`sftp`) | *(dummy)* | **Masked**, Protected *(uncheck Expand)* | SFTP password (used only when `SFTP_SSH_KEY` is not set; passed via `LFTP_PASSWORD` env var). Remove the dummy placeholder from `.gitlab-ci.yml` once set in GitLab UI. |
| `SFTP_KNOWN_HOSTS` | `live` (`sftp`) | *(empty — required)* | Protected | OpenSSH `known_hosts` entry (Variable or File in GitLab; Secret in Forgejo) used with `StrictHostKeyChecking=yes` during SFTP deploys. Fails closed unless `SFTP_ALLOW_INSECURE_HOST_KEY=true`. |
| `SFTP_ALLOW_INSECURE_HOST_KEY` | `live` (`sftp`) | `false` | — | Explicit temporary opt-in (`true`) to allow SFTP deployment without `SFTP_KNOWN_HOSTS`. Leave `false` in production. |
| `BUILDAH_TLS_VERIFY` | `draft` & `live` | `true` | — | Enforce TLS certificate verification for `buildah login` and `buildah push` in `.gitlab-ci.yml`. |
| `BUILDAH_CA_CERT` | `draft` & `live` | *(uses `$CI_SERVER_TLS_CA_FILE`)* | Protected | Optional custom CA certificate (PEM or GitLab File variable) trusted by Buildah for `$CI_REGISTRY` under `certs.d/<registry>/ca.crt`. Automatically falls back to GitLab Runner's `$CI_SERVER_TLS_CA_FILE` when unset. |
| `S3_BUCKET` | `live` (`s3`) | *(empty)* | Protected | Target S3 bucket name (when `DEPLOY_TARGET=s3`). |
| `AWS_ACCESS_KEY_ID` | `live` (`s3`) | *(empty)* | Masked, Protected | S3 access key ID. |
| `AWS_SECRET_ACCESS_KEY` | `live` (`s3`) | *(empty)* | **Masked**, Protected *(uncheck Expand)* | S3 secret access key. |
| `AWS_DEFAULT_REGION` | `live` (`s3`) | `us-east-1` | Protected | S3 region (e.g. `eu-west-1`). |
| `S3_ENDPOINT_URL` | `live` (`s3`) | *(empty)* | Protected | Optional custom S3 endpoint (MinIO, Cloudflare R2, Scaleway). |

> Mark `live` as a **Protected branch** in your **site content repository** (GitLab/GitHub/Forgejo) so Protected deploy secrets (`SFTP_*`, `AWS_*`) are never exposed to non-production branches or merge requests.

> **Note — Hybrid Retrieval CI/CD Connectivity:** When `RAG_EMBED_API_URL` is configured, the **CI/CD runner running Step 5 (`build_rag_index`) must be able to reach Ollama (`/api/embed`) or an OpenAI-compatible `/v1/embeddings` endpoint** running the exact same `RAG_EMBED_MODEL` (`bge-m3` by default) as `cms-bot-live` at runtime. Because the production `cms-llm-live` container is intentionally air-gapped on an `--internal` Podman network (see [`deploy/PODMAN-LIVE.md`](deploy/PODMAN-LIVE.md)), CI runners cannot connect to it directly — point `RAG_EMBED_API_URL` at a runner-reachable internal Ollama service or a hosted `/v1/embeddings` endpoint (with `RAG_EMBED_API_KEY`), or leave `RAG_EMBED_API_URL` empty to keep BM25-only indexing. Note that Step 5 runs *after* HTML, media, and Pagefind are live, and typical incremental publishes add only **+2 to 10 s** on CPU `bge-m3` (`< 1 s` on GPU); see [Expected CI/CD Build Time Impact](deploy/PODMAN-LIVE.md#expected-cicd-build-time-impact-step-5-build_rag_index).

#### Generating an SFTP Deploy SSH Key (`SFTP_SSH_KEY`)

1. Generate a dedicated passwordless Ed25519 deploy key pair:
   ```sh
   ssh-keygen -t ed25519 -a 100 -N "" -C "ci-deploy@<pipeline-name>" -f ~/.ssh/id_ci_deploy_ed25519
   ```
2. Add the **public** key (`~/.ssh/id_ci_deploy_ed25519.pub`) to `~/.ssh/authorized_keys` of the deploy user on the SFTP server (SFTP runs over standard SSH port 22 — no separate FTP server is needed):
   ```sh
   mkdir -p ~/.ssh && chmod 700 ~/.ssh
   cat ~/.ssh/id_ci_deploy_ed25519.pub >> ~/.ssh/authorized_keys
   chmod 600 ~/.ssh/authorized_keys
   # On SELinux hosts (Rocky Linux / RHEL):
   restorecon -Rv ~/.ssh
   ```
3. Base64-encode the **private** key onto a single line (required by GitLab Masked variables, which disallow spaces/newlines):
   ```sh
   base64 -w 0 ~/.ssh/id_ci_deploy_ed25519
   ```
   *(macOS: `base64 -i ~/.ssh/id_ci_deploy_ed25519 | tr -d '\n'`)*
4. Store the base64 output as `SFTP_SSH_KEY`:
   - **GitLab:** **Settings -> CI/CD -> Variables** -> Type: **Variable** or **File** (both are auto-decoded), Visibility: **Masked** (or **Masked and hidden**), enable **Protected** (make sure `live` is listed under **Settings -> Repository -> Protected branches**), uncheck **Expand variable reference**.
   - **Forgejo:** **Settings -> Actions -> Secrets** -> Name: `SFTP_SSH_KEY`.
   - **GitHub:** **Settings -> Secrets and variables -> Actions -> Secrets** -> Name: `SFTP_SSH_KEY`.
5. Pin the SFTP server's SSH host public key in `SFTP_KNOWN_HOSTS` (required by default for `StrictHostKeyChecking=yes`):
   ```sh
   ssh-keyscan -p 22 <sftp-host>
   ```
   - Store the output in **GitLab (`SFTP_KNOWN_HOSTS`, Protected Variable or File)**, **Forgejo (`SFTP_KNOWN_HOSTS` Secret)**, or **GitHub (`SFTP_KNOWN_HOSTS` Secret)**.

## Multilingual Content & Routing (i18n)

Supported languages and the default language are configured in [`content/settings.yaml`](content/settings.yaml) (`default_language: nl`, `languages: [nl, fr, en]`).

- **Per-language files:** Content files use a `-<lang>.md` suffix (e.g. `content/doctors/dr-jan-peeters-nl.md`, `content/doctors/dr-jan-peeters-fr.md`).
- **URL metadata routing:** Each `.md` file defines `lang` and `url` in its YAML frontmatter (e.g. `url: /dokters/sofie claes` normalizes to `/dokters/sofie-claes/`). Both `cmd/cms` and `cmd/prerender` route pages by `url`.
- **Language-agnostic Markdown links:** Links to other pages in Markdown use the base file path without the language suffix (e.g. `[Cardiologie](specialisms/cardiology.md)`). At render/prerender time, links are automatically resolved to the localized `url` matching the current page's language.
- **Header language switcher & `localStorage`:** The header menu renders links for all enabled languages (linking directly to the translated `url` of the current entity when available). Selecting a language saves the preference to `localStorage` (`cms_preferred_lang`), so returning to `/` automatically redirects to `/<lang>/`.
- **Admin Studio UI i18n (`templates_admin/locales/*.json`):** The entire CMS Admin Studio is localized (`nl`, `en`, `fr` included out of the box) via flat JSON dictionaries in [`templates_admin/locales/`](templates_admin/locales/). Switch languages from the Admin header dropdown (`?ui_lang=<code>`, persisted via the `cms_admin_lang` cookie, with `Accept-Language` auto-detection). **To add a new admin language**, simply copy `templates_admin/locales/en.json` to `templates_admin/locales/<code>.json` (set `"_label"` to the language's display name) — both Go admin templates (`{{t .AdminLang "..."}}`) and Lit admin components (`t('...')`) discover it automatically with zero code changes (and missing keys safely fall back to `en.json`).

## Container Architecture (Draft vs. Live)

The **Draft-only Admin API (`cmd/cms`)** and the **dynamic public Site API (`cmd/api`)** are strictly separated into independent binaries and containers:

- **Draft (`deploy/docker-compose.draft.yml` + `deploy/nginx.draft.conf` / `deploy/haproxy.draft.cfg` / `deploy/Caddyfile.draft`):** Runs a reverse proxy in front of **two separate containers** — `cmd/cms` (`cmd/cms/Dockerfile`) for `/admin/*`, `/auth/*`, `/.well-known/oauth-protected-resource`, `/api/(cms|admin|media|review|auth|mcp)/*`, and Draft preview, and `cmd/api` (`cmd/api/Dockerfile`) for public generic form & health endpoints (`GET /api/health`, `GET /api/challenge`, `GET /api/forms/{id}`, `POST /api/forms/{id}`, plus protected `GET/DELETE /api/form-results*`). Site-specific domain APIs (such as `/api/cost-estimates*`) live in their own microservice repository (`buddha-cms-example-api`). Set `CMS_ADMIN_HOST` and `CMS_PREVIEW_HOST` on `cmd/cms` when using one reverse proxy + single `cmd/cms` backend with separate Admin and Draft preview hostnames.
- **Generic Form Builder & Live Results Bridge (`/admin/forms/`):** Build custom forms in Draft Admin (`site/forms/*.yaml`, stored via `FORMS_STORAGE=local|git|s3|sftp`) and embed them on any page via `:::component:form` (`<cms-public-form>`, fully server-side prerendered into semantic HTML with zero client-side `GET /api/forms/{id}` calls). Submissions run entirely in `cmd/api` (which reads form definitions via `FORMS_STORAGE` — automatically from Git in Draft when `GIT_PROVIDER`+`GIT_TOKEN` are set, or from `FORMS_DIR` / `s3` / `sftp` in Live) and are persisted to SQLite (`FORM_DB_PATH`). To read Live submissions from Draft Admin without deploying an admin component in Live, set `FORM_RESULTS_ALLOWED_IPS` and `FORM_RESULTS_SECRET` on Live `cmd/api` (fail-closed when empty) and set `LIVE_API_URL` and `LIVE_API_SECRET` on Draft `cmd/cms`.
- **Live (`deploy/docker-compose.live.yml`, `deploy/docker-compose.security.yml`, `deploy/PODMAN.md` + `deploy/nginx.live.conf` / `deploy/haproxy.live.cfg` / `deploy/Caddyfile.live`):** Runs **only** the reverse proxy (serving pre-rendered static files from `dist/` / S3 / SFTP with precompressed `.br`/`.gz` and strict rate limits), the stateless `cmd/api` distroless container, and optionally the isolated `cmd/bot` RAG chat bot + resource-capped local LLM (`gemma3:4b` / `qwen2.5:3b`) + CrowdSec IPS. `cmd/cms` is **never** deployed to production.
- **Split CI/CD Pipelines (Engine vs. Site Content Repo):**
  - **Engine ([`.github/workflows/ci-release.yml`](.github/workflows/ci-release.yml) on `main` & `v*` tags):** Runs tests and pushes versioned container images (`cms`, `api`, `bot`, `prerender`) to `ghcr.io`. Does not use `draft`/`live` branches.
  - **Site Content Repo (`prerender-deploy.yml`, Two-Branch `draft` -> `live` Workflow):** Validates PRs/`draft` inside `ghcr.io/.../prerender:latest`, and on merge `draft -> live` runs the 5 strictly ordered, change-gated deploy steps to **SFTP** or **S3**: **(1)** Build Frontend (Vite + site widgets) -> immediate upload, **(2)** Incremental HTML prerender (`-task=html`) -> immediate upload + **`deploy_forms_s3` / `deploy_forms_sftp`** for `forms/*.yaml`, **(3)** `media_lib/` upload (when `MEDIA_STORAGE_DRAFT=git`), **(4)** Incremental Pagefind index (`-task=pagefind`) -> immediate upload, **(5)** RAG index (`-task=rag`) -> immediate upload.
- **Podman (No Docker Compose):** See [`deploy/PODMAN.md`](deploy/PODMAN.md) for rootless Podman + systemd Quadlet deployment with strict `--memory`/`--cpus` caps and CrowdSec abuse/DDoS protection.

## SEO, Web Manifest & Responsive Image Preloading

- **Per-Page SEO Component (`schemas/components/seo.yaml`):** Every content type schema includes an **SEO** block (`meta_title`, `meta_description`, `keywords`, `noindex`, `nofollow`, `canonical_url`, `short_urls`, `og_image`) with a highlighted SEO importance guide, character counters, and live Google snippet preview in CMS Studio. Site-wide fallback defaults live in [`content/settings.yaml`](content/settings.yaml).
- **Complete `<head>` Metadata & `/manifest.webmanifest`:** Every HTML page renders `canonical`, `hreflang` alternates, `description`, `keywords`, Open Graph (`og:*`), Twitter Card (`twitter:*`), `robots` (`index, follow` / `noindex, nofollow`), `theme-color`, and `/manifest.webmanifest`. Pages marked `noindex: true` are automatically excluded from `sitemap.xml`. On Draft, `robots.txt` intentionally disallows crawlers (`Disallow: /`); in Live (`cmd/prerender`), `robots.txt` emits `Allow: /` and `dist/manifest.webmanifest` is generated automatically.
- **5 Responsive WebP Widths & LCP Preloads:** Uploaded images are converted to `64w`, `768w`, `1000w`, `1920w`, and `2560w` (never upscaling). Schema-defined `image` fields populated on a page automatically emit responsive `<link rel="preload" as="image" imagesrcset="..." media="..." fetchpriority="high">` tags in `<head>`.
- **Interactive & Embed Components (`map`, `video`, `podcast`, `doctor_schedule`, `accordion`, `quick_actions`, `cost_simulator`, `feedback_form`, plus global `<cms-font-size-toggle>`, `<cms-share-bar>`, `<cms-lightbox>`, `<cms-content-list>`):** Light DOM Lit islands can be inserted in any Markdown block (`:::component:... :::`) or Go template and are code-split so pure static pages keep 0 KB external JS on initial load.

## Performance, Core Web Vitals & Per-Component CSS

- **Automatic Per-Component CSS Splitting (`styles/components/<tag>.css`):** Global chrome lives in `styles/themes/<theme>.css` + `styles/custom.css`, while optional Lit component styles live in `styles/components/<element-tag>.css` (e.g. `doctor-schedule.css`, `cms-accordion.css`, `cms-video.css`, `cost-simulator.css`, `site-chatbot.css`). The Go renderer dynamically discovers `styles/components/*.css` and includes each stylesheet **only on pages that actually render that component** (content-hashed + `.gz`/`.br` precompressed at `/static/assets/comp-<name>-<hash8>.css` in Live). Global click-triggered widgets like `<site-chatbot>` lazy-load their drawer stylesheet only on first click.
- **Zero-CLS & 0 KB Static JS:** Presentational components (such as `quick_actions`) render directly in Go templates with zero client JS and `CLS = 0`. Images emit explicit `width`/`height` attributes matching their intrinsic aspect ratios, and pure static pages ship zero external JS bundles until a user interacts with search, font-size toggle, lightbox, or chatbot.
- **Precompressed Immutable Assets & WCAG 2.1 AA:** `cmd/prerender` minifies HTML and precompresses HTML, CSS, and JS to `.br` and `.gz`; accent colors and button `aria-label`s follow WCAG 2.1 AA contrast (`>= 4.5:1`) and accessible-name parity (WCAG 2.5.3).
- **Build-Time Static Asset Delta Updates (Import Maps & RFC 9842 `dcz`):**
  - **File-Level Deltas (Import Maps):** `frontend/vite.config.ts` rewrites intra-chunk JS imports to `@app/<name>` specifiers and emits `.vite/importmap.json`, while `internal/renderer` injects a route-scoped `<script type="importmap">` before `<link rel="modulepreload">` / `<script type="module">` so updating one chunk (e.g. `main`) never invalidates unchanged shared chunks (e.g. `lit-runtime`).
  - **Byte-Level Deltas (RFC 9842 `dcz`):** `cmd/prerender` uses pure-Go `klauspost/compress/zstd` to prebuild `.dcz.<dictHash8>` sidecars (and `dist/static/assets/deltas.json`) for active hashed `.js`/`.css` assets against up to 5 retained prior versions (skipped whenever not smaller than `.br`). [`deploy/nginx.live.conf`](deploy/nginx.live.conf) and [`deploy/Caddyfile.live`](deploy/Caddyfile.live) negotiate `Use-As-Dictionary` / `Available-Dictionary` / `Dictionary-ID` with `Vary: Accept-Encoding, Available-Dictionary` and fall back seamlessly to `.br`/`.gz` for unsupported browsers (e.g. Safari) or after `cleanup_old_assets` prunes >14-day dictionaries.
- **Site-Wide Lighthouse Sitemap Auditor (`cmd/lighthouse`):** Configure `LIGHTHOUSE_URL` and `LIGHTHOUSE_CONCURRENCY` in `.env` and run `go run ./cmd/lighthouse` to audit every URL in `sitemap.xml` in parallel with live progress and generate a sortable interactive summary dashboard (`lighthouse-report/index.html`) linking to each page's full Lighthouse HTML report (see [DEVELOPMENT.md](DEVELOPMENT.md#8-site-wide-lighthouse-audits-cmdlighthouse)).

## Media Library Hosting (`local`, `git`, `s3`, `sftp`)

Uploaded WebP images and documents are stored under `media_lib/<slug>-<sha256_8>/` and served at `/static/media_lib/...`:

- **Local (`MEDIA_STORAGE=local`, default):** Files are written to `MEDIA_LOCAL_DIR=./media_lib`, served at `/static/media_lib/` on `Draft`, and synced incrementally into `dist/static/media_lib/` during `cmd/prerender`.
- **Git (`MEDIA_STORAGE=git`):** Media binaries and `content/media.yaml` are committed atomically to `media_lib/<slug>-<sha256_8>/` on the `draft` Git branch via `gitstore.Provider` (zero local disk writes on `cmd/cms`, served directly from Git on `Draft`). During `cmd/prerender`, **only changed/deleted** `media_lib/` files are synced into `dist/static/media_lib/` and — when `-media-upload=s3` or `-media-upload=sftp` (`MEDIA_UPLOAD_TARGET`) is configured — uploaded/deleted incrementally directly in your S3 bucket (`static/media_lib/`) or SFTP server (`$SFTP_REMOTE_DIR/static/media_lib/`) right next to the prerendered files.
- **S3 / R2 / MinIO (`MEDIA_STORAGE=s3`, `MEDIA_S3_PREFIX=media_lib`):**
  - *Direct CDN/Bucket URL (recommended):* Set `MEDIA_PUBLIC_BASE_URL=https://cdn.example.com` (or leave empty to use the bucket/endpoint URL directly). Browsers fetch immutable WebP assets directly from S3/CDN.
  - *Same-origin reverse proxy:* Set `MEDIA_PUBLIC_BASE_URL=/static` and proxy `/static/media_lib/` in Nginx, Caddy, or HAProxy over HTTP directly to your bucket's `/media_lib/` prefix (no FUSE/s3fs mount needed).
- **SFTP (`MEDIA_STORAGE=sftp`, `MEDIA_SFTP_REMOTE_DIR=/media_lib`):**
  - Point `MEDIA_SFTP_REMOTE_DIR` at the web server's static subfolder (e.g. `/var/www/site/static/media_lib`) so Nginx/Caddy serves `/static/media_lib/` natively from disk, and exclude `static/media_lib/` from CI `sync --delete` so prerender deploys never delete SFTP-uploaded media. Alternatively, set `MEDIA_PUBLIC_BASE_URL=https://media.example.com` if served from a separate media vhost.

## Git Provider & OIDC Setup

`cmd/cms` connects to your repository using a service token (`GIT_TOKEN`) and authenticates human editors via **OIDC** (`OIDC_ISSUER`, `OIDC_CLIENT_ID`). When an editor saves content or uploads media, `cmd/cms` sets the Git commit author to the signed-in OIDC user's `name` and `email`—so if their OIDC email matches their GitLab/Forgejo/GitHub account email, Git history attributes every change to that user automatically.

Read and write access per content type is configured via `permissions.read`, `permissions.write`, and `permissions.deny` claims in `schemas/*.yaml`, and admin section access (**Media Library**, **Templates**, **Widgets**, **Schemas**, **Site CSS**, **Publish**, and per-content-type allow/deny overrides) is configured in [`content/permissions.yaml`](content/permissions.yaml).

### OIDC Feature Flag & Claim-Based Permissions (`content/permissions.yaml`)

OIDC authentication is gated behind `-oidc` (or `OIDC_ENABLED=true`). When enabled:
- Every `/admin/*` page, `/api/cms/*`, `/api/media*`, `/api/admin/*`, `/api/review/*`, `/api/mcp` endpoint, and (by default when `DRAFT_PREVIEW_PUBLIC=false`) Draft preview pages and assets (`/`, `/pagefind/`, `/static/`, `/styles/`, `/sitemap.xml`, `/manifest.webmanifest`, served with `Cache-Control: private, no-store`) require a verified OIDC session cookie (`Authorization: Bearer <jwt>` is accepted **strictly on `POST /api/mcp`** and rejected on all other routes). Health checks (`/api/cms/health`), `/robots.txt`, `/favicon.ico`, `/.well-known/oauth-protected-resource`, `/auth/*`, and `/api/auth/me` remain reachable without a session. Note: Draft preview requires a valid login but no specific role — set **"Assignment required = Yes"** on the Entra ID app if not every tenant user should see drafts.
- **Fail-closed RBAC, canonical names & cookie domain separation:** Browser sessions use a compact HMAC-signed opaque `sid` cookie (`cms_session`) backed by a bounded, revocable in-memory server-side session store (single-instance; restarts require re-login; prevents >4 KB Entra ID group-claim cookie drops and revokes immediately on `POST /auth/logout`), retaining only allowlisted claims (`OIDC_ALLOWED_CLAIMS`). Session (`cms_session`) and OIDC transaction (`cms_oidc_tx`) cookies use separate HKDF-SHA256-derived keys, verify `typ`, reject empty `sub`, use `subtle.ConstantTimeCompare` for `state`/`nonce`, and emit `Cache-Control: no-store`. MCP Bearer authentication is scoped strictly to `POST /api/mcp`, rejects browser ID tokens (`nonce` or `ClientID`-only audience), and validates access-token `aud`/`scp` against `OIDC_MCP_AUDIENCE` and `OIDC_MCP_REQUIRED_SCOPE`. Content-type RBAC always checks canonical `sc.Name` (preventing folder-base alias bypasses), and `ValidateSchema` / `handleAdminSaveSchema` block duplicate singleton/folder targets including second singletons pointing to `settings.yaml`. If `content/permissions.yaml` is missing or omits an `allow:` map for a section, `AdminPermissions.AllowSection` and `ClaimRule.Allowed` **fail closed** (access is denied unless an explicit matching `allow` rule exists; `deny` always takes precedence over `allow`), and `Schema.CanWrite` denies writes by default when `permissions.write` is omitted or empty. Signed-in users without roles only see sections/schemas that explicitly allow access (with a **"No roles assigned — Read-only mode"** banner on `/admin/` when lacking write roles).
- **Role-gated writes, Widgets isolation & history restore:** `content/permissions.yaml` and `schemas/*.yaml` (`permissions.write` / `permissions.deny`) enforce `allow` and `deny` claim rules on writes, deletes, and restores. Editing custom `.ts` widgets under `site/widgets/*/*.ts` requires the dedicated **`widgets`** permission (separate from `templates`) because saving triggers a Vite build (confined via Rolldown import restrictions, pre-save TypeScript validation, and sanitized environment variables, and best isolated into the secret-less `cmd/widget-builder` sidecar via `WIDGET_BUILDER_URL`). `POST /api/admin/sync` and `POST /api/admin/search/rebuild` require at least one administrative/editorial section role (`templates`, `widgets`, `schemas`, `media`, or `publish`). `POST /api/admin/history/restore` blocks protected files (`permissions.yaml`, `media.yaml`, `publish-schedule.yaml`), enforces content-type write claims, and runs `ValidateTemplate` (and widget TypeScript validation on `.ts` restores) before committing.
- **POST-only logout & canonical origins:** `POST /auth/logout` is required (`GET /auth/logout` returns `405 Method Not Allowed`; both UI logout controls submit a `POST` form, and `/auth` is excluded from SPA prefetching/`speculationrules`). Session, OIDC transaction, and admin language cookies automatically set `Secure` behind HTTPS reverse proxies (`X-Forwarded-Proto: https` or `https://` `RedirectURL`/`SITE_URL`), and OIDC metadata uses `SITE_URL` / `RedirectURL` / validated `Host` instead of `X-Forwarded-Host`.

### Built-In Security Hardening

- **HTML & SVG XSS Defenses:** Hoisted scoped `<style>` blocks are returned out-of-band after `bluemonday` (with `</style` escaping), `data-cms-*` visual-edit attributes are stripped from Markdown and restricted to verified `/admin/` URLs, SVG uploads pass strict `encoding/xml` allowlist validation (`ValidateSVG`), `/static/media_lib/` is served with `X-Content-Type-Options: nosniff` and `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; sandbox` on **both Draft and Live** static reverse proxies, and uploads use server-derived MIME types plus WebP magic-byte/width checks.
- **Widget Build Isolation:** When `OIDC_ENABLED=true`, `cmd/cms` **refuses in-process Vite builds** and requires the isolated, secret-less `cmd/widget-builder` sidecar (`WIDGET_BUILDER_URL`, `network_mode: "none"` / `Network=none`, Unix socket IPC) — or `WIDGET_BUILD_ENABLED=false` to disable builds. Pre-save TypeScript validation and Vite/Rolldown confinement (`import.meta`, CSS `url()`/`@import`/`image-set()`, cross-root imports) are defense-in-depth only, not the security boundary.
- **Path & Extraction Bounds:** `ParseSchema` validates schema/field identifiers and `content/` containment, `settings.Languages` is regex-validated, Pagefind output deletion checks path containment, CSS save canonicalizes paths (rejecting `\`), GitHub/Forgejo paths are per-segment escaped, and image (`<= 20000` px / `<= 100 MP`), ZIP (`<= 16 MiB` uncompressed, `<= 200` entries), and PDF text extractors enforce memory caps.
- **HTTP Headers, CSRF, Timeouts & Rate Limiting:** All Go HTTP services emit `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`, and `Content-Security-Policy` headers (plus `HSTS` over HTTPS in `cmd/cms`), enforce `Content-Type: application/json` (`415`) on JSON APIs, check `Sec-Fetch-Site` and `Origin` (including HTTPS scheme downgrade) on mutating `cmd/cms` routes, configure explicit `http.Server` timeouts, and enforce trusted-proxy (`TRUSTED_PROXIES`) right-to-left `X-Forwarded-For` parsing with bounded-memory rate limiters and ALTCHA replay store. Bundled Draft reverse-proxy configs restrict access to private networks by default, and all bundled proxies strip `CF-Connecting-IP` (with Caddy overwriting `X-Real-IP`); `CF-Connecting-IP` is ignored by default unless `TRUST_CF_CONNECTING_IP=true`.

### Configured Roles & Permission Matrix

The default roles configured in [`content/permissions.yaml`](content/permissions.yaml) and [`schemas/*.yaml`](schemas/) (matched against the OIDC `roles` claim, e.g. Microsoft Entra ID App Roles) are:

| Role | Description |
|---|---|
| *(No role assigned)* | Any authenticated OIDC user without a `roles` claim. Full **read-only** access across the Admin Portal, with a **"No roles assigned — Read-only mode"** banner on `/admin/`. |
| `cms.reader` | Explicit read-only user. Can browse all Admin sections, content, media, templates, schemas, CSS, history, and Draft→Live diffs without triggering the no-roles warning banner. |
| `cms.editor` | Content & media author on `draft`. Can create, edit, and delete content items (`page`, `doctor`, `specialism`, `news`) and upload/delete Media Library assets. |
| `cms.developer` | Technical studio developer on `draft`. Can edit and restore Schemas (`schemas/*.yaml`), HTML Templates (`templates/*.html`), Lit Widgets (`site/widgets/*/*.ts`, triggers Vite build), and Site CSS (`styles/custom.css`). |
| `cms.reviewer` | Release approver. Can review `draft -> live` diffs, revert pending draft changes, and trigger immediate or scheduled `draft -> live` publishing. |
| `cms.admin` | Full CMS administrator. Write access to all content types (including `settings`), Media Library, Schemas, Templates, Widgets, Site CSS, version restore, and `draft -> live` publishing. |
| `cms.mcp` | AI agent / MCP client gate for `POST /api/mcp`. Individual MCP tools still enforce the underlying content/template/CSS/media write roles; publishing to `live` is never exposed over MCP. |

#### Capability Matrix (`R` = Read-only, `RW` = Read & Write, `—` = Denied)

| Capability / Section | No Role | `cms.reader` | `cms.editor` | `cms.developer` | `cms.reviewer` | `cms.admin` | `cms.mcp` |
|---|:---:|:---:|:---:|:---:|:---:|:---:|:---:|
| Admin Portal & Dashboard | R *(banner)* | R | R | R | R | R | — |
| Content (`page`, `doctor`, `specialism`, `news`) | R | R | **RW** | R | R | **RW** | *(via paired role)* |
| Site Settings (`content/settings.yaml`) | R | R | R | R | R | **RW** | *(via paired role)* |
| Media Library (`/admin/media/`, upload/delete) | R | R | **RW** | R | R | **RW** | *(via paired role)* |
| Templates (`/admin/templates/`, save/restore) | R | R | R | **RW** | R | **RW** | *(via paired role)* |
| Widgets (`site/widgets/*/*.ts`, triggers Vite build) | R | R | R | **RW** | R | **RW** | *(via paired role)* |
| Schemas (`/admin/schemas/`, save/restore) | R | R | R | **RW** | R | **RW** | *(via paired role)* |
| Site CSS (`/admin/css/`, save/restore) | R | R | R | **RW** | R | **RW** | *(via paired role)* |
| Draft → Live Diff (`GET /api/review/diff`) | R | R | R | R | R | R | R *(with `cms.mcp`)* |
| Undo Draft Changes (`POST /api/review/revert`) | — | — | — | — | **Yes** | **Yes** | **Never** |
| Publish `Draft -> Live` (`POST /api/review/publish`) | — | — | — | — | **Yes** | **Yes** | **Never** |
| Scheduled Publishing (`GET`/`POST`/`DELETE /api/review/schedule`) | R | R | R | R | **RW** | **RW** | **Never** |
| MCP Server (`POST /api/mcp`) | — | — | — | — | — | — | **Yes** |

> **Tip:** Users can hold multiple roles at once (for example, `cms.editor` + `cms.reviewer`, or `cms.mcp` + `cms.editor` for an AI authoring account). To inspect the exact claims and roles in your current OIDC session, visit `/api/auth/me` while signed in.

### Real-Time Presence & Conflict Prevention (No CRDTs)

`cmd/cms` coordinates concurrent editors across **Content Entities**, **Entity Lists**, **Studio** (templates, schemas, components, CSS), and **Form Builder** using an in-memory collaboration hub over Server-Sent Events (`GET /api/admin/events`, `POST /api/admin/presence`, `POST /api/admin/presence/takeover`):

- **Live Presence & Advisory Soft Locks:** Shows who else is viewing/editing each resource (including row pills on entity lists and sidebar counts in Studio/Forms), warns when another editor holds the advisory 45s lease, and offers **Take over** (RBAC-checked, notifies the previous holder immediately) or **Edit anyway**.
- **Extended `expected_sha` CAS & 3-Way Smart Merge:** Atomic optimistic concurrency (`expected_sha` / `If-Match`, returning `409 Conflict` on stale writes) applies to **Entities**, **Studio** files, **Forms**, and **MCP**. Clean editors auto-reload silently on remote saves; dirty editors see the conflict banner immediately, with **Smart merge** in `<cms-form>` to auto-merge non-overlapping frontmatter/body changes.

### Scheduled Publishing (`Draft -> Live`)

Reviewers with the `publish` permission can schedule, reschedule, or cancel a future `draft -> live` PR merge directly from the `<cms-review>` panel on `/admin/`:

- **API Endpoints:** `GET /api/review/schedule` (read-only for signed-in users), `POST /api/review/schedule` (schedule/reschedule with a future RFC3339 `publish_at` timestamp, optional `title`, and optional `body`; requires pending changes and `publish` permission), and `DELETE /api/review/schedule` (cancel or dismiss a failed schedule; requires `publish` permission).
- **Stateless Git Storage (`site/content/publish-schedule.yaml`):** Schedules are persisted on `draft` (legacy fallback: `content/publish-schedule.yaml`), hidden from `/api/review/diff`, and protected from singleton schemas, review reverts, and file history/restore.
- **Automatic Execution & Safety:** `cmd/cms` runs a background scheduler loop (15s poll interval with immediate wake on save; 60s remote cache refresh) that deletes `publish-schedule.yaml` before calling `CreateAndMergePR` so `live` never receives it, preserves the scheduling OIDC user's commit attribution, auto-clears the schedule if no pending changes remain, and records `status: failed` with `last_error` (surfaced as a banner with **Reschedule** and **Dismiss**) without retrying infinitely. Triggering a manual `POST /api/review/publish` clears any active schedule first (and restores it if the merge fails).

### Draft-Only MCP Server for AI Agents (`POST /api/mcp`)

`cmd/cms` exposes a Streamable HTTP **Model Context Protocol (MCP)** server at `POST /api/mcp` (and RFC 9728 OAuth Protected Resource Metadata at `GET /.well-known/oauth-protected-resource`) so AI coding/content agents can author content, templates, and `styles/custom.css` on `draft`:
- **Automatic OIDC Discovery:** Unauthenticated calls to `/api/mcp` return `401 Unauthorized` with `WWW-Authenticate: Bearer realm="cms-mcp", resource_metadata="https://<host>/.well-known/oauth-protected-resource"`, prompting MCP clients to sign in via your OIDC provider.
- **Role-Gated (`cms.mcp`):** Access requires the `mcp` permission in [`content/permissions.yaml`](content/permissions.yaml) (`roles: [cms.mcp]`), and each tool call enforces the section/content-type RBAC rules and attributes Git commits on `draft` to the signed-in user.
- **Optimistic Concurrency (`expected_sha`):** `get_content` returns the file's current `sha`, and `save_content` accepts an optional `expected_sha` argument to enforce atomic compare-and-swap (returning `ErrConflict` on concurrent edits instead of silently overwriting).
- **Human-Only Merge to Live:** By design, MCP **never** exposes any immediate or scheduled `publish` / `draft -> live` merge tool. All agent edits land on `draft` and must be reviewed and merged by a human reviewer at `/admin/review/`.

### 0. Microsoft Entra ID (Azure AD) OIDC Setup

1. In the **Microsoft Entra admin center**, go to **App registrations -> New registration**:
   - **Redirect URI (Web):** `http://localhost:8080/auth/callback` (use your `https://` URL in staging/production).
2. Under **App roles**, create roles matching your `content/permissions.yaml` and `schemas/*.yaml` rules (e.g. `cms.admin`, `cms.editor`, `cms.reader`, `cms.developer`, `cms.reviewer`) and assign users/groups under **Enterprise applications -> Users and groups**.
3. Under **Certificates & secrets**, create a client secret (optional if configured as a public PKCE client).
4. Enable OIDC with `-oidc` or `OIDC_ENABLED=true`:
   ```env
   OIDC_ENABLED=true
   OIDC_ISSUER=https://login.microsoftonline.com/<your-tenant-id>/v2.0
   OIDC_CLIENT_ID=<application-client-id>
   OIDC_CLIENT_SECRET=<client-secret>
   OIDC_REDIRECT_URL=http://localhost:8080/auth/callback
   OIDC_SCOPES=openid profile email
   OIDC_SESSION_SECRET=change-me-to-a-long-random-string
   ```

### 1. GitLab (API Token + Optional GitLab OIDC)

1. **Repository Access Token (`GIT_TOKEN`):**
   - In your GitLab project, go to **Settings -> Access Tokens** and create a **Project Access Token** (or Group Access Token) with the `api` and `write_repository` scopes and `Maintainer` role (required to merge `draft -> live`).
2. **OIDC Login (Optional — using GitLab as the IdP):**
   - In GitLab **Admin Area -> Applications** (or User/Group Applications), create an **Instance OAuth Application** with:
     - **Redirect URI:** `http://localhost:8080/auth/callback` (use your `https://` URL in production)
     - **Confidential:** Checked
     - **Scopes:** `openid`, `profile`, `email`
3. **Environment Variables:**
   ```env
   GIT_PROVIDER=gitlab
   GIT_BASE_URL=https://gitlab.example.com   # omit for gitlab.com
   GIT_OWNER=your-group
   GIT_REPO=your-site-repo                 # site content repository (holds draft & live branches)
   GIT_TOKEN=glpat-xxxxxxxxxxxxxxxxxxxx
   GIT_DRAFT_BRANCH=draft
   GIT_LIVE_BRANCH=live

   OIDC_ISSUER=https://gitlab.example.com
   OIDC_CLIENT_ID=your-application-id
   OIDC_CLIENT_SECRET=your-application-secret
   OIDC_REDIRECT_URL=http://localhost:8080/auth/callback
   OIDC_SESSION_SECRET=change-me-to-a-long-random-string
   ```

### 2. Forgejo / Gitea (API Token + Optional Forgejo OIDC)

1. **Repository Access Token (`GIT_TOKEN`):**
   - Create a dedicated bot user (or use a service account) with write/merge access to the repository, then under **Settings -> Applications -> Generate New Token**, create a token with `write:repository` scope.
2. **OIDC Login (Optional — using Forgejo as the IdP):**
   - Under **Settings -> Applications -> OAuth2 Applications**, create an application with:
     - **Redirect URI:** `http://localhost:8080/auth/callback`
     - **Confidential Client:** Checked
3. **Environment Variables:**
   ```env
   GIT_PROVIDER=forgejo
   GIT_BASE_URL=https://git.example.com
   GIT_OWNER=your-org
   GIT_REPO=your-site-repo                 # site content repository (holds draft & live branches)
   GIT_TOKEN=your-forgejo-token
   GIT_DRAFT_BRANCH=draft
   GIT_LIVE_BRANCH=live

   OIDC_ISSUER=https://git.example.com
   OIDC_CLIENT_ID=your-client-id
   OIDC_CLIENT_SECRET=your-client-secret
   OIDC_REDIRECT_URL=http://localhost:8080/auth/callback
   OIDC_SESSION_SECRET=change-me-to-a-long-random-string
   ```

### 3. GitHub (API Token + External OIDC Provider)

1. **Repository Access Token (`GIT_TOKEN`):**
   - Create a **Fine-grained Personal Access Token** (or GitHub App installation token) scoped to your repository with **Contents: Read & Write** and **Pull requests: Read & Write** permissions.
2. **OIDC Login:**
   - GitHub does **not** expose an OIDC discovery endpoint for user login (only OAuth2). Pair GitHub with an OIDC provider such as **Entra ID**, **authentik**, or **Keycloak** (you can configure GitHub as an upstream social login source inside authentik/Keycloak so users still sign in with GitHub).
   - Ensure the OIDC user's `email` claim matches their GitHub account email so commits are attributed to their GitHub profile.
3. **Environment Variables:**
   ```env
   GIT_PROVIDER=github
   GIT_OWNER=your-org
   GIT_REPO=your-site-repo                 # site content repository (holds draft & live branches)
   GIT_TOKEN=github_pat_xxxxxxxxxxxxxxxxxxxx
   GIT_DRAFT_BRANCH=draft
   GIT_LIVE_BRANCH=live

   OIDC_ISSUER=https://auth.example.com/application/o/cms/
   OIDC_CLIENT_ID=your-oidc-client-id
   OIDC_CLIENT_SECRET=your-oidc-client-secret
   OIDC_REDIRECT_URL=http://localhost:8080/auth/callback
   OIDC_SESSION_SECRET=change-me-to-a-long-random-string
   ```

## Debugging in VS Code

Debug configurations and build tasks are preconfigured in [`.vscode/launch.json`](.vscode/launch.json) and [`.vscode/tasks.json`](.vscode/tasks.json).

1. **Debug CMS & Draft Preview (`cmd/cms`)**
   - Select **Debug CMS + Draft Preview (cmd/cms)** in the Run & Debug panel (`F5`).
   - Runs the `Build Frontend (Vite)` pre-launch task, then starts the Go server on `http://localhost:8080`:
     - Draft preview: `http://localhost:8080/`
     - CMS Studio: `http://localhost:8080/admin/`
   - Without `GIT_PROVIDER` / `GIT_TOKEN` set, `cmd/cms` runs in **in-memory `draft`/`live` mode** seeded from `content/` and `schemas/`.
   - Without `OIDC_ISSUER` / `OIDC_CLIENT_ID` set, `cmd/cms` runs in local dev mode without requiring login.

2. **Debug Full Stack (Go + Lit TypeScript)**
   - Select **Debug Full Stack (CMS + Chrome)** to launch both `cmd/cms` and Chrome attached to `http://localhost:8080`.
   - For rapid frontend iteration while debugging `cmd/cms`, run the **Watch Frontend (Vite)** task (`Terminal -> Run Task... -> Watch Frontend (Vite)`), which rebuilds `frontend/dist/` on file changes.

3. **Debug Incremental Static Prerenderer (`cmd/prerender`)**
   - Select **Debug Prerender CLI (cmd/prerender)** to step through `LoadAll`, `LinkEntities`, `computeDirtySet`, and HTML generation into `./dist`.
   - To debug incremental builds, add `"-changed", "content/doctors/dr-jan-peeters.md"` to `args` in `.vscode/launch.json`.

4. **Debug Stateless Production API (`cmd/api`)**
   - Select **Debug Production API (cmd/api)** to run the standalone `/api/*` service on `http://localhost:8081` (`GET /api/health`, `GET /api/challenge`, `POST /api/forms/{id}`).

## Debugging in Zed

Debug scenarios and tasks are preconfigured in [`.zed/debug.json`](.zed/debug.json) and [`.zed/tasks.json`](.zed/tasks.json).

1. Run **Build Frontend (Vite)** (or **Watch Frontend (Vite)** for live `.ts`/`.css` rebuilds) via Command Palette -> `task: spawn`.
2. Press **`F4`** (or Command Palette -> `debugger: start`) and choose:
   - **Debug CMS + Draft Preview (cmd/cms)** (`http://localhost:8080`, `/admin/`)
   - **Debug Prerender CLI (cmd/prerender)**
   - **Debug Production API (cmd/api)** (`http://localhost:8081`)
   - **Debug Go Tests (All Packages)**

## CLI Verification Commands

```sh
# Format, vet, and test Go packages
gofmt -w .
go vet ./...
go test ./...

# Build frontend bundle
cd frontend && npm run build

# Split prerender tasks (fast HTML first, then Pagefind and RAG independently)
go run ./cmd/prerender -task=html -site ./site -frontend ./frontend/dist -out ./dist
go run ./cmd/prerender -task=pagefind -site ./site -frontend ./frontend/dist -out ./dist
go run ./cmd/prerender -task=rag -site ./site -frontend ./frontend/dist -out ./dist

# Audit all sitemap.xml URLs with Lighthouse (reads LIGHTHOUSE_URL & LIGHTHOUSE_CONCURRENCY from .env)
go run ./cmd/lighthouse -limit 5

# Compile all 5 Go binaries
go build ./cmd/cms ./cmd/prerender ./cmd/api ./cmd/bot ./cmd/lighthouse
```
