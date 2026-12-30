import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).parent))
import generate_sbom


def make_root(test):
    tmp = tempfile.TemporaryDirectory()
    test.addCleanup(tmp.cleanup)
    root = Path(tmp.name)
    (root / "server").mkdir()
    (root / "server/go.mod").write_text(
        "module example.com/x\n\ngo 1.26.0\n\n"
        "require example.com/direct v1.2.3\n\n"
        "require example.com/indirect v0.1.0 // indirect\n")
    (root / "android/gradle").mkdir(parents=True)
    (root / "android/gradle/libs.versions.toml").write_text(
        '[versions]\nagp = "8.7.3"\nlib = "2.0.0"\n'
        '[libraries]\n'
        'a = { group = "g.example", name = "locked", '
        'version.ref = "lib" }\n'
        'b = { group = "g.example", name = "bom-managed" }\n'
        'c = { group = "g.example", name = "unlocked", '
        'version.ref = "lib" }\n'
        '[plugins]\n'
        'android-application = { id = "com.android.application", '
        'version.ref = "agp" }\n')
    (root / "android/app").mkdir(parents=True)
    (root / "android/app/gradle.lockfile").write_text(
        "# generated\n"
        "g.example:locked:2.0.0=debugCompileClasspath\n"
        "g.example:bom-managed:3.1.0=debugRuntimeClasspath\n"
        "g.example:transitive:1.0.0=debugRuntimeClasspath\n"
        "g.example:transitive:0.9.0=kspClasspath\n"
        "empty=androidApis\n")
    return root


class SbomTests(unittest.TestCase):
    def test_lockfile_transitives_and_no_fake_versions(self):
        sbom = generate_sbom.build_sbom("v9.9.9", "abc", make_root(self))
        by_name = {}
        for component in sbom["components"]:
            by_name.setdefault(component["name"], []).append(component)
        # Exact locked version wins; no managed-by-bom purl anywhere.
        self.assertEqual(by_name["bom-managed"][0]["version"], "3.1.0")
        self.assertNotIn("managed-by-bom", json.dumps(sbom))
        # Both transitive versions kept, configs recorded.
        self.assertEqual(
            sorted(c["version"] for c in by_name["transitive"]),
            ["0.9.0", "1.0.0"])
        # Uncovered catalog entry and build plugin still listed.
        self.assertIn("unlocked", by_name)
        self.assertIn("com.android.application.gradle.plugin", by_name)
        # Go direct/indirect distinguished.
        scopes = {c["name"]: [p["value"] for p in c["properties"]
                              if p["name"] == "agentic:go-scope"][0]
                  for c in sbom["components"]
                  if c["name"].startswith("example.com/")}
        self.assertEqual(scopes, {"example.com/direct": "direct",
                                  "example.com/indirect": "indirect"})
        # Unique bom-refs, root dependency list matches components.
        refs = [c["bom-ref"] for c in sbom["components"]]
        self.assertEqual(len(refs), len(set(refs)))
        self.assertEqual(sbom["dependencies"][0]["dependsOn"],
                         sorted(refs))

    def test_out_path_keeps_subdirectory_and_refuses_escape(self):
        root = make_root(self)
        target = generate_sbom.out_path("dist/sbom.json", cwd=root)
        self.assertEqual(target, (root / "dist/sbom.json").resolve())
        self.assertTrue(target.parent.is_dir())
        with self.assertRaises(ValueError):
            generate_sbom.out_path("../outside.json", cwd=root)
        with self.assertRaises(ValueError):
            generate_sbom.out_path("/etc/passwd", cwd=root)

    def test_provenance_rejects_missing_and_duplicate_assets(self):
        root = make_root(self)
        asset = root / "a.bin"
        asset.write_bytes(b"x")
        record = generate_sbom.build_provenance(
            "v1", "abc", [str(asset)], "test")
        self.assertIn("a.bin", record["assets_sha256"])
        with self.assertRaises(ValueError):
            generate_sbom.build_provenance(
                "v1", "abc", [str(root / "missing.bin")], "test")
        other = root / "sub"
        other.mkdir()
        (other / "a.bin").write_bytes(b"y")
        with self.assertRaises(ValueError):
            generate_sbom.build_provenance(
                "v1", "abc", [str(asset), str(other / "a.bin")], "test")


if __name__ == "__main__":
    unittest.main()
