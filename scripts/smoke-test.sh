#!/bin/sh
# Start a built bundle with a fresh data folder, check CARE works end to end, take screenshots
# of the dashboard and CARE's sign-in page, then stop it.
# Usage: scripts/smoke-test.sh dist/care-anywhere-<os>-<arch> [screenshot-dir] [data-dir]
set -u
bundle=$(cd "$1" && pwd)
shots=${2:-$bundle/../screenshots}
mkdir -p "$shots" && shots=$(cd "$shots" && pwd)
data=${3:-$(mktemp -d)}
mkdir -p "$data" && data=$(cd "$data" && pwd)
dash=http://127.0.0.1:27099
web=http://127.0.0.1:27100
py() { uv run --no-project --python 3.13 python "$@"; }
native() { if command -v cygpath >/dev/null; then cygpath -w "$1"; else echo "$1"; fi; }

for exe in "$bundle/care-anywhere.exe" "$bundle/CARE Anywhere.app/Contents/MacOS/care-anywhere" "$bundle/care-anywhere"; do
  [ -x "$exe" ] && break
done
"$exe" -headless -data "$(native "$data")" > "$data/launcher.out" 2>&1 &
pid=$!

fail() {
  echo "FAIL: $*"
  cat "$data/launcher.out"
  for f in "$data"/logs/*.log; do echo "===== $f"; tail -n 60 "$f"; done
  kill "$pid" 2>/dev/null
  exit 1
}

echo "waiting for CARE Anywhere to be ready"
start=$(date +%s)
while :; do
  st=$(curl -fsS "$dash/api/status" 2>/dev/null) || st=""
  case "$st" in
    *'"ready":true'*) break ;;
    *'"state":"failed"'*) fail "a service failed: $st" ;;
  esac
  kill -0 "$pid" 2>/dev/null || fail "launcher exited"
  [ $(( $(date +%s) - start )) -lt 1200 ] || fail "not ready after 20 minutes: $st"
  sleep 5
done
echo "ready after $(( $(date +%s) - start ))s"

password=$(echo "$st" | py -c "import json,sys; print(json.load(sys.stdin)['password'])")
curl -fsS "$web/" | grep -q 'id="root"' || fail "web app index.html not served"
curl -fsS "$web/runtime-env.js" | grep -q "$web" || fail "runtime-env.js missing API address"
curl -fsS "$web/health/" >/dev/null || fail "API health check failed through the web server"
curl -fsS -X POST "$web/api/v1/auth/login/" -H "Content-Type: application/json" \
  -d "{\"username\":\"admin\",\"password\":\"$password\"}" | grep -q '"access"' || fail "admin sign-in failed"
grep -q "Connected to redis" "$data/logs/worker.log" || fail "Celery worker did not connect to the task queue"
echo "checks passed"

for chrome in google-chrome chromium "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
  "/c/Program Files/Google/Chrome/Application/chrome.exe"; do
  if command -v "$chrome" >/dev/null 2>&1 || [ -x "$chrome" ]; then
    for page in dashboard:$dash care:$web/login; do
      out=$(native "$shots/${page%%:*}.png")
      "$chrome" --headless=new --disable-gpu --hide-scrollbars --window-size=1280,900 \
        --virtual-time-budget=10000 --screenshot="$out" "${page#*:}" >/dev/null 2>&1 || echo "screenshot ${page%%:*} failed"
    done
    break
  fi
done
ls -la "$shots"

curl -fsS -X POST -H "X-Care-Anywhere: 1" "$dash/api/stop" >/dev/null || fail "stop request failed"
for _ in $(seq 1 60); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
kill -0 "$pid" 2>/dev/null && fail "launcher did not stop within 60s"
echo "stopped cleanly"
