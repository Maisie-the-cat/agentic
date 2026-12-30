"""Chunk Q: Mac/Linux re-audit regression tests (Linux core)."""
import json
import os
import sys
import tempfile
import time
import unittest
from datetime import datetime, timedelta, timezone

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

from agentic_linux import api, util
from agentic_linux.config import Config


class FakeSecret:
    def __init__(self, value=None):
        self.value = value

    def get(self):
        return self.value

    def set(self, token):
        self.value = token

    def clear(self):
        self.value = None


def client_returning(payload, status=200):
    def transport(request, timeout, max_bytes):
        return status, json.dumps(payload).encode()
    return api.APIClient("http://127.0.0.1:8471", "tok",
                         transport=transport)


class TokenBindingResurrectionTests(unittest.TestCase):
    def test_routine_save_keeps_binding_for_other_server(self):
        # Regression: token bound to A, config now points at B, an
        # appearance save erased the binding and the next launch
        # loaded A's token for B.
        with tempfile.TemporaryDirectory() as tmp:
            secret = FakeSecret()
            cfg = Config(directory=tmp, secret_store=secret)
            cfg.server_url = "http://a.local:8471"
            cfg.token = "tok-a"
            cfg.save()
            with open(cfg.path) as handle:
                data = json.load(handle)
            data["server_url"] = "http://b.local:8471"
            with open(cfg.path, "w") as handle:
                json.dump(data, handle)
            again = Config(directory=tmp, secret_store=secret)
            self.assertEqual(again.token, "")
            again.appearance = "dark"
            again.save()  # routine save, token never loaded
            third = Config(directory=tmp, secret_store=secret)
            self.assertEqual(third.token, "")
            self.assertEqual(third.server_url, "http://b.local:8471")
            self.assertEqual(secret.value, "tok-a")

    def test_equivalent_spelling_still_bound(self):
        with tempfile.TemporaryDirectory() as tmp:
            secret = FakeSecret()
            cfg = Config(directory=tmp, secret_store=secret)
            cfg.server_url = "http://pi.local:8471"
            cfg.token = "tok"
            cfg.save()
            with open(cfg.path) as handle:
                data = json.load(handle)
            data["server_url"] = "http://PI.local.:8471/"
            with open(cfg.path, "w") as handle:
                json.dump(data, handle)
            again = Config(directory=tmp, secret_store=secret)
            self.assertEqual(again.token, "tok")


class CanonicalURLTests(unittest.TestCase):
    def test_canonical_host_and_default_port(self):
        self.assertEqual(api.normalise_server_url("HTTP://PI.LOCAL.:80/"),
                         "http://pi.local")
        self.assertEqual(
            api.normalise_server_url("https://Example.COM:443/agentic/"),
            "https://example.com/agentic")
        self.assertEqual(api.normalise_server_url("http://[FD00::1]:8471"),
                         "http://[fd00::1]:8471")

    def test_bare_suffix_and_empty_labels_rejected(self):
        for url in ("http://.local:8471", "http://pi..local:8471",
                    "http://.lan:8471"):
            with self.assertRaises(api.APIError, msg=url):
                api.normalise_server_url(url)


class CleanItemCapTests(unittest.TestCase):
    def test_over_tag_or_photo_max_refused_not_truncated(self):
        with self.assertRaises(api.APIError):
            api._clean_item({"id": 1,
                             "tags": [f"t{i}" for i in range(51)]})
        with self.assertRaises(api.APIError):
            api._clean_item({"id": 1,
                             "photo_ids": list(range(1, 102))})

    def test_duplicate_tags_and_photos_deduped(self):
        item = api._clean_item({"id": 1, "tags": ["a", "a", "b"],
                                "photo_ids": [3, 3, -1, 0, 4]})
        self.assertEqual(item["tags"], ["a", "b"])
        self.assertEqual(item["photo_ids"], [3, 4])


