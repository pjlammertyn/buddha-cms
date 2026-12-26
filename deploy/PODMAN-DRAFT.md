# Podman Deployment Manual — Draft (`wwwdraft`, On-Premise)

This guide runs the **Level 3 — Hardened Enterprise** **Draft** stack on a **dedicated on-premise Linux server behind your corporate firewall** using **Rootless Podman + systemd Quadlets only** (**no Docker Compose**). It is **completely separate** from your public Live VPS ([`deploy/PODMAN-LIVE.md`](PODMAN-LIVE.md)).

> **Prerequisites First:** Complete host OS setup on the on-premise Draft server in [`deploy/PODMAN.md`](PODMAN.md) (`SERVICE_USER=wwwdraft`, `loginctl enable-linger wwwdraft`, cgroup v2 `Delegate=yes`, firewalld `443 -> 8443` restricted to corporate LAN/VPN CIDRs, and optional private registry auth).

### Architecture Inside `cms-draft-pod` (`-p 8443:8443`)

All Draft containers share `127.0.0.1` inside `cms-draft-pod` so backend ports (`:8080`, `:8081`, `:8082`) are never exposed outside the pod:
- **TLS Reverse Proxy (`cms-proxy-draft`)** — terminates HTTPS on `:8443` (firewalld forwards `443 -> 8443`) and routes traffic using your choice of **Nginx (`deploy/nginx.draft.conf`)** or **HAProxy (`deploy/haproxy.draft.cfg`)**:
  - `/admin/*`, `/auth/*`, `/api/(cms|admin|media|review|auth|mcp)/*`, and Draft preview `/*` -> `127.0.0.1:8080`
  - `/api/chat*` -> `127.0.0.1:8082`
  - Public `/api/*` -> `127.0.0.1:8081`
- **CMS + Draft Preview (`cms-draft`)** — `cmd/cms` (`127.0.0.1:8080`), hydrating `templates/`, `styles/`, `static/`, `content/`, `schemas/`, `forms/`, and `media_lib/` directly from Git (`draft` branch).
- **Draft Site API (`cms-api-draft`)** — distroless Go container (`127.0.0.1:8081`, `64 MB` RAM cap, read-only rootfs), completely isolated from `cms-api-live` on the Live VPS.
- **Draft AI RAG Chat Bot (`cms-bot-draft`, *optional*)** — distroless Go container (`127.0.0.1:8082`, `128 MB` RAM cap) talking to the air-gapped LLM over `cms-draft-ai-internal`.
- **Local LLM (`cms-llm-draft`, *optional*)** — runs outside the pod on the `--internal` `cms-draft-ai-internal` network (`5632m` RAM cap for `gemma3:4b` + `bge-m3`, or `4 GB` for BM25-only; `2 CPU` cap, zero internet egress).

---

## 1. Switch to `wwwdraft` & Pull Container Images

Use `machinectl shell` so `XDG_RUNTIME_DIR` and the systemd user bus are initialized properly:

```bash
sudo machinectl shell wwwdraft@

export REGISTRY="ghcr.io/pjlammertyn/buddha-cms"

# Level 3 requires pinning every image to an immutable @sha256:<digest> (never :latest).
# Resolve current digests first, e.g.:
#   podman inspect --format '{{.RepoDigests}}' "${REGISTRY}/cms:latest"
podman pull "${REGISTRY}/cms@sha256:<digest>"
podman pull "${REGISTRY}/api@sha256:<digest>"
# Optional if running the AI chat bot on Draft:
podman pull "${REGISTRY}/bot@sha256:<digest>"
```

*Or build locally from a checkout of `buddha-cms` (`main`):*

```bash
podman build -f cmd/cms/Dockerfile \
  --build-arg GIT_PROVIDER=github \
  --build-arg GIT_BASE_URL="https://api.github.com" \
  --build-arg GIT_OWNER="your-org" \
  --build-arg GIT_REPO="buddha-cms-example" \
  --build-arg GIT_SITE_PREFIX="" \
  --build-arg GIT_DRAFT_BRANCH="draft" \
  --build-arg GIT_LIVE_BRANCH="live" \
  --build-arg MEDIA_STORAGE="git" \
  -t localhost/cms-draft:latest .

podman build -f cmd/api/Dockerfile -t localhost/cms-api-draft:latest .
podman build -f cmd/bot/Dockerfile -t localhost/cms-bot-draft:latest .
```

