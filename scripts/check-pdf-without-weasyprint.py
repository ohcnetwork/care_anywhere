"""Check that core starts and renders PDFs through care_fullbleed_pdf without WeasyPrint.

Usage: python check-pdf-without-weasyprint.py <core-dir> [--broken-weasyprint]

Run it with a Python that has core's dependencies and care_fullbleed_pdf installed.
--broken-weasyprint puts a fake weasyprint on the path that fails on import the way
WeasyPrint does when Pango is missing (OSError), instead of relying on it being absent.
"""

import json
import os
import sys
import tempfile
from pathlib import Path

core = Path(sys.argv[1]).resolve()
sys.path.insert(0, str(core))
if "--broken-weasyprint" in sys.argv:
    fake = Path(tempfile.mkdtemp()) / "weasyprint"
    fake.mkdir()
    (fake / "__init__.py").write_text("raise OSError('cannot load library pango-1.0-0')\n")
    sys.path.insert(0, str(fake.parent))

os.chdir(core)
os.environ.setdefault("DJANGO_SETTINGS_MODULE", "config.settings.base")
os.environ["ADDITIONAL_PLUGS"] = json.dumps(
    [{"name": "care_fullbleed_pdf", "package_name": "care_fullbleed_pdf"}]
)

import django  # noqa: E402

django.setup()

from django.conf import settings  # noqa: E402
from django.urls import get_resolver  # noqa: E402

get_resolver(settings.ROOT_URLCONF).url_patterns  # loads the report template API

from care.emr.reports.renderer.generators import GeneratorRegistry  # noqa: E402
from care.emr.reports.renderer.generators.weasyprint_generator import (  # noqa: E402
    ReportURLFetcher,
    WeasyPrintGenerator,
)

assert "weasyprint" not in sys.modules or sys.modules["weasyprint"] is None
generator = GeneratorRegistry.get("pdf")
assert generator.__name__ == "FullbleedGenerator", generator

pdf = generator().generate("<h1>CARE Anywhere</h1><p>Rendered without WeasyPrint.</p>")
assert pdf.startswith(b"%PDF"), pdf[:20]

assert ReportURLFetcher().fetch("data:text/plain,ok").read() == b"ok"
for url in ("https://example.invalid/logo.png", "http://example.com/a.png", "file:///etc/passwd"):
    try:
        ReportURLFetcher().fetch(url)
    except ValueError:
        pass
    else:
        raise AssertionError(f"fetch allowed {url}")

try:
    WeasyPrintGenerator().generate("<p>x</p>")
except Exception as e:  # noqa: BLE001
    assert "WeasyPrint is unavailable" in str(e), e
else:
    raise AssertionError("WeasyPrint generator rendered without WeasyPrint")

print(f"ok: {generator.__name__} rendered {len(pdf)} bytes; fetcher checks hold")
