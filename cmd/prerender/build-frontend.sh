#!/bin/sh
set -eu

OUT_DIR="${1:-}"

export HOME=/tmp
export NPM_CONFIG_CACHE=/tmp/.npm
export NPM_CONFIG_UPDATE_NOTIFIER=false

cd /app/frontend
./node_modules/.bin/tsc --noEmit

if [ -n "$OUT_DIR" ]; then
  mkdir -p "$OUT_DIR"
  ./node_modules/.bin/vite build --bypass-lock --outDir "$OUT_DIR" --emptyOutDir
else
  ./node_modules/.bin/vite build --bypass-lock
fi
