"""Chunk J (Mac/Linux token/session) Linux regression tests."""
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

from agentic_linux import api
from agentic_linux.config import Config


class FakeSecret:
    def __init__(self, clear_fails=False):
        self.value = None
        self.clear_fails = clear_fails

    def get(self):
        return self.value

    def set(self, token):
        self.value = token

    def clear(self):
        if self.clear_fails:
            raise OSError("keyring refused")
        self.value = None


class LocalHostTests(unittest.TestCase):
    def test_tailscale_and_lan_suffixes_are_local(self):
        for url in ("http://100.64.1.2:8471", "http://pi.lan:8471",
                    "http://pi.home.arpa:8471",
                    "http://pi.tail1234.ts.net:8471",
                    "http://[fd00::1]:8471", "http://[fe80::1]:8471"):
            self.assertEqual(api.normalise_server_url(url), url)

    def test_reserved_and_documentation_ranges_not_local(self):
        for url in ("http://192.0.2.1:8471", "http://198.51.100.1:8471",
                    "http://203.0.113.1:8471", "http://198.18.0.1:8471",
                    "http://240.0.0.1:8471", "http://010.0.0.1:8471"):
            with self.assertRaises(api.APIError, msg=url):
                api.normalise_server_url(url)


class TokenBindingTests(unittest.TestCase):
    def test_token_not_loaded_for_different_server(self):
        with tempfile.TemporaryDirectory() as tmp:
            secret = FakeSecret()
            cfg = Config(directory=tmp, secret_store=secret)
            cfg.server_url, cfg.token = "http://pi.local:8471", "sekret"
            cfg.save()
            # Hand-edited / restored config pointing elsewhere.
            with open(cfg.path) as handle:
                data = json.load(handle)
            data["server_url"] = "http://other.local:8471"
            with open(cfg.path, "w") as handle:
                json.dump(data, handle)
            again = Config(directory=tmp, secret_store=secret)
            self.assertEqual(again.token, "")
            # The stored token itself is untouched.
            self.assertEqual(secret.value, "sekret")

    def test_routine_save_does_not_clear_unloaded_token(self):
        with tempfile.TemporaryDirectory() as tmp:
            secret = FakeSecret()
            secret.value = "sekret"
            cfg = Config(directory=tmp, secret_store=secret)
            cfg.token = ""
            cfg.save()  # e.g. appearance save before connecting
            self.assertEqual(secret.value, "sekret")

    def test_forget_failure_propagates(self):
        with tempfile.TemporaryDirectory() as tmp:
            secret = FakeSecret(clear_fails=True)
            cfg = Config(directory=tmp, secret_store=secret)
            cfg.server_url, cfg.token = "http://pi.local:8471", "sekret"
            cfg.save()
            with self.assertRaises(OSError):
                cfg.clear_token()
            self.assertEqual(secret.value, "sekret")


if __name__ == "__main__":
    unittest.main()