---

## 2. Create Directories, Random Secrets & Env Files (`0600`)

No secrets are baked into container images. Create persistent storage for Draft SQLite form submissions (`~/api_db`) and generate strong random secrets:

```bash
mkdir -p ~/api_db ~/.config/containers/systemd

FORM_RESULTS_SECRET_DRAFT=$(openssl rand -hex 32)
# Must match FORM_RESULTS_SECRET configured in wwwlive's ~/api.env!
FORM_RESULTS_SECRET_LIVE="<paste-matching-secret-from-wwwlive>"
ALTCHA_HMAC_SECRET_DRAFT=$(openssl rand -hex 32)
OIDC_SESSION_SECRET_DRAFT=$(openssl rand -hex 32)
```

### `~/api.env` (Draft Forms API)

```bash
cat <<EOF > ~/api.env
HOST=0.0.0.0
PORT=8081
ALTCHA_HMAC_SECRET=${ALTCHA_HMAC_SECRET_DRAFT}
CORS_ALLOWED_ORIGIN=https://wwwdraft.example.com
TRUSTED_PROXIES=127.0.0.0/8,::1/128

# --- SQLite Submissions & Git-Backed Form Definitions ---
FORM_DB_PATH=/data/db/forms.db
FORMS_STORAGE=git
FORMS_SYNC_INTERVAL_SEC=30

# Fail-closed results endpoint (read by Draft cmd/cms "Submissions (Draft)")
FORM_RESULTS_ALLOWED_IPS=127.0.0.1/32
FORM_RESULTS_SECRET=${FORM_RESULTS_SECRET_DRAFT}

# Git backend (read-only repo token suffices for Draft cmd/api)
GIT_PROVIDER=github
GIT_BASE_URL=https://api.github.com
GIT_OWNER=pjlammertyn
GIT_REPO=buddha-cms-example
GIT_SITE_PREFIX=
GIT_TOKEN=<read-only-git-token>
GIT_DRAFT_BRANCH=draft
GIT_LIVE_BRANCH=live
GIT_SYNC_INTERVAL_SEC=30
EOF
```

### `~/cms.env` (Draft Admin Studio, Preview & Form Results Bridges)

