# CARE Anywhere

Experiment: a lightweight, download-and-run build of [CARE](https://github.com/ohcnetwork/care)
for Windows, Linux and macOS. No Docker. Self-contained Python, Postgres, a Redis-compatible
server and an S3-compatible server, started by one launcher. Each OS gets its own build;
a Windows build does not run on macOS or Linux.

Status: early. Only the PDF engine question is worked out so far.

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
WeasyPrint, with `psycopg[binary]` instead of the compiled `psycopg[c]`.
