#!/bin/sh
# Export the pinned core revision into build/core and apply our temporary core patches.
# The core checkout itself is never modified.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
core_repo=${CARE_CORE_REPO:-$root/../care}
core_rev=$(cat "$root/patches/core/REVISION")
out=$root/build/core

rm -rf "$out" && mkdir -p "$out"
# autocrlf off: keep LF so the patches apply on Windows checkouts too.
git -c core.autocrlf=false -C "$core_repo" archive "$core_rev" | tar -x -C "$out"
for p in "$root"/patches/core/*.patch; do
  patch -d "$out" -p1 --forward --quiet < "$p"
done
# Bundle requirements: core's lockfile minus WeasyPrint, with psycopg's prebuilt wheel.
# Core's python-magic wheels (from the python-magic-bin find-links) bundle libmagic for
# Linux and macOS only; on Windows, PyPI's python-magic-bin bundles it instead.
# uv's Python, because Windows' "python3" is often a Microsoft Store stub.
uv run --no-project --python 3.13 python - "$out/Pipfile.lock" > "$root/build/requirements.txt" <<'EOF'
import json, sys
for name, info in json.load(open(sys.argv[1]))["default"].items():
    if name in ("weasyprint", "psycopg-c"):
        continue
    if name == "python-magic":
        print(f'python-magic{info["version"]}; sys_platform != "win32"')
        print('python-magic-bin==0.4.14; sys_platform == "win32"')
        continue
    print(f"{'psycopg[binary]' if name == 'psycopg' else name}{info.get('version', '')}")
EOF
echo "core $core_rev prepared in $out; requirements in build/requirements.txt"
