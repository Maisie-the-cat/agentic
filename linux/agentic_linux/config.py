"""Settings + token storage.

The token goes to the Secret Service (GNOME Keyring / KWallet via
libsecret, `gir1.2-secret-1`) when that is available and a keyring
answers. Otherwise it falls back to the JSON config file, which is
created mode 0600 inside a 0700 directory under
$XDG_CONFIG_HOME/agentic-linux/ (default ~/.config/agentic-linux/).
The fallback is documented in linux/README.md and surfaced in the
Settings screen — it protects against other local users, not against
anything already running as you. The server URL and appearance are
not secret and always live in the config file; the token is only
written there when the keyring path fails.
"""
from __future__ import annotations

import json
import os
import stat
import threading
import uuid

SECRET_SCHEMA_NAME = "org.maisie-the-cat.Agentic"
SECRET_ATTRIBUTES = {"application": "agentic-linux", "kind": "server-token"}


def config_dir(env=None):
    env = os.environ if env is None else env
    base = env.get("XDG_CONFIG_HOME") or os.path.join(os.path.expanduser("~"), ".config")
    return os.path.join(base, "agentic-linux")


class _LibsecretStore:
    """Thin wrapper; construction raises if libsecret is unusable."""

    def __init__(self):
        import gi

        gi.require_version("Secret", "1")
        from gi.repository import Secret

        self._secret = Secret
        self._schema = Secret.Schema.new(
            SECRET_SCHEMA_NAME, Secret.SchemaFlags.NONE,
            {k: Secret.SchemaAttributeType.STRING for k in SECRET_ATTRIBUTES})

    def get(self):
        return self._secret.password_lookup_sync(
            self._schema, SECRET_ATTRIBUTES, None)

    def set(self, token):
        ok = self._secret.password_store_sync(
            self._schema, SECRET_ATTRIBUTES, self._secret.COLLECTION_DEFAULT,
            "agentic server token", token, None)
        if not ok:
            raise OSError("libsecret refused to store the token")

    def clear(self):
        # password_clear_sync returns whether anything was removed;
        # False with an item still present is indistinguishable from
        # "nothing to clear", so verify by lookup afterwards.
        self._secret.password_clear_sync(self._schema, SECRET_ATTRIBUTES, None)
        if self.get():
            raise OSError("libsecret still holds the token after clear")


def _default_secret_store():
    # No session bus (headless/SSH/CI): libsecret would try to
    # autolaunch D-Bus and can stall; go straight to the file fallback.
    if not os.environ.get("DBUS_SESSION_BUS_ADDRESS"):
        return None
    try:
        return _LibsecretStore()
    except Exception:
        return None


