"""Stdlib-only client for the agentic REST API (/api/v1, bearer token).

No third-party dependencies: urllib does the HTTP, so the app runs on a
stock Raspberry Pi OS / Debian / Ubuntu Python 3.11+ install. The
transport is injectable so unit tests never touch the network.

Every response body is size-capped before it is read into memory
(a Pi must not OOM on a hostile/buggy server), and every JSON shape
is validated/sanitised before the UI sees it, so malformed server
data raises APIError or degrades to safe defaults instead of
crashing a GTK callback.
"""
from __future__ import annotations

import math

import ipaddress
import json
import mimetypes
import socket
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

USER_AGENT = "agentic-linux/0.1.0"

# Response caps. Photos are capped by the server at 10 MiB; JSON
# pages/lists at 8 MiB (a 500-item page of maximal items is well
# under that); exports get a larger but still bounded allowance.
MAX_JSON_BYTES = 8 << 20
MAX_PHOTO_BYTES = 10 << 20
MAX_EXPORT_BYTES = 64 << 20
MAX_ERROR_BYTES = 64 << 10
MAX_LIST_ROWS = 20000


class APIError(Exception):
    def __init__(self, message, status=None, code=None):
        super().__init__(message)
        self.message = message if isinstance(message, str) else "Server error"
        self.status = status
        self.code = code

    @property
    def user_message(self):
        if self.code == "timeout":
            return "The server took too long to respond. Check it is running and try again."
        if self.code == "too_large":
            return f"The server sent more data than this app will load: {self.message}"
        if self.status == 401:
            return "The server rejected the token (401). Check it with `agentic token` on the server."
        if self.status == 403:
            return f"Not allowed for this token (403): {self.message}"
        if self.status == 409:
            return f"Conflict: {self.message}"
        if self.status == 429:
            return "Too many failed attempts — the server is rate-limiting this machine. Wait a minute and try again."
        if self.status:
            return f"{self.message} ({self.code or 'error'}, HTTP {self.status})"
        return self.message


class RequestCancelled(Exception):
    """A request was cancelled/superseded. Deliberately not an
    APIError: cancellation is not a network failure and must never
    be shown to the user as one."""


_LOCAL_V4 = [ipaddress.ip_network(n) for n in (
    "10.0.0.0/8", "127.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
    "169.254.0.0/16", "100.64.0.0/10")]  # last: Tailscale CGNAT
_LOCAL_V6 = [ipaddress.ip_network(n) for n in (
    "::1/128", "fc00::/7", "fe80::/10")]


def _is_local_host(host):
    """True only for genuinely local/LAN/Tailscale hosts.

    Explicit ranges, not ipaddress.is_private: that also covers
    documentation/reserved/benchmarking ranges (192.0.2.0/24,
    198.18.0.0/15, 240.0.0.0/4 ...) which are not a LAN, and it
    misses Tailscale's 100.64.0.0/10. .lan/.home.arpa are local
    resolver suffixes and .ts.net is Tailscale MagicDNS (encrypted
    tailnet), matching the Mac client.
    """
    host = (host or "").lower()
    if host.endswith("."):
        host = host[:-1]  # one FQDN root dot only
    if host == "localhost":
        return True
    for suffix in (".local", ".lan", ".home.arpa", ".ts.net"):
        if host.endswith(suffix):
            # A bare suffix (".local") or an empty label
            # ("pi..local") is not a hostname at all.
            labels = host[: -len(suffix)].split(".")
            return all(labels)
    # Leading-zero dotted quads can be read as octal by some
    # resolvers; the address seen may not be the one contacted.
    parts = host.split(".")
    if len(parts) == 4 and all(p.isdigit() for p in parts) and any(
            len(p) > 1 and p.startswith("0") for p in parts):
        return False
    try:
        addr = ipaddress.ip_address(host.split("%")[0])
    except ValueError:
        return False
    if isinstance(addr, ipaddress.IPv6Address) and addr.ipv4_mapped:
        addr = addr.ipv4_mapped
    nets = _LOCAL_V4 if isinstance(addr, ipaddress.IPv4Address) else _LOCAL_V6
    return any(addr in net for net in nets)


