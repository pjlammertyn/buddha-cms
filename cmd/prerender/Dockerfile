# Multi-stage build for the Buddha-CMS Static Site Prerenderer & Frontend Builder (cmd/prerender).
# Site repositories (such as buddha-cms-example) mount their repo at /app/site and run:
#   - Frontend build (including site components/widgets): --entrypoint /app/build-frontend.sh ... /out/frontend-dist
#   - HTML/Pagefind/RAG prerender: /app/prerender -task=html|pagefind|rag|all -site /app/site -out /app/dist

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
COPY cmd/prerender ./cmd/prerender
COPY internal/content ./internal/content
COPY internal/forms ./internal/forms
COPY internal/gitstore ./internal/gitstore
COPY internal/media ./internal/media
COPY internal/rag ./internal/rag
COPY internal/renderer ./internal/renderer
COPY internal/searchindex ./internal/searchindex
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/prerender ./cmd/prerender

FROM docker.io/node:26-bookworm-slim@sha256:91800df00693b328158b9ed5ed77eb28d63afdba500fed37789eed57dc17e214
LABEL org.opencontainers.image.title="Buddha-CMS Prerender & Frontend Builder" \
      org.opencontainers.image.description="Buddha-CMS — Be zen with your website security." \
      org.opencontainers.image.source="https://github.com/pjlammertyn/buddha-cms" \
      org.opencontainers.image.licenses="MIT"
WORKDIR /app
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates git poppler-utils \
 && rm -rf /var/lib/apt/lists/* \
 && rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack /opt/yarn* /usr/local/bin/yarn /usr/local/bin/yarnpkg \
 && git config --system --add safe.directory '*' \
 && groupadd --system nonroot && useradd --system --gid nonroot nonroot \
 && mkdir -p /app/dist /app/site \
 && chown -R nonroot:nonroot /app/dist /app/site
COPY --chown=nonroot:nonroot --from=builder /out/prerender /app/prerender
COPY --chown=nonroot:nonroot cmd/prerender/build-frontend.sh /app/build-frontend.sh
RUN sed -i 's/\r$//' /app/build-frontend.sh && chmod +x /app/build-frontend.sh
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/dist /app/frontend/dist
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/src /app/frontend/src
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/scripts /app/frontend/scripts
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/templates_admin /app/frontend/templates_admin
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/package.json /app/frontend/package.json
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/vite.config.ts /app/frontend/vite.config.ts
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/tsconfig.json /app/frontend/tsconfig.json
COPY --chown=nonroot:nonroot --from=frontend /src/frontend/node_modules /app/frontend/node_modules
RUN mkdir -p /app/frontend/node_modules/.vite /app/frontend/node_modules/.vite-temp \
 && chown nonroot:nonroot /app/frontend /app/frontend/node_modules/.vite /app/frontend/node_modules/.vite-temp \
 && chmod 0775 /app/frontend /app/frontend/node_modules/.vite /app/frontend/node_modules/.vite-temp \
 && chmod -R ug+rwX /app/frontend/dist
ENV FRONTEND_DIR="/app/frontend"
USER nonroot:nonroot
ENTRYPOINT ["/app/prerender"]
