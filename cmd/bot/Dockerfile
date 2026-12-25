# syntax=docker/dockerfile:1

FROM docker.io/golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/bot ./cmd/bot
COPY internal/api ./internal/api
COPY internal/content ./internal/content
COPY internal/forms ./internal/forms
COPY internal/gitstore ./internal/gitstore
COPY internal/proxyip ./internal/proxyip
COPY internal/rag ./internal/rag
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/cms-bot ./cmd/bot

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
LABEL org.opencontainers.image.title="Buddha-CMS Isolated RAG Chat Bot" \
      org.opencontainers.image.description="Buddha-CMS — Be zen with your website security." \
      org.opencontainers.image.source="https://github.com/pjlammertyn/buddha-cms" \
      org.opencontainers.image.licenses="MIT"
WORKDIR /app
COPY --from=builder /out/cms-bot /app/cms-bot
EXPOSE 8082
ENV PORT=8082
ENV RAG_INDEX_PATH=/data/rag/index.json
USER nonroot:nonroot
ENTRYPOINT ["/app/cms-bot"]