def normalise_server_url(raw):
    """Return a canonical base URL or raise APIError. Accepts a bare
    host:port (assumes http, the LAN default) and strips any trailing
    slash or /api/v1 suffix the user pasted in."""
    text = raw.strip() if isinstance(raw, str) else ""
    if not text:
        raise APIError("Enter the server address, e.g. your-server.local:8471")
    if any(ord(ch) <= 0x20 or ord(ch) == 0x7F for ch in text):
        raise APIError("That server address does not look valid. Use e.g. your-server.local:8471")
    if "://" not in text:
        # Bare host: plain HTTP only for local/LAN servers (the agentic
        # server's LAN mode); anything public defaults to HTTPS so the
        # bearer token is never sent in cleartext over the internet.
        host = text.split("/")[0]
        if host.startswith("["):  # [::1]:8471
            host = host[1:].split("]")[0]
        elif host.count(":") == 1:
            host = host.rsplit(":", 1)[0]
        scheme = "http" if _is_local_host(host) else "https"  # NOSONAR LAN-only, see _is_local_host
        text = scheme + "://" + text
    try:
        parts = urllib.parse.urlsplit(text)
        port = parts.port  # raises ValueError for junk/out-of-range ports
    except ValueError:
        raise APIError("That server address does not look valid. Use e.g. your-server.local:8471") from None
    scheme = parts.scheme.lower()
    if scheme not in ("http", "https") or not parts.hostname:
        raise APIError("That server address does not look valid. Use e.g. your-server.local:8471")
    if port is not None and not 1 <= port <= 65535:
        raise APIError("That server address does not look valid. Use e.g. your-server.local:8471")
    # Canonical host: lowercase, one FQDN root dot stripped, no
    # empty labels. The canonical form is what the token is bound
    # to, so equivalent spellings of one server (case, root dot,
    # explicit default port) must not look like different servers.
    host = parts.hostname.lower()
    if host.endswith("."):
        host = host[:-1]
    if not host or host.startswith(".") or host.endswith(".") \
            or ".." in host:
        raise APIError("That server address does not look valid. Use e.g. your-server.local:8471")
    if scheme == "http" and not _is_local_host(host):
        raise APIError("Plain HTTP is only allowed for local/LAN servers; "
                       "use HTTPS for a public address so the token stays private.")
    if parts.username or parts.password:
        raise APIError("Put the token in the token field, not in the server address.")
    path = parts.path.rstrip("/")
    if path.endswith("/api/v1"):
        path = path[: -len("/api/v1")]
    netloc = f"[{host}]" if ":" in host else host
    if port is not None and port != (443 if scheme == "https" else 80):
        netloc = f"{netloc}:{port}"
    return urllib.parse.urlunsplit((scheme, netloc, path, "", ""))