class Config:
    def __init__(self, directory=None, secret_store="auto"):
        self.directory = directory or config_dir()
        self.path = os.path.join(self.directory, "config.json")
        self.server_url = ""
        self.appearance = "system"  # system | light | dark
        self.token = ""
        # Server the stored token belongs to. A token must never be
        # sent to a different server just because server_url changed
        # (hand-edited config, restored backup); load() drops a
        # token whose binding does not match. "" = legacy/unbound.
        self.token_server_url = ""
        # "libsecret" | "file" | "" (no token stored)
        self.token_storage = ""
        self._secret = _default_secret_store() if secret_store == "auto" else secret_store
        # save() is called from worker threads (appearance, settings,
        # forget-token); serialise so two saves cannot interleave on
        # the same tmp file or resurrect a just-forgotten token.
        self._save_lock = threading.Lock()
        # Only an explicit forget clears the keyring. A routine save
        # with no token loaded (e.g. appearance before connecting, or
        # a token bound to another server) must not delete a stored
        # token it never loaded.
        self._clear_secret_on_save = False
        self.load()

    def load(self):
        data = {}
        try:
            if os.path.getsize(self.path) > 1 << 20:
                raise ValueError("config file implausibly large")
            with open(self.path, encoding="utf-8") as handle:
                data = json.load(handle)
        except (OSError, ValueError):
            data = {}
        if not isinstance(data, dict):  # malformed/hand-edited file
            data = {}
        url = data.get("server_url", "")
        self.server_url = url[:2048] if isinstance(url, str) else ""
        bound = data.get("token_server_url", "")
        self.token_server_url = bound[:2048] if isinstance(bound, str) else ""
        appearance = data.get("appearance", "system")
        appearance = appearance if isinstance(appearance, str) else "system"
        self.appearance = appearance if appearance in ("system", "light", "dark") else "system"
        self.token = ""
        self.token_storage = ""
        if self._secret is not None:
            try:
                found = self._secret.get()
            except Exception:
                found = None
            if isinstance(found, str) and found:
                if self._token_bound_ok():
                    self.token = found
                    self.token_storage = "libsecret"
                return
        if isinstance(data.get("token"), str) and data["token"] \
                and self._token_bound_ok():
            self.token = data["token"]
            self.token_storage = "file"

    def _token_bound_ok(self):
        if not self.token_server_url:
            return True
        if self.token_server_url == self.server_url:
            return True
        # Equivalent spellings of one server (host case, root dot,
        # explicit default port, pasted /api/v1) are the same
        # binding; anything else is a different server.
        try:
            from .api import normalise_server_url
            return (normalise_server_url(self.token_server_url)
                    == normalise_server_url(self.server_url))
        except Exception:
            return False

    def save(self):
        """Persist settings; returns where the token ended up."""
        with self._save_lock:
            return self._save_locked()

    def _save_locked(self):
        os.makedirs(self.directory, mode=0o700, exist_ok=True)
        try:
            os.chmod(self.directory, 0o700)
        except OSError:
            pass
        data = {"server_url": self.server_url, "appearance": self.appearance}
        stored = ""
        if self.token:
            self._clear_secret_on_save = False
            # Bind the token to the server it was verified against.
            self.token_server_url = self.server_url
            data["token_server_url"] = self.token_server_url
            if self._secret is not None:
                try:
                    self._secret.set(self.token)
                    stored = "libsecret"
                except Exception:
                    stored = ""
            if not stored:
                data["token"] = self.token
                stored = "file"
        elif self._clear_secret_on_save:
            if self._secret is not None:
                # Forget must not fail silently: if the keyring still
                # holds the token it would resurrect on next launch.
                # Propagate so the UI can say so; the config file is
                # not rewritten claiming a forget that did not happen.
                self._secret.clear()
            self._clear_secret_on_save = False
            self.token_server_url = ""
        elif self.token_server_url:
            # Routine save with no token loaded (appearance change,
            # or a token bound to a different server than the one
            # now in server_url): the keyring may still hold that
            # token, so its binding must survive this save. Erasing
            # it would make the stored token "legacy/unbound" and
            # the next launch would load it for whatever server_url
            # then says -- sending one server's token to another.
            data["token_server_url"] = self.token_server_url
        # Write via a fresh fd with 0600 so a pre-existing looser file
        # is tightened, and rename so a crash cannot truncate settings.
        tmp = f"{self.path}.{os.getpid()}.{uuid.uuid4().hex}.tmp"
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        try:
            payload = (json.dumps(data, indent=2) + "\n").encode()
            while payload:  # os.write may write only part
                payload = payload[os.write(fd, payload):]
        finally:
            os.close(fd)
        try:
            os.chmod(tmp, 0o600)
            os.replace(tmp, self.path)
        finally:
            try:
                os.unlink(tmp)
            except OSError:
                pass
        self.token_storage = stored
        return stored

    def clear_token(self):
        self.token = ""
        self.token_server_url = ""
        self._clear_secret_on_save = True
        self.save()

    def file_mode(self):
        try:
            return stat.S_IMODE(os.stat(self.path).st_mode)
        except OSError:
            return None
