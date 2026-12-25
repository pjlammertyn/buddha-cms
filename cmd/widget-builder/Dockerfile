# Isolated, secret-less Vite widget builder sidecar (cmd/widget-builder).
# Runs in its own container/PID namespace with --network=none and zero CMS/Git/OIDC secrets.
# Mount site/components and site/widgets read-only, frontend/dist read-write, and a shared
# IPC directory at /run/cms-builder for the Unix domain socket.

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
COPY cmd/widget-builder ./cmd/widget-builder
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/widget-builder ./cmd/widget-builder

FROM docker.io/node:26-bookworm-slim@sha256:91800df00693b328158b9ed5ed77eb28d63afdba500fed37789eed57dc17e214
LABEL org.opencontainers.image.title="Buddha-CMS Isolated Widget Builder" \
      org.opencontainers.image.description="Secret-less Vite sidecar for compiling custom Buddha-CMS TypeScript widgets." \
      org.opencontainers.image.source="https://github.com/pjlammertyn/buddha-cms" \
      org.opencontainers.image.licenses="MIT"
WORKDIR /app
RUN rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack /opt/yarn* /usr/local/bin/yarn /usr/local/bin/yarnpkg \
 && groupadd --system --gid 10001 nonroot \
 && useradd --system --uid 10001 --gid nonroot nonroot \
 && mkdir -p /app/site/components /app/site/widgets /run/cms-builder \
 && chown -R nonroot:nonroot /app/site /run/cms-builder
COPY --chown=nonroot:nonroot --from=builder /out/widget-builder /app/widget-builder
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/dist /app/frontend/dist
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/src /app/frontend/src
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/scripts /app/frontend/scripts
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/package.json /app/frontend/package.json
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/vite.config.ts /app/frontend/vite.config.ts
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/tsconfig.json /app/frontend/tsconfig.json
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/node_modules /app/frontend/node_modules
RUN mkdir -p /app/frontend/node_modules/.vite /app/frontend/node_modules/.vite-temp \
 && chown -R nonroot:nonroot /app/frontend/dist /app/frontend/node_modules/.vite /app/frontend/node_modules/.vite-temp
ENV FRONTEND_DIR="/app/frontend" \
    SITE_DIR="/app/site" \
    WIDGET_BUILDER_LISTEN="unix:///run/cms-builder/builder.sock"
USER nonroot:nonroot
ENTRYPOINT ["/app/widget-builder"]