```bash
cat <<EOF > ~/cms.env
HOST=0.0.0.0
PORT=8080
# Canonical external origin for sitemap/robots/OIDC/RFC 9728 metadata (prevents Host spoofing)
SITE_URL=https://wwwdraft.example.com

# Draft & Live Form Results Bridges (Admin -> /admin/forms/)
SITE_API_URL=http://127.0.0.1:8081
DRAFT_API_SECRET=${FORM_RESULTS_SECRET_DRAFT}
LIVE_API_URL=https://www.example.com
LIVE_API_SECRET=${FORM_RESULTS_SECRET_LIVE}

# Leave BOT_API_URL empty when HAProxy or Nginx routes /api/chat* to :8082
BOT_API_URL=
AI_BOT_ENABLED=true

# Media Library stored directly in Git (zero local disk writes on cmd/cms)
MEDIA_STORAGE=git

# Git backend (read/commit on draft + merge draft -> live)
# GitHub: Fine-grained PAT (Contents: RW, Pull requests: RW)
# GitLab: Maintainer (api, write_repository) | Forgejo: write:repository
GIT_PROVIDER=github
GIT_BASE_URL=https://api.github.com
GIT_OWNER=pjlammertyn
GIT_REPO=buddha-cms-example
# Leave empty when site files live at repo root; set GIT_SITE_PREFIX=site for monorepos
GIT_SITE_PREFIX=
GIT_TOKEN=<git-rw-pat>
GIT_DRAFT_BRANCH=draft
GIT_LIVE_BRANCH=live
GIT_SYNC_INTERVAL_SEC=30

# Local disposable SQLite WAL + FTS5 Draft index (lazy body loading & fast FTS5 lists).
# Defaults to /tmp/buddha-cms-draft-index.db; point to a persistent volume path for
# zero-crawl restarts with diff-based GIT_SYNC_INTERVAL_SEC resume, or set 'off' to disable.
# DRAFT_INDEX_DB=/data/draft-index.db

# OIDC PKCE login & RBAC
OIDC_ENABLED=true
OIDC_ISSUER=https://login.microsoftonline.com/<TENANT_ID>/v2.0
OIDC_CLIENT_ID=<client-id>
OIDC_CLIENT_SECRET=<client-secret>
OIDC_REDIRECT_URL=https://wwwdraft.example.com/auth/callback
OIDC_SCOPES=openid profile email
OIDC_SESSION_SECRET=${OIDC_SESSION_SECRET_DRAFT}

# Optional: Separate Draft Admin and Preview origins on this same container
# CMS_ADMIN_HOST=admin-draft.example.com
# CMS_PREVIEW_HOST=preview-draft.example.com

# Isolated secret-less cms-widget-builder sidecar (REQUIRED when OIDC_ENABLED=true;
# in-process Vite builds are refused while OIDC is enabled). Set WIDGET_BUILD_ENABLED=false
# instead if you do not compile custom TypeScript widgets on Draft.
# WIDGET_BUILD_ENABLED=false
WIDGET_BUILDER_URL=unix:///run/cms-builder/builder.sock
EOF

chmod 600 ~/api.env ~/cms.env
```

*(Optional — Internal Root CA)* If your Git server, OIDC IdP, or Live endpoint uses an internal corporate CA certificate, copy it to `~/example.com-root-ca.crt` and mount it read-only with `SSL_CERT_DIR=/etc/ssl/certs:/etc/ssl/custom-certs` (shown commented in the Quadlet units below).

*(Optional — Draft `~/bot.env` & `~/llm.env`)* Create only if enabling the AI chat bot on Draft:

```bash
cat <<'EOF' > ~/llm.env
OLLAMA_NUM_PARALLEL=1
OLLAMA_MAX_LOADED_MODELS=2
OLLAMA_MAX_QUEUE=4
OLLAMA_KEEP_ALIVE=-1
EOF

cat <<'EOF' > ~/bot.env
HOST=0.0.0.0
PORT=8082
RAG_INDEX_PATH=/data/rag/index.json
RAG_EMBED_API_URL=http://cms-llm-draft:11434/api/embed
RAG_EMBED_MODEL=bge-m3
RAG_EMBED_TIMEOUT_SEC=5
LLM_API_URL=http://cms-llm-draft:11434/v1/chat/completions
LLM_MODEL=gemma3:4b
LLM_TIMEOUT_SEC=120
LLM_KEEP_ALIVE=-1
LLM_THINK=false
BOT_MAX_CONCURRENT=2
BOT_RATE_LIMIT_PER_MIN=10
# Loopback-only by default; list ONLY your reverse-proxy IP/CIDR (e.g. Podman network subnet).
TRUSTED_PROXIES=127.0.0.0/8,::1/128
EOF

chmod 600 ~/llm.env ~/bot.env
```

---

## 3. Optional: Air-Gapped Draft LLM (`cms-llm-draft`)

Skip this section if Draft runs with `AI_BOT_ENABLED=false` or uses an external internal LLM endpoint. When running Ollama locally on `wwwdraft`, isolate it on an `--internal` network with zero internet egress after pulling models once:

