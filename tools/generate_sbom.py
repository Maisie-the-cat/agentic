#!/usr/bin/env python3
"""Generate a CycloneDX SBOM + build-provenance record for a release.

Stdlib only, deterministic (sorted components, no timestamps except
the caller-supplied ones), and honest about its limits:

- Go: every module in server/go.mod, direct and indirect.
- Android: the transitive artifacts resolved in the committed
  Gradle lockfiles (android/app/gradle.lockfile and
  android/wear/gradle.lockfile), which carry exact versions, plus
  any catalog-declared dependency the lockfiles do not cover.
  The lockfiles only cover the debug configurations that were
  resolved when they were generated -- release configurations are
  not locked and there is no gradle/verification-metadata.xml yet
  (docs/DEPENDENCY-UPGRADES.md) -- so a release-only transitive
  artifact can still be missing here, and that limit is stated in
  the SBOM itself.
- Dependency licences are NOASSERTION: neither go.mod nor the
  Gradle lockfiles carry licence metadata, and inventing one per
  artifact would be false. The project's own licence is recorded
  as the implemented metadata (GPL-3.0-only) with the
  only-vs-or-later question explicitly open (README "Licence");
  this script does not decide it.

The provenance file is a plain JSON record (builder, ref, commit,
asset SHA-256s). The cryptographic attestation is separate:
release.yml runs actions/attest (Sigstore-signed SLSA provenance
and an SBOM attestation) over the same assets. This file stays as
the human-readable record inside SHA256SUMS.
"""
import argparse
import hashlib
import json
import re
import sys
import uuid
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
LOCKFILES = ("android/app/gradle.lockfile",
             "android/wear/gradle.lockfile")


def _component(group, name, version, purl, ecosystem, extra=()):
    properties = [{"name": "agentic:ecosystem", "value": ecosystem}]
    properties.extend({"name": k, "value": v} for k, v in extra)
    component = {
        "type": "library",
        "name": name,
        "version": version,
        "bom-ref": purl,
        "purl": purl,
        "licenses": [{"license": {"name": "NOASSERTION"}}],
        "properties": properties,
    }
    if group:
        component["group"] = group
    return component


def go_components(root=ROOT):
    text = (root / "server/go.mod").read_text(encoding="utf-8")
    components = []
    for match in re.finditer(
            r"^\s*(?:require\s+)?([\w./-]+)\s+(v[^\s]+)(.*)$",
            text, re.M):
        name, version, rest = match.groups()
        if name in ("module", "go", "toolchain"):
            continue
        scope = "indirect" if "// indirect" in rest else "direct"
        components.append(_component(
            "", name, version, f"pkg:golang/{name}@{version}", "go",
            [("agentic:go-scope", scope)]))
    return components


def lockfile_components(root=ROOT):
    """Transitive artifacts from the committed Gradle lockfiles.

    Each line is group:name:version=config1,config2,... (plus an
    `empty=` line). The same artifact can appear at two versions
    for different classpaths; both are kept, with the
    configurations recorded so the debug-only coverage is visible
    rather than implied complete.
    """
    found = {}
    for relative in LOCKFILES:
        path = root / relative
        if not path.exists():
            continue
        for line in path.read_text(encoding="utf-8").splitlines():
            line = line.strip()
            if not line or line.startswith("#") \
                    or line.startswith("empty="):
                continue
            coordinate, _, configs = line.partition("=")
            parts = coordinate.split(":")
            if len(parts) != 3:
                continue
            group, name, version = parts
            key = (group, name, version)
            entry = found.setdefault(key, {"configs": set(),
                                           "modules": set()})
            entry["configs"].update(
                c for c in configs.split(",") if c)
            entry["modules"].add(relative)
    components = []
    for (group, name, version), entry in sorted(found.items()):
        components.append(_component(
            group, name, version,
            f"pkg:maven/{group}/{name}@{version}",
            "android-gradle-lockfile",
            [("agentic:lockfile-modules",
              ",".join(sorted(entry["modules"]))),
             ("agentic:lockfile-configurations",
              ",".join(sorted(entry["configs"])))]))
    return components


