"""Stdlib-only client for the agentic REST API (/api/v1, bearer token).

No third-party dependencies: urllib does the HTTP, so the app runs on a
stock Raspberry Pi OS / Debian / Ubuntu Python 3.11+ install. The
transport is injectable so unit tests never touch the network.
"""
from __future__ import annotations

import ipaddress
import json
import mimetypes
import urllib.error
import urllib.parse
import urllib.request
import uuid

USER_AGENT = "agentic-linux/0.1.0"


class APIError(Exception):
    def __init__(self, message, status=None, code=None):
        super().__init__(message)
        self.message = message
        self.status = status
        self.code = code

    @property
    def user_message(self):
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


def _is_local_host(host):
    """True for localhost, mDNS .local names and private/loopback IPs."""
    host = (host or "").lower().rstrip(".")
    if host in ("localhost",) or host.endswith(".local"):
        return True
    try:
        addr = ipaddress.ip_address(host)
    except ValueError:
        return False
    return addr.is_private or addr.is_loopback or addr.is_link_local


def normalise_server_url(raw):
    """Return a canonical base URL or raise APIError. Accepts a bare
    host:port (assumes http, the LAN default) and strips any trailing
    slash or /api/v1 suffix the user pasted in."""
    text = (raw or "").strip()
    if not text:
        raise APIError("Enter the server address, e.g. your-server.local:8471")
    if "://" not in text:
        # Bare host: plain HTTP only for local/LAN servers (the agentic
        # server's LAN mode); anything public defaults to HTTPS so the
        # bearer token is never sent in cleartext over the internet.
        host = text.split("/")[0].rsplit(":", 1)[0].strip("[]")
        scheme = "http" if _is_local_host(host) else "https"  # NOSONAR LAN-only, see _is_local_host
        text = scheme + "://" + text
    parts = urllib.parse.urlsplit(text)
    if parts.scheme not in ("http", "https") or not parts.hostname:
        raise APIError("That server address does not look valid. Use e.g. your-server.local:8471")
    if parts.scheme == "http" and not _is_local_host(parts.hostname):
        raise APIError("Plain HTTP is only allowed for local/LAN servers; "
                       "use HTTPS for a public address so the token stays private.")
    if parts.username or parts.password:
        raise APIError("Put the token in the token field, not in the server address.")
    path = parts.path.rstrip("/")
    if path.endswith("/api/v1"):
        path = path[: -len("/api/v1")]
    return urllib.parse.urlunsplit((parts.scheme, parts.netloc, path, "", ""))


