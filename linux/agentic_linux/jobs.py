"""Bounded background job runner (no GTK; unit-tested).

The Pi client must not spawn a thread per refresh/photo/search:
at most ``max_workers`` daemon threads ever run, and at most
``max_pending`` jobs queue. Jobs submitted with the same ``key``
supersede earlier *queued* jobs with that key — a superseded job
never runs and neither callback fires, so a stale search/refresh
being replaced is silent rather than surfacing as a network
failure. A job already running cannot be interrupted (urllib has
no cancellation), but the caller can drop its result; the app does
that via session generations and per-key sequence checks.

Callbacks run on a worker thread; the app wraps them in
GLib.idle_add. Callback exceptions are swallowed so one bad
callback cannot kill a worker.
"""
from __future__ import annotations

import collections
import threading


class _Job:
    __slots__ = ("key", "token", "work", "on_done", "on_error")

    def __init__(self, key, token, work, on_done, on_error):
        self.key = key
        self.token = token
        self.work = work
        self.on_done = on_done
        self.on_error = on_error


class JobRunner:
    def __init__(self, max_workers=4, max_pending=128):
        # Clamp both ends: a caller passing an absurd cap must not
        # turn this back into thread-per-job / unbounded queue.
        self.max_workers = min(32, max(1, max_workers))
        self.max_pending = min(4096, max(1, max_pending))
        self._cond = threading.Condition()
        self._queue = collections.deque()
        self._latest = {}          # key -> token of newest submission
        self._token = 0
        self._workers = 0
        self._closed = False

    def submit(self, work, on_done=None, on_error=None, key=None):
        """Queue work; return its token if accepted, else None.

        Returns None (and calls nothing) when the pending queue is
        full or the runner is closed, so the caller can tell the
        user the app is busy instead of spawning unbounded work.
        A keyed submission that replaces a queued job with the same
        key is always accepted: it does not grow the queue."""
        with self._cond:
            if self._closed:
                return None
            if key is not None:
                # Drop superseded queued jobs now instead of leaving
                # them occupying queue slots until a worker pops
                # them: hammering a keyed search could otherwise fill
                # the whole queue with dead jobs and starve real
                # work. Their callbacks never fire (unchanged).
                self._queue = collections.deque(
                    job for job in self._queue if job.key != key)
            if len(self._queue) >= self.max_pending:
                return None
            self._token += 1
            token = self._token
            if key is not None:
                self._latest[key] = token
            self._queue.append(_Job(key, token, work, on_done, on_error))
            if self._workers < self.max_workers:
                self._workers += 1
                threading.Thread(target=self._worker, daemon=True,
                                 name="agentic-job").start()
            self._cond.notify()
            return token

    def is_current(self, key, token):
        with self._cond:
            return self._latest.get(key) == token

    def forget(self, key, token):
        """Drop the latest-token record for key if it is token's.

        Callers with per-entity keys (photo:<id>) would otherwise
        grow _latest for the whole session. Call after the result
        has been delivered/dropped; a newer submission for the same
        key is left alone.
        """
        if key is None:
            return
        with self._cond:
            if self._latest.get(key) == token:
                del self._latest[key]

    def pending(self):
        with self._cond:
            return len(self._queue)

    def close(self):
        with self._cond:
            self._closed = True
            self._queue.clear()
            self._latest.clear()
            self._cond.notify_all()

    def _worker(self):
        while True:
            with self._cond:
                while not self._queue and not self._closed:
                    self._cond.wait()
                if self._closed:
                    return
                job = self._queue.popleft()
                superseded = (job.key is not None
                              and self._latest.get(job.key) != job.token)
            if superseded:
                continue  # silent: replaced before it ever ran
            try:
                result = job.work()
            except Exception as exc:  # surfaced via on_error, not swallowed
                self._call(job.on_error, exc)
            else:
                self._call(job.on_done, result)

    @staticmethod
    def _call(callback, arg):
        if callback is None:
            return
        try:
            callback(arg)
        except Exception:
            pass