class _SafeRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Refuse cross-origin and https->http redirects outright.

    Stripping Authorization and following anyway (the old behaviour)
    still let another origin feed this client responses it would
    trust as its server's. Same-origin redirects (e.g. a reverse
    proxy adding a trailing slash) still work, as on the Mac.
    """
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        new = super().redirect_request(req, fp, code, msg, headers, newurl)
        if new is None:
            return None
        old = urllib.parse.urlsplit(req.full_url)
        dest = urllib.parse.urlsplit(new.full_url)
        if old.scheme == "https" and dest.scheme != "https":
            raise APIError("Refused insecure redirect from HTTPS server.")
        def origin(parts):
            try:
                port = parts.port
            except ValueError:
                return None
            return (parts.scheme.lower(),
                    (parts.hostname or "").lower().rstrip("."),
                    port or (443 if parts.scheme == "https" else 80),
                    parts.username, parts.password)
        if origin(old) != origin(dest) or dest.username or dest.password:
            raise APIError("Refused redirect to a different server origin.")
        return new


def _read_capped(stream, max_bytes, deadline=None):
    """Read at most max_bytes+1; raise APIError past the cap without
    ever holding an unbounded body in memory. ``deadline`` (a
    monotonic timestamp) bounds the whole body: the socket timeout
    alone is per-read, so a server dripping a byte just inside it
    could hold a worker thread indefinitely under the byte cap."""
    chunks, total = [], 0
    while True:
        if deadline is not None and time.monotonic() > deadline:
            raise APIError("timed out", code="timeout")
        chunk = stream.read(min(65536, max_bytes + 1 - total))
        if not chunk:
            break
        chunks.append(chunk)
        total += len(chunk)
        if total > max_bytes:
            raise APIError(f"response over {max_bytes // (1 << 20)} MiB",
                           code="too_large")
    return b"".join(chunks)


def _default_transport(request, timeout, max_bytes=MAX_JSON_BYTES):
    opener = urllib.request.build_opener(_SafeRedirectHandler())
    deadline = time.monotonic() + max(1, timeout)
    try:
        with opener.open(request, timeout=timeout) as response:
            return response.status, _read_capped(
                response, max_bytes, deadline=deadline)
    except urllib.error.HTTPError as exc:  # 4xx/5xx still carry a body
        try:
            return exc.code, _read_capped(
                exc, MAX_ERROR_BYTES, deadline=deadline)
        except APIError:
            return exc.code, b""


# -- malformed-server sanitising --------------------------------------
# The UI assumes dicts with string/number fields. Anything else from
# the wire is coerced to a safe default here, once, instead of
# sprinkling isinstance checks through every GTK callback.

def _str(value, cap=20000):
    # Cap display strings: a malformed server must not hand GTK a
    # megabyte label/entry. Editors validate the server's own field
    # caps before saving, so a capped over-long value is refused
    # there rather than silently written back truncated.
    return value[:cap] if isinstance(value, str) else ""


def _int(value):
    if isinstance(value, bool):
        return None
    if isinstance(value, int) and abs(value) <= 10**15:
        return value
    if isinstance(value, float) and value.is_integer() and abs(value) <= 10**15:
        return int(value)
    return None


def _num(value):
    if isinstance(value, bool) or not isinstance(value, (int, float)):
        return None
    if isinstance(value, float) and not math.isfinite(value):
        return None
    if abs(value) > 10**15:
        return None
    return value


def _dict(value, what):
    if not isinstance(value, dict):
        raise APIError(f"The server sent a malformed {what} response.")
    return value


def _rows(value, what):
    if not isinstance(value, list):
        raise APIError(f"The server sent a malformed {what} response.")
    if len(value) > MAX_LIST_ROWS:
        # Never silently truncate at 20,000: a partial category /
        # location / tag / household list would look complete and
        # edits made against it could clear unseen references.
        raise APIError(
            f"The server sent more than {MAX_LIST_ROWS} {what} rows, "
            "so the list would be incomplete. Nothing was loaded "
            "from it.", code="too_large")
    return [row for row in value if isinstance(row, dict)]


def _dedupe_by_id(rows):
    """First occurrence wins for a repeated positive id, matching
    the Mac client: duplicate identities must not reach list
    widgets or editor dropdowns. Rows without a valid id are kept
    (malformed-field tolerance); they carry no identity to clash."""
    seen, out = set(), []
    for row in rows:
        ident = row.get("id") if isinstance(row, dict) else None
        if isinstance(ident, int) and not isinstance(ident, bool) \
                and ident > 0:
            if ident in seen:
                continue
            seen.add(ident)
        out.append(row)
    return out


def _clean_loan(loan):
    if not isinstance(loan, dict):
        return None
    return {
        "id": _int(loan.get("id")), "item_id": _int(loan.get("item_id")),
        "item_title": _str(loan.get("item_title")),
        "borrower": _str(loan.get("borrower")),
        "loaned_at": _str(loan.get("loaned_at")),
        "due_at": _str(loan.get("due_at")) or None,
        "returned_at": _str(loan.get("returned_at")) or None,
        "notes": _str(loan.get("notes")),
    }


def _clean_item(item):
    item = _dict(item, "item")
    tags = item.get("tags")
    photo_ids = item.get("photo_ids")
    # Server maxima: 50 tags, 100 photos. More is malformed: refuse
    # rather than silently truncating, because an editor save would
    # then drop the unseen extras (matching the Mac client).
    if isinstance(tags, list) and len(tags) > 50:
        raise APIError("The server sent an item with more than 50 "
                       "tags, so editing it here could drop some. "
                       "Nothing was loaded from it.", code="too_large")
    if isinstance(photo_ids, list) and len(photo_ids) > 100:
        raise APIError("The server sent an item with more than 100 "
                       "photos, so it cannot be shown completely. "
                       "Nothing was loaded from it.", code="too_large")
    return {
        "id": _int(item.get("id")), "title": _str(item.get("title")),
        "creator": _str(item.get("creator")),
        "category_id": _int(item.get("category_id")),
        "category_name": _str(item.get("category_name")),
        "format": _str(item.get("format")),
        "platform": _str(item.get("platform")),
        "condition": _str(item.get("condition")),
        "location_id": _int(item.get("location_id")),
        "location_name": _str(item.get("location_name")),
        "barcode": _str(item.get("barcode")), "isbn": _str(item.get("isbn")),
        "purchase_price_cents": _int(item.get("purchase_price_cents")),
        "purchase_date": _str(item.get("purchase_date")),
        "purchase_source": _str(item.get("purchase_source")),
        "notes": _str(item.get("notes")),
        "rating": _int(item.get("rating")),
        # Tag cap above the editor's 100: an over-long stored tag
        # is refused there, not silently truncated on save.
        "tags": list(dict.fromkeys(
            t[:500] for t in tags if isinstance(t, str)))
        if isinstance(tags, list) else [],
        "photo_ids": list(dict.fromkeys(
            p for p in (_int(x) for x in photo_ids)
            if p is not None and p > 0))
        if isinstance(photo_ids, list) else [],
        "active_loan": _clean_loan(item.get("active_loan")),
        "visibility": _str(item.get("visibility")) or "shared",
        "owner_id": _int(item.get("owner_id")),
        "created_at": _str(item.get("created_at")),
        "updated_at": _str(item.get("updated_at")),
    }


def _clean_category(row):
    return {"id": _int(row.get("id")), "name": _str(row.get("name")),
            "icon": _str(row.get("icon")), "color": _str(row.get("color")),
            "created_at": _str(row.get("created_at"))}


def _clean_location(row):
    return {"id": _int(row.get("id")), "name": _str(row.get("name")),
            "parent_id": _int(row.get("parent_id")),
            "notes": _str(row.get("notes")),
            "visibility": _str(row.get("visibility")) or "shared",
            "owner_id": _int(row.get("owner_id"))}


def _clean_stats(stats):
    stats = _dict(stats, "stats")

    def nested(name):
        value = stats.get(name)
        return value if isinstance(value, dict) else {}

    def buckets(name):
        if not isinstance(stats.get(name), list):
            return []
        rows = _rows(stats[name], "stats")
        if len(rows) > 5000:
            raise APIError(
                "The server sent more than 5000 stats buckets, so "
                "the dashboard would be incomplete.", code="too_large")
        return [{"name": _str(b.get("name"), 500),
                 "count": max(0, _num(b.get("count")) or 0),
                 "id": _int(b.get("id"))} for b in rows]

    ratings, completeness = nested("ratings"), nested("completeness")
    added, loans = nested("added"), nested("loans")
    def count(value):
        # Counts are never negative; a malformed server must not
        # put "-5 items" on the dashboard (Mac clamps the same way).
        return max(0, _int(value) or 0)

    average = _num(ratings.get("average"))
    total_value = _int(stats.get("total_value_cents"))
    return {
        "total_items": count(stats.get("total_items")),
        "total_value_cents": total_value if total_value is not None
        and total_value >= 0 else None,
        "active_loans": count(stats.get("active_loans")),
        "completeness": {"photos": count(completeness.get("photos")),
                         "without_photo": count(
                             completeness.get("without_photo"))},
        "added": {"last_30_days": count(added.get("last_30_days"))},
        "ratings": {"average": min(max(average, 0), 5)
                    if average is not None else None},
        "loans": {"overdue": count(loans.get("overdue"))},
        "by_category": buckets("by_category"),
        "by_location": buckets("by_location"),
        "by_format": buckets("by_format"),
        "by_tag": buckets("by_tag"),
        "by_platform": buckets("by_platform"),
        "by_condition": buckets("by_condition"),
        "top_creators": buckets("top_creators"),
    }


def _clean_household_user(row):
    row = _dict(row, "household user")
    user = {"id": _int(row.get("id")), "name": _str(row.get("name"), 1000),
            "role": _str(row.get("role"), 50),
            "created_at": _str(row.get("created_at"), 100),
            "revoked": row.get("revoked") is True}
    if isinstance(row.get("token"), str) and row["token"]:
        if len(row["token"]) > 512:
            # Never truncate a shown-once token: the copy the user
            # saves would simply not work.
            raise APIError("The server returned an implausibly "
                           "long household token.")
        user["token"] = row["token"]
    return user


def _clean_backup_status(data):
    data = _dict(data, "backup status")

    def text(name):
        value = data.get(name)
        return _str(value, 500) or None

    def flag(name):
        return data.get(name) is True

    def number(name, default, cap):
        value = _num(data.get(name))
        return min(max(value, 0), cap) if value is not None else default

    return {
        "last_backup_at": text("last_backup_at"),
        "last_restore_test_at": text("last_restore_test_at"),
        "last_export_at": text("last_export_at"),
        "backup_due": flag("backup_due"),
        "restore_test_due": flag("restore_test_due"),
        "export_reminder_due": flag("export_reminder_due"),
        "backup_interval_hours": number("backup_interval_hours", 24, 24 * 366),
        "export_reminder_days": int(number("export_reminder_days", 30, 36500)),
        "last_backup_error": text("last_backup_error"),
        "last_restore_test_error": text("last_restore_test_error"),
        # Admin-only server path: shown only in Settings, never logged.
        "last_backup_path": text("last_backup_path"),
    }


def _valid_id(value, what="id"):
    ident = _int(value)
    if ident is None or ident <= 0:
        raise APIError(f"That {what} is not valid; refresh and try again.")
    return ident


class APIClient:
    def __init__(self, base_url, token, transport=None, timeout=30):
        self.base_url = normalise_server_url(base_url)
        self.token = token if isinstance(token, str) else ""
        self.transport = transport or _default_transport
        self.timeout = timeout

    # -- plumbing -----------------------------------------------------
    def _url(self, path, query=None):
        url = self.base_url + "/api/v1/" + path.lstrip("/")
        if query:
            clean = {k: v for k, v in query.items() if v is not None and v != ""}
            if clean:
                url += "?" + urllib.parse.urlencode(clean)
        return url

    def _request(self, path, method="GET", query=None, body=None,
                 content_type=None, idempotent=False, auth=True,
                 max_bytes=MAX_JSON_BYTES):
        headers = {"Accept": "application/json", "User-Agent": USER_AGENT}
        if auth and self.token:
            headers["Authorization"] = "Bearer " + self.token
        if body is not None:
            headers["Content-Type"] = content_type or "application/json"
        if idempotent:
            # True generates a fresh key; a string is a caller-stable
            # key so retrying from the same dialog cannot duplicate.
            headers["Idempotency-Key"] = idempotent if isinstance(idempotent, str) \
                else str(uuid.uuid4())
        request = urllib.request.Request(
            self._url(path, query), data=body, headers=headers, method=method)
        try:
            status, data = self.transport(request, self.timeout, max_bytes)
        except RequestCancelled:
            raise  # cancellation is not a network failure
        except (TimeoutError, socket.timeout) as exc:
            raise APIError("timed out", code="timeout") from exc
        except urllib.error.URLError as exc:
            if isinstance(exc.reason, (TimeoutError, socket.timeout)):
                raise APIError("timed out", code="timeout") from exc
            raise APIError(f"Could not reach the server: {exc.reason}") from exc
        except OSError as exc:
            raise APIError(f"Could not reach the server: {exc}") from exc
        if not isinstance(data, (bytes, bytearray)):
            raise APIError("The server sent a response this app could not read.")
        if len(data) > max_bytes:  # injected transports included
            raise APIError(f"response over {max_bytes // (1 << 20)} MiB",
                           code="too_large")
        if isinstance(status, int) and 200 <= status < 300:
            return bytes(data)
        code, message = f"http_{status}", f"HTTP {status}"
        try:
            envelope = json.loads(bytes(data[:MAX_ERROR_BYTES]).decode("utf-8"))
            error = envelope["error"]
            if isinstance(error.get("code"), str):
                code = error["code"][:100]
            if isinstance(error.get("message"), str):
                message = error["message"][:500]
        except (ValueError, KeyError, TypeError, AttributeError,
                UnicodeDecodeError):
            pass
        raise APIError(message, status=status if isinstance(status, int) else None,
                       code=code)

    def _get(self, path, query=None):
        return self._decode(self._request(path, query=query))

    def _send(self, path, method, payload=None, idempotent=False):
        body = json.dumps(payload).encode() if payload is not None else None
        data = self._request(path, method=method, body=body, idempotent=idempotent)
        return self._decode(data) if data else None

    @staticmethod
    def _decode(data):
        try:
            return json.loads(data.decode("utf-8"))
        except (ValueError, UnicodeDecodeError, RecursionError) as exc:
            raise APIError("The server sent a response this app could not read.") from exc

    # -- connection ---------------------------------------------------
    def health(self):
        data = self._decode(self._request("health", auth=False))
        return isinstance(data, dict) and data.get("status") == "ok"

    def me(self):
        me = _dict(self._get("me"), "account")
        return {"name": _str(me.get("name"), 200),
                "role": _str(me.get("role"), 50),
                "id": _int(me.get("id")),
                "is_admin": me.get("is_admin") is True}

    def backup_status(self):
        return _clean_backup_status(self._get("backup-status"))

    def household_users(self):
        data = _dict(self._get("household/users"), "household")
        return _dedupe_by_id([_clean_household_user(r)
                              for r in _rows(data.get("users"),
                                             "household")])

    @staticmethod
    def _household_payload(name, role):
        name = name.strip() if isinstance(name, str) else ""
        if not name or len(name) > 200:
            raise APIError("Enter a household user name (at most "
                           "200 characters).")
        if role not in ("member", "readonly"):
            raise APIError("Household role must be member or readonly.")
        return {"name": name, "role": role}

    def create_household_user(self, name, role="member",
                              idempotency_key=None):
        return _clean_household_user(self._send(
            "household/users", "POST",
            self._household_payload(name, role),
            idempotent=idempotency_key or True))

    def update_household_user(self, user_id, name, role, revoked=False):
        payload = self._household_payload(name, role)
        payload["revoked"] = revoked is True
        return _clean_household_user(self._send(
            f"household/users/{_valid_id(user_id, 'household user')}",
            "PUT", payload))

    def rotate_household_token(self, user_id):
        result = _dict(self._send(
            f"household/users/{_valid_id(user_id, 'household user')}/token",
            "POST"), "household token")
        token = result.get("token")
        if not isinstance(token, str) or not token or len(token) > 512:
            raise APIError("The server did not return a usable "
                           "new token.")
        return {"id": _int(result.get("id")), "token": token}

    def delete_household_user(self, user_id):
        self._send(
            f"household/users/{_valid_id(user_id, 'household user')}",
            "DELETE")

    # -- items --------------------------------------------------------
    def items(self, search="", category_id=None, location_id=None, tag=None,
              loaned=None, sort="title", limit=100, offset=0):
        query = {"q": search.strip()[:500] if isinstance(search, str) else "",
                 "category_id": category_id, "location_id": location_id,
                 "tag": tag, "sort": sort,
                 "limit": max(1, min(500, _int(limit) or 100)),
                 "offset": min(1_000_000, max(0, _int(offset) or 0))}
        if loaned is not None:
            query["loaned"] = "true" if loaned else "false"
        page = _dict(self._get("items", query), "items")
        rows = _rows(page.get("items"), "items")
        if len(rows) > query["limit"]:
            raise APIError(
                "The server sent more items than the page size "
                "requested, so paging would be unreliable.",
                code="too_large")
        items = _dedupe_by_id([_clean_item(row) for row in rows])
        total = _int(page.get("total"))
        if total is not None and total > 10_000_000:
            raise APIError("The server sent an implausible item "
                           "total.", code="too_large")
        # "received" is the raw row count before de-duplication:
        # pagination must advance the server offset by rows sent,
        # not rows kept, or a page containing duplicates is
        # re-requested and paging stalls short of the total.
        return {"items": items, "received": len(rows),
                "total": total if total is not None and total >= len(items)
                else len(items)}

    def item(self, item_id):
        return _clean_item(self._get(f"items/{_valid_id(item_id, 'item')}"))

    def create_item(self, payload, idempotency_key=None):
        return _clean_item(self._send("items", "POST", payload,
                                      idempotent=idempotency_key or True))

    def update_item(self, item_id, payload):
        return _clean_item(self._send(
            f"items/{_valid_id(item_id, 'item')}", "PUT", payload))

    def delete_item(self, item_id):
        self._send(f"items/{_valid_id(item_id, 'item')}", "DELETE")

    # -- photos -------------------------------------------------------
    def photo_data(self, photo_id):
        return self._request(f"photos/{_valid_id(photo_id, 'photo')}",
                             max_bytes=MAX_PHOTO_BYTES)

    def upload_photo(self, item_id, data, filename, idempotency_key=None):
        if not isinstance(data, (bytes, bytearray)) or not data:
            raise APIError("That photo file is empty or unreadable.")
        if len(data) > MAX_PHOTO_BYTES:
            raise APIError("Photos can be at most 10 MiB.", code="too_large")
        boundary = "agentic-" + uuid.uuid4().hex
        safe = "".join(ch for ch in str(filename)
                       if ch not in '"\r\n/\\' and ord(ch) >= 0x20) or "photo"
        mime = mimetypes.guess_type(safe)[0] or "application/octet-stream"
        body = (
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="file"; filename="{safe}"\r\n'
            f"Content-Type: {mime}\r\n\r\n"
        ).encode() + bytes(data) + f"\r\n--{boundary}--\r\n".encode()
        result = self._request(
            f"items/{_valid_id(item_id, 'item')}/photos", method="POST",
            body=body, content_type=f"multipart/form-data; boundary={boundary}",
            idempotent=idempotency_key or True)
        return _dict(self._decode(result), "photo")

    def delete_photo(self, photo_id):
        self._send(f"photos/{_valid_id(photo_id, 'photo')}", "DELETE")

    # -- categories / locations / tags --------------------------------
    def categories(self):
        return _dedupe_by_id(
            [_clean_category(r)
             for r in _rows(self._get("categories"), "categories")])

    def create_category(self, payload, idempotency_key=None):
        return _clean_category(self._send(
            "categories", "POST", payload,
            idempotent=idempotency_key or True))

    def update_category(self, category_id, payload):
        return _clean_category(self._send(
            f"categories/{_valid_id(category_id, 'category')}", "PUT", payload))

    def delete_category(self, category_id, force=False):
        query = {"force": "true"} if force else None
        self._request(f"categories/{_valid_id(category_id, 'category')}",
                      method="DELETE", query=query)

    def locations(self):
        return _dedupe_by_id(
            [_clean_location(r)
             for r in _rows(self._get("locations"), "locations")])

    def create_location(self, payload, idempotency_key=None):
        return _clean_location(self._send("locations", "POST", payload,
                                          idempotent=idempotency_key or True))

    def update_location(self, location_id, payload):
        return _clean_location(self._send(
            f"locations/{_valid_id(location_id, 'location')}", "PUT", payload))

    def delete_location(self, location_id, force=False):
        query = {"force": "true"} if force else None
        self._request(f"locations/{_valid_id(location_id, 'location')}",
                      method="DELETE", query=query)

    def tags(self):
        return _dedupe_by_id(
            [{"id": _int(r.get("id")), "name": _str(r.get("name")),
              "count": max(0, _int(r.get("count")) or 0)}
             for r in _rows(self._get("tags"), "tags")])

    def delete_tag(self, tag_id):
        self._send(f"tags/{_valid_id(tag_id, 'tag')}", "DELETE")

    # -- loans --------------------------------------------------------
    def loans(self, active=None, limit=200, offset=0):
        rows, _received = self._loans_page(active=active, limit=limit,
                                           offset=offset)
        return rows

    def _loans_page(self, active=None, limit=200, offset=0):
        """(de-duplicated rows, raw rows received). Pagination
        advances by the raw count; see items()."""
        query = {"limit": max(1, min(1000, _int(limit) or 200)),
                 "offset": min(1_000_000, max(0, _int(offset) or 0))}
        if active is not None:
            query["active"] = "true" if active else "false"
        rows = _rows(self._get("loans", query), "loans")
        if len(rows) > query["limit"]:
            raise APIError(
                "The server sent more loans than the page size "
                "requested, so paging would be unreliable.",
                code="too_large")
        cleaned = [loan for loan in (_clean_loan(r) for r in rows)
                   if loan is not None]
        return _dedupe_by_id(cleaned), len(rows)

    def loans_all(self, active=None, page_size=200, max_items=2000):
        """Every loan, paging until a short page. Returns
        (rows, truncated): truncated is True only when max_items
        was hit with more apparently available, so the UI can say
        so instead of silently showing a partial list."""
        rows, offset, seen = [], 0, set()
        page_size = max(1, min(1000, _int(page_size) or 200))
        max_items = max(1, min(20000, _int(max_items) or 2000))
        while len(rows) < max_items:
            want = min(page_size, max_items - len(rows))
            page, received = self._loans_page(
                active=active, limit=want, offset=offset)
            offset += received
            fresh = [loan for loan in page
                     if loan.get("id") not in seen]
            seen.update(loan.get("id") for loan in fresh)
            rows.extend(fresh)
            if received < want:
                return rows, False
            if not fresh:
                # A server repeating the same page forever must not
                # loop (or fill the cap with duplicates): stop and
                # report truncation honestly.
                return rows, True
        # Exactly at the cap: one probe row decides truncation.
        probe = self.loans(active=active, limit=1, offset=offset)
        return rows, bool(probe)

    def loan_item(self, item_id, payload, idempotency_key=None):
        result = self._send(f"items/{_valid_id(item_id, 'item')}/loan",
                            "POST", payload,
                            idempotent=idempotency_key or True)
        return _clean_loan(result) or {}

    def return_loan(self, loan_id):
        result = self._send(f"loans/{_valid_id(loan_id, 'loan')}/return", "POST")
        return _clean_loan(result) or {}

    # -- stats / export -----------------------------------------------
    def stats(self):
        return _clean_stats(self._get("stats"))

    def export_data(self, fmt):
        if fmt not in ("json", "csv"):
            raise APIError("Export format must be json or csv.")
        return self._request("export", query={"format": fmt},
                             max_bytes=MAX_EXPORT_BYTES)
