#!/usr/bin/env python3
"""Check Markdown docs and CI pinning invariants.

Markdown: relative links (inline, image, reference-style and
angle-bracket destinations) must resolve to a file inside the repo,
and #anchors must match a heading in the target file (GitHub slug
rules, including -1/-2 duplicate suffixes). External links are not
fetched (no network in the docs CI job), so their liveness is NOT
checked -- that limit is deliberate and stated here.

CI invariants (the pinning holes a docs-only review kept missing):
every `uses:` in .github/workflows and .github/actions (.yml and
.yaml) must be a local path or pinned to a full 40-hex commit SHA,
no job may use a floating *-latest runner label, the release
workflow must not gain a workflow_dispatch trigger (a
dispatch-supplied tag flowing into the gate checkouts is the
cache-poisoning vector release.yml documents), Android signing
secrets may only be referenced from ci.yml/release.yml, and a
workflow using actions/attest must declare the id-token and
attestations write permissions it needs.
"""
import re
import sys
from pathlib import Path
from urllib.parse import unquote, urlparse

ROOT = Path(__file__).resolve().parent.parent
def link_targets(text):
    """Linear scan for inline/image and reference link destinations.

    Deliberately not regex: nested-quantifier link patterns are a
    backtracking hazard on hostile Markdown (Sonar S8786).
    """
    targets = []
    i = 0
    while True:
        j = text.find("](", i)
        if j < 0:
            break
        k = j + 2
        if k < len(text) and text[k] == "<":
            end = text.find(">", k)
            if end > k:
                targets.append(text[k:end + 1])
            i = k + 1
        else:
            end = k
            while end < len(text) and not text[end].isspace() \
                    and text[end] != ")":
                end += 1
            if end > k:
                targets.append(text[k:end])
            i = end
    for line in text.splitlines():
        stripped = line.lstrip()
        if stripped.startswith("[") and "]:" in stripped:
            rest = stripped.split("]:", 1)[1].strip()
            if rest:
                targets.append(rest.split()[0])
    return targets

def headings(text):
    found = []
    for line in text.splitlines():
        stripped = line.lstrip()
        hashes = len(stripped) - len(stripped.lstrip("#"))
        if 1 <= hashes <= 6 and stripped[hashes:hashes + 1].isspace():
            found.append(stripped[hashes:].strip().rstrip("#").strip())
    return found

def yaml_values(text, key):
    """Values of simple `key: value` lines (linear, no regex)."""
    values = []
    for line in text.splitlines():
        stripped = line.strip().lstrip("-").strip()
        if stripped.startswith(key + ":"):
            rest = stripped[len(key) + 1:].strip()
            if rest:
                values.append(rest.split()[0].strip("\"'"))
    return values



def slug(heading):
    text = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", heading)
    text = re.sub(r"[`*_~]", "", text).strip().lower()
    text = re.sub(r"[^\w\s-]", "", text, flags=re.UNICODE)
    return re.sub(r"\s+", "-", text)


def anchors_of(path, cache={}):
    if path not in cache:
        seen, anchors = {}, set()
        text = re.sub(r"```.*?```", "",
                      path.read_text(encoding="utf-8", errors="replace"),
                      flags=re.S)
        for heading in headings(text):
            base = slug(heading)
            count = seen.get(base, 0)
            seen[base] = count + 1
            anchors.add(base if count == 0 else f"{base}-{count}")
        cache[path] = anchors
    return cache[path]


def check_markdown(root=ROOT):
    problems = []
    for md in sorted(root.rglob("*.md")):
        if ".git" in md.parts:
            continue
        text = md.read_text(encoding="utf-8", errors="replace")
        # Fenced code blocks contain example links/paths, not links.
        text = re.sub(r"```.*?```", "", text, flags=re.S)
        targets = link_targets(text)
        for raw in targets:
            target = raw[1:-1] if raw.startswith("<") else raw
            if target.startswith("mailto:"):
                continue
            parsed = urlparse(target)
            if parsed.scheme or parsed.netloc:
                continue
            path_part = unquote(parsed.path)
            dest = md if not path_part else (md.parent / path_part)
            try:
                resolved = dest.resolve()
                resolved.relative_to(root.resolve())
            except (ValueError, RuntimeError):
                problems.append(
                    f"{md.relative_to(root)}: {target} escapes the repo")
                continue
            if not resolved.exists():
                problems.append(f"{md.relative_to(root)}: {target}")
                continue
            if parsed.fragment and resolved.suffix == ".md":
                if unquote(parsed.fragment) not in anchors_of(resolved):
                    problems.append(
                        f"{md.relative_to(root)}: {target} "
                        "(no such heading anchor)")
    return problems


def check_ci_pinning(root=ROOT):
    problems = []
    files = []
    for pattern in ("*.yml", "*.yaml"):
        files += sorted((root / ".github" / "workflows").rglob(pattern))
        files += sorted((root / ".github" / "actions").rglob(pattern))
    for workflow in files:
        text = workflow.read_text(encoding="utf-8", errors="replace")
        rel = workflow.relative_to(root)
        for uses in yaml_values(text, "uses"):
            if uses.startswith("./"):
                continue
            if not re.fullmatch(r"[\w.-]+/[\w./-]+@[0-9a-f]{40}", uses):
                problems.append(f"{rel}: unpinned uses: {uses}")
        for runner in yaml_values(text, "runs-on"):
            if runner.endswith("-latest"):
                problems.append(
                    f"{rel}: floating runner {runner} "
                    "(pin an OS version)")
        if workflow.name == "release.yml" \
                and re.search(r"^\s*workflow_dispatch\s*:", text, re.M):
            problems.append(
                f"{rel}: workflow_dispatch on the release workflow "
                "reintroduces the dispatch-supplied-tag "
                "cache-poisoning vector (see release.yml header)")
        if workflow.name == "release.yml":
            # download-artifact without a pattern fetches every
            # artifact in the run, including gate-CI artifacts
            # built at default versions (v0.2.0 shipped stray
            # agentic-linux_0.1.0_* files that way).
            lines = text.splitlines()
            for i, line in enumerate(lines):
                if "actions/download-artifact@" in line and not any(
                        "pattern:" in later
                        for later in lines[i:i + 8]):
                    problems.append(
                        f"{rel}: download-artifact without a "
                        "pattern would fetch gate-CI artifacts "
                        "into the release")
        if workflow.name not in ("ci.yml", "release.yml") \
                and "secrets.ANDROID_" in text:
            problems.append(
                f"{rel}: Android signing secrets referenced outside "
                "ci.yml/release.yml")
        if "actions/attest@" in text:
            for permission in ("id-token: write",
                               "attestations: write"):
                if permission not in text:
                    problems.append(
                        f"{rel}: actions/attest used without "
                        f"`{permission}` permission")
    return problems


def main() -> int:
    problems = check_markdown() + check_ci_pinning()
    if problems:
        print("Docs/CI check failures:")
        print("\n".join(problems))
        return 1
    print("All relative Markdown links/anchors resolve; "
          "CI actions/runners pinned, release-gate invariants hold.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
