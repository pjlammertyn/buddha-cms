#!/bin/sh
set -eu

OUT_DIR="${1:-}"

cd /app/frontend
npm run build

if [ -n "$OUT_DIR" ]; then
  mkdir -p "$OUT_DIR"
  rm -rf "${OUT_DIR:?}"/* "${OUT_DIR:?}"/.vite 2>/dev/null || true
  cp -a /app/frontend/dist/. "$OUT_DIR/"
fi
