#!/usr/bin/env bash
set -euo pipefail

export GORTEX_DAEMON_SOCKET="${GORTEX_DAEMON_SOCKET:-$HOME/.gortex/cache/daemon.sock}"
mkdir -p "$(dirname "$GORTEX_DAEMON_SOCKET")"

if ! gortex daemon status >/dev/null 2>&1; then
  rm -f "$GORTEX_DAEMON_SOCKET"
  gortex daemon start --detach </dev/null >/tmp/gortex-daemon.log 2>&1
  for ((i = 0; i < 20; i++)); do
    gortex daemon status >/dev/null 2>&1 && break
    sleep 0.5
  done
fi

if [ -d /workspace/.git ] && ! gortex repos 2>/dev/null | grep -Fq "/workspace"; then
  setsid -f gortex track /workspace </dev/null >/tmp/gortex-track.log 2>&1
fi
