#!/bin/sh
set -eu

OUT_DIR="${1:-}"
CLEAN_PATH="${PATH:-/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin}"
CLEAN_SITE_DIR="${SITE_DIR:-/app/site}"

cd /app/frontend
env -i \
  PATH="$CLEAN_PATH" \
  HOME=/tmp \
  TMPDIR=/tmp \
  NODE_ENV=production \
  SITE_DIR="$CLEAN_SITE_DIR" \
  NPM_CONFIG_CACHE=/tmp/.npm \
  NPM_CONFIG_UPDATE_NOTIFIER=false \
  ./node_modules/.bin/tsc --noEmit

if [ -n "$OUT_DIR" ]; then
  mkdir -p "$OUT_DIR"
  env -i \
    PATH="$CLEAN_PATH" \
    HOME=/tmp \
    TMPDIR=/tmp \
    NODE_ENV=production \
    SITE_DIR="$CLEAN_SITE_DIR" \
    NPM_CONFIG_CACHE=/tmp/.npm \
    NPM_CONFIG_UPDATE_NOTIFIER=false \
    ./node_modules/.bin/vite build --bypass-lock --outDir "$OUT_DIR" --emptyOutDir
else
  env -i \
    PATH="$CLEAN_PATH" \
    HOME=/tmp \
    TMPDIR=/tmp \
    NODE_ENV=production \
    SITE_DIR="$CLEAN_SITE_DIR" \
    NPM_CONFIG_CACHE=/tmp/.npm \
    NPM_CONFIG_UPDATE_NOTIFIER=false \
    ./node_modules/.bin/vite build --bypass-lock
fi
