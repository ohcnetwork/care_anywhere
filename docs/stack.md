# CARE Anywhere: the stack and how it runs on each OS

CARE Anywhere packages CARE as a download-and-run app for Linux, macOS and Windows, without
Docker. Each OS gets its own build. Everything CARE needs (Python, Postgres and the rest) ships
inside the download as ordinary programs, and one launcher starts them.

Most of this is still a plan. Each part is marked:

- **Verified:** done and checked, by the CI workflow or by hand.
- **Decided:** chosen, not built yet.
- **Candidate:** the likely choice, still to be proven.
- **Open:** a known problem without a solution yet.

## What runs

The user starts one launcher. It starts six background services, all listening only on
`127.0.0.1`, and opens CARE in the browser.

```mermaid
flowchart LR
    browser[Browser] -->|one URL| proxy[Caddy<br/>web server]
    proxy -->|static files| fe[care_fe build]
    proxy -->|/api| web[Django<br/>CARE API]
    proxy -->|files| s3[S3-compatible<br/>file store]
    web --> pg[(Postgres)]
    web --> redis[(Redis-compatible<br/>cache + queue)]
    worker[Celery worker] --> redis
    beat[Celery beat<br/>scheduler] --> redis
    worker --> pg
    launcher[Launcher] -. starts and stops .-> proxy & web & worker & beat & pg & redis & s3
```

| Part | What it does | What it is | Status |
| --- | --- | --- | --- |
| Launcher | Creates the data folder, generates secrets, starts and stops every service, runs first-run setup, opens the browser | Python script run by the bundled Python, with `start.sh` / `start.command` / `start.bat` to double-click | Decided |
| Python | Runs CARE's backend and Celery | `python-build-standalone`, a relocatable Python 3.13 with dependencies pre-installed | Decided |
| CARE backend | API, admin, report generation | Core at the commit in `patches/core/REVISION`, plus the patches in `patches/core/` | Patch verified |
| PDF engine | Turns report HTML into PDF | `care_fullbleed_pdf` plugin (Rust engine, pip wheels only) instead of WeasyPrint | Verified on Linux, macOS and Windows (CI) |
| Postgres | Database | Portable Postgres binaries, started with `initdb` and `pg_ctl` | Candidate |
| Redis-compatible server | Cache, Celery queue | Valkey on Linux and macOS, Microsoft Garnet on Windows | Candidate |
| S3-compatible server | Uploaded files | SeaweedFS, a single Go binary for all three OSes | Candidate |
| Frontend | CARE's web UI | `care_fe` built once into static files, same on every OS | Decided |
| Web server | Serves the frontend and forwards `/api` and file requests, so the browser sees one URL | Caddy, a single binary | Candidate |

## How CARE is configured

Core reads its settings from environment variables, so the launcher configures everything
without editing core files:

| Setting | Points CARE at |
| --- | --- |
| `DATABASE_URL` | The bundled Postgres |
| `REDIS_URL` | The bundled Redis-compatible server, which also serves as the Celery queue |
| `BUCKET_*`, `FILE_UPLOAD_*`, `FACILITY_S3_*` | The bundled S3-compatible server |
| `JWKS_BASE64`, `DJANGO_SECRET_KEY` | Keys generated once, on first run, and kept in the data folder |
| `ADDITIONAL_PLUGS` | The plugins shipped in the bundle, starting with `care_fullbleed_pdf` |
| `FULLBLEED_FONT_DIRS` | The fonts shipped in the bundle (see Known problems) |

The frontend is built with an empty API URL, so it calls `/api` on the address it was loaded
from. The web server routes those calls to Django.

## First run and every start

On first run the launcher:

1. Creates the data folder (database, uploaded files, keys, logs).
2. Generates the secret key and signing keys.
3. Creates the database with `initdb`.
4. Runs core's setup commands: `migrate`, `sync_permissions_roles` and `sync_valueset`.
5. Creates an admin user and shows its password once.

On every start it starts Postgres, the Redis-compatible server and the S3-compatible server,
waits until they answer, then starts Django, the Celery worker and Celery beat, and finally
the web server. Closing the launcher stops them all.

The data folder lives outside the app folder, so installing a new version doesn't touch the
data.

## Per-OS differences

Everything except these is the same on all three OSes. All of it is planned, not built yet.