```bash
podman network create cms-draft-edge
podman network create --internal cms-draft-ai-internal
podman volume create cms-draft-ollama-models

# Temporarily attach edge network to pull models once, then detach
podman run -d \
  --name cms-llm-draft \
  --network cms-draft-ai-internal \
  --memory=5632m --memory-swap=6144m --cpus=2.0 \
  --security-opt=no-new-privileges:true \
  --env-file ~/llm.env \
  -v cms-draft-ollama-models:/root/.ollama:Z \
  docker.io/ollama/ollama@sha256:<digest>

podman network connect cms-draft-edge cms-llm-draft
podman exec -it cms-llm-draft ollama pull gemma3:4b
podman exec -it cms-llm-draft ollama pull bge-m3
podman network disconnect cms-draft-edge cms-llm-draft
```

> To let systemd manage `cms-llm-draft` permanently, remove the temporary container (`podman rm -f cms-llm-draft`) after the models are downloaded into `cms-draft-ollama-models` and use the `cms-llm-draft.container` Quadlet below.

---

## 4. Deploy Draft with Rootless Podman Quadlets (`systemd`)

Place the unit files in `~/.config/containers/systemd/`. `cms-draft-pod.pod` publishes only HTTPS `:8443` (firewalld forwards `443 -> 8443`); internal services communicate over `127.0.0.1:8080/8081/8082` inside the pod.

```bash
D=~/.config/containers/systemd
mkdir -p "$D"

cat <<'EOF' > "$D/cms-draft-edge.network"
[Network]
NetworkName=cms-draft-edge
EOF

cat <<'EOF' > "$D/cms-draft-ai-internal.network"
[Network]
NetworkName=cms-draft-ai-internal
Internal=true
EOF

cat <<'EOF' > "$D/cms-draft-ollama-models.volume"
[Volume]
VolumeName=cms-draft-ollama-models
EOF

cat <<'EOF' > "$D/cms-draft-pod.pod"
[Unit]
Description=Buddha-CMS Draft Pod (TLS Proxy + CMS + API + optional Bot)

[Pod]
PodName=cms-draft-pod
Network=cms-draft-edge.network
Network=cms-draft-ai-internal.network
# Only TLS :8443 is published (firewalld forwards corporate 443 -> 8443)
PublishPort=8443:8443

[Install]
WantedBy=default.target
EOF

cat <<'EOF' > "$D/cms-api-draft.container"
[Unit]
Description=Buddha-CMS Draft Forms API
After=network-online.target

[Container]
ContainerName=cms-api-draft
Image=ghcr.io/pjlammertyn/buddha-cms/api@sha256:<digest>
Pod=cms-draft-pod.pod
EnvironmentFile=%h/api.env
Volume=%h/api_db:/data/db:Z,U
# Uncomment for internal corporate Root CA:
# Environment=SSL_CERT_DIR=/etc/ssl/certs:/etc/ssl/custom-certs
# Volume=%h/example.com-root-ca.crt:/etc/ssl/custom-certs/example.com-root-ca.crt:ro,Z
ReadOnly=true
NoNewPrivileges=true
PodmanArgs=--memory=64m --cpus=0.5

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF

cat <<'EOF' > "$D/cms-draft-site-components.volume"
[Volume]
VolumeName=cms-draft-site-components
EOF

cat <<'EOF' > "$D/cms-draft-site-widgets.volume"
[Volume]
VolumeName=cms-draft-site-widgets
EOF

cat <<'EOF' > "$D/cms-draft-frontend-dist.volume"
[Volume]
VolumeName=cms-draft-frontend-dist
EOF

cat <<'EOF' > "$D/cms-draft-builder-ipc.volume"
[Volume]
VolumeName=cms-draft-builder-ipc
EOF

cat <<'EOF' > "$D/cms-widget-builder.container"
[Unit]
Description=Buddha-CMS Isolated Secret-Less Widget Builder
After=local-fs.target

[Container]
ContainerName=cms-widget-builder
Image=ghcr.io/pjlammertyn/buddha-cms/widget-builder@sha256:<digest>
Network=none
NoNewPrivileges=true
Volume=cms-draft-site-components.volume:/app/site/components:ro,Z
Volume=cms-draft-site-widgets.volume:/app/site/widgets:ro,Z
Volume=cms-draft-frontend-dist.volume:/app/frontend/dist:Z
Volume=cms-draft-builder-ipc.volume:/run/cms-builder:Z
PodmanArgs=--memory=512m --cpus=1.0

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF

cat <<'EOF' > "$D/cms-draft.container"
[Unit]
Description=Buddha-CMS Draft Admin & Preview
After=network-online.target cms-api-draft.service cms-widget-builder.service

[Container]
ContainerName=cms-draft
Image=ghcr.io/pjlammertyn/buddha-cms/cms@sha256:<digest>
Pod=cms-draft-pod.pod
EnvironmentFile=%h/cms.env
Volume=cms-draft-site-components.volume:/app/site/components:Z
Volume=cms-draft-site-widgets.volume:/app/site/widgets:Z
Volume=cms-draft-frontend-dist.volume:/app/frontend/dist:ro,Z
Volume=cms-draft-builder-ipc.volume:/run/cms-builder:Z
# Uncomment for internal corporate Root CA:
# Environment=SSL_CERT_DIR=/etc/ssl/certs:/etc/ssl/custom-certs
# Volume=%h/example.com-root-ca.crt:/etc/ssl/custom-certs/example.com-root-ca.crt:ro,Z
NoNewPrivileges=true
PodmanArgs=--memory=512m --cpus=1.0

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF
```

