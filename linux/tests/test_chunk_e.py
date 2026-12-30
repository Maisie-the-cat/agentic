"""Chunk E (Linux medium audit) regression tests: unbounded
responses, cancellation vs network failure, pagination truncation,
editor field clearing, date/money edges, malformed-server crashes,
O(n^2) rebuild helpers, bounded threads, refresh fan-out."""
import io
import json
import os
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
from datetime import datetime, timezone

sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))

from agentic_linux import api, util
from agentic_linux.config import Config
from agentic_linux.jobs import JobRunner


class FakeTransport:
    def __init__(self, responses):
        self.responses = list(responses)
        self.requests = []
        self.caps = []

    def __call__(self, request, timeout, max_bytes=None):
        self.requests.append(request)
        self.caps.append(max_bytes)
        status, body = self.responses.pop(0)
        if isinstance(body, (dict, list)):
            body = json.dumps(body).encode()
        return status, body


def client(responses):
    transport = FakeTransport(responses)
    return api.APIClient("http://pi.local:8471", "sekret",
                         transport=transport), transport


class BoundedResponseTests(unittest.TestCase):
    def test_oversized_json_rejected(self):
        big = b'{"items": []}' + b" " * (api.MAX_JSON_BYTES + 1)
        c, _ = client([(200, big)])
        with self.assertRaises(api.APIError) as ctx:
            c.items()
        self.assertEqual(ctx.exception.code, "too_large")

    def test_caps_passed_to_transport(self):
        c, transport = client([(200, b"\xff\xd8jpeg"), (200, b"{}")])
        c.photo_data(3)
        c.export_data("json")
        self.assertEqual(transport.caps,
                         [api.MAX_PHOTO_BYTES, api.MAX_EXPORT_BYTES])

    def test_read_capped_stops_at_cap(self):
        stream = io.BytesIO(b"x" * 100000)
        with self.assertRaises(api.APIError):
            api._read_capped(stream, 1000)
        self.assertLess(stream.tell(), 100000)

    def test_upload_size_cap_and_empty(self):
        c, transport = client([])
        with self.assertRaises(api.APIError):
            c.upload_photo(1, b"x" * (api.MAX_PHOTO_BYTES + 1), "a.jpg")
        with self.assertRaises(api.APIError):
            c.upload_photo(1, b"", "a.jpg")
        self.assertEqual(transport.requests, [])

    def test_stable_idempotency_key_reused(self):
        c, transport = client([(201, {"id": 1}), (201, {"id": 1})])
        c.create_item({"title": "Dune"}, idempotency_key="dialog-1")
        c.create_item({"title": "Dune"}, idempotency_key="dialog-1")
        keys = [r.get_header("Idempotency-key") for r in transport.requests]
        self.assertEqual(keys, ["dialog-1", "dialog-1"])


class CancellationTests(unittest.TestCase):
    def test_cancelled_is_not_network_failure(self):
        def transport(request, timeout, max_bytes=None):
            raise api.RequestCancelled()
        c = api.APIClient("http://pi.local:8471", "t", transport=transport)
        with self.assertRaises(api.RequestCancelled):
            c.me()

    def test_timeout_distinguished(self):
        def transport(request, timeout, max_bytes=None):
            raise TimeoutError("slow")
        c = api.APIClient("http://pi.local:8471", "t", transport=transport)
        with self.assertRaises(api.APIError) as ctx:
            c.me()
        self.assertEqual(ctx.exception.code, "timeout")
        self.assertIn("too long", ctx.exception.user_message)

    def test_url_error_timeout_reason(self):
        def transport(request, timeout, max_bytes=None):
            raise urllib.error.URLError(TimeoutError("slow"))
        c = api.APIClient("http://pi.local:8471", "t", transport=transport)
        with self.assertRaises(api.APIError) as ctx:
            c.me()
        self.assertEqual(ctx.exception.code, "timeout")


class PaginationTests(unittest.TestCase):
    def test_loans_all_pages_until_short_page(self):
        page1 = [{"id": i} for i in range(200)]
        page2 = [{"id": 200 + i} for i in range(5)]
        c, transport = client([(200, page1), (200, page2)])
        rows, truncated = c.loans_all(active=True)
        self.assertEqual(len(rows), 205)
        self.assertFalse(truncated)
        self.assertIn("offset=200", transport.requests[1].full_url)

    def test_loans_all_truncation_is_explicit(self):
        full = [{"id": i} for i in range(10)]
        c, _ = client([(200, full), (200, [{"id": 99}])])
        rows, truncated = c.loans_all(page_size=10, max_items=10)
        self.assertEqual(len(rows), 10)
        self.assertTrue(truncated)

    def test_loans_all_exact_cap_not_truncated(self):
        full = [{"id": i} for i in range(10)]
        c, _ = client([(200, full), (200, [])])
        _rows, truncated = c.loans_all(page_size=10, max_items=10)
        self.assertFalse(truncated)