class DedupeAndPaginationTests(unittest.TestCase):
    def test_reference_rows_deduped_by_id(self):
        rows = [{"id": 1, "name": "A"}, {"id": 1, "name": "A again"},
                {"id": 2, "name": "B"}]
        cats = client_returning(rows).categories()
        self.assertEqual([c["name"] for c in cats], ["A", "B"])

    def test_items_received_counts_raw_rows(self):
        payload = {"items": [{"id": 1}, {"id": 1}, {"id": 2}],
                   "total": 3}
        page = client_returning(payload).items(limit=10)
        self.assertEqual([i["id"] for i in page["items"]], [1, 2])
        self.assertEqual(page["received"], 3)

    def test_loans_all_advances_by_raw_rows(self):
        # Page 1 has a duplicate; offset must still advance by the
        # raw page size or page 2 is never reached correctly.
        pages = {0: [{"id": 1}, {"id": 1}, {"id": 2}],
                 3: [{"id": 3}]}
        seen_offsets = []

        def transport(request, timeout, max_bytes):
            query = request.full_url.split("offset=")[1].split("&")[0]
            seen_offsets.append(int(query))
            return 200, json.dumps(pages.get(int(query), [])).encode()

        client = api.APIClient("http://127.0.0.1:8471", "tok",
                               transport=transport)
        rows, truncated = client.loans_all(page_size=3, max_items=100)
        self.assertEqual([r["id"] for r in rows], [1, 2, 3])
        self.assertFalse(truncated)
        self.assertEqual(seen_offsets, [0, 3])


class StatsAndErrorCapTests(unittest.TestCase):
    def test_negative_counts_clamped(self):
        stats = client_returning({
            "total_items": -5, "total_value_cents": -100,
            "active_loans": -2,
            "completeness": {"photos": -1, "without_photo": -3},
            "added": {"last_30_days": -1},
            "ratings": {"average": 99},
            "loans": {"overdue": -3}}).stats()
        self.assertEqual(stats["total_items"], 0)
        self.assertIsNone(stats["total_value_cents"])
        self.assertEqual(stats["active_loans"], 0)
        self.assertEqual(stats["completeness"]["photos"], 0)
        self.assertEqual(stats["ratings"]["average"], 5)
        self.assertEqual(stats["loans"]["overdue"], 0)

    def test_error_envelope_capped(self):
        client = client_returning(
            {"error": {"code": "x" * 5000, "message": "y" * 5000}},
            status=400)
        with self.assertRaises(api.APIError) as ctx:
            client.me()
        self.assertLessEqual(len(ctx.exception.code), 100)
        self.assertLessEqual(len(ctx.exception.message), 500)


class ReadDeadlineTests(unittest.TestCase):
    def test_slow_drip_hits_deadline(self):
        class Drip:
            def read(self, _n):
                time.sleep(0.05)
                return b"x"

        with self.assertRaises(api.APIError) as ctx:
            api._read_capped(Drip(), 1 << 20,
                             deadline=time.monotonic() + 0.12)
        self.assertEqual(ctx.exception.code, "timeout")


class UtilBoundTests(unittest.TestCase):
    def test_parse_money_huge_digits_clean_error(self):
        with self.assertRaises(ValueError) as ctx:
            util.parse_money("9" * 5000)
        self.assertIn("Price must be a number", str(ctx.exception))

    def test_parse_tags_huge_field_refused(self):
        with self.assertRaises(ValueError):
            util.parse_tags("a," * 60000)

    def test_overdue_date_only_local_day(self):
        # Due today (local) is not overdue this evening; due
        # yesterday is. Constructed in local time so the test is
        # timezone-independent.
        today = datetime.now().astimezone().date()
        evening = datetime.combine(
            today, datetime.max.time()).astimezone()
        self.assertFalse(util.is_overdue(
            {"due_at": today.isoformat()}, now=evening))
        yesterday = today - timedelta(days=1)
        self.assertTrue(util.is_overdue(
            {"due_at": yesterday.isoformat()}, now=evening))


if __name__ == "__main__":
    unittest.main()
