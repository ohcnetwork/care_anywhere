# DRAFT — not filed. File on ohcnetwork/care only if the CARE Portable experiment works out.

## Make WeasyPrint optional so another PDF generator can replace it

### Problem

`GeneratorRegistry` lets a plugin replace the `"pdf"` generator (for example
[care_fullbleed_pdf](https://github.com/egovhealthcare/care_fullbleed_pdf)), but core cannot
start unless WeasyPrint and its native libraries (Pango, GObject, HarfBuzz) load:

- `care/emr/reports/renderer/generators/__init__.py` always imports `weasyprint_generator`.
- `weasyprint_generator.py` imports `weasyprint` at module level. WeasyPrint opens the native
  libraries while it is imported (`weasyprint/text/ffi.py`), raising `OSError` when they are
  missing.
- The package is imported at startup: `EMRConfig.ready()` → `care.emr.reports.context_builder`,
  and the report template API (`care/emr/api/viewsets/report/template.py`) via
  `context_builder.data_points.utils` → `generators.registry`.
- `ReportURLFetcher` (the security-checked resource fetcher) subclasses
  `weasyprint.urls.URLFetcher`, so replacement generators that reuse it also need WeasyPrint.

Pango is easy to get on Linux containers but hard to bundle on Windows and macOS, which blocks
native (non-Docker) packaging of CARE.

### Reproduction

Core revision `ddfd840dbe314b4e53d2a719d2138324d970634b`, Python 3.13, core dependencies installed
without `weasyprint` (or with it installed but Pango missing):

```
DJANGO_SETTINGS_MODULE=config.settings.base python -c "import django; django.setup(); \
  from django.urls import get_resolver; get_resolver().url_patterns"
```

Actual: `ModuleNotFoundError: No module named 'weasyprint'`, or
`OSError: cannot load library 'pango-1.0-0'`.
Expected: core starts. WeasyPrint rendering is unavailable and another registered `"pdf"`
generator is used.

### Proposed change

Tested as a temporary patch:
[`patches/core/0001-optional-weasyprint.patch`](../patches/core/0001-optional-weasyprint.patch)

1. Wrap the WeasyPrint imports in `try/except (ImportError, OSError)`.
2. On failure, take `URLFetcher`, `URLFetcherResponse` and `iri_to_uri` from a small stdlib
   fallback (`generators/url_fetcher.py`, data: and https: only, matching what
   `ReportURLFetcher` allows). `ReportURLFetcher`'s origin, size and type checks are unchanged.
3. Skip registering the WeasyPrint `"pdf"` generator and log a warning; `generate()` raises a
   clear "WeasyPrint is unavailable" error if called anyway.

When WeasyPrint loads, behaviour is unchanged (`URLFetcher` still comes from `weasyprint.urls`).

A cleaner long-term option: move `ReportURLFetcher` to a WeasyPrint-independent module so
generators do not depend on WeasyPrint's fetcher at all.

### Verification

`scripts/check-pdf-without-weasyprint.py` in CARE Portable:

| Core | WeasyPrint | Result |
| --- | --- | --- |
| unpatched | absent | `ModuleNotFoundError: No module named 'weasyprint'` |
| unpatched | fails like missing Pango | `OSError: cannot load library pango-1.0-0` |
| patched | absent | starts; `FullbleedGenerator` renders a PDF; fetcher checks hold |
| patched | fails like missing Pango | same as above |
| patched | installed and working | `WeasyPrintGenerator` registered and renders, as before |

Not yet run: core's own test suite against the patch.