class MalformedServerTests(unittest.TestCase):
    def test_wrong_top_level_shapes_raise_api_error(self):
        for responses, call in [
                ([(200, [1, 2])], lambda c: c.me()),
                ([(200, {"items": "nope"})], lambda c: c.items()),
                ([(200, {"nope": 1})], lambda c: c.categories()),
                ([(200, "text")], lambda c: c.stats()),
                ([(200, [1])], lambda c: c.item(1))]:
            c, _ = client(responses)
            with self.assertRaises(api.APIError):
                call(c)

    def test_malformed_fields_sanitised(self):
        c, _ = client([(200, {
            "id": "7", "title": 42, "tags": "sci-fi",
            "photo_ids": [1, "x", None, True], "rating": "5",
            "purchase_price_cents": 12.5, "active_loan": "yes",
            "visibility": None})])
        item = c.item(7)
        self.assertEqual(item["title"], "")
        self.assertEqual(item["tags"], [])
        self.assertEqual(item["photo_ids"], [1])
        self.assertIsNone(item["rating"])
        self.assertIsNone(item["active_loan"])
        self.assertEqual(item["visibility"], "shared")

    def test_malformed_stats_and_lists(self):
        c, _ = client([
            (200, {"total_items": "many", "ratings": [1],
                   "by_category": [{"name": 3, "count": "x"}, "junk"],
                   "completeness": None}),
            (200, [{"id": 1, "name": None}, "junk", 7]),
            (200, {"items": [{"id": 1}], "total": "lots"})])
        stats = c.stats()
        self.assertEqual(stats["total_items"], 0)
        self.assertEqual(stats["by_category"], [{"name": "", "count": 0, "id": None}])
        self.assertEqual(c.categories()[0]["name"], "")
        self.assertEqual(c.items()["total"], 1)

    def test_error_envelope_wrong_types(self):
        c, _ = client([(500, {"error": {"code": 3, "message": ["x"]}})])
        with self.assertRaises(api.APIError) as ctx:
            c.me()
        self.assertEqual(ctx.exception.status, 500)

    def test_bad_ids_raise_api_error_not_type_error(self):
        c, _ = client([])
        for call in (lambda: c.item(None), lambda: c.delete_photo("x"),
                     lambda: c.return_loan(0), lambda: c.item(True)):
            with self.assertRaises(api.APIError):
                call()

    def test_health_malformed(self):
        c, _ = client([(200, [1]), (200, {"status": "degraded"})])
        self.assertFalse(c.health())
        self.assertFalse(c.health())

    def test_url_port_and_ipv6(self):
        self.assertEqual(api.normalise_server_url("[::1]:8471"),
                         "http://[::1]:8471")
        for bad in ("pi.local:99999", "pi.local:notaport", "pi .local:8471"):
            with self.assertRaises(api.APIError):
                api.normalise_server_url(bad)


class MoneyDateTests(unittest.TestCase):
    def test_parse_money_edges(self):
        self.assertEqual(util.parse_money(".50"), 50)
        self.assertEqual(util.parse_money("12."), 1200)
        self.assertEqual(util.parse_money("£ 1,234.56"), 123456)
        for bad in ("-5", "1,23,456", "12.345", "1 2", "£-5",
                    "99999999999", "12,34"):
            with self.assertRaises(ValueError, msg=bad):
                util.parse_money(bad)

    def test_format_money_malformed_and_exact_input(self):
        self.assertEqual(util.format_money("123"), "")
        self.assertEqual(util.format_money(True), "")
        self.assertEqual(util.format_money(12.5), "")
        self.assertEqual(util.format_money_input(100_000_000_000),
                         "1000000000.00")
        self.assertEqual(util.parse_money(
            util.format_money_input(999_999_999_99)), 999_999_999_99)

    def test_date_input_validation(self):
        self.assertEqual(util.normalise_date_input("2026-01-31"), "2026-01-31")
        self.assertEqual(util.normalise_date_input(""), "")
        self.assertEqual(
            util.normalise_date_input("2026-01-31T10:00:00Z"),
            "2026-01-31T10:00:00Z")
        for bad in ("2026-13-01", "2026-02-30", "tomorrow", "31/01/2026"):
            with self.assertRaises(ValueError, msg=bad):
                util.normalise_date_input(bad)

    def test_due_date_end_of_local_day(self):
        due = util.due_at_from_input("2026-01-31")
        parsed = datetime.fromisoformat(due.replace("Z", "+00:00"))
        local = parsed.astimezone()
        self.assertEqual((local.day, local.hour, local.minute), (31, 23, 59))
        self.assertIsNone(util.due_at_from_input(""))
        with self.assertRaises(ValueError):
            util.due_at_from_input("2026-01-31T99:99")

    def test_format_date_and_overdue_edges(self):
        self.assertEqual(util.format_date("2026-01-31"), "31 Jan 2026")
        self.assertEqual(util.format_date("junk"), "")
        self.assertEqual(util.format_date(20260131), "")
        self.assertEqual(util.format_date("2026-02-30"), "")
        # Date-only due date: not overdue during that day.
        now = datetime(2026, 1, 31, 12, tzinfo=timezone.utc)
        self.assertFalse(util.is_overdue({"due_at": "2026-01-31"}, now=now))
        self.assertTrue(util.is_overdue(
            {"due_at": "2026-01-31"},
            now=datetime(2026, 2, 1, 12, tzinfo=timezone.utc)))
        self.assertFalse(util.is_overdue("junk"))
        self.assertFalse(util.is_overdue({"due_at": 5}))

    def test_tags_caps_and_stars(self):
        with self.assertRaises(ValueError):
            util.parse_tags(",".join(f"t{i}" for i in range(51)))
        with self.assertRaises(ValueError):
            util.parse_tags("x" * 101)
        self.assertEqual(util.stars(99), "★★★★★")
        self.assertEqual(util.stars(-1), "")
        self.assertEqual(util.stars("5"), "")

    def test_item_payload_malformed_fields(self):
        payload = util.item_payload({
            "title": None, "rating": 99, "purchase_price_cents": -5,
            "tags": "sci-fi", "category_id": "3"})
        self.assertEqual(payload["title"], "")
        self.assertIsNone(payload["rating"])
        self.assertIsNone(payload["purchase_price_cents"])
        self.assertEqual(payload["tags"], [])
        self.assertIsNone(payload["category_id"])


