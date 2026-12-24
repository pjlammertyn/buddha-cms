#!/usr/bin/env bash
set -e

# 1. Ensure ~/.gemini exists (in case it's a fresh mount)
mkdir -p "$HOME/.gemini"

# 2. User-level Gortex & RTK wiring (runs once per mounted ~/.gemini config)
export RTK_TELEMETRY_DISABLED=1
export DO_NOT_TRACK=1

if [ ! -f "$HOME/.gemini/.sandbox_tools_wired" ]; then
  gortex install || true
  rtk init -g --gemini --auto-patch < /dev/null || true
  touch "$HOME/.gemini/.sandbox_tools_wired"
fi

# 3. Per-repo wiring in /workspace
if [ -d /workspace/.git ]; then
  if [ ! -f /workspace/.git/.gortex_initialized ]; then
    (cd /workspace && gortex init && touch /workspace/.git/.gortex_initialized) || true
  fi
  if [ ! -f /workspace/.git/.rtk_initialized ]; then
    (cd /workspace && rtk init --agent antigravity --auto-patch < /dev/null && touch /workspace/.git/.rtk_initialized) || true
  fi
fi

# 4. Playwright Chromium browser (matched to e2e/package-lock.json)
if [ -d /workspace/e2e ]; then
  (cd /workspace/e2e && ([ -d node_modules ] || npm ci) && npx playwright install chromium) \
    || echo "Warning: Playwright Chromium install failed; run 'cd /workspace/e2e && npx playwright install chromium' manually." >&2
fi
