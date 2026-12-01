#!/bin/sh
# Export the pinned core revision into build/core and apply our temporary core patches.
# The core checkout itself is never modified.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
core_repo=${CARE_CORE_REPO:-$root/../care}
core_rev=$(cat "$root/patches/core/REVISION")
out=$root/build/core

rm -rf "$out" && mkdir -p "$out"
git -C "$core_repo" archive "$core_rev" | tar -x -C "$out"
for p in "$root"/patches/core/*.patch; do
  patch -d "$out" -p1 --forward --quiet < "$p"
done
# Bundle requirements: core's lockfile minus WeasyPrint, with psycopg's prebuilt wheel.
python3 - "$out/Pipfile.lock" > "$root/build/requirements.txt" <<'EOF'
import json, sys
for name, info in json.load(open(sys.argv[1]))["default"].items():
    if name in ("weasyprint", "psycopg-c"):
        continue
    print(f"{'psycopg[binary]' if name == 'psycopg' else name}{info.get('version', '')}")
EOF
echo "core $core_rev prepared in $out; requirements in build/requirements.txt"
