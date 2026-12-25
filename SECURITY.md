# Security Policy — Buddha-CMS

> **Be zen with your website security.**

---

## 1. Security Architecture Overview

Buddha-CMS is engineered to minimize the production attack surface:

- **Zero CMS / Admin Runtime in Production:** `cmd/cms` (Admin Studio, Git provider tokens, OIDC login, template/schema editors, Draft preview) runs **only** on the Draft instance. Live production serves static prerendered HTML (`dist/`) behind Nginx/Caddy/HAProxy alongside minimal `CGO_ENABLED=0` distroless `cmd/api` and optional `cmd/bot` containers.
- **Dual-Origin Draft Isolation (Optional) & Private Draft Preview:** Setting `CMS_ADMIN_HOST` and `CMS_PREVIEW_HOST` enforces origin separation between the authenticated Admin UI (`cms_session`) and editable Draft preview HTML (in dual-origin mode with OIDC enabled, set `DRAFT_PREVIEW_PUBLIC=true` and enforce access at the reverse proxy on `CMS_PREVIEW_HOST`). In single-origin mode with `OIDC_ENABLED=true`, `cmd/cms` requires an authenticated OIDC session for Draft preview pages and assets (`/`, `/pagefind/`, `/static/`, `/styles/`, `/sitemap.xml`, `/manifest.webmanifest`, served with `Cache-Control: private, no-store`) by default (`DRAFT_PREVIEW_PUBLIC=false`), and bundled Draft reverse-proxy configs restrict access to private networks by default.
- **Authentication & Fail-Closed RBAC (`internal/auth`, `internal/content/permissions.go`):**
  - OIDC PKCE + JWKS RS256 verification with revocable in-memory server-side sessions (single-instance; restarts require re-login) backed by compact HKDF-SHA256-signed `sid` cookies (`cms_session` vs `cms_oidc_tx`, preventing >4 KB Entra ID cookie drops and revoking on `POST /auth/logout`), claim allowlisting (`OIDC_ALLOWED_CLAIMS`), verified `typ` claims, non-empty `sub` enforcement, constant-time `state`/`nonce` checks, `HttpOnly`, `SameSite=Lax`, HTTPS `Secure` cookies, `Cache-Control: no-store` on auth responses, canonical redirect origins (ignoring spoofable `X-Forwarded-Host`), `POST /auth/logout` (`405` on `GET`), and `Sec-Fetch-Site` / `Origin` (including scheme-downgrade) CSRF validation on mutations. MCP Bearer tokens are accepted **strictly on `POST /api/mcp`** (rejected on `/api/review/publish` and all other routes), reject browser ID tokens, and validate access-token `aud`/`scope` via `OIDC_MCP_AUDIENCE` and `OIDC_MCP_REQUIRED_SCOPE`. Draft preview requires a valid login without a specific role — set **"Assignment required = Yes"** on Entra ID if not every tenant user should view drafts.
  - Section and schema permissions (`content/permissions.yaml` + `schemas/*.yaml`) **fail closed** when unauthenticated, when `permissions.yaml` is missing, when a section omits an `allow:` map, or when a schema omits/empties `permissions.write` (`Schema.CanWrite` denies writes by default; explicit `deny` always wins). Content-type checks always resolve to canonical `sc.Name` (blocking folder-base alias bypasses), and `ValidateSchema` / `handleAdminSaveSchema` reject duplicate singleton files (including second `settings.yaml` singletons) and duplicate collection folders.
  - A dedicated **`widgets`** permission (separate from `templates`) gates editing custom `.ts` Lit widgets under `site/widgets/*/*.ts` (and related widget builds). Treat `widgets` as developer/code-execution trust on Draft. When `OIDC_ENABLED=true`, `cmd/cms` **refuses in-process Vite builds** and requires the isolated, secret-less `cmd/widget-builder` sidecar (`WIDGET_BUILDER_URL`, `network_mode: "none"`, Unix socket IPC) — or `WIDGET_BUILD_ENABLED=false` to disable automatic builds. Pre-save TypeScript validation (`import.meta` and forbidden specifier checks) and Vite/Rolldown confinement (`import.meta`, CSS `url()`/`@import`/`image-set()`, cross-root imports) are defense-in-depth only, not the security boundary.
