"""Chunk G critical: GLib idle callbacks must return False.

GLib repeats an idle source while its callback returns truthy.
The save/delete/return-loan completion handlers return tuples
(toast, render, refresh), so delivering them via a bare lambda
looped forever, hammering the server and freezing the Pi.
"""
import os
import unittest


class IdleCallbackTests(unittest.TestCase):
    def test_idle_deliveries_return_false(self):
        path = os.path.join(os.path.dirname(__file__), "..",
                            "agentic_linux", "app.py")
        with open(path) as f:
            src = f.read()
        # The looping form must not come back.
        self.assertNotIn("idle_add(lambda:", src)
        # Both delivery paths explicitly stop the idle source.
        self.assertGreaterEqual(src.count("return False"), 2)


if __name__ == "__main__":
    unittest.main()