| | Linux | macOS | Windows |
| --- | --- | --- | --- |
| Download | `.tar.gz` | `.zip` (later a signed `.app`) | `.zip` (later a signed installer) |
| Start | `start.sh` | `start.command` | `start.bat` |
| Data folder | `~/.local/share/care-anywhere` | `~/Library/Application Support/CARE Anywhere` | `%LOCALAPPDATA%\CARE Anywhere` |
| Django server | Gunicorn, as core uses | Gunicorn, as core uses | Waitress, because Gunicorn doesn't run on Windows |
| Celery worker | Default worker pool | Default worker pool | `--pool=solo`, because the default pool doesn't work on Windows |
| Redis-compatible server | Valkey | Valkey | Garnet, because Redis and Valkey have no official Windows builds |
| File-type detection (`python-magic`) | Works: core's wheel includes `libmagic` | Works: core's wheel includes `libmagic` | `python-magic-bin` 0.4.14 from PyPI, which includes `libmagic`; core starts with it (CI) |
| First-launch warning | None | Gatekeeper warning until the app is signed ($99 a year) | SmartScreen warning until it is signed (about $10 a month) |

Each OS's bundle is built on that OS by GitHub Actions, so no Python packages need
cross-compiling.

## Known problems

- **WeasyPrint needs Pango.** Core imports WeasyPrint at startup, and WeasyPrint loads the Pango
  libraries as soon as it is imported. Pango is hard to bundle on Windows and macOS.
  - Workaround: a temporary core patch makes the import optional, and the fullbleed plugin
    renders PDFs instead.
  - Verified on Linux, macOS and Windows by `scripts/check-pdf-without-weasyprint.py` in CI,
    both with WeasyPrint absent and with it failing as it does when Pango is missing.
  - The matching upstream issue is drafted in `docs/issue-optional-weasyprint.md`, not filed.
- **`python-magic` on Windows.** Core imports `magic` when the file-upload API loads, which
  happens at startup. The `python-magic` wheels core uses include `libmagic` for Linux and macOS
  only.
  - Fix: on Windows, `prepare-core.sh` requests `python-magic-bin==0.4.14` from PyPI instead.
    Its Windows wheel includes `libmagic.dll` and the file-type database, and supports the one
    call core makes (`magic.from_buffer(..., mime=True)`).
  - Verified: core starts on Windows in CI, including the file-upload API that imports
    `magic`. File-type detection itself is not yet exercised.
  - Caveat: its `libmagic` dates from 2017, so a few file types may be detected differently
    than on Linux and macOS.
- **Translations need `gettext`.** Core's compiled translation files (`.mo`) aren't in Git,
  and core's start scripts compile them with `compilemessages` on every start, which needs
  GNU gettext. Instead, the build compiles them once on Linux and ships the results, so no
  user machine needs gettext. Decided.
- **psycopg.** Core installs `psycopg[c]`, which compiles from source. The bundle installs
  `psycopg[binary]` instead, a drop-in replacement with prebuilt wheels. Installs on all three
  OSes in CI; no database connection is tested yet.
- **PDF fonts on macOS and Windows (open).** The fullbleed plugin looks for fonts in
  `/usr/share/fonts` and `/usr/local/share/fonts` by default, which exist only on Linux.
  Elsewhere it falls back to non-embedded base fonts that cannot show non-Latin text (for
  example Malayalam or Hindi). In CI, the same test PDF was 25,314 bytes on Linux (fonts
  embedded) and 997 bytes on macOS and Windows.
  - Fix: ship fonts in the bundle (for example Noto fonts for the languages CARE supports)
    and set `FULLBLEED_FONT_DIRS` to that folder. Shipping fonts is decided; which fonts is
    still open.

## Resources

Packaging adds no extra layer: there is no virtual machine or container runtime, so memory use
is what CARE itself needs (Postgres, Django, Celery). The download size and memory use still
need measuring once the bundle exists.

## Building

All builds run on GitHub Actions runners, one per OS: `ubuntu-latest`, `macos-latest` and
`windows-latest`.

- **Today:** CI prepares the patched core and runs the PDF check on all three
  (`.github/workflows/check.yml`).
- **Planned:** the same workflow downloads each OS's binaries, installs dependencies into the
  bundled Python, adds the frontend build and the launcher, and publishes one download per OS
  as a GitHub Release.
