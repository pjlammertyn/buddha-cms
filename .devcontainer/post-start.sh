#!/usr/bin/env bash
set -e

if ! gortex status >/dev/null 2>&1; then
  nohup gortex daemon start --detach >/tmp/gortex-daemon.log 2>&1 </dev/null
  sleep 1
fi

if [ -d /workspace/.git ]; then
  gortex track /workspace >/dev/null 2>&1 || true
fi