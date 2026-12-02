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

# Run from a read-only bundle, as macOS does for apps opened from Downloads (App Translocation),
# so anything that writes into the app fails here.
case "$(uname -s)" in
  Linux*|Darwin*) chmod -R a-w "$bundle" ;;
esac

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

wait_ready() {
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
}
wait_ready
echo "ready after $(( $(date +%s) - start ))s"

password=$(echo "$st" | py -c "import json,sys; print(json.load(sys.stdin)['password'])")
curl -fsS "$web/" | grep -q 'id="root"' || fail "web app index.html not served"
curl -fsS "$web/runtime-env.js" | grep -q "$web" || fail "runtime-env.js missing API address"
curl -fsS "$web/health/" >/dev/null || fail "API health check failed through the web server"
curl -fsS -X POST "$web/api/v1/auth/login/" -H "Content-Type: application/json" \
  -d "{\"username\":\"admin\",\"password\":\"$password\"}" | grep -q '"access"' || fail "admin sign-in failed"
grep -q "Connected to redis" "$data/logs/worker.log" || fail "Celery worker did not connect to the task queue"
echo "checks passed"

# Dashboard actions, as the buttons send them.
action() { body=${2:-'{}'}; curl -sS -X POST -H "X-Care-Anywhere: 1" -H "Content-Type: application/json" "$dash/api/$1" -d "$body"; }
json_str() { py -c 'import json,sys; print(json.dumps(sys.argv[1]))' "$1"; }

echo "checking backups"
backups=$data/../care-backups
mkdir -p "$backups" && backups=$(cd "$backups" && pwd)
action settings "{\"backup_dir\": $(json_str "$(native "$backups")")}" | grep -q restarting || fail "saving the backup folder failed"
out=$(action backup)
echo "$out" | grep -q '"file"' || fail "backup failed: $out"
enc=$(ls "$backups"/care-anywhere-backup-*.zip.age | head -1)
[ -f "$backups/HOW-TO-RESTORE.txt" ] || fail "no restore notes next to the backups"
# Open it the way the restore notes say, with the standard age tool and the key from the window.
curl -fsS "$dash/api/status" | py -c 'import json,sys; print(json.load(sys.stdin)["backupKey"])' > "$backups/key.txt"
zip=$backups/opened.zip
(go run filippo.io/age/cmd/age@v1.4.0 -d -i "$(native "$backups/key.txt")" -o "$(native "$zip")" "$(native "$enc")") \
  || fail "the backup key doesn't open the backup"
rm "$backups/key.txt"
py -m zipfile -l "$zip" | grep -q "database.dump" || fail "backup has no database dump"
py -m zipfile -l "$zip" | grep -q "secrets.json" || fail "backup has no secrets"
echo "backup ok: $enc (encrypted, opens with the backup key)"

echo "checking restore"
mkdir -p "$data/files/patient-bucket" && echo marker > "$data/files/patient-bucket/restore-marker.txt"
action restore "{\"file\": $(json_str "$(native "$enc")")}" | grep -q started || fail "restore didn't start"
while curl -fsS "$dash/api/status" | grep -q '"running":true'; do sleep 3; done
wait_ready
r=$(echo "$st" | py -c 'import json,sys; r=json.load(sys.stdin)["restore"]; print(r["error"] or "ok:" + r["safety"])')
case "$r" in ok:?*) ;; *) fail "restore failed: $r" ;; esac
[ ! -e "$data/files/patient-bucket/restore-marker.txt" ] || fail "restore kept a file that isn't in the backup"
curl -fsS -X POST "$web/api/v1/auth/login/" -H "Content-Type: application/json" \
  -d "{\"username\":\"admin\",\"password\":\"$password\"}" | grep -q '"access"' || fail "admin sign-in failed after restore"
echo "restore ok: the data it replaced is in ${r#ok:}"

echo "checking the network name"
action settings '{"network_name": "care-anywhere-ci"}' | grep -q '"restarting":true' || fail "saving the network name failed"
sleep 5
wait_ready
# Port 80 when the OS allows it (Linux keeps it for root), else CARE's own port.
care_url=$(echo "$st" | grep -o '"careUrl":"[^"]*"' | cut -d'"' -f4)
case "$care_url" in
  http://care-anywhere-ci.local) shared=80 ;;
  http://care-anywhere-ci.local:27100) shared=27100 ;;
  *) fail "CARE address doesn't use the network name: $st" ;;
esac
ip=$(py -c "import socket; s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.connect(('192.0.2.1', 9)); print(s.getsockname()[0])")
curl -fsS "http://$ip:$shared/" | grep -q 'id="root"' || fail "web app not reachable at $ip:$shared"
code=$(curl -s -o /dev/null -w '%{http_code}' "http://$ip:27104/patient-bucket")
[ "$code" = 403 ] || fail "file storage answered an unsigned network request with $code"
echo "network name ok: $care_url, web app on $ip:$shared, unsigned file requests refused"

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
