FROM docker.io/golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd/api ./cmd/api
COPY internal/api ./internal/api
COPY internal/forms ./internal/forms
COPY internal/gitstore ./internal/gitstore
COPY internal/proxyip ./internal/proxyip

RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
LABEL org.opencontainers.image.title="Buddha-CMS Public Site API" \
      org.opencontainers.image.description="Buddha-CMS — Be zen with your website security." \
      org.opencontainers.image.source="https://github.com/pjlammertyn/buddha-cms" \
      org.opencontainers.image.licenses="MIT"
WORKDIR /
COPY --from=builder /out/api /api
ARG GIT_PROVIDER=""
ARG GIT_BASE_URL=""
ARG GIT_OWNER=""
ARG GIT_REPO=""
ARG GIT_SITE_PREFIX=""
ARG GIT_DRAFT_BRANCH="draft"
ARG FORMS_STORAGE=""
ENV GIT_PROVIDER=${GIT_PROVIDER} \
    GIT_BASE_URL=${GIT_BASE_URL} \
    GIT_OWNER=${GIT_OWNER} \
    GIT_REPO=${GIT_REPO} \
    GIT_SITE_PREFIX=${GIT_SITE_PREFIX} \
    GIT_DRAFT_BRANCH=${GIT_DRAFT_BRANCH} \
    FORMS_STORAGE=${FORMS_STORAGE}
EXPOSE 8081
USER nonroot:nonroot
ENTRYPOINT ["/api"]
