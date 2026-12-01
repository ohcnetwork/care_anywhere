# CARE Anywhere: the stack and how it runs on each OS

CARE Anywhere packages CARE as a download-and-run app for Linux, macOS and Windows, without
Docker. Each OS gets its own build. Everything CARE needs ships inside the download, and one
launcher starts it.

Status markers below:

- **Verified:** built and checked by CI on Linux, macOS and Windows.
- **Open:** a known gap.

## What runs

The user starts the launcher, a desktop app (`CARE Anywhere.app` on macOS, `care-anywhere.exe`
on Windows, `care-anywhere` on Linux). Its window shows the status dashboard while it starts
CARE's services; **Open CARE** opens CARE in the user's browser. Closing the window stops CARE.
Everything listens only on `127.0.0.1`. With `-headless` there is no window, and the dashboard
is at `http://127.0.0.1:27099`.

```mermaid
flowchart LR
    browser[Browser] -->|:27100| web[CARE web app<br/>in the launcher]
    web -->|/api, /admin, /health| api[CARE API<br/>Django + Waitress]
    browser -->|presigned uploads :27104| s3[File storage<br/>in the launcher]
    api --> pg[(Postgres :27102)]
    api --> redis[(Cache + task queue<br/>in the launcher :27103)]
    api --> s3
    worker[Celery worker] --> redis
    beat[Celery beat] --> redis
    worker --> pg
    dash[Dashboard :27099] -.-> launcher[Launcher]
    launcher -. starts and stops .-> pg & api & worker & beat
```

