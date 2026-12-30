"""Chunk M: Mac/Linux/CI/docs second-audit leftovers (Linux core)."""
import json
import threading
import time
import unittest
import urllib.parse

from agentic_linux import api, util
from agentic_linux.jobs import JobRunner


def client_returning(payload, status=200):
    def transport(request, timeout, max_bytes):
        return status, json.dumps(payload).encode()
    return api.APIClient("http://127.0.0.1:8471", "tok",
                         transport=transport)


class SilentTruncationTests(unittest.TestCase):
    def test_rows_over_cap_raise_not_truncate(self):
        rows = [{"id": i, "name": "x"} for i in range(api.MAX_LIST_ROWS + 1)]
        with self.assertRaises(api.APIError):
            client_returning(rows).categories()

    def test_stats_buckets_over_cap_raise(self):
        payload = {"by_category": [{"name": str(i), "count": 1}
                                   for i in range(5001)]}
        with self.assertRaises(api.APIError):
            client_returning(payload).stats()

    def test_stats_by_tag_and_inf_count(self):
        stats = client_returning(
            {"by_tag": [{"name": "sf", "count": float("inf")}]}).stats()
        self.assertEqual(stats["by_tag"][0]["count"], 0)

    def test_items_page_over_limit_raises(self):
        payload = {"items": [{"id": 1}, {"id": 2}], "total": 2}
        with self.assertRaises(api.APIError):
            client_returning(payload).items(limit=1)


class HouseholdAndBackupTests(unittest.TestCase):
    def test_household_crud_shapes(self):
        seen = []

        def transport(request, timeout, max_bytes):
            seen.append((request.get_method(),
                         urllib.parse.urlsplit(request.full_url).path,
                         json.loads(request.data) if request.data else None))
            if request.full_url.endswith("/token"):
                return 200, b'{"id": 7, "token": "new-token"}'
            if request.get_method() == "DELETE":
                return 204, b""
            return 201, b'{"id": 7, "name": "Ada", "role": "readonly",' \
                        b' "token": "shown-once", "created_at": "x"}'

        client = api.APIClient("http://127.0.0.1:8471", "tok",
                               transport=transport)
        created = client.create_household_user(" Ada ", "readonly")
        self.assertEqual(created["token"], "shown-once")
        self.assertEqual(seen[0][2], {"name": "Ada", "role": "readonly"})
        self.assertEqual(client.rotate_household_token(7)["token"],
                         "new-token")
        client.delete_household_user(7)
        with self.assertRaises(api.APIError):
            client.create_household_user("Ada", "admin")
        with self.assertRaises(api.APIError):
            client.delete_household_user("7; DROP")

    def test_backup_status_cleaned(self):
        status = client_returning({
            "export_reminder_due": True, "backup_due": "yes",
            "export_reminder_days": 10**9,
            "last_backup_error": "x" * 5000}).backup_status()
        self.assertTrue(status["export_reminder_due"])
        self.assertFalse(status["backup_due"])
        self.assertEqual(status["export_reminder_days"], 36500)
        self.assertEqual(len(status["last_backup_error"]), 500)


class PaginationLoopTests(unittest.TestCase):
    def test_loans_all_repeating_page_stops_truncated(self):
        page = [{"id": i} for i in range(10)]
        client = client_returning(page)
        rows, truncated = client.loans_all(page_size=10, max_items=100)
        self.assertEqual(len(rows), 10)
        self.assertTrue(truncated)


class LocationPathsTests(unittest.TestCase):
    def test_deep_chain_leaf_first_no_recursion(self):
        locations = [{"id": i, "name": f"L{i}",
                      "parent_id": i - 1 or None}
                     for i in range(5000, 0, -1)]
        paths = util.location_paths(locations)
        self.assertTrue(paths[5000].endswith("L5000"))
        self.assertLessEqual(len(paths[5000]), 1000)

    def test_cycle_members_and_child(self):
        paths = util.location_paths([
            {"id": 1, "name": "A", "parent_id": 2},
            {"id": 2, "name": "B", "parent_id": 1},
            {"id": 3, "name": "C", "parent_id": 1},
            {"id": [4], "name": "junk", "parent_id": None}])
        self.assertEqual(paths[1], "B › A")
        self.assertEqual(paths[2], "A › B")
        self.assertEqual(paths[3], "B › A › C")


class JobRunnerCapTests(unittest.TestCase):
    def test_superseded_jobs_leave_queue_and_forget(self):
        runner = JobRunner(max_workers=1, max_pending=2)
        gate, started = threading.Event(), threading.Event()

        def block():
            started.set()
            gate.wait(5)

        runner.submit(block)
        self.assertTrue(started.wait(5))
        runner.submit(lambda: None, key="a")
        token = runner.submit(lambda: None, key="a")
        # The superseded "a" no longer occupies a slot.
        self.assertEqual(runner.pending(), 1)
        self.assertIsNotNone(runner.submit(lambda: None, key="b"))
        self.assertTrue(runner.is_current("a", token))
        runner.forget("a", token)
        self.assertFalse(runner.is_current("a", token))
        gate.set()
        runner.close()

    def test_absurd_caps_clamped(self):
        runner = JobRunner(max_workers=10000, max_pending=10**9)
        self.assertLessEqual(runner.max_workers, 32)
        self.assertLessEqual(runner.max_pending, 4096)
        runner.close()


if __name__ == "__main__":
    unittest.main()
