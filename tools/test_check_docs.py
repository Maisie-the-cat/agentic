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


if __name__ == "__main__":
    unittest.main()
