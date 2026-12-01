#!/bin/bash
# Open the launcher's desktop window on an existing data folder, wait until CARE is ready,
# capture the screen, then stop CARE. Used by CI for README screenshots.
# Usage: scripts/window-screenshot.sh <bundle-dir> <data-dir> <out.png>
set -u
bundle=$(cd "$1" && pwd)
data=$2
out=$3
dash=http://127.0.0.1:47099
native() { if command -v cygpath >/dev/null; then cygpath -w "$1"; else echo "$1"; fi; }

for exe in "$bundle/care-anywhere.exe" "$bundle/CARE Anywhere.app/Contents/MacOS/care-anywhere" "$bundle/care-anywhere"; do
  [ -x "$exe" ] && break
done

case "$(uname -s)" in
  Linux*)
    export DISPLAY=:99
    Xvfb :99 -screen 0 1000x780x24 >/dev/null 2>&1 &
    sleep 2 ;;
esac
"$exe" -data "$(native "$data")" > "$data/window.out" 2>&1 &
pid=$!

for _ in $(seq 1 120); do
  curl -fsS "$dash/api/status" 2>/dev/null | grep -q '"ready":true' && break
  sleep 5
done
sleep 5 # let the window render the ready state

case "$(uname -s)" in
  Linux*) import -window root "$out" ;;
  Darwin*) screencapture -x "$out" ;;
  *) powershell -NoProfile -Command "
       Add-Type -AssemblyName System.Windows.Forms, System.Drawing
       \$b = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
       \$img = New-Object System.Drawing.Bitmap \$b.Width, \$b.Height
       [System.Drawing.Graphics]::FromImage(\$img).CopyFromScreen(\$b.Location, [System.Drawing.Point]::Empty, \$b.Size)
       \$img.Save('$(native "$out")')" ;;
esac
ls -la "$out" 2>/dev/null || echo "no screenshot"

curl -fsS -X POST -H "X-Care-Anywhere: 1" "$dash/api/stop" >/dev/null
for _ in $(seq 1 60); do kill -0 "$pid" 2>/dev/null || break; sleep 1; done
kill "$pid" 2>/dev/null
exit 0
