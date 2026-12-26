# Deployment Guide (Draft, Live Production & CI/CD)

This guide explains how to deploy **Buddha-CMS** across **Draft** (authoring/preview) and **Live** (public production) using either **Docker Compose** or **Rootless Podman**, plus automated container-based CI/CD pipelines.

---

## Start Small: 3-Tier Deployment Progression

You do **not** need all containers, CrowdSec, or an LLM on day one. Start at Level 1 and add layers only when your site needs them:

| Tier | Config | What You Deploy |
| :--- | :--- | :--- |
| **Level 1 — Minimal** | [`deploy/docker-compose.minimal.yml`](deploy/docker-compose.minimal.yml) or `ghcr.io/pjlammertyn/buddha-cms/demo:latest` | Single `cmd/cms` container in local mode (zero Git tokens, zero OIDC, zero Forms API, zero AI bot, zero `.dcz`). |
| **Level 2 — Standard** | [`deploy/docker-compose.draft.yml`](deploy/docker-compose.draft.yml) + [`deploy/docker-compose.live.yml`](deploy/docker-compose.live.yml) | Separate `Draft` (`cmd/cms` + `cmd/api`) and `Live` (static `dist/` + `cmd/api` + Pagefind search) with Git `draft -> live` CI/CD. Pin all container images (`cms`, `api`, `prerender`, reverse proxy) to immutable `@sha256:<digest>` hashes (never `:latest`). |
| **Level 3 — Hardened Enterprise** | [`deploy/PODMAN.md`](deploy/PODMAN.md) + [`deploy/PODMAN-DRAFT.md`](deploy/PODMAN-DRAFT.md) / [`deploy/PODMAN-LIVE.md`](deploy/PODMAN-LIVE.md) | **Rootless Podman only (no Docker Compose).** Separate **on-premise Draft server** (`wwwdraft`, Nginx or HAProxy TLS/routing) + **public Live VPS** (`wwwlive`, Nginx static + TLS + routing), cgroup v2 caps, firewalld `443 -> 8443`, systemd Quadlets, digest-pinned container images (`@sha256:<digest>`, never `:latest`), OIDC PKCE/RBAC, dual-origin isolation, air-gapped RAG bot (`cmd/bot`), CrowdSec IPS & RFC 9842 `.dcz`. |

---

## 1. Security Topology: Strict Draft / Live Separation

Buddha-CMS separates authoring/admin infrastructure from the public runtime so production servers never hold CMS code, Git API tokens, or OIDC admin credentials:

| Service | Container Image | Draft | Live | Responsibility |
| :--- | :--- | :---: | :---: | :--- |
| **Static Site** | Reverse proxy (`dist/`) | Served live by `cmd/cms` | **Yes** | Pre-rendered HTML (`.br`/`.gz`), WebP media, Pagefind search, RFC 9842 `.dcz` deltas |
| **CMS Studio & Preview** | `ghcr.io/pjlammertyn/buddha-cms/cms:latest` | **Yes** | **Never** | Admin UI (`/admin/`), live Draft preview, Git `draft -> live` diff/merge, Draft form results |
| **Public Forms API** | `ghcr.io/pjlammertyn/buddha-cms/api:latest` | **Yes** | **Yes** | Distroless SQLite API: `/api/health`, `/api/challenge`, `/api/forms/{id}`, fail-closed `/api/form-results*` |
| **AI RAG Chat Bot** | `ghcr.io/pjlammertyn/buddha-cms/bot:latest` | Optional | Optional | Distroless RAG backend (`POST /api/chat`, BM25 + quantized `int8` RRF + phone/URL verifier) |
| **Prerender CLI** | `ghcr.io/pjlammertyn/buddha-cms/prerender:latest` | CI Dry-Run | **CI/CD Only** | Compiles custom `/site` widgets + renders HTML, media manifest, Pagefind, and RAG index |
| **Domain Site API** | Standalone repo (e.g. `buddha-cms-example-api`) | Optional | Optional | Custom dynamic endpoints (e.g. `/api/cost-estimates*`) routed cleanly at the proxy |

---

## 2. Published Container Images (`ghcr.io`)

Engine releases from [`.github/workflows/ci-release.yml`](.github/workflows/ci-release.yml) run on `main` and `v*` tags (the `buddha-cms` engine repository does **not** use `draft`/`live` branches) and publish five images:

