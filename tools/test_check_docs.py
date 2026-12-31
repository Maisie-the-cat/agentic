import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).parent))
import check_docs


class CheckDocsTests(unittest.TestCase):
    def make(self, files):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        for name, content in files.items():
            path = root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content)
        return root

    def test_anchor_and_reference_and_angle_links(self):
        root = self.make({
            "README.md": "# Title\n\n[go](docs/a.md#hello-world) "
                         "[ref][r] [angle](<docs/a.md>)\n\n"
                         "[r]: docs/a.md\n",
            "docs/a.md": "# Hello World\n",
        })
        self.assertEqual(check_docs.check_markdown(root), [])

    def test_broken_anchor_and_escape(self):
        root = self.make({
            "README.md": "[x](a.md#nope) [y](../outside.md)\n",
            "a.md": "# Real\n",
        })
        problems = check_docs.check_markdown(root)
        self.assertEqual(len(problems), 2)

    def test_ci_pinning(self):
        root = self.make({
            ".github/workflows/ci.yml":
                "jobs:\n  a:\n    runs-on: ubuntu-latest\n"
                "    steps:\n      - uses: actions/checkout@v4\n"
                "      - uses: ./.github/actions/local\n",
        })
        self.assertEqual(len(check_docs.check_ci_pinning(root)), 2)


    def test_release_gate_invariants(self):
        root = self.make({
            ".github/workflows/release.yml":
                "on:\n  workflow_dispatch:\n"
                "jobs:\n  a:\n    runs-on: ubuntu-24.04\n"
                "    steps:\n"
                "      - uses: actions/attest@"
                + "a" * 40 + "\n",
            ".github/workflows/other.yaml":
                "jobs:\n  a:\n    runs-on: 'ubuntu-latest'\n"
                "    env:\n"
                "      X: ${{ secrets.ANDROID_KEYSTORE_BASE64 }}\n",
        })
        problems = check_docs.check_ci_pinning(root)
        # dispatch trigger, both missing attest permissions,
        # quoted floating runner in a .yaml file, signing secret
        # outside ci/release.
        self.assertEqual(len(problems), 5, problems)

    def test_release_download_artifact_needs_pattern(self):
        sha = "a" * 40
        root = self.make({
            ".github/workflows/release.yml":
                "jobs:\n  a:\n    runs-on: ubuntu-24.04\n"
                "    steps:\n"
                f"      - uses: actions/download-artifact@{sha}\n"
                "        with:\n"
                "          path: dist\n"
                "          merge-multiple: true\n",
        })
        problems = check_docs.check_ci_pinning(root)
        self.assertEqual(len(problems), 1, problems)
        self.assertIn("without a pattern", problems[0])

    def test_fenced_heading_is_not_an_anchor(self):
        root = self.make({
            "README.md": "[go](docs/a.md#example)\n",
            "docs/a.md": "# Real\n\n```\n# Example\n```\n",
        })
        self.assertEqual(len(check_docs.check_markdown(root)), 1)


if __name__ == "__main__":
    unittest.main()
