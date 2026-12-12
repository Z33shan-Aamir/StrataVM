#!/usr/bin/env bash
set -euo pipefail

SCRATCH_DIR="/home/zeeshan/.gemini/antigravity-cli/brain/8ccaa785-1772-41af-826b-cf9c346d4b28/scratch"
mkdir -p "$SCRATCH_DIR" /tmp/c-cfg /tmp/c-cache

npm --prefix /home/zeeshan/Projects/StrataVM/web run preview -- --port 4173 --host 127.0.0.1 >/tmp/vite_preview.log 2>&1 &
PREVIEW_PID=$!
trap 'kill "$PREVIEW_PID" 2>/dev/null || true' EXIT

for _ in $(seq 1 30); do
  if grep -q "4173" /tmp/vite_preview.log 2>/dev/null; then
    break
  fi
  sleep 0.2
done
sleep 0.5

export XDG_CONFIG_HOME=/tmp/c-cfg
export XDG_CACHE_HOME=/tmp/c-cache

chromium --headless=new --disable-gpu --no-sandbox --disable-crash-reporter \
  --user-data-dir=/tmp/chromium-strata-d \
  --window-size=1440,1150 \
  --virtual-time-budget=2000 \
  --screenshot="$SCRATCH_DIR/stitch_desktop.png" \
  http://127.0.0.1:4173/

chromium --headless=new --disable-gpu --no-sandbox --disable-crash-reporter \
  --user-data-dir=/tmp/chromium-strata-m \
  --window-size=390,1250 \
  --virtual-time-budget=2000 \
  --screenshot="$SCRATCH_DIR/stitch_mobile.png" \
  http://127.0.0.1:4173/

ls -lh "$SCRATCH_DIR/stitch_desktop.png" "$SCRATCH_DIR/stitch_mobile.png"