```text
ghcr.io/pjlammertyn/buddha-cms/cms:latest
ghcr.io/pjlammertyn/buddha-cms/api:latest
ghcr.io/pjlammertyn/buddha-cms/bot:latest
ghcr.io/pjlammertyn/buddha-cms/prerender:latest
ghcr.io/pjlammertyn/buddha-cms/demo:latest
```

> **Security Requirement (Levels 2 & 3 — Pin to Container Digest, Never `:latest`):** `:latest` is **only** for Level 1 evaluation and local demos. For **Level 2 (Standard)** and **Level 3 (Hardened Enterprise)**, always pin every engine (`ghcr.io/pjlammertyn/buddha-cms/*`) and third-party (`nginx`, `haproxy`, `ollama`, `crowdsec`) container image to an immutable SHA-256 digest (`<image>@sha256:<digest>`), never `:latest` or floating tags. Resolve the current digest before deploying:
> ```sh
> docker buildx imagetools inspect ghcr.io/pjlammertyn/buddha-cms/cms:latest
> # or with Podman:
> podman inspect --format '{{.RepoDigests}}' ghcr.io/pjlammertyn/buddha-cms/cms:latest
> ```
>
> Verify the keyless Cosign signature on the pinned digest before deploying:
> ```sh
> cosign verify \
>   --certificate-identity-regexp='^https://github\.com/pjlammertyn/buddha-cms/\.github/workflows/ci-release\.yml@.*$' \
>   --certificate-oidc-issuer='https://token.actions.githubusercontent.com' \
>   ghcr.io/pjlammertyn/buddha-cms/cms@sha256:<digest>
> ```

---

## 3. Docker Compose Reference Stacks

Reference Compose and reverse proxy configurations live under [`deploy/`](deploy/):

| Scenario | Compose File | Reverse Proxy Examples |
| :--- | :--- | :--- |
| **Draft** | [`deploy/docker-compose.draft.yml`](deploy/docker-compose.draft.yml) | [`deploy/nginx.draft.compose.conf`](deploy/nginx.draft.compose.conf) *(Compose)*, [`deploy/nginx.draft.conf`](deploy/nginx.draft.conf) *(Podman)*, [`deploy/Caddyfile.draft`](deploy/Caddyfile.draft), [`deploy/haproxy.draft.cfg`](deploy/haproxy.draft.cfg) |
| **Live (Production)** | [`deploy/docker-compose.live.yml`](deploy/docker-compose.live.yml) | [`deploy/nginx.live.compose.conf`](deploy/nginx.live.compose.conf) *(Compose)*, [`deploy/nginx.live.conf`](deploy/nginx.live.conf) *(Podman)*, [`deploy/Caddyfile.live`](deploy/Caddyfile.live), [`deploy/haproxy.live.cfg`](deploy/haproxy.live.cfg) |
| **Live + AI Bot + LLM + CrowdSec** *(Docker Compose option)* | [`deploy/docker-compose.security.yml`](deploy/docker-compose.security.yml) | Security headers include [`deploy/nginx-security-headers.conf`](deploy/nginx-security-headers.conf) *(not used in Level 3 Podman)* |

### Starting Draft with Docker Compose

