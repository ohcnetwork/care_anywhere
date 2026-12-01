#!/bin/sh
# Build CARE's frontend at the pinned revision into build/care_fe/build.
# The same files serve every OS, so CI builds them once.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
fe_repo=${CARE_FE_REPO:-$root/../care_fe}
fe_rev=$(cat "$root/frontend/REVISION")
out=$root/build/care_fe

rm -rf "$out" && mkdir -p "$out"
git -c core.autocrlf=false -C "$fe_repo" archive "$fe_rev" | tar -x -C "$out"
cd "$out"
npm ci --no-audit --no-fund
# The launcher serves /runtime-env.js with the API address, so the build's value is only a fallback.
REACT_CARE_API_URL="" npm run build
echo "frontend $fe_rev built in $out/build"
