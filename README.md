# CARE Anywhere

> [!WARNING]
> **This is an experiment, nothing more.** It is not an official CARE release, not supported,
> and not ready for any use. Do not use it with real patient data or in clinical settings.
> It may change completely or be abandoned. For CARE itself, see
> [ohcnetwork/care](https://github.com/ohcnetwork/care).

The experiment asks one question: can [CARE](https://github.com/ohcnetwork/care) be packaged
as a lightweight, download-and-run app for Windows, Linux and macOS, without Docker? The idea
is self-contained Python, Postgres, a Redis-compatible server and an S3-compatible server,
started by one launcher. Each OS would get its own build; a Windows build would not run on
macOS or Linux.

**Status:** there is no app to download. So far the repo only shows that CARE can start and
render PDFs without WeasyPrint's native libraries, checked by CI on Linux, macOS and Windows. See [docs/stack.md](docs/stack.md) for the
planned stack and how it would run on each OS.

## PDF without native libraries

Core renders PDFs with WeasyPrint, which needs Pango/GTK libraries that are hard to bundle on
Windows and macOS. CARE Anywhere uses the
[care_fullbleed_pdf](https://github.com/egovhealthcare/care_fullbleed_pdf) plugin (Rust engine,
pip wheels only) instead.

Core still imports WeasyPrint at startup, so a **temporary core patch** makes that import
optional: [`patches/core/0001-optional-weasyprint.patch`](patches/core/0001-optional-weasyprint.patch).
It is applied to an exported copy of core, never to the `../care` checkout. The matching
upstream issue is drafted, not filed: [`docs/issue-optional-weasyprint.md`](docs/issue-optional-weasyprint.md).

## Layout

| Path | Purpose |
| --- | --- |
| `patches/core/REVISION` | Core commit the patches apply to |
| `patches/core/*.patch` | Temporary core changes, applied in order |
| `scripts/prepare-core.sh` | Exports that core revision to `build/core`, applies the patches, writes `build/requirements.txt` |
| `scripts/check-pdf-without-weasyprint.py` | Checks core starts and renders PDFs via fullbleed without WeasyPrint |
| `.github/workflows/check.yml` | Runs the check on Linux, macOS and Windows on every push |
| `docs/` | Notes and drafts |
| `build/` | Generated; ignored |

## Try it

```bash
scripts/prepare-core.sh
uv venv --python 3.13 build/.venv
uv pip install --python build/.venv/bin/python -r build/requirements.txt \
  --find-links https://github.com/ohcnetwork/python-magic-bin/releases/expanded_assets/v0.1 \
  "care_fullbleed_pdf @ git+https://github.com/egovhealthcare/care_fullbleed_pdf.git@64d0edb"
DJANGO_SECRET_KEY=x DATABASE_URL=postgres://u:p@localhost/care \
  build/.venv/bin/python scripts/check-pdf-without-weasyprint.py build/core
```

`prepare-core.sh` also writes `build/requirements.txt`: core's locked dependencies minus
WeasyPrint, with `psycopg[binary]` instead of the compiled `psycopg[c]`, and on Windows
`python-magic-bin` instead of `python-magic` (it includes the `libmagic` DLL). On Windows, use
`build/.venv/Scripts/python.exe` in place of `build/.venv/bin/python`.

## License

[MIT](LICENSE). The core patch modifies [CARE](https://github.com/ohcnetwork/care), which is
also MIT-licensed.