| Part | What it is | Runs as |
| --- | --- | --- |
| Launcher | Go program (`launcher/`), one binary per OS; its window uses the OS's web view ([webview_go](https://github.com/webview/webview_go): WebKit on macOS, WebView2 on Windows, WebKitGTK on Linux) | The program the user starts |
| Dashboard | Status of every service, logs, sign-in details, Stop button; CARE's palette, font and logo | Inside the launcher, port 27099, shown in its window |
| CARE web app | `care_fe` built once into static files; the launcher serves them and forwards `/api`, `/admin`, `/staticfiles` and `/health` to Django, so the browser sees one address | Inside the launcher, port 27100 |
| Cache and task queue | Redis-compatible server ([miniredis](https://github.com/alicebob/miniredis)) | Inside the launcher, port 27103 |
| File storage | S3-compatible server ([gofakes3](https://github.com/johannesboyne/gofakes3)), files kept in the data folder | Inside the launcher, port 27104 |
| Database | PostgreSQL 17.5 ([zonky](https://github.com/zonkyio/embedded-postgres-binaries) portable binaries) | Separate process, port 27102 |
| CARE API | Core at `patches/core/REVISION` plus `patches/core/`, served by Waitress | Python process, port 27101 |
| Background tasks | Celery worker, `--pool=solo` | Python process |
| Scheduled tasks | Celery beat | Python process |
| Python | `python-build-standalone` 3.13 via `uv`, with dependencies in `app/site-packages` | Used by the three Python processes |
| PDF engine | `care_fullbleed_pdf` plugin instead of WeasyPrint | Inside the CARE API and worker |

Running the cache, task queue, file storage and web server inside the launcher means only
Postgres and Python ship as separate programs.

## How CARE is configured

The launcher passes settings to core as environment variables, so no core files are edited:

| Setting | Value |
| --- | --- |
| `DJANGO_SETTINGS_MODULE` | `config.settings.deployment`, with SSL redirect off (local HTTP) |
| `DATABASE_URL` | Bundled Postgres, `postgres` database, generated password |
| `REDIS_URL`, `CELERY_BROKER_URL` | The launcher's Redis-compatible server |
| `BUCKET_*`, `FILE_UPLOAD_BUCKET`, `FACILITY_S3_BUCKET` | The launcher's S3-compatible server |
| `DJANGO_SECRET_KEY`, `JWKS_BASE64` | Generated on first run, kept in `secrets.json` in the data folder |
| `ADDITIONAL_PLUGS` | `care_fullbleed_pdf` |
| `CSRF_TRUSTED_ORIGINS` | `http://127.0.0.1:27100`, `http://localhost:27100` |

The web app gets its API address at runtime: the launcher serves `/runtime-env.js` (care_fe's
runtime-configuration hook) pointing at the address the page was loaded from.

## First run and every start

On first run the launcher:

1. Creates the data folder and generates the secret key, signing keys, database password and
   admin password.
2. Creates the database with `initdb` (password authentication, UTF-8, no Unix socket).

On every start it starts the cache, task queue and file storage; starts Postgres with `pg_ctl`;
runs `migrate`, `sync_permissions_roles`, `sync_valueset` and creates the `admin` user if
missing; then starts the CARE API, the Celery worker and beat, and finally the web app. Each
step waits for the previous one to be healthy. Closing the window, the dashboard's Stop button
or Ctrl+C stops them in reverse order.

Data folder:

| Linux | macOS | Windows |
| --- | --- | --- |
| `~/.local/share/care-anywhere` | `~/Library/Application Support/CARE Anywhere` | `%LOCALAPPDATA%\CARE Anywhere` |

It holds `postgres/`, `files/`, `logs/`, `secrets.json` and the beat schedule. It lives outside
the app folder, so a new version doesn't touch the data.

## Per-OS differences

| | Linux | macOS | Windows |
| --- | --- | --- | --- |
| Download | `.tar.gz` | `.tar.gz` | `.zip` |
| Start | `./care-anywhere` | `CARE Anywhere.app` | `care-anywhere.exe` (windowed; child processes get no console windows) |
| Window needs | WebKitGTK 4.1 | Built in | WebView2 runtime (built into Windows 11 and most Windows 10) |
| Postgres binaries | zonky `linux-amd64` | zonky `darwin-arm64v8` | zonky `windows-amd64` |
| `python-magic` | Core's wheel, includes `libmagic` | Core's wheel, includes `libmagic` | `python-magic-bin` 0.4.14 from PyPI, includes `libmagic.dll` |
| Stopping child processes | Interrupt signal, then kill after 15 s | Same | Kill (Windows has no interrupt signal for child processes); Postgres stops via `pg_ctl stop` everywhere |
| First-launch warning | None | Gatekeeper blocks unsigned binaries | SmartScreen warns about unsigned programs |

Each OS's bundle is built on that OS by GitHub Actions, so nothing is cross-compiled.

## Known problems

- **WeasyPrint needs Pango.** Core imports WeasyPrint at startup, and WeasyPrint loads Pango
  when imported. A temporary core patch makes the import optional, and the fullbleed plugin
  renders PDFs. Verified. Upstream issue drafted in `docs/issue-optional-weasyprint.md`, not filed.
- **`python-magic` on Windows.** Fixed by `python-magic-bin` (see above). Its `libmagic` dates
  from 2017, so a few file types may be detected differently than on Linux and macOS.
- **Translations.** Core ships only `.po` files and its start scripts compile them with GNU
  gettext. The build compiles them with Babel instead, so no machine needs gettext.
- **psycopg.** The bundle installs `psycopg[binary]` instead of core's `psycopg[c]`. Verified.
- **Cache and queue are in memory (open).** The launcher's Redis-compatible server keeps nothing
  on disk: tasks still queued when CARE stops are lost, and the cache starts empty. Bundling
  Valkey or Redis would fix this at the cost of another binary per OS.
- **File storage doesn't check signatures (open).** The S3-compatible server accepts any
  request. It listens only on `127.0.0.1`, but any program on the machine can read the files,
  as it can read the data folder.
- **Unsigned (open).** macOS Gatekeeper and Windows SmartScreen warn about or block the
  binaries until they are signed (Apple Developer Program $99 a year; Microsoft Trusted
  Signing about $10 a month).
- **PDF fonts on macOS and Windows (open).** The fullbleed plugin looks for fonts in
  `/usr/share/fonts` and `/usr/local/share/fonts`, which exist only on Linux. Elsewhere PDFs use
  non-embedded base fonts that cannot show non-Latin text. Fix: ship fonts in the bundle and set
  `FULLBLEED_FONT_DIRS`.
- **Orphaned processes (open).** If the launcher crashes, its child processes keep running.
  Postgres is reused on the next start; the other processes block their ports until killed.
- **Size.** About 180 MB to download and 540 MB unpacked. Python dependencies are 300 MB of
  that, Postgres 130 MB.

## Building

`.github/workflows/build.yml` runs on every push:

1. **frontend** (Linux): `scripts/build-frontend.sh` builds `care_fe` at `frontend/REVISION`.
2. **bundle** (Linux, macOS, Windows): `scripts/build-bundle.sh` assembles the bundle, then
   `scripts/smoke-test.sh` starts it with a fresh data folder, waits for every service, checks
   the web app, API health, admin sign-in and the Celery worker, takes screenshots and stops it.
   `scripts/window-screenshot.sh` then opens the launcher window and captures it.
3. **release** (pushes to `main`): replaces the `nightly` pre-release with the three bundles.

`.github/workflows/check.yml` separately checks PDF rendering without WeasyPrint.
