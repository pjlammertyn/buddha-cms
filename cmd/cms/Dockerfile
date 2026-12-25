# Multi-stage build for Draft-only Buddha-CMS Admin API & Live Preview Server (cmd/cms).
# Note: cmd/api and internal/api are intentionally excluded so the dynamic public Site API
# runs in its own isolated container (cmd/api/Dockerfile).

FROM docker.io/node:26-bookworm-slim@sha256:91800df00693b328158b9ed5ed77eb28d63afdba500fed37789eed57dc17e214 AS frontend
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

FROM docker.io/golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/cms ./cmd/cms
COPY internal/auth ./internal/auth
COPY internal/content ./internal/content
COPY internal/draftindex ./internal/draftindex
COPY internal/forms ./internal/forms
COPY internal/gitstore ./internal/gitstore
COPY internal/media ./internal/media
COPY internal/proxyip ./internal/proxyip
COPY internal/rag ./internal/rag
COPY internal/renderer ./internal/renderer
COPY internal/searchindex ./internal/searchindex
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/cms ./cmd/cms

FROM docker.io/node:26-bookworm-slim@sha256:91800df00693b328158b9ed5ed77eb28d63afdba500fed37789eed57dc17e214
LABEL org.opencontainers.image.title="Buddha-CMS Admin & Live Preview" \
      org.opencontainers.image.description="Buddha-CMS — Be zen with your website security." \
      org.opencontainers.image.source="https://github.com/pjlammertyn/buddha-cms" \
      org.opencontainers.image.licenses="MIT"
WORKDIR /app
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
 && rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack /opt/yarn* /usr/local/bin/yarn /usr/local/bin/yarnpkg \
 && groupadd --system --gid 10001 nonroot && useradd --system --uid 10001 --gid nonroot nonroot \
 && mkdir -p /app/dist /app/site/media_lib /app/site/content /app/site/schemas /app/site/forms /app/site/templates /app/site/styles /app/site/components /app/site/widgets /app/site/static /run/cms-builder \
 && chown -R nonroot:nonroot /app/dist /app/site /run/cms-builder
COPY --chown=nonroot:nonroot --from=builder /out/cms /app/cms
# Only the Buddha-CMS engine frontend (templates_admin/, built-in components, Vite & Pagefind toolchain)
# is baked into the image. Site content, templates, styles, and custom widgets are hydrated live from Git.
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/dist /app/frontend/dist
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/src /app/frontend/src
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/scripts /app/frontend/scripts
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/templates_admin /app/frontend/templates_admin
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/package.json /app/frontend/package.json
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/vite.config.ts /app/frontend/vite.config.ts
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/tsconfig.json /app/frontend/tsconfig.json
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/node_modules /app/frontend/node_modules
ARG GIT_PROVIDER=""
ARG GIT_BASE_URL=""
ARG GIT_OWNER=""
ARG GIT_REPO=""
ARG GIT_SITE_PREFIX=""
ARG GIT_DRAFT_BRANCH="draft"
ARG GIT_LIVE_BRANCH="live"
ARG MEDIA_STORAGE="git"
ARG FORMS_STORAGE="git"
ARG AI_BOT_ENABLED="true"
ARG SITE_URL=""
ENV GIT_PROVIDER=${GIT_PROVIDER} \
    GIT_BASE_URL=${GIT_BASE_URL} \
    GIT_OWNER=${GIT_OWNER} \
    GIT_REPO=${GIT_REPO} \
    GIT_SITE_PREFIX=${GIT_SITE_PREFIX} \
    GIT_DRAFT_BRANCH=${GIT_DRAFT_BRANCH} \
    GIT_LIVE_BRANCH=${GIT_LIVE_BRANCH} \
    MEDIA_STORAGE=${MEDIA_STORAGE} \
    FORMS_STORAGE=${FORMS_STORAGE} \
    AI_BOT_ENABLED=${AI_BOT_ENABLED} \
    SITE_URL=${SITE_URL} \
    FRONTEND_DIR="/app/frontend"
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/app/cms"]