- **XSS-Safe Rendering & Visual Editing (`internal/renderer`):**
  - Markdown passes through Goldmark and `bluemonday`, stripping author-injected scripts, `on*` handlers, `style`, `srcdoc`, and forged `data-cms-*` attributes before visual-edit metadata is injected using per-render random nonces.
  - Custom site Lit components discovered under `site/widgets/*/*.ts` and `site/components/*/*.ts` allowlist only validated HTML attribute names from YAML/TypeScript decorators and block event handlers (`on*`), `style`, and `srcdoc`.
  - Trusted component `<style>` blocks are scoped deterministically (`data-s-<hash8>`), sanitized, and hoisted out-of-band after HTML sanitization.
- **Forms & Results Bridge (`cmd/api`, `internal/forms`):**
  - Public submissions (`POST /api/forms/{id}`) enforce ALTCHA proof-of-work (`ALTCHA_HMAC_SECRET`), `ReplayStore` nonce single-use checks, field validation, size limits, honeypot filtering, and `TRUSTED_PROXIES`-aware rate limiting. `CF-Connecting-IP` is stripped at all bundled proxies (and Caddy overwrites `X-Real-IP` with `{remote_host}`); `cmd/api` and `cmd/bot` ignore `CF-Connecting-IP` by default unless `TRUST_CF_CONNECTING_IP=true` is explicitly opted in (only when origin ingress is restricted to Cloudflare IPs).
  - Reading/deleting stored submissions (`/api/form-results*`) **fails closed** unless both `FORM_RESULTS_ALLOWED_IPS` and `FORM_RESULTS_SECRET` match.
- **Media, Document Parsing & Container Hardening:**
  - Media uploads enforce server-derived MIME sniffing, pixel/megapixel decompression bounds (`<= 20,000` px / `<= 100 MP`), strict `encoding/xml` allowlist SVG validation (`ValidateSVG`), and sandboxed `/static/media_lib/` CSP headers (`default-src 'none'; style-src 'unsafe-inline'; sandbox`, `X-Content-Type-Options: nosniff`) enforced on **both Draft (`cmd/cms` + Draft reverse proxies) and Live reverse proxies** (`nginx.live.conf`, `Caddyfile.live`, `haproxy.live.cfg`, `nginx.draft.conf`, `Caddyfile.draft`, `haproxy.draft.cfg`).
  - Document extraction in `internal/rag` bounds ZIP/OOXML entry counts and uncompressed sizes.
  - SFTP transfers require verified host keys (`SFTP_KNOWN_HOSTS` / `SFTP_HOST_KEY`) by default, and `cmd/bot` isolates LLM calls over an internal network with zero host ports plus a deterministic phone/URL answer verifier.
  - **Immutable Container Digest Pinning & CI Supply Chain (Levels 2–3):** Level 2 and Level 3 deployments pin engine and third-party container images to immutable `@sha256:<digest>` hashes (never `:latest`) across Compose files, Podman Quadlets, and CI pipelines. GitHub Actions workflows pin actions to full 40-char commit SHAs; `main` publishes `:<short-sha>` and `:edge` (reserving `:latest` for tagged releases); and `ci-release.yml` scans each built image with Trivy (`CRITICAL,HIGH`, unfixed ignored) **before** pushing to `ghcr.io`, emits Buildx SBOM + `provenance: mode=max`, and signs pushed digests with keyless Cosign.

---

## 2. Supported Versions

Security updates are applied directly to the `main` branch and released container tags on `ghcr.io/pjlammertyn/buddha-cms/*`.

---

## 3. Reporting a Vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Instead, report suspected vulnerabilities privately via **GitHub Security Advisories** (`Security -> Advisories -> Report a vulnerability` in the [`buddha-cms`](https://github.com/pjlammertyn/buddha-cms) repository) with:
- A clear description of the vulnerability and affected component (`cmd/cms`, `cmd/api`, `cmd/bot`, `cmd/prerender`, `internal/*`, or `frontend/`).
- Minimal steps or a proof-of-concept to reproduce the issue.
- Potential impact and suggested remediation, if known.

We aim to acknowledge reports promptly, validate the issue, and coordinate a fix before public disclosure.