class LocationPathTests(unittest.TestCase):
    def test_paths_match_and_handle_cycles(self):
        locations = [{"id": 1, "name": "House", "parent_id": None},
                     {"id": 2, "name": "Room", "parent_id": 1},
                     {"id": 3, "name": "Shelf", "parent_id": 2},
                     {"id": 4, "name": "Loop", "parent_id": 4},
                     {"id": 5, "name": "Orphan", "parent_id": 99}]
        paths = util.location_paths(locations)
        self.assertEqual(paths[3], "House › Room › Shelf")
        self.assertEqual(paths[5], "Orphan")
        self.assertIn("Loop", paths[4])

    def test_deep_chain_is_linear_enough(self):
        locations = [{"id": i, "name": f"L{i}",
                      "parent_id": i - 1 or None} for i in range(1, 2001)]
        start = time.monotonic()
        paths = util.location_paths(locations)
        self.assertTrue(paths[2000].endswith("L2000"))
        self.assertLess(time.monotonic() - start, 2.0)


class JobRunnerTests(unittest.TestCase):
    def test_worker_bound(self):
        runner = JobRunner(max_workers=2, max_pending=50)
        running, peak = 0, 0
        lock = threading.Lock()
        done = threading.Event()
        count = [0]

        def work():
            nonlocal running, peak
            with lock:
                running += 1
                peak = max(peak, running)
            time.sleep(0.05)
            with lock:
                running -= 1
            return 1

        def on_done(_r):
            count[0] += 1
            if count[0] == 10:
                done.set()
        for _ in range(10):
            self.assertIsNotNone(runner.submit(work, on_done=on_done))
        self.assertTrue(done.wait(5))
        self.assertLessEqual(peak, 2)
        runner.close()

    def test_superseded_queued_job_is_silent(self):
        runner = JobRunner(max_workers=1, max_pending=10)
        gate = threading.Event()
        ran, errors = [], []
        runner.submit(lambda: gate.wait(5))
        runner.submit(lambda: ran.append("old"),
                      on_error=errors.append, key="search")
        runner.submit(lambda: ran.append("new"),
                      on_error=errors.append, key="search")
        gate.set()
        deadline = time.monotonic() + 5
        while ran != ["new"] and time.monotonic() < deadline:
            time.sleep(0.01)
        self.assertEqual(ran, ["new"])  # old never ran, no error shown
        self.assertEqual(errors, [])
        runner.close()

    def test_pending_cap_rejects_and_keyed_replace_accepted(self):
        runner = JobRunner(max_workers=1, max_pending=2)
        gate = threading.Event()
        started = threading.Event()

        def block():
            started.set()
            gate.wait(5)

        runner.submit(block)
        # max_pending counts queued jobs only, so the gate job must be
        # running (not still queued) before a/b fill the queue. Without
        # this wait the test raced worker-thread startup: b was rejected
        # while the gate job still occupied a queue slot, then the worker
        # popped the gate job and c was wrongly accepted.
        self.assertTrue(started.wait(5))
        self.assertIsNotNone(runner.submit(lambda: None, key="a"))
        self.assertIsNotNone(runner.submit(lambda: None, key="b"))
        self.assertIsNone(runner.submit(lambda: None, key="c"))
        self.assertIsNotNone(runner.submit(lambda: None, key="a"))
        gate.set()
        runner.close()


class ConfigTests(unittest.TestCase):
    def test_malformed_config_file(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = os.path.join(tmp, "config.json")
            for content in ('[1,2]', '{"server_url": 5, "token": {"x": 1},'
                            ' "appearance": 7}'):
                with open(path, "w") as handle:
                    handle.write(content)
                cfg = Config(directory=tmp, secret_store=None)
                self.assertEqual(cfg.server_url, "")
                self.assertEqual(cfg.token, "")
                self.assertEqual(cfg.appearance, "system")


if __name__ == "__main__":
    unittest.main()