### Draft TLS Reverse Proxy Quadlet (`cms-proxy-draft.container`): Nginx **or** HAProxy

Choose **either** Nginx **or** HAProxy to terminate TLS on `:8443` and route traffic to `127.0.0.1:8080/8081/8082` inside `cms-draft-pod`:

#### Choice 1 — Nginx (`deploy/nginx.draft.conf`)

Copy `deploy/nginx.draft.conf` and `deploy/nginx-security-headers.conf` into `~/` and place your TLS cert/key in `~/certs/server.crt` and `~/certs/server.key` (`chmod 600 ~/certs/server.key`):

```bash
cat <<'EOF' > "$D/cms-proxy-draft.container"
[Unit]
Description=Buddha-CMS Draft TLS Reverse Proxy (Nginx)
After=network-online.target cms-draft.service cms-api-draft.service

[Container]
ContainerName=cms-proxy-draft
Image=docker.io/library/nginx@sha256:<digest>
Pod=cms-draft-pod.pod
ReadOnly=true
NoNewPrivileges=true
Tmpfs=/var/cache/nginx:rw,noexec,nosuid
Tmpfs=/var/run:rw,noexec,nosuid
Volume=%h/nginx.draft.conf:/etc/nginx/conf.d/default.conf:ro,Z
Volume=%h/nginx-security-headers.conf:/etc/nginx/snippets/security-headers.conf:ro,Z
Volume=%h/certs:/etc/nginx/certs:ro,Z
PodmanArgs=--memory=128m --cpus=0.5

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF
```

#### Choice 2 — HAProxy (`deploy/haproxy.draft.cfg`)

Copy `deploy/haproxy.draft.cfg` to `~/haproxy.draft.cfg` (update `wwwdraft.example.com` to your Draft hostname). Inside `haproxy:alpine`, the `haproxy` process runs as UID `99`, so use `podman unshare` on the key file:

```bash
mkdir -p ~/certs
install -m 644 /path/to/fullchain.pem ~/certs/site.crt
install -m 600 /path/to/privkey.pem   ~/certs/site.crt.key
podman unshare chown 99 ~/certs/site.crt.key

# Validate HAProxy syntax before starting
podman run --rm \
  -v ~/haproxy.draft.cfg:/usr/local/etc/haproxy/haproxy.cfg:ro,Z \
  -v ~/certs/:/usr/local/etc/haproxy/certs/:ro,Z \
  docker.io/library/haproxy@sha256:<digest> -c -f /usr/local/etc/haproxy/haproxy.cfg

cat <<'EOF' > "$D/cms-proxy-draft.container"
[Unit]
Description=Buddha-CMS Draft TLS Reverse Proxy (HAProxy)
After=network-online.target cms-draft.service cms-api-draft.service

[Container]
ContainerName=cms-proxy-draft
Image=docker.io/library/haproxy@sha256:<digest>
Pod=cms-draft-pod.pod
ReadOnly=true
NoNewPrivileges=true
Ulimit=nofile=65536:65536
PidsLimit=512
Volume=%h/haproxy.draft.cfg:/usr/local/etc/haproxy/haproxy.cfg:ro,Z
Volume=%h/certs/:/usr/local/etc/haproxy/certs/:ro,Z
PodmanArgs=--cpus=1 --memory=256m --memory-swap=256m

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF
```

