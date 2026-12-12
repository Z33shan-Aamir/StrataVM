#!/usr/bin/env bash
set -euo pipefail
S=/home/zeeshan/.gemini/antigravity-cli/brain/8ccaa785-1772-41af-826b-cf9c346d4b28/scratch
CSS=$(sed -n '/Gemini Markdown summary/,/@keyframes spinFast/p' /home/zeeshan/Projects/StrataVM/web/src/app.css | sed '$d')
BODY=$(node "$S/md_test.ts")
cat > /tmp/md_preview.html <<EOF
<!doctype html><html><head><meta charset="utf-8"><style>
:root{--font-headline:sans-serif;--font-mono:monospace}
*{box-sizing:border-box} ul,ol{margin:0;padding:0;list-style:none} h1,h2,h3,h4,p,pre,blockquote{margin:0}
body{background:#0d0e12;margin:0;padding:24px;font-family:sans-serif;font-size:13px;color:#e3e2e7}
.card{max-width:760px;border:1px solid rgb(158 233 57/.5);background:#1f1f24;border-radius:6px;padding:12px}
.lbl{font-size:11px;font-weight:600;letter-spacing:.4px;color:#9ee939;margin-bottom:4px}
$CSS
</style></head><body><div class="card"><div class="lbl">GEMINI SUMMARY</div><div class="md-content">$BODY</div></div></body></html>
EOF
mkdir -p /tmp/c-cfg /tmp/c-cache
XDG_CONFIG_HOME=/tmp/c-cfg XDG_CACHE_HOME=/tmp/c-cache chromium --headless=new --disable-gpu --no-sandbox --disable-crash-reporter --user-data-dir=/tmp/chromium-md --window-size=820,1000 --screenshot="$S/md_preview.png" file:///tmp/md_preview.html 2>/dev/null
ls -lh "$S/md_preview.png"
