#!/usr/bin/env python3
"""Check that relative links in Markdown docs point at real files.

Only relative, non-anchor links are checked; http(s)/mailto links and
pure in-page anchors are left alone (no network in CI for this job).
Exits non-zero and lists every broken link.
"""
import re
import sys
from pathlib import Path
from urllib.parse import unquote, urlparse

ROOT = Path(__file__).resolve().parent.parent
LINK = re.compile(r"\[[^\]]*\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)")


def main() -> int:
    broken = []
    for md in sorted(ROOT.rglob("*.md")):
        if ".git" in md.parts:
            continue
        text = md.read_text(encoding="utf-8", errors="replace")
        for target in LINK.findall(text):
            if target.startswith(("#", "mailto:")):
                continue
            parsed = urlparse(target)
            if parsed.scheme or parsed.netloc:
                continue
            path = unquote(parsed.path)
            if not path:
                continue
            if not (md.parent / path).resolve().exists():
                broken.append(f"{md.relative_to(ROOT)}: {target}")
    if broken:
        print("Broken relative Markdown links:")
        print("\n".join(broken))
        return 1
    print("All relative Markdown links resolve.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