def catalog_components(root=ROOT, covered=()):
    """Catalog declarations the lockfiles do not already cover.

    BOM-managed entries have no version in the catalog; when the
    lockfile resolves them the exact version is already listed, so
    only uncovered entries with a real version are added -- never a
    fabricated "managed-by-bom" version in a purl. Build plugins
    (AGP/Kotlin/KSP) are included and labelled as such.
    """
    text = (root / "android/gradle/libs.versions.toml").read_text(
        encoding="utf-8")
    versions = dict(re.findall(r'^(\w+)\s*=\s*"([^"]+)"', text, re.M))
    covered = {(c.get("group", ""), c["name"]) for c in covered}
    components = []
    for match in re.finditer(
            r'group\s*=\s*"([^"]+)",\s*name\s*=\s*"([^"]+)"'
            r'(?:,\s*version\.ref\s*=\s*"([^"]+)")?', text):
        group, name, ref = match.groups()
        if (group, name) in covered or not ref \
                or ref not in versions:
            continue
        version = versions[ref]
        components.append(_component(
            group, name, version,
            f"pkg:maven/{group}/{name}@{version}",
            "android-gradle-catalog"))
    for match in re.finditer(
            r'^[\w-]+\s*=\s*\{\s*id\s*=\s*"([^"]+)"'
            r',\s*version\.ref\s*=\s*"([^"]+)"', text, re.M):
        plugin_id, ref = match.groups()
        if ref not in versions:
            continue
        version = versions[ref]
        # Gradle plugin marker artifact coordinates.
        group, name = plugin_id, f"{plugin_id}.gradle.plugin"
        if (group, name) in covered:
            continue
        components.append(_component(
            group, name, version,
            f"pkg:maven/{group}/{name}@{version}",
            "android-gradle-plugin",
            [("agentic:role", "build-plugin")]))
    return components


def build_sbom(version, commit, root=ROOT):
    locked = lockfile_components(root)
    components = sorted(
        go_components(root) + locked
        + catalog_components(root, covered=locked),
        key=lambda c: (c.get("group", ""), c["name"], c["version"]))
    # bom-ref must be unique; the same purl from two sources would
    # have been de-duplicated above, but fail loudly if not.
    refs = [c["bom-ref"] for c in components]
    if len(refs) != len(set(refs)):
        raise ValueError("duplicate component bom-ref in SBOM")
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
                "version": version, "bom-ref": "agentic",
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
                     "value": "Go modules from server/go.mod (direct "
                              "and indirect) and Android artifacts "
                              "from the committed Gradle lockfiles, "
                              "which cover debug configurations "
                              "only: release configurations are not "
                              "locked and no verification-metadata "
                              "exists yet, so release-only "
                              "transitives may be missing. "
                              "Dependency licences are NOASSERTION "
                              "(no licence metadata in go.mod or "
                              "the lockfiles)."},
                ],
            },
            "tools": [{"vendor": "agentic", "name": "generate_sbom.py",
                       "version": "2"}],
        },
        "components": components,
        "dependencies": [{
            "ref": "agentic",
            "dependsOn": sorted(refs),
        }],
    }


def build_provenance(version, commit, assets, builder):
    digests = {}
    for asset in sorted(assets):
        path = Path(asset)
        if not path.is_file():
            raise ValueError(f"asset not found: {asset}")
        if path.name in digests:
            raise ValueError(f"duplicate asset basename: {path.name}")
        digests[path.name] = hashlib.sha256(
            path.read_bytes()).hexdigest()
    return {
        "format": "agentic-build-provenance/1",
        "note": "Plain human-readable record, not itself a "
                "cryptographic attestation. release.yml also "
                "publishes Sigstore-signed GitHub attestations "
                "(actions/attest: SLSA provenance + SBOM) for "
                "these assets; verify with "
                "`gh attestation verify <file> --repo "
                "Maisie-the-cat/agentic` and against SHA256SUMS.",
        "version": version,
        "commit": commit,
        "builder": builder,
        "assets_sha256": digests,
    }


def out_path(value, cwd=None):
    """Resolve an output path, refusing to escape the working tree.

    The release job passes dist/... paths and expects the files
    there (inside SHA256SUMS and the release upload); writing only
    the basename into the repo root silently dropped them from
    both. Parent directories are created; anything resolving
    outside the current directory is refused.
    """
    root = (cwd or Path.cwd()).resolve()
    target = (root / value).resolve()
    try:
        target.relative_to(root)
    except ValueError:
        raise ValueError(
            f"output path escapes the working tree: {value}")
    target.parent.mkdir(parents=True, exist_ok=True)
    return target


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True)
    parser.add_argument("--commit", required=True)
    parser.add_argument("--output", required=True, help="SBOM path")
    parser.add_argument("--provenance-output")
    parser.add_argument("--builder", default="local")
    parser.add_argument("--asset", action="append", default=[])
    args = parser.parse_args(argv)
    try:
        sbom = build_sbom(args.version, args.commit)
        out_path(args.output).write_text(
            json.dumps(sbom, indent=2, sort_keys=True) + "\n",
            encoding="utf-8")
        if args.provenance_output:
            provenance = build_provenance(
                args.version, args.commit, args.asset, args.builder)
            out_path(args.provenance_output).write_text(
                json.dumps(provenance, indent=2, sort_keys=True) + "\n",
                encoding="utf-8")
    except ValueError as error:
        print(f"::error::{error}", file=sys.stderr)
        return 1
    print(f"SBOM: {len(sbom['components'])} components -> {args.output}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
