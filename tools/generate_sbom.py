#!/usr/bin/env python3
"""Generate a CycloneDX SBOM + build-provenance record for a release.

Stdlib only, deterministic (sorted components, no timestamps except
the caller-supplied ones), and honest about its limits: it lists the
direct/declared dependencies found in server/go.mod and the Android
version catalog, plus the no-dependency Linux/Swift clients. It does
NOT resolve transitive Gradle artifacts (no verification metadata
exists yet -- see docs/DEPENDENCY-UPGRADES.md), so dependency
licences are NOASSERTION rather than invented. The project's own
licence is recorded as the implemented metadata (GPL-3.0-only) with
the only-vs-or-later question explicitly open (README "Licence");
this script does not decide it.

Provenance is a plain JSON record (builder, ref, commit, asset
SHA-256s), not a cryptographic attestation: no signing identity is
configured for this repo, and claiming SLSA provenance without one
would be false. SHA256SUMS in the release covers both files.
"""
import argparse
import hashlib
import json
import re
import sys
import uuid
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent


def go_components():
    text = (ROOT / "server/go.mod").read_text(encoding="utf-8")
    components = []
    for match in re.finditer(
            r"^\s*(?:require\s+)?([\w./-]+)\s+(v[^\s]+)", text, re.M):
        name, version = match.groups()
        if name in ("module", "go"):
            continue
        components.append({
            "type": "library", "name": name, "version": version,
            "purl": f"pkg:golang/{name}@{version}",
            "licenses": [{"license": {"name": "NOASSERTION"}}],
            "properties": [{"name": "agentic:ecosystem", "value": "go"}],
        })
    return components


def android_components():
    text = (ROOT / "android/gradle/libs.versions.toml").read_text(
        encoding="utf-8")
    versions = dict(re.findall(r'^(\w+)\s*=\s*"([^"]+)"', text, re.M))
    components = []
    for match in re.finditer(
            r'group\s*=\s*"([^"]+)",\s*name\s*=\s*"([^"]+)"'
            r'(?:,\s*version\.ref\s*=\s*"([^"]+)")?', text):
        group, name, ref = match.groups()
        version = versions.get(ref, "managed-by-bom") if ref else \
            "managed-by-bom"
        components.append({
            "type": "library", "group": group, "name": name,
            "version": version,
            "purl": f"pkg:maven/{group}/{name}@{version}",
            "licenses": [{"license": {"name": "NOASSERTION"}}],
            "properties": [{"name": "agentic:ecosystem",
                            "value": "android-gradle-catalog"}],
        })
    return components


def build_sbom(version, commit):
    components = sorted(
        go_components() + android_components(),
        key=lambda c: (c.get("group", ""), c["name"], c["version"]))
    return {
        "bomFormat": "CycloneDX",
        "specVersion": "1.5",
        "serialNumber": "urn:uuid:" + str(uuid.uuid5(
            uuid.NAMESPACE_URL,
            f"https://github.com/Maisie-the-cat/agentic/{version}/{commit}")),
        "version": 1,
        "metadata": {
            "component": {
                "type": "application", "name": "agentic",
                "version": version,
                "licenses": [{"license": {"id": "GPL-3.0-only"}}],
                "properties": [
                    {"name": "agentic:licence-note",
                     "value": "Implemented metadata is GPL-3.0-only; "
                              "GPL-3.0-only vs GPL-3.0-or-later is "
                              "Samuel's open decision (README)."},
                    {"name": "agentic:commit", "value": commit},
                    {"name": "agentic:linux-client-dependencies",
                     "value": "none (distro GTK4/libadwaita/PyGObject)"},
                    {"name": "agentic:macos-client-dependencies",
                     "value": "none (SwiftPM, no external packages)"},
                    {"name": "agentic:sbom-limits",
                     "value": "Declared Go modules + Android catalog "
                              "only; transitive Gradle artifacts and "
                              "dependency licences not resolved."},
                ],
            },
            "tools": [{"vendor": "agentic", "name": "generate_sbom.py",
                       "version": "1"}],
        },
        "components": components,
    }


def build_provenance(version, commit, assets, builder):
    digests = {}
    for asset in sorted(assets):
        path = Path(asset)
        digests[path.name] = hashlib.sha256(path.read_bytes()).hexdigest()
    return {
        "format": "agentic-build-provenance/1",
        "note": "Plain record, not a cryptographic attestation; "
                "verify assets against the release SHA256SUMS.",
        "version": version,
        "commit": commit,
        "builder": builder,
        "assets_sha256": digests,
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--output", required=True, help="SBOM path")
    parser.add_argument("--provenance-output")
    parser.add_argument("--builder", default="local")
    parser.add_argument("--asset", action="append", default=[])
    args = parser.parse_args(argv)
    # Outputs must stay inside the working tree: this runs in the
    # release job with signing secrets present, so a stray --output
    # must never overwrite files elsewhere on the runner.
    root = Path.cwd().resolve()
    for value in (args.output, args.provenance_output):
        if value and root not in Path(value).resolve().parents:
            parser.error(f"output path escapes working tree: {value}")
    sbom = build_sbom(args.version, args.commit)
    Path(args.output).write_text(
        json.dumps(sbom, indent=2, sort_keys=True) + "\n",
        encoding="utf-8")
    if args.provenance_output:
        provenance = build_provenance(
            args.version, args.commit, args.asset, args.builder)
        Path(args.provenance_output).write_text(
            json.dumps(provenance, indent=2, sort_keys=True) + "\n",
            encoding="utf-8")
    print(f"SBOM: {len(sbom['components'])} components -> {args.output}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