class _SafeRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Never forward Authorization cross-origin or https->http."""
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        new = super().redirect_request(req, fp, code, msg, headers, newurl)
        if new is None:
            return None
        old = urllib.parse.urlsplit(req.full_url)
        dest = urllib.parse.urlsplit(new.full_url)
        if old.scheme == "https" and dest.scheme != "https":
            raise APIError("Refused insecure redirect from HTTPS server.")
        if (old.scheme, old.netloc) != (dest.scheme, dest.netloc):
            new.remove_header("Authorization")
        return new


def _default_transport(request, timeout):
    opener = urllib.request.build_opener(_SafeRedirectHandler())
    try:
        with opener.open(request, timeout=timeout) as response:
            return response.status, response.read()
    except urllib.error.HTTPError as exc:  # 4xx/5xx still carry a body
        return exc.code, exc.read()


class APIClient:
    def __init__(self, base_url, token, transport=None, timeout=30):
        self.base_url = normalise_server_url(base_url)
        self.token = token or ""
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
                 content_type=None, idempotent=False, auth=True):
        headers = {"Accept": "application/json", "User-Agent": USER_AGENT}
        if auth and self.token:
            headers["Authorization"] = "Bearer " + self.token
        if body is not None:
            headers["Content-Type"] = content_type or "application/json"
        if idempotent:
            headers["Idempotency-Key"] = str(uuid.uuid4())
        request = urllib.request.Request(
            self._url(path, query), data=body, headers=headers, method=method)
        try:
            status, data = self.transport(request, self.timeout)
        except (urllib.error.URLError, OSError, TimeoutError) as exc:
            raise APIError(f"Could not reach the server: {exc}") from exc
        if 200 <= status < 300:
            return data
        code, message = f"http_{status}", f"HTTP {status}"
        try:
            envelope = json.loads(data.decode("utf-8"))
            code = envelope["error"]["code"]
            message = envelope["error"]["message"]
        except (ValueError, KeyError, TypeError, UnicodeDecodeError):
            pass
        raise APIError(message, status=status, code=code)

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
        except (ValueError, UnicodeDecodeError) as exc:
            raise APIError("The server sent a response this app could not read.") from exc

    # -- connection ---------------------------------------------------
    def health(self):
        data = self._request("health", auth=False)
        return self._decode(data).get("status") == "ok"

    def me(self):
        return self._get("me")

    def backup_status(self):
        return self._get("backup-status")

    def household_users(self):
        return self._get("household/users").get("users", [])

    # -- items --------------------------------------------------------
    def items(self, search="", category_id=None, location_id=None, tag=None,
              loaned=None, sort="title", limit=100, offset=0):
        query = {"q": search.strip(), "category_id": category_id,
                 "location_id": location_id, "tag": tag, "sort": sort,
                 "limit": limit, "offset": offset}
        if loaned is not None:
            query["loaned"] = "true" if loaned else "false"
        return self._get("items", query)

    def item(self, item_id):
        return self._get(f"items/{int(item_id)}")

    def create_item(self, payload):
        return self._send("items", "POST", payload, idempotent=True)

    def update_item(self, item_id, payload):
        return self._send(f"items/{int(item_id)}", "PUT", payload)

    def delete_item(self, item_id):
        self._send(f"items/{int(item_id)}", "DELETE")

    # -- photos -------------------------------------------------------
    def photo_data(self, photo_id):
        return self._request(f"photos/{int(photo_id)}")

    def upload_photo(self, item_id, data, filename):
        boundary = "agentic-" + uuid.uuid4().hex
        safe = filename.replace('"', "").replace("\r", "").replace("\n", "") or "photo"
        mime = mimetypes.guess_type(safe)[0] or "application/octet-stream"
        body = (
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="file"; filename="{safe}"\r\n'
            f"Content-Type: {mime}\r\n\r\n"
        ).encode() + data + f"\r\n--{boundary}--\r\n".encode()
        result = self._request(
            f"items/{int(item_id)}/photos", method="POST", body=body,
            content_type=f"multipart/form-data; boundary={boundary}",
            idempotent=True)
        return self._decode(result)

    def delete_photo(self, photo_id):
        self._send(f"photos/{int(photo_id)}", "DELETE")

    # -- categories / locations / tags --------------------------------
    def categories(self):
        return self._get("categories")

    def create_category(self, payload):
        return self._send("categories", "POST", payload, idempotent=True)

    def update_category(self, category_id, payload):
        return self._send(f"categories/{int(category_id)}", "PUT", payload)

    def delete_category(self, category_id, force=False):
        query = {"force": "true"} if force else None
        self._request(f"categories/{int(category_id)}", method="DELETE", query=query)

    def locations(self):
        return self._get("locations")

    def create_location(self, payload):
        return self._send("locations", "POST", payload, idempotent=True)

    def update_location(self, location_id, payload):
        return self._send(f"locations/{int(location_id)}", "PUT", payload)

    def delete_location(self, location_id, force=False):
        query = {"force": "true"} if force else None
        self._request(f"locations/{int(location_id)}", method="DELETE", query=query)

    def tags(self):
        return self._get("tags")

    def delete_tag(self, tag_id):
        self._send(f"tags/{int(tag_id)}", "DELETE")

    # -- loans --------------------------------------------------------
    def loans(self, active=None, limit=200, offset=0):
        query = {"limit": limit, "offset": offset}
        if active is not None:
            query["active"] = "true" if active else "false"
        return self._get("loans", query)

    def loan_item(self, item_id, payload):
        return self._send(f"items/{int(item_id)}/loan", "POST", payload, idempotent=True)

    def return_loan(self, loan_id):
        return self._send(f"loans/{int(loan_id)}/return", "POST")

    # -- stats / export -----------------------------------------------
    def stats(self):
        return self._get("stats")

    def export_data(self, fmt):
        if fmt not in ("json", "csv"):
            raise APIError("Export format must be json or csv.")
        return self._request("export", query={"format": fmt})