1. Create `.env.draft.cms`, `.env.draft.api`, `.env.draft.bot` (from `.env.draft.*.example` templates).
2. Ensure `GIT_PROVIDER`, `GIT_OWNER`, `GIT_REPO`, `GIT_TOKEN`, and OIDC settings (`OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET`, `OIDC_REDIRECT_URL`, `OIDC_SESSION_SECRET`) are populated.
   - If your site files sit inside a subdirectory (such as `site/`), set `GIT_SITE_PREFIX=site`. For a dedicated site repository (recommended, like [`buddha-cms-example`](https://github.com/pjlammertyn/buddha-cms-example)), set `GIT_SITE_PREFIX=""`.
3. Launch the stack:
   ```sh
   docker compose -f deploy/docker-compose.draft.yml up -d
   ```
   - **SQLite Draft Index (`DRAFT_INDEX_DB`):** `cmd/cms` maintains a disposable local SQLite WAL + FTS5 metadata/relation/body index at `<tmp>/buddha-cms-draft-index.db` by default (reduces RAM usage via lazy Markdown body loading and enables fast FTS5 admin lists). Mount `DRAFT_INDEX_DB` on a persistent volume for zero-crawl container restarts with diff-based resume via `GIT_SYNC_INTERVAL_SEC`, or set `DRAFT_INDEX_DB=off` to disable it.
   - **Graceful Shutdown:** `cmd/cms` traps `SIGINT`/`SIGTERM` (30s timeout), draining HTTP requests, active Pagefind/Vite/git-sync background tasks, and closing the SQLite Draft index cleanly on restarts.

### Dual-Origin & Single-Origin Draft Isolation

To isolate Draft Admin cookies (`cms_session`) from editable Draft preview HTML/scripts (especially when delegating custom Lit `widgets` to non-publishers), configure distinct hostnames:

```env
CMS_ADMIN_HOST=admin-draft.example.com
CMS_PREVIEW_HOST=preview-draft.example.com
```

- **Dual-origin mode (`CMS_ADMIN_HOST` ≠ `CMS_PREVIEW_HOST`):** `cmd/cms` returns `404` for `/admin*`, `/auth/*` (except `GET /auth/preview-callback`), and CMS API routes on `CMS_PREVIEW_HOST`, and `302`-redirects preview `GET`/`HEAD` requests off `CMS_ADMIN_HOST`. In-app OIDC Draft preview auth works natively with `DRAFT_PREVIEW_PUBLIC=false` via a single-use `/auth/preview-handoff` → `/auth/preview-callback` flow issuing an isolated preview-only cookie (`__Host-cms_preview_session`). Cross-origin Visual Edit links point directly to `https://<CMS_ADMIN_HOST>/admin/...`, and `/admin/` inline/new-tab previews use owner-scoped `/_cms/preview/{token}` snapshots on `CMS_PREVIEW_HOST`.
- **Single-origin mode (both hostnames unset):** Supported out of the box when `widgets` is restricted to publishers (default in `site/` and `starters/`). Draft preview enforces strict per-request nonce CSP (blocking template `<script>` tags from calling `/api/review/publish`). `cmd/cms` refuses single-origin OIDC startup if `permissions.yaml` grants `widgets` to non-publisher roles **and** enforces at permission-check time that `widgets` requires `publish` (preventing post-startup `permissions.yaml` drift) unless `CMS_ALLOW_SINGLE_ORIGIN_AUTH=true` is explicitly set. Half-configured hostnames (only one set or identical) are rejected at startup.

### Level 3 — Hardened Enterprise (Rootless Podman Only)

For hardened production Linux servers, Level 3 uses **Rootless Podman + systemd Quadlets exclusively** (no Docker Compose) across **two separate Linux hosts**:
- Host OS prerequisites (per-server user, linger, cgroup v2, firewalld `443 -> 8443`, auto-updates): [`deploy/PODMAN.md`](deploy/PODMAN.md)
- **On-premise Draft server** (`wwwdraft`, behind corporate firewall, **Nginx or HAProxy** for TLS offloading & routing): [`deploy/PODMAN-DRAFT.md`](deploy/PODMAN-DRAFT.md)
- **Public Live VPS** (`wwwlive`, **Nginx** serves static `dist/` + `.dcz`, handles TLS offloading & API/bot routing directly; includes 3-tier AI model/hardware sizing): [`deploy/PODMAN-LIVE.md`](deploy/PODMAN-LIVE.md)

---

## 4. Two-Repo Container CI/CD for Site Repositories

> **Two-Branch Git Workflow (`draft` -> `live`):** This branching model applies **exclusively to your site content repository** (e.g. `buddha-cms-example`), not to `buddha-cms` itself. `cmd/cms` authors and previews drafts on your site repo's `draft` branch, and human approval merges `draft -> live` to trigger the static prerender pipeline below.

Your site repository only needs the `ghcr.io/pjlammertyn/buddha-cms/prerender` container image (pin to `ghcr.io/pjlammertyn/buddha-cms/prerender@sha256:<digest>` instead of `:latest` in Level 2 and Level 3 CI workflows) to compile custom site Lit widgets (`widgets/`), pre-render HTML, copy static assets, build Pagefind scopes, and index RAG passages. See [`buddha-cms-example/.github/workflows/prerender-deploy.yml`](https://github.com/pjlammertyn/buddha-cms-example/blob/main/.github/workflows/prerender-deploy.yml) for the full GitHub Actions workflow.

### How `/app/build-frontend.sh` + Incremental Prerender Works

```sh
# 1. Compile engine frontend + your custom site/widgets/*/*.ts and site/components/*/*.ts
mkdir -p .out-frontend
docker run --rm \
  -v "$PWD:/app/site:ro" \
  -v "$PWD/.out-frontend:/out" \
  --entrypoint /app/build-frontend.sh \
  ghcr.io/pjlammertyn/buddha-cms/prerender:latest /out

# 2. Incrementally render HTML, Pagefind, and RAG index
mkdir -p dist
docker run --rm \
  -v "$PWD:/app/site:ro" \
  -v "$PWD/.out-frontend:/app/frontend/dist:ro" \
  -v "$PWD/dist:/app/dist" \
  ghcr.io/pjlammertyn/buddha-cms/prerender:latest \
  -task=all -site /app/site -frontend /app/frontend/dist -out /app/dist \
  -base-url "https://www.example.com" \
  -pagefind -rag
```

In CI/CD on merges to `live`, run deploys in 5 ordered stages so live HTML never links to missing assets:
1. **Frontend JS/CSS (`frontend/`)** -> upload immutable `/static/assets/*` (never `--delete` so RFC 9842 `.dcz.*` base dictionaries stay valid).
2. **HTML + Merged Theme CSS (`-task=html -prune-assets-days 14`)** -> pass `-changed` paths from `git diff`; upload changed/deleted HTML immediately (excluding `dist/static/media_lib/`).
3. **Media Library (`media_lib/`)** -> sync when `MEDIA_STORAGE=git` (skip when using S3/SFTP direct upload from Draft).
4. **Pagefind Search (`-task=pagefind`)** -> upload updated `dist/pagefind/` scopes.
5. **RAG Bot Index (`-task=rag`)** -> upload `dist/rag/index.json` (and optionally reload/restart `cmd/bot`).

---

## 5. Forms, Storage Backends & Live -> Draft Form Results Bridge

`cmd/api` is a stateless-API, single-instance SQLite-backed Forms service (`FORM_DB_PATH`). Claimed ALTCHA signature hashes are persisted in SQLite (`altcha_replays`) so replay protection survives restarts; do not run multiple `cmd/api` replicas against separate local SQLite files.

- **Storage (`FORMS_STORAGE`):**
  - **Live:** set `FORMS_STORAGE=local` and mount your deployed `forms/*.yaml` folder read-only (e.g. `FORMS_DIR=/site/forms`).
  - **Draft:** set `FORMS_STORAGE=git` (auto-enabled when `GIT_PROVIDER` + `GIT_TOKEN` are set with a read-only token) or share S3/SFTP (`FORMS_STORAGE=s3|sftp`).
- **Reading Live Submissions from Draft Admin (`/admin/forms/`):**
  - On **Live `cmd/api`**, configure **both** `FORM_RESULTS_ALLOWED_IPS` (the Draft `cmd/cms` egress IP/CIDR) and `FORM_RESULTS_SECRET`. When either is empty, `/api/form-results*` **fails closed (`403`/`503`)**.
  - On **Draft `cmd/cms`**, set `LIVE_API_URL` (e.g. `https://www.example.com`) and `LIVE_API_SECRET` (matching Live's `FORM_RESULTS_SECRET`), plus `SITE_API_URL` / `DRAFT_API_SECRET` for draft test submissions.

---

## 6. Deploying Custom Site APIs Separately

Domain-specific dynamic endpoints (outside generic YAML forms) belong in their own dedicated microservice repository rather than `buddha-cms/cmd/api`.

For example, the cost estimator widget in `buddha-cms-example` (`<cost-simulator>`) calls `/api/cost-estimates*`, implemented separately in `buddha-cms-example-api`. Route that prefix in Nginx/Caddy/HAProxy directly to the domain API container while keeping `/api/challenge`, `/api/forms/*`, and `/api/health` on `cmd/api`.

---

## 7. Production Hardening Checklist

- [ ] **No `cmd/cms` in Live:** Verify `/admin/`, `/auth/`, and `/api/cms/*` are unreachable on live production hosts.
- [ ] **Immutable Container Digests & Supply Chain (Levels 2–3):** Pin all engine and third-party container images to immutable `@sha256:<digest>` hashes in Compose files, Podman Quadlets, and CI workflows — never deploy `:latest`. Release tags (`v*`) publish `:latest`; `main` publishes `:<short-sha>` and `:edge` with Buildx SBOM/provenance, Trivy scans, and keyless Cosign signatures.
- [ ] **Unique Secrets & MCP Access Tokens:** Generate strong random secrets for `ALTCHA_HMAC_SECRET`, `FORM_RESULTS_SECRET`, and `OIDC_SESSION_SECRET` (`openssl rand -hex 32`). For `/api/mcp` Bearer clients, configure `OIDC_MCP_AUDIENCE` (and optionally `OIDC_MCP_REQUIRED_SCOPE`) — browser ID tokens are rejected.
- [ ] **Fail-Closed RBAC, `widgets` Trust & Build Isolation:** Restrict write permissions in `site/content/permissions.yaml` and `site/schemas/*.yaml` to explicit OIDC groups/emails. RBAC fails closed if `permissions.yaml` is missing or omits an `allow:` map, and `Schema.CanWrite` denies writes by default unless a schema explicitly defines `permissions.write`. Keep the dedicated **`widgets`** permission restricted to trusted developers/admins. When `OIDC_ENABLED=true`, in-process Vite builds are refused — you **must** run the isolated secret-less `cmd/widget-builder` sidecar (`WIDGET_BUILDER_URL`, `network_mode: "none"`, Unix socket IPC) or set `WIDGET_BUILD_ENABLED=false`. Pre-save validation and Vite hooks are defense-in-depth only, not the security boundary.
- [ ] **Draft Preview Auth & Proxy Allowlists:** When `OIDC_ENABLED=true`, prefer distinct `CMS_ADMIN_HOST` and `CMS_PREVIEW_HOST` (especially if non-publishers hold `widgets`). Keep `DRAFT_PREVIEW_PUBLIC=false` to use native in-app OIDC preview handoff (`__Host-cms_preview_session`) with **\"Assignment required = Yes\"** on Entra ID, or set `DRAFT_PREVIEW_PUBLIC=true` if access on `CMS_PREVIEW_HOST` is enforced at the reverse proxy. In single-origin mode (both hostnames unset), Draft preview enforces per-request nonce CSP and `cmd/cms` blocks non-publisher `widgets` grants at both startup and permission-check time (requiring `publish`) unless `CMS_ALLOW_SINGLE_ORIGIN_AUTH=true`. Narrow the bundled Draft reverse-proxy private-network allowlists to your corporate/VPN CIDRs, and preserve `cmd/cms`'s CSP and `frame-ancestors` headers (including `/_cms/preview/`). Note that browser and preview sessions are stored in memory on the single `cmd/cms` instance (restarts require re-login).
- [ ] **Trusted Proxies & `CF-Connecting-IP`:** Set `TRUSTED_PROXIES` on `cmd/cms`, `cmd/api`, and `cmd/bot` to your actual reverse-proxy IP/CIDR so rate limiting, `FORM_RESULTS_ALLOWED_IPS`, and HTTPS scheme detection (`IsHTTPS`) inspect the right client IP and proxy headers. The bundled Docker Compose stacks (`docker-compose.{draft,live,security}.yml`) pin `proxy` to a static IP on a dedicated `edge` subnet and set `TRUSTED_PROXIES` automatically (overridable via `COMPOSE_EDGE_SUBNET`/`COMPOSE_PROXY_IP` for Live/Security and `COMPOSE_DRAFT_EDGE_SUBNET`/`COMPOSE_DRAFT_PROXY_IP` for Draft). Keep `TRUST_CF_CONNECTING_IP=false` (default) unless origin ingress is strictly restricted to Cloudflare IPs, and keep proxy configs stripping `CF-Connecting-IP` (and overwriting `X-Real-IP` in Caddy).
- [ ] **SSH Host-Key Pinning:** When using `SFTP`, configure `MEDIA_SFTP_KNOWN_HOSTS` / `MEDIA_SFTP_HOST_KEY` and never enable insecure host-key skipping in production.
- [ ] **HTTPS + Headers:** Terminate TLS with HSTS at Nginx/Caddy/HAProxy and preserve `nginx-security-headers.conf` / CSP rules, including sandboxed `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; sandbox` on `/static/media_lib/` in **both Draft and Live** reverse proxies.
- [ ] **SSE Buffering (Draft `cmd/cms`):** `/api/admin/events` is a long-lived Server-Sent Events stream used for real-time presence, soft locks, and live conflict notifications. `cmd/cms` emits `X-Accel-Buffering: no` and clears `WriteTimeout` per connection, so ensure your Draft reverse proxy does not buffer or aggressively time out `/api/admin/events`. Presence state is held in memory on the single `cmd/cms` instance (no Redis required).
- [ ] **Search Crawlers:** Verify `robots.txt` serves `Disallow: /` on Draft and `Allow: /` + `Sitemap:` on Live.
