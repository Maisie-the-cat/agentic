import json
import os
import stat
import sys
import tempfile
import unittest
import urllib.parse
import urllib.request

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

from agentic_linux import api, util
from agentic_linux.config import Config


class FakeTransport:
    def __init__(self, responses):
        self.responses = list(responses)
        self.requests = []

    def __call__(self, request, timeout, max_bytes=None):
        self.requests.append(request)
        status, body = self.responses.pop(0)
        if isinstance(body, (dict, list)):
            body = json.dumps(body).encode()
        return status, body


class URLTests(unittest.TestCase):
    def test_normalise(self):
        self.assertEqual(api.normalise_server_url("192.168.1.10:8471"),
                         "http://192.168.1.10:8471")
        self.assertEqual(api.normalise_server_url("http://pi.local:8471/api/v1/"),
                         "http://pi.local:8471")
        self.assertEqual(api.normalise_server_url("example.com:8471"),
                         "https://example.com:8471")
        self.assertEqual(api.normalise_server_url("https://example.com/agentic/"),
                         "https://example.com/agentic")

    def test_rejects_junk_and_credentials(self):
        for bad in ("", "ftp://x", "http://user:pass@host:8471",
                    "http://example.com:8471"):  # public HTTP would leak token
            with self.assertRaises(api.APIError):
                api.normalise_server_url(bad)


class RedirectTests(unittest.TestCase):
    def test_cross_origin_redirect_strips_authorization(self):
        req = urllib.request.Request("https://pi.local/api/v1/me",
                                     headers={"Authorization": "Bearer sekret"})
        new = api._SafeRedirectHandler().redirect_request(
            req, None, 302, "Found", {}, "https://evil.example/me")
        self.assertIsNone(new.get_header("Authorization"))

    def test_https_downgrade_refused(self):
        req = urllib.request.Request("https://pi.local/api/v1/me",
                                     headers={"Authorization": "Bearer sekret"})
        with self.assertRaises(api.APIError):
            api._SafeRedirectHandler().redirect_request(
                req, None, 302, "Found", {}, "http://pi.local/me")


class ClientTests(unittest.TestCase):
    def client(self, responses):
        transport = FakeTransport(responses)
        return api.APIClient("http://pi.local:8471", "sekret", transport=transport), transport

    def test_items_query_and_auth(self):
        client, transport = self.client([ (200, {"items": [], "total": 0}) ])
        client.items(search="dune", category_id=3, loaned=True, sort="created")
        req = transport.requests[0]
        self.assertEqual(req.get_header("Authorization"), "Bearer sekret")
        query = dict(urllib.parse.parse_qsl(urllib.parse.urlsplit(req.full_url).query))
        self.assertEqual(query, {"q": "dune", "category_id": "3", "loaned": "true",
                                 "sort": "created", "limit": "100", "offset": "0"})

    def test_create_is_idempotent(self):
        client, transport = self.client([(201, {"id": 1, "title": "Dune"})])
        client.create_item({"title": "Dune"})
        self.assertTrue(transport.requests[0].get_header("Idempotency-key"))

    def test_error_envelope(self):
        client, _ = self.client([(401, {"error": {"code": "unauthorized",
                                                   "message": "bad token"}})])
        with self.assertRaises(api.APIError) as ctx:
            client.me()
        self.assertEqual(ctx.exception.status, 401)
        self.assertIn("rejected the token", ctx.exception.user_message)

    def test_photo_upload_multipart_escapes_filename(self):
        client, transport = self.client([(201, {"id": 9})])
        client.upload_photo(4, b"\xff\xd8jpeg", 'evil"\r\nname.jpg')
        body = transport.requests[0].data
        self.assertIn(b'filename="evilname.jpg"', body)
        self.assertIn(b"\xff\xd8jpeg", body)
        self.assertIn("multipart/form-data; boundary=",
                      transport.requests[0].get_header("Content-type"))

    def test_delete_defaults_to_non_force(self):
        client, transport = self.client([(204, b""), (204, b""), (204, b"")])
        client.delete_category(3)
        client.delete_location(4)
        client.delete_category(3, force=True)
        urls = [r.full_url for r in transport.requests]
        self.assertNotIn("force", urls[0])
        self.assertNotIn("force", urls[1])
        self.assertIn("force=true", urls[2])

    def test_export_format_guard(self):
        client, _ = self.client([])
        with self.assertRaises(api.APIError):
            client.export_data("xml")


class FakeSecret:
    def __init__(self, fail=False):
        self.value = None
        self.fail = fail

    def get(self):
        return self.value

    def set(self, token):
        if self.fail:
            raise OSError("no keyring")
        self.value = token

    def clear(self):
        self.value = None


class ConfigTests(unittest.TestCase):
    def test_libsecret_preferred_and_token_not_in_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            secret = FakeSecret()
            cfg = Config(directory=tmp, secret_store=secret)
            cfg.server_url, cfg.token, cfg.appearance = "http://pi:8471", "tok", "dark"
            self.assertEqual(cfg.save(), "libsecret")
            with open(cfg.path) as handle:
                self.assertNotIn("tok", handle.read())
            again = Config(directory=tmp, secret_store=secret)
            self.assertEqual((again.token, again.token_storage, again.appearance),
                             ("tok", "libsecret", "dark"))

    def test_fallback_file_is_0600(self):
        with tempfile.TemporaryDirectory() as tmp:
            cfg = Config(directory=os.path.join(tmp, "cfg"),
                         secret_store=FakeSecret(fail=True))
            cfg.token = "tok"
            self.assertEqual(cfg.save(), "file")
            self.assertEqual(stat.S_IMODE(os.stat(cfg.path).st_mode), 0o600)
            self.assertEqual(stat.S_IMODE(os.stat(cfg.directory).st_mode), 0o700)
            self.assertEqual(Config(directory=cfg.directory,
                                    secret_store=None).token, "tok")

    def test_clear_token(self):
        with tempfile.TemporaryDirectory() as tmp:
            secret = FakeSecret()
            cfg = Config(directory=tmp, secret_store=secret)
            cfg.token = "tok"
            cfg.save()
            cfg.clear_token()
            self.assertIsNone(secret.value)
            self.assertEqual(cfg.token_storage, "")


class UtilTests(unittest.TestCase):
    def test_money_roundtrip(self):
        self.assertEqual(util.format_money(123456), "£1,234.56")
        self.assertEqual(util.parse_money("£1,234.5"), 123450)
        self.assertIsNone(util.parse_money(""))
        with self.assertRaises(ValueError):
            util.parse_money("twelve")

    def test_tags_dedupe_case_insensitive(self):
        self.assertEqual(util.parse_tags("Sci-Fi, sci-fi, , classic"),
                         ["Sci-Fi", "classic"])

    def test_location_path_cycle_safe(self):
        by_id = {1: {"id": 1, "name": "House", "parent_id": 2},
                 2: {"id": 2, "name": "Room", "parent_id": 1}}
        self.assertEqual(util.location_path(by_id[2], by_id), "House › Room")

    def test_overdue(self):
        self.assertTrue(util.is_overdue(
            {"due_at": "2020-01-01T00:00:00Z", "returned_at": None}))
        self.assertFalse(util.is_overdue(
            {"due_at": "2020-01-01T00:00:00Z", "returned_at": "2020-01-02"}))


if __name__ == "__main__":
    unittest.main()