### Optional Quadlets: Draft AI Bot & Air-Gapped LLM

Add only if running the AI chat bot on Draft:

```bash
# Optional air-gapped Ollama (remove manual cms-llm-draft container first)
cat <<'EOF' > "$D/cms-llm-draft.container"
[Unit]
Description=Buddha-CMS Draft Air-Gapped LLM (Ollama)
After=network-online.target

[Container]
ContainerName=cms-llm-draft
Image=docker.io/ollama/ollama@sha256:<digest>
Network=cms-draft-ai-internal.network
EnvironmentFile=%h/llm.env
Volume=cms-draft-ollama-models.volume:/root/.ollama:Z
NoNewPrivileges=true
PodmanArgs=--memory=5632m --memory-swap=6144m --cpus=2.0

[Service]
Restart=always
RestartSec=5
TimeoutStartSec=900

[Install]
WantedBy=default.target
EOF

# Optional Draft RAG Chat Bot
cat <<'EOF' > "$D/cms-bot-draft.container"
[Unit]
Description=Buddha-CMS Draft RAG Chat Bot
After=network-online.target cms-llm-draft.service

[Container]
ContainerName=cms-bot-draft
Image=ghcr.io/pjlammertyn/buddha-cms/bot@sha256:<digest>
Pod=cms-draft-pod.pod
EnvironmentFile=%h/bot.env
Volume=%h/rag:/data/rag:ro,Z
ReadOnly=true
NoNewPrivileges=true
PodmanArgs=--memory=128m --cpus=0.5

[Service]
Restart=always
RestartSec=5

[Install]
WantedBy=default.target
EOF
```

### Start Services

```bash
systemctl --user daemon-reload
systemctl --user restart cms-api-draft.service cms-draft.service cms-proxy-draft.service
# If using the optional AI bot:
# systemctl --user restart cms-llm-draft.service cms-bot-draft.service
```

---

## 5. Verify, Logs & Troubleshooting

```bash
# Container & systemd status
podman ps
systemctl --user status cms-draft.service cms-api-draft.service cms-proxy-draft.service

# Endpoint smoke checks via Draft TLS proxy (:8443)
curl -kI -H "Host: wwwdraft.example.com" https://127.0.0.1:8443/admin/
curl -ks -H "Host: wwwdraft.example.com" https://127.0.0.1:8443/api/health
curl -ks -H "Host: wwwdraft.example.com" https://127.0.0.1:8443/api/chat/health   # if bot enabled

# Live logs
journalctl --user -xeu cms-draft.service
journalctl --user -xeu cms-api-draft.service
journalctl --user -xeu cms-proxy-draft.service
podman logs -f cms-draft
```

---

## 6. Optional: Separate Draft Admin and Preview Origins (Recommended)

Because `cmd/cms` serves both the Admin Studio and editable Draft preview templates/components, separating them onto distinct origins prevents any Draft template/JS edit (`cms.developer`) from sharing an origin or session cookie with `/admin/*` or `/api/review/publish`.

You do **not** need a second CMS container — keep the single `cms-draft` container and have HAProxy (or `cms-proxy-draft`) route **two hostnames** to `127.0.0.1:8080` while preserving the `Host` header and setting `X-Forwarded-Proto: https`:

```env
CMS_ADMIN_HOST=admin-draft.example.com
CMS_PREVIEW_HOST=preview-draft.example.com
SITE_URL=https://admin-draft.example.com
OIDC_REDIRECT_URL=https://admin-draft.example.com/auth/callback
```

