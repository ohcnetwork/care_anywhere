#!/bin/sh
# Build the CARE Anywhere bundle for the OS this runs on, into dist/.
# Needs: git, uv, go, and the frontend from scripts/build-frontend.sh.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root"

case "$(uname -s)" in
  Linux*) os=linux pg=x86_64-unknown-linux-gnu ;;
  Darwin*) os=macos pg=aarch64-apple-darwin ;;
  MINGW*|MSYS*|CYGWIN*) os=windows pg=x86_64-pc-windows-msvc ;;
  *) echo "unsupported OS: $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=x64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) arch=$(uname -m) ;;
esac
pg_version=17.5.0
name=care-anywhere-$os-$arch
out=$root/dist/$name
frontend=${FRONTEND_DIST:-$root/build/care_fe/build}
host_py() { uv run --no-project --python 3.13 python "$@"; }

[ -f "$frontend/index.html" ] || { echo "frontend build missing at $frontend (run scripts/build-frontend.sh)" >&2; exit 1; }
[ -d "$out" ] && chmod -R u+w "$out" # smoke-test.sh leaves bundles read-only
rm -rf "$out" && mkdir -p "$out/app"

echo "== core"
./scripts/prepare-core.sh
cp -R build/core "$out/app/core"
# Core's deployment settings read jwks.b64.txt (and create it if missing) even when JWKS_BASE64
# is set, which fails in a read-only app. The launcher always sets JWKS_BASE64; this placeholder
# only stops the write, and isn't a key, so CARE fails instead of using it if the variable is lost.
printf 'unused: CARE Anywhere passes the signing keys in JWKS_BASE64\n' > "$out/app/core/jwks.b64.txt"
# Compiled translations: core ships only .po files. Babel avoids needing GNU gettext.
uv run --no-project --python 3.13 --with babel pybabel compile -d "$out/app/core/locale" -D django

echo "== python"
uv python install 3.13 --install-dir build/pythons
py_dir=$(ls -d build/pythons/cpython-3.13*/ | head -1)
cp -R "$py_dir" "$out/python"
if [ "$os" = windows ]; then py=$out/python/python.exe; else py=$out/python/bin/python3; fi
uv pip install --python "$py" --target "$out/app/site-packages" -r build/requirements.txt waitress \
  --find-links https://github.com/ohcnetwork/python-magic-bin/releases/expanded_assets/v0.1 \
  "care_fullbleed_pdf @ git+https://github.com/egovhealthcare/care_fullbleed_pdf.git@64d0edb"
rm -rf "$out/app/site-packages/bin"

echo "== static files"
# Base settings: deployment settings would write a signing key into the bundle.
# ":" also on Windows: Git Bash converts POSIX path lists for native programs.
(cd "$out/app/core" && PYTHONPATH="$out/app/core:$out/app/site-packages" \
  DJANGO_SETTINGS_MODULE=config.settings.base DJANGO_SECRET_KEY=build DATABASE_URL=postgres://u:p@localhost/care \
  "$py" manage.py collectstatic --noinput -v 0)
"$py" -m compileall -q -j 0 "$out/app" >/dev/null || true

echo "== postgres $pg_version ($pg)"
# theseus-rs builds: full, relocatable PostgreSQL with client tools such as pg_dump for backups.
tgz=build/postgresql-$pg_version-$pg.tar.gz
[ -f "$tgz" ] || curl -fsSL -o "$tgz" \
  "https://github.com/theseus-rs/postgresql-binaries/releases/download/$pg_version/postgresql-$pg_version-$pg.tar.gz"
rm -rf build/pg && mkdir -p build/pg
host_py -c "import sys, tarfile; tarfile.open(sys.argv[1]).extractall(sys.argv[2], filter='tar')" "$tgz" build/pg
if [ "$os" = linux ]; then
  # theseus' Linux server needs system libraries some distributions no longer ship (libxml2.so.2),
  # so the server comes from zonky's self-contained build. pg_dump and libpq come from theseus;
  # they need only OpenSSL 3, Kerberos GSSAPI, zstd, lz4 and zlib from the system.
  jar=build/postgres-linux-amd64-$pg_version.jar
  [ -f "$jar" ] || curl -fsSL -o "$jar" \
    "https://repo1.maven.org/maven2/io/zonky/test/postgres/embedded-postgres-binaries-linux-amd64/$pg_version/embedded-postgres-binaries-linux-amd64-$pg_version.jar"
  rm -rf build/zonky && mkdir -p build/zonky "$out/postgres/tools/bin" "$out/postgres/tools/lib"
  host_py -m zipfile -e "$jar" build/zonky
  host_py -c "import sys, tarfile; tarfile.open(sys.argv[1]).extractall(sys.argv[2], filter='tar')" build/zonky/postgres-*.txz "$out/postgres"
  theseus=build/pg/postgresql-$pg_version-$pg
  cp "$theseus/bin/pg_dump" "$theseus/bin/pg_restore" "$out/postgres/tools/bin/"
  cp -P "$theseus"/lib/libpq.so* "$out/postgres/tools/lib/"