Routing enforced by `cmd/cms` when both hostnames differ:
- **Preview host (`preview-draft.example.com`):** Serves Draft preview HTML pages (`/`, `/nl/...`), ephemeral admin preview snapshots (`/_cms/preview/*`), `GET /auth/preview-callback` (for in-app OIDC preview handoff), shared static assets (`/static/`, `/styles/`, `/pagefind/`), and returns **`404 Not Found`** for `/admin`, all other `/auth/*` routes, `/.well-known/oauth-protected-resource`, and `/api/(cms|admin|media|review|auth|mcp)`.
- **Admin host (`admin-draft.example.com`):** Serves `/admin/*`, `/auth/*` (except `/auth/preview-callback`, which returns `404`), CMS/MCP APIs, and shared static assets, and `302`-redirects `GET`/`HEAD` requests for public preview pages to `preview-draft.example.com` so editable Draft preview HTML/JS never executes on the Admin origin. `/_cms/preview/*` returns `404` on the Admin host.
- **Health probes:** `/api/cms/health` remains accessible on any host so container probes (`127.0.0.1:8080`) continue working.
- **Cookie, Visual Edit & CSRF isolation:** `cms_session` (`__Host-cms_session` on HTTPS) is host-only on `CMS_ADMIN_HOST` with `Secure` and `SameSite=Lax`, and mutating routes reject cross-site `Sec-Fetch-Site` / mismatched `Origin` headers as well as non-`application/json` payloads (`415`). Visual Edit overlay links automatically prefix `https://<CMS_ADMIN_HOST>` so hover editing continues working across origins.
- **Preview authentication in dual-origin mode:** Keep `DRAFT_PREVIEW_PUBLIC=false` (default) to use native in-app OIDC preview handoff: unauthenticated requests on `CMS_PREVIEW_HOST` redirect to `https://<CMS_ADMIN_HOST>/auth/preview-handoff`, which mints a single-use, 30-second code redeemed at `https://<CMS_PREVIEW_HOST>/auth/preview-callback` for an isolated, claims-free `__Host-cms_preview_session` cookie (rejected on all `/admin/*` and `/api/*` routes, revoked on `POST /auth/logout`). Alternatively, set `DRAFT_PREVIEW_PUBLIC=true` if access on `CMS_PREVIEW_HOST` is enforced at the reverse proxy. For single-origin on-prem Draft (both hostnames unset), Draft preview enforces strict per-request nonce CSP and `widgets` must remain restricted to publishers (unless `CMS_ALLOW_SINGLE_ORIGIN_AUTH=true`). Note that Draft preview checks for a valid login (no specific role is required), so enable **"Assignment required = Yes"** on your Entra ID Enterprise Application if not every tenant user should view drafts.

Verify origin separation:

```bash
# Preview host blocks Admin/API routes (404)
curl -kI -H "Host: preview-draft.example.com" https://127.0.0.1:8443/admin/
# Admin host redirects preview routes to preview origin (302)
curl -kI -H "Host: admin-draft.example.com" https://127.0.0.1:8443/
```

---

## 7. Updating Draft Containers After Engine Releases

Because `cmd/cms` hydrates and syncs `content/`, `schemas/`, `templates/`, `styles/`, `static/`, `forms/`, and `media_lib/` directly from Git, content/template/CSS edits never require a container restart. Since Level 3 Quadlets pin `Image=` to immutable `@sha256:<digest>` hashes (never `:latest`), upgrade deliberately by inspecting and pulling the new release digest, updating `Image=...@sha256:<new-digest>` in `~/.config/containers/systemd/cms-draft.container` and `cms-api-draft.container`, and reloading systemd:

```bash
# 1. Pull the verified release digest
podman pull "${REGISTRY}/cms@sha256:<new-digest>"
podman pull "${REGISTRY}/api@sha256:<new-digest>"

# 2. Update Image= in ~/.config/containers/systemd/{cms-draft,cms-api-draft}.container, then:
systemctl --user daemon-reload
systemctl --user restart cms-draft.service cms-api-draft.service
```