else
  mv build/pg/postgresql-$pg_version-$pg "$out/postgres"
fi

echo "== frontend"
cp -R "$frontend" "$out/app/web"

echo "== launcher"
# The launcher shows its window through the OS's web view, which needs cgo.
ldflags="-s -w"
case $os in
  windows) launcher=care-anywhere.exe; ldflags="$ldflags -H windowsgui" ;;
  linux)
    launcher=care-anywhere
    # webview_go asks pkg-config for WebKitGTK 4.0; current distributions ship the API-compatible 4.1.
    mkdir -p build/pkgconfig
    printf 'Name: webkit2gtk-4.0\nDescription: alias\nVersion: 2.0\nRequires: webkit2gtk-4.1\n' > build/pkgconfig/webkit2gtk-4.0.pc
    export PKG_CONFIG_PATH="$root/build/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}" ;;
  *) launcher=care-anywhere ;;
esac
(cd launcher && CGO_ENABLED=1 go build -trimpath -ldflags "$ldflags" -o "$out/$launcher" .)
cp LICENSE "$out/"

if [ "$os" = macos ]; then
  # A double-clickable app: the launcher in Contents/MacOS, everything else in Contents/Resources.
  app="$out/CARE Anywhere.app"
  mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
  mv "$out/$launcher" "$app/Contents/MacOS/"
  mv "$out/python" "$out/postgres" "$out/app" "$out/LICENSE" "$app/Contents/Resources/"
  iconset=build/CARE.iconset && rm -rf "$iconset" && mkdir -p "$iconset"
  for size in 16 32 128 256 512; do
    sips -z $size $size assets/icon.png --out "$iconset/icon_${size}x${size}.png" >/dev/null
    sips -z $((size * 2)) $((size * 2)) assets/icon.png --out "$iconset/icon_${size}x${size}@2x.png" >/dev/null
  done
  iconutil -c icns "$iconset" -o "$app/Contents/Resources/CARE.icns"
  cat > "$app/Contents/Info.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>CARE Anywhere</string>
  <key>CFBundleDisplayName</key><string>CARE Anywhere</string>
  <key>CFBundleIdentifier</key><string>network.ohc.care-anywhere</string>
  <key>CFBundleExecutable</key><string>care-anywhere</string>
  <key>CFBundleIconFile</key><string>CARE</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>0.1.0</string>
  <key>LSMinimumSystemVersion</key><string>12.0</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSLocalNetworkUsageDescription</key><string>Other devices on this network open CARE through this computer.</string>
</dict>
</plist>
PLIST
  # Sign the whole app (ad hoc: there's no Developer ID). An app whose bundle isn't signed as a
  # whole is reported as "damaged" by Gatekeeper.
  codesign --force --deep --sign - "$app"
  codesign --verify --deep --strict "$app"
fi

echo "== archive"
cd "$root/dist"
if [ "$os" = windows ]; then
  rm -f "$name.zip" && host_py -m zipfile -c "$name.zip" "$name"
  echo "built dist/$name.zip"
elif [ "$os" = macos ]; then
  # A disk image with just the app and a shortcut to drag it into Applications.
  stage=$root/build/dmg && rm -rf "$stage" && mkdir -p "$stage"
  cp -R "$out/CARE Anywhere.app" "$stage/"
  ln -s /Applications "$stage/Applications"
  rm -f "$name.dmg"
  hdiutil create -volname "CARE Anywhere" -srcfolder "$stage" -fs HFS+ -format UDZO -ov "$name.dmg" >/dev/null
  echo "built dist/$name.dmg"
else
  tar -czf "$name.tar.gz" "$name"
  echo "built dist/$name.tar.gz"
fi
