"""GTK4 / libadwaita UI. Minimum versions: GTK 4.8, libadwaita 1.2
(Raspberry Pi OS Bookworm and newer; Ubuntu 22.04+). All network work
runs on worker threads; results come back via GLib.idle_add.
"""
from __future__ import annotations

import collections
import os
import sys
import uuid

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
gi.require_version("GdkPixbuf", "2.0")
from gi.repository import Adw, Gdk, GdkPixbuf, Gio, GLib, Gtk  # noqa: E402

from . import APP_ID, __version__
from .api import (APIClient, APIError, MAX_PHOTO_BYTES,
                  RequestCancelled, normalise_server_url)
from .config import Config
from .jobs import JobRunner
from . import util

PAGE_SIZE = 100
MAX_RENDER_ROWS = 1000      # categories/locations/loans rows built at once
MAX_PHOTO_CACHE = 24        # decoded textures kept (LRU)
MAX_PHOTOS_SHOWN = 48       # photo holders/jobs built at once
MAX_ITEMS_LOADED = 5000     # rows kept in memory via Load more
MAX_OVERDUE_SHOWN = 50


def label(text, css=None, wrap=True, xalign=0.0):
    # Malformed server strings must not reach GTK as non-strings or
    # as megabyte labels that freeze layout on a Pi.
    text = text if isinstance(text, str) else str(text or "")
    if len(text) > 20000:
        text = text[:20000] + "…"
    widget = Gtk.Label(label=text, wrap=wrap, xalign=xalign)
    if css:
        widget.add_css_class(css)
    return widget


def box(orientation=Gtk.Orientation.VERTICAL, spacing=8, margin=12):
    widget = Gtk.Box(orientation=orientation, spacing=spacing)
    for setter in (widget.set_margin_top, widget.set_margin_bottom,
                   widget.set_margin_start, widget.set_margin_end):
        setter(margin)
    return widget


def scrolled(child):
    view = Gtk.ScrolledWindow(hexpand=True, vexpand=True)
    view.set_child(child)
    return view


def dropdown(strings):
    return Gtk.DropDown.new_from_strings(strings or ["—"])


class MainWindow(Adw.ApplicationWindow):
    def __init__(self, app, config, smoke=False):
        super().__init__(application=app, title="agentic",
                         default_width=1100, default_height=720)
        self.config = config
        self.smoke = smoke
        self.client = None
        self.me = None
        self.categories = []
        self.locations = []
        self.items = []
        self.items_total = 0
        self.selected_item = None
        self.photo_cache = collections.OrderedDict()
        self._session_generation = 0
        self._search_timer = None
        # Bounded workers/queue: refresh, search and photo loads can
        # never spawn unbounded threads on the Pi. Keyed jobs
        # supersede queued duplicates silently.
        self._runner = JobRunner(max_workers=4, max_pending=128)
        self._filling_filters = False
        self._filter_entries = {}
        self._items_loading = False
        self._items_next_offset = 0
        self._loans_truncated = False
        self._inflight = set()
        self.backup_status = None
        self.household_users = []
        self._open_dialogs = set()
        self._household_create_key = None

        self.apply_appearance()
        self.toast = Adw.ToastOverlay()
        root = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
        header = Adw.HeaderBar()
        self.header_title = Adw.WindowTitle(title="agentic", subtitle="not connected")
        header.set_title_widget(self.header_title)
        refresh = Gtk.Button(icon_name="view-refresh-symbolic",
                             tooltip_text="Refresh")
        refresh.connect("clicked", lambda *_: self.refresh_all())
        header.pack_end(refresh)
        add = Gtk.Button(icon_name="list-add-symbolic", tooltip_text="Add item")
        add.add_css_class("suggested-action")
        add.connect("clicked", lambda *_: self.edit_item(None))
        header.pack_end(add)
        root.append(header)

        self.stack = Gtk.Stack(hexpand=True, vexpand=True)
        self.stack.set_transition_type(Gtk.StackTransitionType.CROSSFADE)
        self.sidebar = Gtk.ListBox()
        self.sidebar.add_css_class("navigation-sidebar")
        self.pages = {}
        for name, title, icon in [
                ("dashboard", "Dashboard", "view-grid-symbolic"),
                ("items", "Items", "view-list-symbolic"),
                ("categories", "Categories", "folder-symbolic"),
                ("locations", "Locations", "mark-location-symbolic"),
                ("loans", "Loans", "mail-send-symbolic"),
                ("import", "Import / Export", "document-save-symbolic"),
                ("settings", "Settings", "preferences-system-symbolic")]:
            row = Gtk.ListBoxRow()
            row.page_name = name
            inner = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=10)
            inner.set_margin_top(8); inner.set_margin_bottom(8)
            inner.set_margin_start(10); inner.set_margin_end(10)
            inner.append(Gtk.Image.new_from_icon_name(icon))
            inner.append(label(title))
            row.set_child(inner)
            self.sidebar.append(row)
        self.sidebar.connect("row-activated", self._on_page)
        side = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
        side.set_size_request(210, -1)
        side.append(scrolled(self.sidebar))

        self._build_dashboard()
        self._build_items()
        self._build_categories()
        self._build_locations()
        self._build_loans()
        self._build_import()
        self._build_settings()
        for name, page in self.pages.items():
            self.stack.add_named(page, name)

        paned = Gtk.Paned(orientation=Gtk.Orientation.HORIZONTAL)
        paned.set_start_child(side)
        paned.set_end_child(self.stack)
        paned.set_position(215)
        paned.set_shrink_start_child(False)
        root.append(paned)
        self.toast.set_child(root)
        self.set_content(self.toast)
        self.sidebar.select_row(self.sidebar.get_row_at_index(0))
        self.stack.set_visible_child_name("dashboard")

        if config.server_url and config.token:
            self.connect_client(show_errors=False)
        else:
            self.stack.set_visible_child_name("settings")
            self.sidebar.select_row(self.sidebar.get_row_at_index(6))
            self.show_toast("Enter your server address and token to connect.")
        if smoke:
            GLib.timeout_add(600, self._smoke_quit)

    # -- plumbing -----------------------------------------------------
    def _smoke_quit(self):
        print("agentic-linux smoke test: window constructed OK", flush=True)
        self.get_application().quit()
        return False

    def show_toast(self, message):
        self.toast.add_toast(Adw.Toast.new(str(message)))

    def show_error(self, exc):
        message = exc.user_message if isinstance(exc, APIError) else str(exc)
        self.show_toast(message)

    def run_async(self, work, on_done=None, on_error=None, key=None,
                  session_bound=True):
        """Queue work on the bounded runner.

        With a key, a newer submission supersedes a queued older one
        (silently — being replaced is not a network failure) and a
        running older job's result is dropped when it lands. Returns
        False when the queue is full; the caller decides whether
        that is worth a toast."""
        generation = self._session_generation
        token_box = {}

        def current():
            if session_bound and generation != self._session_generation:
                return False
            return key is None or self._runner.is_current(
                key, token_box.get("token"))

        def done(result):
            if on_done:
                def deliver():
                    # GLib repeats an idle source while its callback
                    # returns truthy; on_done may return a tuple
                    # (toast, render, refresh), so always return
                    # False explicitly or this loops forever.
                    if current():
                        on_done(result)
                    self._runner.forget(key, token_box.get("token"))
                    return False
                GLib.idle_add(deliver)

        def failed(exc):
            handler = on_error or self.show_error
            def deliver():
                if current():
                    handler(exc)
                self._runner.forget(key, token_box.get("token"))
                return False
            GLib.idle_add(deliver)

        def guarded_work():
            # A job queued before disconnect/server-switch must not run

            # at all: its mutation would land on the previous server

            # after the user left it. Local config saves opt out via

            # session_bound=False. Already-running work cannot be

            # cancelled (urllib); its result is dropped by current().
            if session_bound and generation != self._session_generation:

                raise RequestCancelled()
            return work()

        token = self._runner.submit(guarded_work, on_done=done, on_error=failed,
                                    key=key)
        token_box["token"] = token
        return token is not None

    def _busy_toast(self):
        self.show_toast("Busy — wait for the current work to "
                        "finish, then try again.")

    def _run_or_busy(self, work, on_done=None, key=None):
        """Queue a mutation, or say plainly that it was dropped
        because the bounded queue is full (never silently)."""
        if not self.run_async(work, on_done=on_done, key=key):
            self._busy_toast()

    def require_client(self):
        if self.client is None:
            self.show_toast("Connect to a server first (Settings).")
            self.stack.set_visible_child_name("settings")
            return None
        return self.client

    def _present_dialog(self, dialog):
        """Present a dialog/chooser tied to this session.

        _new_session closes everything registered here: an editor,
        delete confirmation or file chooser opened against the old
        server must not save/delete/export against the new one (or
        keep the old inventory/token on screen after disconnect).
        """
        self._open_dialogs.add(dialog)

        def forget(*_args):
            self._open_dialogs.discard(dialog)
            return False

        for signal in ("close-request", "response", "destroy"):
            try:
                dialog.connect(signal, forget)
            except Exception:
                pass
        dialog.present() if hasattr(dialog, "present") else dialog.show()
        return dialog

    @property
    def is_admin(self):
        return bool(self.me) and (self.me.get("is_admin")
                                  or self.me.get("role") == "admin")

    @property
    def can_write(self):
        return bool(self.me) and self.me.get("role") != "readonly"

    def guard_write(self):
        if self.require_client() is None:
            return False
        if self.me and not self.can_write:
            self.show_toast("This token is read-only.")
            return False
        return True

    def apply_appearance(self):
        manager = Adw.StyleManager.get_default()
        scheme = {"dark": Adw.ColorScheme.FORCE_DARK,
                  "light": Adw.ColorScheme.FORCE_LIGHT}.get(
                      self.config.appearance, Adw.ColorScheme.DEFAULT)
        manager.set_color_scheme(scheme)

    def _on_page(self, _list, row):
        if row is not None:
            self.stack.set_visible_child_name(row.page_name)

    def _new_session(self):
        self._session_generation += 1
        # Close editors/confirms/choosers from the old session first:
        # their captured ids/client belong to the previous server.
        for dialog in list(getattr(self, "_open_dialogs", [])):
            try:
                dialog.close()
            except Exception:
                try:
                    dialog.destroy()
                except Exception:
                    pass
        if hasattr(self, "_open_dialogs"):
            self._open_dialogs.clear()
        if getattr(self, "_search_timer", None):
            GLib.source_remove(self._search_timer)
            self._search_timer = None
        self.client = None
        self.me = None
        self.backup_status = None
        self.household_users = []
        self._household_create_key = None
        self.categories = []; self.locations = []; self.items = []
        self.items_total = 0; self.selected_item = None
        self.photo_cache.clear()
        self._items_loading = False
        self._items_next_offset = 0
        self._loans_truncated = False
        if hasattr(self, "_inflight"):
            self._inflight.clear()
        if hasattr(self, "load_more"):
            self.load_more.set_sensitive(True)
            self.load_more.set_visible(False)
        # Clearing the lists is not enough: the previous server's
        # inventory must leave the screen on disconnect/switch, not
        # sit rendered until the next successful refresh.
        if hasattr(self, "dashboard_box"):
            self._render_dashboard(None, [], False)
        if hasattr(self, "item_list"):
            child = self.item_list.get_first_child()
            while child:
                nxt = child.get_next_sibling()
                self.item_list.remove(child)
                child = nxt
            self.items_status.set_label("")
        if hasattr(self, "detail_box"):
            self._render_detail(None)
        if hasattr(self, "category_list"):
            self._render_categories()
        if hasattr(self, "location_list"):
            self._render_locations()
        if hasattr(self, "loan_list"):
            self._render_loans([], False)
        if hasattr(self, "category_drop"):
            self._fill_filter_dropdowns()
        # No stale-session leftovers on screen: header, search text
        # and filters from the previous server must not carry over.
        if hasattr(self, "header_title"):
            self.header_title.set_subtitle("not connected")
        if hasattr(self, "search"):
            self.search.set_text("")
            if self._search_timer:
                GLib.source_remove(self._search_timer)
                self._search_timer = None
            self.sort_drop.set_selected(0)
            self.loaned_drop.set_selected(0)
        if hasattr(self, "loans_drop"):
            self.loans_drop.set_selected(0)
        if hasattr(self, "connect_button"):
            # A save/verify dropped by the session change must not
            # leave Settings buttons disabled forever.
            self.connect_button.set_sensitive(True)
            self.forget_button.set_sensitive(True)
        if hasattr(self, "household_list"):
            self._render_household()
        if hasattr(self, "export_reminder_label"):
            self.export_reminder_label.set_label("")

    def connect_client(self, show_errors=True):
        self._new_session()
        try:
            self.client = APIClient(self.config.server_url, self.config.token)
        except APIError as exc:
            if show_errors:
                self.show_error(exc)
            return
        client = self.client

        def work():
            if not client.health():
                raise APIError("That server answered but did not report healthy.")
            return True, client.me()
        self.run_async(work, key="connect", on_done=self._connected,
                       on_error=self.show_error if show_errors else
                       lambda exc: self.show_toast(
                           "Saved server unreachable — check Settings."))

    def _connected(self, result):
        _healthy, self.me = result
        role = self.me.get("role", "")
        self.header_title.set_subtitle(
            f"{self.config.server_url} · {self.me.get('name', '')} ({role})")
        self.show_toast("Connected.")
        self.refresh_all()

    def refresh_all(self):
        client = self.require_client()
        if client is None:
            return

        is_admin = self.is_admin

        def work():
            # Sequential in one job; loans paged in full (with an
            # explicit truncation flag) instead of silently stopping
            # at the first page.
            loans, truncated = client.loans_all(active=True)
            # Backup/export reminder + household list are parity
            # features; a failure there must not blank the dashboard.
            try:
                backup = client.backup_status()
            except Exception:
                backup = None
            household = []
            if is_admin:
                try:
                    household = client.household_users()
                except Exception:
                    household = []
            return (client.categories(), client.locations(), client.stats(),
                    loans, truncated, backup, household)
        # Keyed: hammering Refresh (or save-then-refresh) coalesces
        # to the newest queued refresh instead of fanning out.
        self.run_async(work, on_done=self._refreshed, key="refresh")
        self.load_items(reset=True)

    def _refreshed(self, result):
        (self.categories, self.locations, stats, loans, truncated,
         self.backup_status, self.household_users) = result
        self._render_household()
        self._update_export_reminder()
        self._loans_truncated = truncated
        self._fill_filter_dropdowns()
        self._render_dashboard(stats, loans, truncated)
        self._render_categories()
        self._render_locations()
        # Only overwrite the loans page when it is showing active
        # loans; an "All loans" view keeps its own (paged) data.
        if getattr(self, "loans_drop", None) is None \
                or self.loans_drop.get_selected() == 0:
            self._render_loans(loans, truncated)

    # -- dashboard ----------------------------------------------------
    def _build_dashboard(self):
        self.dashboard_box = box(spacing=14, margin=18)
        self.pages["dashboard"] = scrolled(self.dashboard_box)
        self._render_dashboard(None, [], False)

    def _render_dashboard(self, stats, loans, loans_truncated=False):
        child = self.dashboard_box.get_first_child()
        while child:
            nxt = child.get_next_sibling()
            self.dashboard_box.remove(child)
            child = nxt
        self.dashboard_box.append(label("Dashboard", "title-1"))
        if not stats:
            self.dashboard_box.append(label(
                "Connect to your agentic server in Settings to see your "
                "inventory at a glance.", "dim-label"))
            return
        cards = Gtk.FlowBox(selection_mode=Gtk.SelectionMode.NONE,
                            column_spacing=12, row_spacing=12,
                            max_children_per_line=4, homogeneous=True)
        completeness = stats.get("completeness", {})
        loan_stats = stats.get("loans", {})
        for title, value in [
                ("Items", str(stats.get("total_items", 0))),
                ("Total value", util.format_money(stats.get("total_value_cents")) or "£0.00"),
                ("On loan", str(stats.get("active_loans", 0))),
                ("Overdue", str(loan_stats.get("overdue", 0))),
                ("Photos", str(completeness.get("photos", 0))),
                ("Without photo", str(completeness.get("without_photo", 0))),
                ("Added (30 days)", str(stats.get("added", {}).get("last_30_days", 0))),
                ("Average rating",
                 f"{stats.get('ratings', {}).get('average'):.1f}"
                 if stats.get("ratings", {}).get("average") else "—")]:
            card = box(spacing=4, margin=14)
            card.add_css_class("card")
            card.append(label(value, "title-1"))
            card.append(label(title, "dim-label"))
            cards.append(card)
        self.dashboard_box.append(cards)
        for heading, key in [("By category", "by_category"),
                             ("By location", "by_location"),
                             ("By format", "by_format"),
                             ("By tag", "by_tag"),
                             ("Top creators", "top_creators")]:
            buckets = stats.get(key) or []
            if not buckets:
                continue
            self.dashboard_box.append(label(heading, "title-3"))
            peak = max((b.get("count", 0) for b in buckets), default=1) or 1
            for bucket in buckets[:12]:
                row = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=10)
                name = label(bucket.get("name") or "(none)")
                name.set_size_request(200, -1)
                bar = Gtk.LevelBar(min_value=0, max_value=peak, hexpand=True)
                bar.set_value(bucket.get("count", 0))
                row.append(name)
                row.append(bar)
                row.append(label(str(bucket.get("count", 0))))
                self.dashboard_box.append(row)
        overdue = [ln for ln in loans if util.is_overdue(ln)]
        if overdue:
            self.dashboard_box.append(label("Overdue loans", "title-3"))
            for loan in overdue[:MAX_OVERDUE_SHOWN]:
                self.dashboard_box.append(label(
                    f"{loan.get('item_title', '')} — {loan.get('borrower', '')}, "
                    f"due {util.format_date(loan.get('due_at'))}"))
            if len(overdue) > MAX_OVERDUE_SHOWN:
                self.dashboard_box.append(label(
                    f"…and {len(overdue) - MAX_OVERDUE_SHOWN} more overdue "
                    "loans (see the Loans page).", "dim-label"))
        if loans_truncated:
            self.dashboard_box.append(label(
                "Loan list truncated: only the first loans were loaded, "
                "so overdue figures above may be incomplete.", "warning"))
        backup = self.backup_status or {}
        if backup.get("export_reminder_due"):
            self.dashboard_box.append(label(
                "Export reminder due: no export has been recorded "
                f"recently (reminder every "
                f"{backup.get('export_reminder_days', 30)} days). "
                "Export a copy from Import / Export, in addition to "
                "backups.", "warning"))
        if backup.get("last_backup_error"):
            self.dashboard_box.append(label(
                f"Backup error: {backup['last_backup_error']}", "warning"))
        elif backup.get("backup_due"):
            self.dashboard_box.append(label(
                "Automatic backup is due.", "warning"))

    # -- items --------------------------------------------------------
    def _build_items(self):
        outer = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=8)
        toolbar = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
        for setter in (toolbar.set_margin_top, toolbar.set_margin_start,
                       toolbar.set_margin_end):
            setter(12)
        self.search = Gtk.SearchEntry(placeholder_text="Search title, creator, barcode…",
                                      hexpand=True)
        # Gtk.SearchEntry has no max-length (that is Gtk.Entry);
        # the 500-char server query cap is applied in load_items.
        self.search.connect("search-changed", self._search_changed)
        toolbar.append(self.search)
        self.sort_drop = dropdown(["Title", "Recently added", "Recently updated"])
        self.sort_drop.set_tooltip_text("Sort order")
        self.sort_drop.connect("notify::selected", lambda *_: self._filter_changed())
        toolbar.append(self.sort_drop)
        outer.append(toolbar)
        filters = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
        filters.set_margin_start(12); filters.set_margin_end(12)
        self.category_drop = dropdown(["All categories"])
        self.location_drop = dropdown(["All locations"])
        self.loaned_drop = dropdown(["Any loan state", "On loan", "Not on loan"])
        for widget in (self.category_drop, self.location_drop, self.loaned_drop):
            widget.set_hexpand(True)
            widget.connect("notify::selected", lambda *_: self._filter_changed())
            filters.append(widget)
        outer.append(filters)

        self.item_list = Gtk.ListBox()
        self.item_list.add_css_class("boxed-list")
        self.item_list.connect("row-activated", self._item_activated)
        list_side = box(spacing=8, margin=12)
        list_side.append(scrolled(self.item_list))
        self.items_status = label("", "dim-label")
        list_side.append(self.items_status)
        self.load_more = Gtk.Button(label="Load more")
        self.load_more.connect("clicked", lambda *_: self.load_items(reset=False))
        list_side.append(self.load_more)

        self.detail_box = box(spacing=10, margin=16)
        detail_side = scrolled(self.detail_box)
        paned = Gtk.Paned(orientation=Gtk.Orientation.HORIZONTAL, vexpand=True)
        paned.set_start_child(list_side)
        paned.set_end_child(detail_side)
        paned.set_position(420)
        outer.append(paned)
        self.pages["items"] = outer
        self._render_detail(None)

    def _search_changed(self, _entry):
        if self._search_timer:
            GLib.source_remove(self._search_timer)
            self._search_timer = None

        def fire():
            self._search_timer = None  # id may be reused once fired
            self.load_items(reset=True)
            return False
        self._search_timer = GLib.timeout_add(350, fire)

    def _fill_filter_dropdowns(self):
        # Preserve the selection by id (not position: a reordered or
        # shrunk list must not silently change the active filter),
        # and suppress notify::selected so refilling does not fan
        # out into extra item reloads.
        self._filling_filters = True
        try:
            for widget, entries, first in [
                    (self.category_drop, self.categories, "All categories"),
                    (self.location_drop, self.locations, "All locations")]:
                wanted = self._selected_id(widget, getattr(
                    self, "_filter_entries", {}).get(id(widget), entries))
                widget.set_model(Gtk.StringList.new(
                    [first] + [e.get("name", "") for e in entries]))
                widget.set_selected(self._index_of(entries, wanted)
                                    if wanted is not None else 0)
                if not hasattr(self, "_filter_entries"):
                    self._filter_entries = {}
                self._filter_entries[id(widget)] = entries
        finally:
            self._filling_filters = False

    def _selected_id(self, widget, entries):
        index = widget.get_selected()
        if index == 0 or index > len(entries):
            return None
        return entries[index - 1].get("id")

    def _filter_changed(self):
        if not self._filling_filters:
            self.load_items(reset=True)

    def load_items(self, reset):
        client = self.client
        if client is None:
            return
        if not reset and self._items_loading:
            return  # double-clicked Load more: one page at a time
        # Advance by rows the server sent ("received"), not rows
        # kept after de-duplication, or paging re-requests the
        # same window and stalls short of the total.
        offset = 0 if reset else self._items_next_offset
        sort = ["title", "created", "updated"][
            min(self.sort_drop.get_selected(), 2)]
        loaned = [None, True, False][min(self.loaned_drop.get_selected(), 2)]
        kwargs = dict(search=self.search.get_text()[:500],
                      category_id=self._selected_id(self.category_drop, self.categories),
                      location_id=self._selected_id(self.location_drop, self.locations),
                      loaned=loaned, sort=sort, limit=PAGE_SIZE, offset=offset)
        self._items_loading = True
        self.load_more.set_sensitive(False)

        def done(page):
            self._items_loading = False
            self.load_more.set_sensitive(True)
            self._items_loaded(page, reset)

        def failed(exc):
            self._items_loading = False
            self.load_more.set_sensitive(True)
            self.show_error(exc)

        if not self.run_async(lambda: client.items(**kwargs),
                              on_done=done, on_error=failed, key="items"):
            self._items_loading = False
            self.load_more.set_sensitive(True)

    def _append_item_row(self, item):
        row = Gtk.ListBoxRow()
        row.item_id = item.get("id")
        inner = box(spacing=2, margin=8)
        title = item.get("title") or "(untitled)"
        if item.get("active_loan"):
            title += "  ·  on loan"
        inner.append(label(title, "heading"))
        subtitle = util.item_subtitle(item)
        if subtitle:
            inner.append(label(subtitle, "dim-label"))
        row.set_child(inner)
        self.item_list.append(row)

    def _items_loaded(self, page, reset):
        incoming = page.get("items", []) if isinstance(page, dict) else []
        received = page.get("received") if isinstance(page, dict) else None
        if not isinstance(received, int) or received < len(incoming):
            received = len(incoming)
        self._items_next_offset = received if reset else \
            self._items_next_offset + received
        if reset:
            self.items = incoming
            child = self.item_list.get_first_child()
            while child:
                nxt = child.get_next_sibling()
                self.item_list.remove(child)
                child = nxt
            for item in self.items:
                self._append_item_row(item)
        else:
            # Append only the new page: rebuilding every row on each
            # Load more is O(n^2) widget churn. Dedupe by id so a
            # shifting server list cannot show an item twice.
            known = {item.get("id") for item in self.items}
            fresh = [item for item in incoming if item.get("id") not in known]
            self.items = self.items + fresh
            for item in fresh:
                self._append_item_row(item)
            if not fresh:
                incoming = []  # no progress: stop offering Load more
        total = page.get("total") if isinstance(page, dict) else None
        self.items_total = total if isinstance(total, int) \
            and total >= len(self.items) else len(self.items)
        status = f"Showing {len(self.items)} of {self.items_total}"
        more = len(self.items) < self.items_total and bool(incoming)
        if len(self.items) >= MAX_ITEMS_LOADED and more:
            more = False
            status += (f" — stopped loading at {MAX_ITEMS_LOADED} "
                       "items to bound memory; narrow the search "
                       "or filters to see the rest")
        if len(self.items) < self.items_total and not incoming:
            status += " — the server returned no more items, so this " \
                      "list may be incomplete"
        self.items_status.set_label(status)
        self.load_more.set_visible(more)

    def _item_activated(self, _list, row):
        client = self.require_client()
        if client is None or row is None:
            return
        item_id = row.item_id
        self.run_async(lambda: client.item(item_id),
                       on_done=self._render_detail, key="detail")

    def _render_detail(self, item):
        self.selected_item = item
        child = self.detail_box.get_first_child()
        while child:
            nxt = child.get_next_sibling()
            self.detail_box.remove(child)
            child = nxt
        if not item:
            self.detail_box.append(label(
                "Select an item to see its details and photos.", "dim-label"))
            return
        self.detail_box.append(label(item.get("title", ""), "title-1"))
        subtitle = util.item_subtitle(item)
        if subtitle:
            self.detail_box.append(label(subtitle, "dim-label"))
        loan = item.get("active_loan")
        if loan:
            overdue = " (overdue)" if util.is_overdue(loan) else ""
            self.detail_box.append(label(
                f"On loan to {loan.get('borrower', '')} since "
                f"{util.format_date(loan.get('loaned_at'))}"
                + (f", due {util.format_date(loan.get('due_at'))}{overdue}"
                   if loan.get("due_at") else ""), "warning"))
        photos = Gtk.FlowBox(selection_mode=Gtk.SelectionMode.NONE,
                             column_spacing=10, row_spacing=10)
        self.detail_box.append(photos)
        photo_ids = item.get("photo_ids") or []
        for photo_id in photo_ids[:MAX_PHOTOS_SHOWN]:
            holder = box(spacing=4, margin=6)
            holder.add_css_class("card")
            picture = Gtk.Picture()
            picture.set_size_request(220, 220)
            if hasattr(Gtk, "ContentFit"):
                picture.set_content_fit(Gtk.ContentFit.CONTAIN)
            holder.append(picture)
            remove = Gtk.Button(label="Delete photo")
            remove.add_css_class("destructive-action")
            remove.connect("clicked",
                           lambda *_a, pid=photo_id: self._delete_photo(pid))
            holder.append(remove)
            status = label("", "dim-label")
            holder.append(status)
            photos.append(holder)
            self._load_photo(photo_id, picture, status)
        if len(photo_ids) > MAX_PHOTOS_SHOWN:
            self.detail_box.append(label(
                f"Showing the first {MAX_PHOTOS_SHOWN} of {len(photo_ids)} "
                "photos.", "warning"))
        if not photo_ids:
            self.detail_box.append(label("No photos yet.", "dim-label"))
        rows = [
            ("Creator", item.get("creator")), ("Category", item.get("category_name")),
            ("Location", item.get("location_name")), ("Format", item.get("format")),
            ("Platform", item.get("platform")), ("Condition", item.get("condition")),
            ("Barcode", item.get("barcode")), ("ISBN", item.get("isbn")),
            ("Price", util.format_money(item.get("purchase_price_cents"))),
            ("Purchased", " · ".join(p for p in [
                util.format_date(item.get("purchase_date")),
                item.get("purchase_source", "")] if p)),
            ("Rating", util.stars(item.get("rating"))),
            ("Tags", ", ".join(item.get("tags") or [])),
            ("Visibility", item.get("visibility")),
            ("Added", util.format_date(item.get("created_at"))),
            ("Notes", item.get("notes")),
        ]
        grid = Gtk.Grid(column_spacing=14, row_spacing=6)
        line = 0
        for name, value in rows:
            if not value:
                continue
            grid.attach(label(name, "dim-label"), 0, line, 1, 1)
            grid.attach(label(str(value)), 1, line, 1, 1)
            line += 1
        self.detail_box.append(grid)
        actions = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
        edit = Gtk.Button(label="Edit")
        edit.add_css_class("suggested-action")
        edit.connect("clicked", lambda *_: self.edit_item(item))
        actions.append(edit)
        upload = Gtk.Button(label="Add photo")
        upload.connect("clicked", lambda *_: self._choose_photo(item))
        actions.append(upload)
        if loan:
            ret = Gtk.Button(label="Mark returned")
            ret.connect("clicked", lambda *_: self._return_loan(loan.get("id")))
            actions.append(ret)
        else:
            lend = Gtk.Button(label="Lend")
            lend.connect("clicked", lambda *_: self._lend(item))
            actions.append(lend)
        delete = Gtk.Button(label="Delete")
        delete.add_css_class("destructive-action")
        delete.connect("clicked", lambda *_: self._confirm_delete_item(item))
        actions.append(delete)
        self.detail_box.append(actions)

    def _load_photo(self, photo_id, picture, status=None):
        cache_key = (self._session_generation, photo_id)
        cached = self.photo_cache.get(cache_key)
        if cached is not None:
            self.photo_cache.move_to_end(cache_key)
            picture.set_paintable(cached)
            return
        client = self.client
        if client is None:
            return
        generation = self._session_generation

        def done(data):
            # Decode scaled to display size: a 10 MiB photo can be
            # 60 megapixels, whose full texture would be ~240 MB on
            # a Pi. Refuse dimensions past the server's own caps.
            loader = GdkPixbuf.PixbufLoader()
            too_big = []

            def size_prepared(_loader, width, height):
                if width > 20000 or height > 20000 or width * height > 60_000_000:
                    # An exception here would be swallowed by GLib;
                    # force a 1x1 decode and refuse afterwards.
                    too_big.append(True)
                    loader.set_size(1, 1)
                    return
                scale = min(1.0, 440 / max(width, height))
                if scale < 1.0:
                    loader.set_size(max(1, int(width * scale)),
                                    max(1, int(height * scale)))
            loader.connect("size-prepared", size_prepared)
            try:
                loader.write(data)
                loader.close()
                pixbuf = loader.get_pixbuf()
            except Exception:
                if status is not None:
                    status.set_label("Photo could not be displayed.")
                return
            if pixbuf is None or too_big:
                if status is not None:
                    status.set_label("Photo could not be displayed.")
                return
            texture = Gdk.Texture.new_for_pixbuf(pixbuf)
            if generation == self._session_generation:
                self.photo_cache[cache_key] = texture
                self.photo_cache.move_to_end(cache_key)
                while len(self.photo_cache) > MAX_PHOTO_CACHE:
                    self.photo_cache.popitem(last=False)
            picture.set_paintable(texture)

        def failed(_exc):
            if status is not None:
                status.set_label("Photo could not be loaded.")
        self.run_async(lambda: client.photo_data(photo_id), on_done=done,
                       on_error=failed, key=f"photo:{photo_id}")

    def _choose_photo(self, item):
        if not self.guard_write():
            return
        chooser = Gtk.FileChooserNative.new(
            "Choose a photo", self, Gtk.FileChooserAction.OPEN, "Upload", "Cancel")
        image_filter = Gtk.FileFilter()
        image_filter.set_name("Images")
        image_filter.add_pixbuf_formats()
        chooser.add_filter(image_filter)

        def responded(_chooser, response):
            if response != Gtk.ResponseType.ACCEPT:
                return
            chosen = chooser.get_file()
            path = chosen.get_path() if chosen is not None else None
            if not path:
                self.show_toast("That photo is not a local file this app can read.")
                return
            client = self.client
            key = str(uuid.uuid4())  # retry-safe if the reply is lost

            def work():
                if os.path.getsize(path) > MAX_PHOTO_BYTES:
                    raise APIError("Photos can be at most 10 MiB.",
                                   code="too_large")
                with open(path, "rb") as handle:
                    data = handle.read(MAX_PHOTO_BYTES + 1)
                return client.upload_photo(
                    item["id"], data, os.path.basename(path),
                    idempotency_key=key)
            self._run_or_busy(
                work, on_done=lambda _p: self._reload_item(item["id"]))
        chooser.connect("response", responded)
        self._present_dialog(chooser)

    def _delete_photo(self, photo_id):
        if not self.guard_write():
            return
        client, item = self.client, self.selected_item
        cache_key = (self._session_generation, photo_id)

        def done(_result):
            self.photo_cache.pop(cache_key, None)
            if item:
                self._reload_item(item["id"])
        self._run_or_busy(lambda: client.delete_photo(photo_id),
                          on_done=done)

    def _reload_item(self, item_id, refresh_list=False):
        client = self.client
        if client is None:
            return
        self.run_async(lambda: client.item(item_id),
                       on_done=self._render_detail, key="detail")
        if refresh_list:
            self.load_items(reset=True)

    # -- item editor --------------------------------------------------
    def _dialog_save(self, dialog, buttons, work, on_success):
        """Run a dialog's save without closing it first.

        The dialog (and everything typed into it) survives a server
        error: buttons disable while saving, close only on success,
        and re-enable with the error shown on failure."""
        for button in buttons:
            button.set_sensitive(False)

        def done(result):
            dialog.close()
            on_success(result)

        def failed(exc):
            for button in buttons:
                button.set_sensitive(True)
            self.show_error(exc)
        if not self.run_async(work, on_done=done, on_error=failed):
            for button in buttons:
                button.set_sensitive(True)
            self.show_toast("Busy — wait for the current work to finish, "
                            "then save again. Your input is still here.")

    @staticmethod
    def _entries_with_current(entries, current_id, kind):
        """Entries plus a placeholder for a current id that is not in
        the list (deleted/hidden elsewhere), so saving an unrelated
        edit cannot silently clear the field."""
        entries = list(entries)
        if current_id is not None and all(
                e.get("id") != current_id for e in entries):
            entries.insert(0, {"id": current_id,
                               "name": f"(current {kind} #{current_id}, "
                                       "not in list — kept)"})
        return entries

    @staticmethod
    def _visibility_options(current, is_new):
        """(options, selected). An unknown stored visibility gets an
        explicit '(unchanged)' option instead of defaulting to
        shared and silently publishing a private item."""
        if is_new or current in ("shared", "private"):
            return ["shared", "private"], 1 if current == "private" else 0
        return ["(unchanged)", "shared", "private"], 0

    def edit_item(self, item):
        if not self.guard_write():
            return
        dialog = Adw.Window(title="Edit item" if item else "Add item",
                            transient_for=self, modal=True,
                            default_width=520, default_height=640)
        root = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
        header = Adw.HeaderBar()
        cancel = Gtk.Button(label="Cancel")
        cancel.connect("clicked", lambda *_: dialog.close())
        header.pack_start(cancel)
        save = Gtk.Button(label="Save")
        save.add_css_class("suggested-action")
        header.pack_end(save)
        root.append(header)
        form = box(spacing=8, margin=16)
        fields = {}

        def entry(name, title, value=""):
            form.append(label(title, "dim-label"))
            widget = Gtk.Entry(text=value if isinstance(value, str) else "")
            fields[name] = widget
            form.append(widget)
            return widget

        item = item or {}
        entry("title", "Title *", item.get("title"))
        entry("creator", "Creator", item.get("creator"))
        form.append(label("Category", "dim-label"))
        categories = self._entries_with_current(
            self.categories, item.get("category_id"), "category")
        cat_drop = dropdown(["(none)"] + [c.get("name", "") for c in categories])
        cat_drop.set_selected(self._index_of(categories, item.get("category_id")))
        form.append(cat_drop)
        form.append(label("Location", "dim-label"))
        locations = self._entries_with_current(
            self.locations, item.get("location_id"), "location")
        paths = util.location_paths(self.locations)
        loc_drop = dropdown(["(none)"] + [
            paths.get(loc.get("id")) or loc.get("name", "")
            for loc in locations])
        loc_drop.set_selected(self._index_of(locations, item.get("location_id")))
        form.append(loc_drop)
        entry("format", "Format", item.get("format"))
        entry("platform", "Platform", item.get("platform"))
        entry("condition", "Condition", item.get("condition"))
        entry("barcode", "Barcode", item.get("barcode"))
        entry("isbn", "ISBN", item.get("isbn"))
        entry("price", "Purchase price (£)",
              util.format_money_input(item.get("purchase_price_cents")))
        entry("purchase_date", "Purchase date (YYYY-MM-DD)", item.get("purchase_date"))
        entry("purchase_source", "Purchase source", item.get("purchase_source"))
        form.append(label("Rating (0 = unrated)", "dim-label"))
        rating = Gtk.SpinButton.new_with_range(0, 5, 1)
        rating.set_value(max(0, min(5, item.get("rating") or 0))
                         if isinstance(item.get("rating"), int) else 0)
        form.append(rating)
        entry("tags", "Tags (comma separated)",
              ", ".join(t for t in (item.get("tags") or [])
                        if isinstance(t, str)))
        form.append(label("Visibility", "dim-label"))
        vis_options, vis_selected = self._visibility_options(
            item.get("visibility"), not item.get("id"))
        visibility = dropdown(vis_options)
        visibility.set_selected(vis_selected)
        form.append(visibility)
        form.append(label("Notes", "dim-label"))
        notes = Gtk.TextView(wrap_mode=Gtk.WrapMode.WORD)
        notes.get_buffer().set_text(
            item.get("notes") if isinstance(item.get("notes"), str) else "")
        notes.set_size_request(-1, 90)
        form.append(notes)
        root.append(scrolled(form))
        dialog.set_content(root)

        create_key = str(uuid.uuid4())
        # Server field caps (docs/API.md), checked here so the
        # dialog stays open with input intact instead of a 400
        # after the dialog has closed.
        caps = {"title": 500, "creator": 500, "purchase_source": 500,
                "format": 200, "platform": 200, "condition": 200,
                "barcode": 100, "isbn": 100}

        def on_save(*_args):
            buffer = notes.get_buffer()
            notes_text = buffer.get_text(buffer.get_start_iter(),
                                         buffer.get_end_iter(), False)
            try:
                price = util.parse_money(fields["price"].get_text())
                purchase_date = util.normalise_date_input(
                    fields["purchase_date"].get_text(), "Purchase date")
                tags = util.parse_tags(fields["tags"].get_text())
                for name, cap in caps.items():
                    if len(fields[name].get_text().strip()) > cap:
                        raise ValueError(
                            f"{name.replace('_', ' ').title()} can be at "
                            f"most {cap} characters")
                if len(notes_text.strip()) > 10000:
                    raise ValueError("Notes can be at most 10000 characters")
                # A malformed stored price/rating renders as
                # empty/clamped in the editor; saving an unrelated
                # edit must not silently clear/clamp it.
                orig_price = item.get("purchase_price_cents")
                if orig_price is not None and price is None \
                        and not util.format_money_input(orig_price):
                    # Only an unrenderable stored price blocks
                    # saving; clearing a shown price is a deliberate
                    # edit and must be allowed.
                    raise ValueError(
                        "The stored price could not be shown; enter a "
                        "price explicitly before saving.")
                orig_rating = item.get("rating")
                if orig_rating is not None and not (
                        isinstance(orig_rating, int)
                        and 0 <= orig_rating <= 5):
                    raise ValueError(
                        "The stored rating is out of range; fix it on "
                        "the server before editing here.")
            except ValueError as exc:
                self.show_toast(str(exc))
                return
            payload = util.item_payload({
                "title": fields["title"].get_text(),
                "creator": fields["creator"].get_text(),
                "category_id": self._drop_id(cat_drop, categories),
                "location_id": self._drop_id(loc_drop, locations),
                "format": fields["format"].get_text(),
                "platform": fields["platform"].get_text(),
                "condition": fields["condition"].get_text(),
                "barcode": fields["barcode"].get_text(),
                "isbn": fields["isbn"].get_text(),
                "purchase_price_cents": price,
                "purchase_date": purchase_date,
                "purchase_source": fields["purchase_source"].get_text(),
                "rating": int(rating.get_value()),
                "tags": tags,
                "notes": notes_text,
            })
            if not payload["title"]:
                self.show_toast("A title is required.")
                return
            chosen = vis_options[min(visibility.get_selected(),
                                     len(vis_options) - 1)]
            if chosen in ("shared", "private") and (
                    not item.get("id")
                    or chosen != (item.get("visibility") or "shared")):
                payload["visibility"] = chosen
            if item.get("updated_at"):
                payload["expected_updated_at"] = item["updated_at"]
            client = self.client
            work = (lambda: client.update_item(item["id"], payload)) if item.get("id") \
                else (lambda: client.create_item(
                    payload, idempotency_key=create_key))
            # refresh_all reloads the item list too; no extra fan-out.
            self._dialog_save(
                dialog, [save, cancel], work,
                lambda saved: (self.show_toast("Saved."),
                               self._render_detail(saved),
                               self.refresh_all()))
        save.connect("clicked", on_save)
        self._present_dialog(dialog)

    @staticmethod
    def _index_of(entries, wanted):
        if wanted is None:
            return 0
        for index, entry in enumerate(entries, start=1):
            if entry.get("id") == wanted:
                return index
        return 0

    @staticmethod
    def _drop_id(widget, entries):
        index = widget.get_selected()
        return entries[index - 1].get("id") if 0 < index <= len(entries) else None

    def _run_once(self, key, work, on_done):
        """Mutation guard: a double-click cannot run it twice."""
        if key in self._inflight:
            return
        self._inflight.add(key)

        def done(result):
            self._inflight.discard(key)
            on_done(result)

        def failed(exc):
            self._inflight.discard(key)
            self.show_error(exc)
        if not self.run_async(work, on_done=done, on_error=failed):
            self._inflight.discard(key)
            self.show_toast("Busy — try again in a moment.")

    def _confirm(self, heading, body, action_label, callback):
        dialog = Adw.MessageDialog(transient_for=self, heading=heading, body=body)
        dialog.add_response("cancel", "Cancel")
        dialog.add_response("confirm", action_label)
        dialog.set_response_appearance("confirm", Adw.ResponseAppearance.DESTRUCTIVE)
        dialog.set_default_response("cancel")
        dialog.connect("response",
                       lambda _d, response: callback() if response == "confirm" else None)
        self._present_dialog(dialog)

    def _confirm_delete_item(self, item):
        if not self.guard_write():
            return
        client = self.client
        self._confirm("Delete this item?",
                      f"“{item.get('title', '')}” and its photos will be deleted.",
                      "Delete",
                      lambda: self._run_once(
                          f"delete-item:{item.get('id')}",
                          lambda: client.delete_item(item["id"]),
                          lambda _r: (self._render_detail(None),
                                      self.refresh_all())))

    def _lend(self, item):
        if not self.guard_write():
            return
        dialog = Adw.Window(title="Lend item", transient_for=self, modal=True,
                            default_width=420)
        root = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
        header = Adw.HeaderBar()
        cancel = Gtk.Button(label="Cancel")
        cancel.connect("clicked", lambda *_: dialog.close())
        header.pack_start(cancel)
        lend = Gtk.Button(label="Lend")
        lend.add_css_class("suggested-action")
        header.pack_end(lend)
        root.append(header)
        form = box(spacing=8, margin=16)
        form.append(label(f"Lend “{item.get('title', '')}”", "title-3"))
        form.append(label("Borrower *", "dim-label"))
        borrower = Gtk.Entry()
        form.append(borrower)
        form.append(label("Due date (YYYY-MM-DD, optional)", "dim-label"))
        due = Gtk.Entry()
        form.append(due)
        form.append(label("Notes", "dim-label"))
        notes = Gtk.Entry()
        form.append(notes)
        root.append(form)
        dialog.set_content(root)

        lend_key = str(uuid.uuid4())

        def on_lend(*_args):
            borrower_text = borrower.get_text().strip()
            notes_text = notes.get_text().strip()
            if not borrower_text:
                self.show_toast("A borrower is required.")
                return
            if len(borrower_text) > 200 or len(notes_text) > 2000:
                self.show_toast("Borrower can be at most 200 characters "
                                "and notes at most 2000.")
                return
            try:
                due_at = util.due_at_from_input(due.get_text())
            except ValueError as exc:
                self.show_toast(str(exc))
                return
            client = self.client
            payload = {"borrower": borrower_text, "due_at": due_at,
                       "notes": notes_text}
            self._dialog_save(
                dialog, [lend, cancel],
                lambda: client.loan_item(item["id"], payload,
                                         idempotency_key=lend_key),
                lambda _r: self._reload_item(item["id"], refresh_list=True))
        lend.connect("clicked", on_lend)
        self._present_dialog(dialog)

    def _return_loan(self, loan_id):
        if not self.guard_write():
            return
        client = self.client
        item = self.selected_item
        self._run_once(f"return-loan:{loan_id}",
                       lambda: client.return_loan(loan_id),
                       lambda _r: (self.show_toast("Marked returned."),
                                           self._reload_item(
                                               item["id"], refresh_list=True)
                                           if item else self.refresh_all()))

    # -- categories / locations ---------------------------------------
    def _build_categories(self):
        outer = box(spacing=10, margin=16)
        outer.append(label("Categories", "title-1"))
        add = Gtk.Button(label="Add category")
        add.add_css_class("suggested-action")
        add.set_halign(Gtk.Align.START)
        add.connect("clicked", lambda *_: self._edit_category(None))
        outer.append(add)
        self.category_list = Gtk.ListBox()
        self.category_list.add_css_class("boxed-list")
        outer.append(scrolled(self.category_list))
        self.pages["categories"] = outer

    def _render_categories(self):
        self._fill_simple_list(
            self.category_list, self.categories,
            lambda c: (c.get("name", ""), " · ".join(
                p for p in [c.get("icon", ""), c.get("color", "")] if p)),
            self._edit_category, self._delete_category)

    def _edit_category(self, category):
        if not self.guard_write():
            return
        create_key = str(uuid.uuid4())
        self._simple_editor(
            "Edit category" if category else "Add category",
            [("name", "Name *", (category or {}).get("name", "")),
             ("icon", "Icon (name or emoji)", (category or {}).get("icon", "")),
             ("color", "Colour (#rgb or #rrggbb)", (category or {}).get("color", ""))],
            lambda values, dialog, buttons: self._save_category(
                category, values, dialog, buttons, create_key))

    def _save_category(self, category, values, dialog, buttons, create_key):
        payload = {k: v.strip() for k, v in values.items()}
        if not payload["name"]:
            self.show_toast("A name is required.")
            return
        if len(payload["name"]) > 200 or len(payload["icon"]) > 100:
            self.show_toast("Name can be at most 200 characters and "
                            "icon at most 100.")
            return
        color = payload["color"]
        if color and not (color.startswith("#") and len(color) in (4, 7, 9)
                          and all(c in "0123456789abcdefABCDEF"
                                  for c in color[1:])):
            self.show_toast("Colour must be empty or a hex colour like #4e79a7.")
            return
        client = self.client
        work = (lambda: client.update_category(category["id"], payload)) if category \
            else (lambda: client.create_category(
                payload, idempotency_key=create_key))
        self._dialog_save(dialog, buttons, work,
                          lambda _r: self.refresh_all())

    def _delete_category(self, category):
        self._delete_simple(
            "category", category,
            lambda client, force: client.delete_category(category["id"], force=force),
            "Items in it keep existing but lose the category.")

    def _delete_simple(self, kind, entry, delete, force_note):
        if not self.guard_write():
            return
        client = self.client
        def attempt(force):
            if not self.run_async(
                    lambda: delete(client, force),
                    on_done=lambda _r: self.refresh_all(),
                    on_error=lambda exc: on_error(exc, force)):
                self._busy_toast()
        def on_error(exc, force):
            if getattr(exc, "status", None) == 409 and not force:
                self._confirm(f"Force-delete this {kind}?",
                              f"It is still in use. {force_note} "
                              "This can affect other household members' items.",
                              "Force delete", lambda: attempt(True))
            else:
                self.show_error(exc)
        self._confirm(f"Delete this {kind}?",
                      "If it is still in use you will be asked before "
                      "anything is unassigned.", "Delete",
                      lambda: attempt(False))

    def _build_locations(self):
        outer = box(spacing=10, margin=16)
        outer.append(label("Locations", "title-1"))
        add = Gtk.Button(label="Add location")
        add.add_css_class("suggested-action")
        add.set_halign(Gtk.Align.START)
        add.connect("clicked", lambda *_: self._edit_location(None))
        outer.append(add)
        self.location_list = Gtk.ListBox()
        self.location_list.add_css_class("boxed-list")
        outer.append(scrolled(self.location_list))
        self.pages["locations"] = outer

    def _render_locations(self):
        paths = util.location_paths(self.locations)  # O(n), not per-row
        self._fill_simple_list(
            self.location_list, self.locations,
            lambda loc: (paths.get(loc.get("id")) or loc.get("name", ""),
                         "private" if loc.get("visibility") == "private"
                         else loc.get("notes", "")),
            self._edit_location, self._delete_location)

    def _edit_location(self, location):
        if not self.guard_write():
            return
        location = location or {}
        dialog = Adw.Window(title="Edit location" if location else "Add location",
                            transient_for=self, modal=True, default_width=460)
        root = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
        header = Adw.HeaderBar()
        cancel = Gtk.Button(label="Cancel")
        cancel.connect("clicked", lambda *_: dialog.close())
        header.pack_start(cancel)
        save = Gtk.Button(label="Save")
        save.add_css_class("suggested-action")
        header.pack_end(save)
        root.append(header)
        form = box(spacing=8, margin=16)
        form.append(label("Name *", "dim-label"))
        name = Gtk.Entry(text=location.get("name")
                         if isinstance(location.get("name"), str) else "")
        form.append(name)
        # Exclude self and descendants: choosing one as parent would
        # create a cycle the server rejects.
        children = {}
        for loc in self.locations:
            children.setdefault(loc.get("parent_id"), []).append(loc.get("id"))
        banned, stack = set(), [location.get("id")]
        while stack:
            current = stack.pop()
            if current is None or current in banned:
                continue
            banned.add(current)
            stack.extend(children.get(current, []))
        parents = [loc for loc in self.locations
                   if loc.get("id") not in banned]
        parents = self._entries_with_current(
            parents, location.get("parent_id"), "parent")
        paths = util.location_paths(self.locations)
        form.append(label("Parent location", "dim-label"))
        parent_drop = dropdown(["(top level)"] + [
            paths.get(loc.get("id")) or loc.get("name", "")
            for loc in parents])
        parent_drop.set_selected(self._index_of(parents, location.get("parent_id")))
        form.append(parent_drop)
        form.append(label("Visibility", "dim-label"))
        vis_options, vis_selected = self._visibility_options(
            location.get("visibility"), not location.get("id"))
        visibility = dropdown(vis_options)
        visibility.set_selected(vis_selected)
        form.append(visibility)
        form.append(label("Notes", "dim-label"))
        notes = Gtk.Entry(text=location.get("notes")
                          if isinstance(location.get("notes"), str) else "")
        form.append(notes)
        root.append(form)
        dialog.set_content(root)

        create_key = str(uuid.uuid4())

        def on_save(*_args):
            if not name.get_text().strip():
                self.show_toast("A name is required.")
                return
            if len(name.get_text().strip()) > 200 \
                    or len(notes.get_text().strip()) > 2000:
                self.show_toast("Name can be at most 200 characters and "
                                "notes at most 2000.")
                return
            payload = {"name": name.get_text().strip(),
                       "parent_id": self._drop_id(parent_drop, parents),
                       "notes": notes.get_text().strip()}
            chosen = vis_options[min(visibility.get_selected(),
                                     len(vis_options) - 1)]
            if chosen in ("shared", "private") and (
                    not location.get("id")
                    or chosen != (location.get("visibility") or "shared")):
                payload["visibility"] = chosen
            client = self.client
            work = (lambda: client.update_location(location["id"], payload)) \
                if location.get("id") else (lambda: client.create_location(
                    payload, idempotency_key=create_key))
            self._dialog_save(dialog, [save, cancel], work,
                              lambda _r: self.refresh_all())
        save.connect("clicked", on_save)
        self._present_dialog(dialog)

    def _delete_location(self, location):
        self._delete_simple(
            "location", location,
            lambda client, force: client.delete_location(location["id"], force=force),
            "Forcing unassigns its items and child locations.")

    def _fill_simple_list(self, listbox, entries, describe, on_edit, on_delete):
        child = listbox.get_first_child()
        while child:
            nxt = child.get_next_sibling()
            listbox.remove(child)
            child = nxt
        if not entries:
            row = Gtk.ListBoxRow(activatable=False, selectable=False)
            row.set_child(box(margin=10))
            row.get_child().append(label("Nothing here yet — connect or add one.",
                                         "dim-label"))
            listbox.append(row)
            return
        for entry in entries[:MAX_RENDER_ROWS]:
            title, subtitle = describe(entry)
            row = Gtk.ListBoxRow(activatable=False, selectable=False)
            inner = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
            inner.set_margin_top(8); inner.set_margin_bottom(8)
            inner.set_margin_start(12); inner.set_margin_end(12)
            texts = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=2,
                            hexpand=True)
            texts.append(label(title, "heading"))
            if subtitle:
                texts.append(label(subtitle, "dim-label"))
            inner.append(texts)
            edit = Gtk.Button(label="Edit")
            edit.connect("clicked", lambda *_a, e=entry: on_edit(e))
            inner.append(edit)
            delete = Gtk.Button(label="Delete")
            delete.add_css_class("destructive-action")
            delete.connect("clicked", lambda *_a, e=entry: on_delete(e))
            inner.append(delete)
            row.set_child(inner)
            listbox.append(row)
        if len(entries) > MAX_RENDER_ROWS:
            row = Gtk.ListBoxRow(activatable=False, selectable=False)
            inner = box(margin=10)
            inner.append(label(
                f"Showing the first {MAX_RENDER_ROWS} of {len(entries)} — "
                "the rest are not shown here.", "warning"))
            row.set_child(inner)
            listbox.append(row)

    def _simple_editor(self, title, fields, on_save):
        dialog = Adw.Window(title=title, transient_for=self, modal=True,
                            default_width=440)
        root = Gtk.Box(orientation=Gtk.Orientation.VERTICAL)
        header = Adw.HeaderBar()
        cancel = Gtk.Button(label="Cancel")
        cancel.connect("clicked", lambda *_: dialog.close())
        header.pack_start(cancel)
        save = Gtk.Button(label="Save")
        save.add_css_class("suggested-action")
        header.pack_end(save)
        root.append(header)
        form = box(spacing=8, margin=16)
        widgets = {}
        for name, caption, value in fields:
            form.append(label(caption, "dim-label"))
            widgets[name] = Gtk.Entry(
                text=value if isinstance(value, str) else "")
            form.append(widgets[name])
        root.append(form)
        dialog.set_content(root)
        # Do not close first: validation/save errors must leave the
        # typed input on screen (on_save closes via _dialog_save).
        save.connect("clicked", lambda *_: on_save(
            {k: w.get_text() for k, w in widgets.items()},
            dialog, [save, cancel]))
        self._present_dialog(dialog)

    # -- loans --------------------------------------------------------
    def _build_loans(self):
        outer = box(spacing=10, margin=16)
        outer.append(label("Loans", "title-1"))
        self.loans_drop = dropdown(["Active loans", "All loans"])
        self.loans_drop.set_halign(Gtk.Align.START)
        self.loans_drop.connect("notify::selected", lambda *_: self.load_loans())
        outer.append(self.loans_drop)
        self.loan_list = Gtk.ListBox()
        self.loan_list.add_css_class("boxed-list")
        outer.append(scrolled(self.loan_list))
        self.pages["loans"] = outer

    def load_loans(self):
        client = self.require_client()
        if client is None:
            return
        active = self.loans_drop.get_selected() == 0
        self.run_async(
            lambda: client.loans_all(active=True if active else None),
            on_done=lambda result: self._render_loans(result[0], result[1]),
            key="loans")

    def _render_loans(self, loans, truncated=False):
        child = self.loan_list.get_first_child()
        while child:
            nxt = child.get_next_sibling()
            self.loan_list.remove(child)
            child = nxt
        if not loans:
            row = Gtk.ListBoxRow(activatable=False, selectable=False)
            inner = box(margin=10)
            inner.append(label("No loans to show.", "dim-label"))
            row.set_child(inner)
            self.loan_list.append(row)
            return
        for loan in loans[:MAX_RENDER_ROWS]:
            row = Gtk.ListBoxRow(activatable=False, selectable=False)
            inner = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
            inner.set_margin_top(8); inner.set_margin_bottom(8)
            inner.set_margin_start(12); inner.set_margin_end(12)
            texts = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=2,
                            hexpand=True)
            texts.append(label(loan.get("item_title", ""), "heading"))
            detail = f"{loan.get('borrower', '')} · since " \
                     f"{util.format_date(loan.get('loaned_at'))}"
            if loan.get("due_at"):
                detail += f" · due {util.format_date(loan['due_at'])}"
                if util.is_overdue(loan):
                    detail += " (overdue)"
            if loan.get("returned_at"):
                detail += f" · returned {util.format_date(loan['returned_at'])}"
            texts.append(label(detail, "dim-label"))
            inner.append(texts)
            if not loan.get("returned_at"):
                ret = Gtk.Button(label="Mark returned")
                ret.connect("clicked",
                            lambda *_a, lid=loan.get("id"): self._return_loan(lid))
                inner.append(ret)
            row.set_child(inner)
            self.loan_list.append(row)
        if truncated or len(loans) > MAX_RENDER_ROWS:
            row = Gtk.ListBoxRow(activatable=False, selectable=False)
            inner = box(margin=10)
            inner.append(label(
                f"Showing {min(len(loans), MAX_RENDER_ROWS)} loans; more "
                "exist on the server and are not shown here.", "warning"))
            row.set_child(inner)
            self.loan_list.append(row)

    # -- import / export ----------------------------------------------
    def _build_import(self):
        outer = box(spacing=12, margin=18)
        outer.append(label("Import / Export", "title-1"))
        outer.append(label(
            "Library importers (Steam, Goodreads, Discogs, Trakt and CSV) "
            "are Android-only for now — use Settings → Import in the "
            "Android app; everything imported there appears here "
            "immediately, because all clients share the same server."))
        outer.append(label("Export (admin token required)", "title-3"))
        outer.append(label(
            "Download the whole inventory as JSON (full fidelity, "
            "re-importable) or CSV (spreadsheet-friendly).", "dim-label"))
        self.export_reminder_label = label("", "warning")
        outer.append(self.export_reminder_label)
        buttons = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
        for fmt in ("json", "csv"):
            button = Gtk.Button(label=f"Export {fmt.upper()}")
            button.connect("clicked", lambda *_a, f=fmt: self._export(f))
            buttons.append(button)
        outer.append(buttons)
        self.pages["import"] = scrolled(outer)

    def _export(self, fmt):
        client = self.require_client()
        if client is None:
            return
        chooser = Gtk.FileChooserNative.new(
            f"Save {fmt.upper()} export", self, Gtk.FileChooserAction.SAVE,
            "Save", "Cancel")
        chooser.set_current_name(f"agentic-export.{fmt}")

        def responded(_chooser, response):
            if response != Gtk.ResponseType.ACCEPT:
                return
            chosen = chooser.get_file()
            path = chosen.get_path() if chosen is not None else None
            if not path:
                self.show_toast("That destination is not a local file "
                                "this app can write.")
                return

            def work():
                data = client.export_data(fmt)
                # Write beside the target and rename, so a failed
                # export never truncates an existing file.
                tmp = f"{path}.{uuid.uuid4().hex}.tmp"
                try:
                    # Exports are plaintext inventory: owner-only.
                    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
                    with os.fdopen(fd, "wb") as handle:
                        handle.write(data)
                    os.replace(tmp, path)
                finally:
                    try:
                        os.unlink(tmp)
                    except OSError:
                        pass
                return path
            self._run_or_busy(
                work, key="export",
                on_done=lambda p: (self.show_toast(f"Saved to {p}"),
                                   self.refresh_all()))
        chooser.connect("response", responded)
        self._present_dialog(chooser)

    # -- household / backup status ------------------------------------
    def _update_export_reminder(self):
        backup = self.backup_status or {}
        if hasattr(self, "export_reminder_label"):
            self.export_reminder_label.set_label(
                "Export reminder due — export a copy in addition to "
                "backups." if backup.get("export_reminder_due") else "")
        if hasattr(self, "backup_label"):
            parts = []
            if backup.get("last_backup_at"):
                parts.append("Last backup "
                             + util.format_date(backup["last_backup_at"]))
            if backup.get("last_export_at"):
                parts.append("Last export "
                             + util.format_date(backup["last_export_at"]))
            if backup.get("export_reminder_due"):
                parts.append("Export reminder due")
            if backup.get("last_backup_error"):
                parts.append("Backup error: "
                             + str(backup["last_backup_error"]))
            self.backup_label.set_label(" · ".join(parts))

    def _render_household(self):
        if not hasattr(self, "household_list"):
            return
        child = self.household_list.get_first_child()
        while child:
            nxt = child.get_next_sibling()
            self.household_list.remove(child)
            child = nxt
        if not self.is_admin:
            self.household_status.set_label(
                "Connect with the admin token to manage household "
                "users. Each person gets their own token instead of "
                "sharing the admin token.")
            return
        self.household_status.set_label(
            "Tokens are shown once, at creation or rotation; only "
            "their hashes are stored on the server.")
        if not self.household_users:
            row = Gtk.ListBoxRow(activatable=False, selectable=False)
            inner = box(margin=10)
            inner.append(label("No household users yet.", "dim-label"))
            row.set_child(inner)
            self.household_list.append(row)
            return
        for user in self.household_users[:MAX_RENDER_ROWS]:
            row = Gtk.ListBoxRow(activatable=False, selectable=False)
            inner = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL,
                            spacing=8)
            inner.set_margin_top(8); inner.set_margin_bottom(8)
            inner.set_margin_start(12); inner.set_margin_end(12)
            texts = Gtk.Box(orientation=Gtk.Orientation.VERTICAL,
                            spacing=2, hexpand=True)
            texts.append(label(user.get("name", ""), "heading"))
            texts.append(label(
                user.get("role", "")
                + (" · revoked" if user.get("revoked") else ""),
                "dim-label"))
            inner.append(texts)
            for caption, action in [
                    ("Rotate token", self._rotate_household_user),
                    ("Revoke" if not user.get("revoked") else "Unrevoke",
                     self._toggle_revoke_household_user),
                    ("Make readonly" if user.get("role") == "member"
                     else "Make member", self._toggle_role_household_user),
                    ("Delete", self._delete_household_user)]:
                button = Gtk.Button(label=caption)
                if caption == "Delete":
                    button.add_css_class("destructive-action")
                button.connect("clicked",
                               lambda *_a, u=user, a=action: a(u))
                inner.append(button)
            row.set_child(inner)
            self.household_list.append(row)

    def _show_household_token(self, name, token):
        dialog = Adw.Window(title="Household token", transient_for=self,
                            modal=True, default_width=460)
        root = box(spacing=10, margin=16)
        root.append(label(f"Token for {name}", "title-3"))
        root.append(label(
            "Copy it now: it is shown once and only its hash is "
            "stored on the server. Rotating replaces it."))
        entry = Gtk.Entry(text=token, editable=False)
        entry.set_visibility(True)
        root.append(entry)
        close = Gtk.Button(label="Done")
        close.connect("clicked", lambda *_: dialog.close())
        root.append(close)
        dialog.set_content(root)
        self._present_dialog(dialog)

    def _add_household_user(self):
        if not self.is_admin:
            self.show_toast("Household management needs the admin token.")
            return
        client = self.client
        name = self.household_name.get_text().strip()
        role = ["member", "readonly"][
            min(self.household_role.get_selected(), 1)]
        if not name:
            self.show_toast("Enter a name for the household user.")
            return
        if self._household_create_key is None:
            self._household_create_key = str(uuid.uuid4())
        key = self._household_create_key

        def done(user):
            self._household_create_key = None
            self.household_name.set_text("")
            if user.get("token"):
                self._show_household_token(user.get("name", name),
                                           user["token"])
            self.refresh_all()
        self._run_or_busy(
            lambda: client.create_household_user(
                name, role, idempotency_key=key),
            on_done=done, key="household-create")

    def _rotate_household_user(self, user):
        client = self.client
        self._confirm(
            "Rotate this token?",
            f"The current token for {user.get('name', '')} stops "
            "working immediately and its sessions are dropped.",
            "Rotate",
            lambda: self._run_or_busy(
                lambda: client.rotate_household_token(user["id"]),
                on_done=lambda result: (
                    self._show_household_token(user.get("name", ""),
                                               result["token"]),
                    self.refresh_all()),
                key=f"household-rotate:{user.get('id')}"))

    def _toggle_revoke_household_user(self, user):
        client = self.client
        self._run_or_busy(
            lambda: client.update_household_user(
                user["id"], user.get("name", ""), user.get("role", "member"),
                revoked=not user.get("revoked")),
            on_done=lambda _r: self.refresh_all(),
            key=f"household-update:{user.get('id')}")

    def _toggle_role_household_user(self, user):
        client = self.client
        role = "readonly" if user.get("role") == "member" else "member"
        self._run_or_busy(
            lambda: client.update_household_user(
                user["id"], user.get("name", ""), role,
                revoked=bool(user.get("revoked"))),
            on_done=lambda _r: self.refresh_all(),
            key=f"household-update:{user.get('id')}")

    def _delete_household_user(self, user):
        client = self.client
        self._confirm(
            "Delete this household user?",
            f"{user.get('name', '')}'s token stops working. Their "
            "private items become admin-only private (never silently "
            "shared); shared items stay shared.",
            "Delete",
            lambda: self._run_or_busy(
                lambda: client.delete_household_user(user["id"]),
                on_done=lambda _r: self.refresh_all(),
                key=f"household-delete:{user.get('id')}"))

    # -- settings -----------------------------------------------------
    def _build_settings(self):
        outer = box(spacing=12, margin=18)
        outer.append(label("Settings", "title-1"))
        outer.append(label("Server", "title-3"))
        outer.append(label("Server address", "dim-label"))
        self.server_entry = Gtk.Entry(text=self.config.server_url,
                                      placeholder_text="your-server.local:8471")
        outer.append(self.server_entry)
        outer.append(label("Token (from `agentic token` on the server)", "dim-label"))
        self.token_entry = Gtk.PasswordEntry(
            text=self.config.token, show_peek_icon=True)
        outer.append(self.token_entry)
        self.storage_label = label("", "dim-label")
        outer.append(self.storage_label)
        self._update_storage_label()
        buttons = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
        connect = Gtk.Button(label="Save and connect")
        connect.add_css_class("suggested-action")
        connect.connect("clicked", lambda *_: self._save_settings())
        self.connect_button = connect
        buttons.append(connect)
        forget = Gtk.Button(label="Forget token")
        self.forget_button = forget
        forget.add_css_class("destructive-action")
        forget.connect("clicked", lambda *_: self._forget_token())
        buttons.append(forget)
        outer.append(buttons)
        outer.append(label("Household (admin only)", "title-3"))
        self.household_status = label(
            "Connect with the admin token to manage household users.",
            "dim-label")
        outer.append(self.household_status)
        self.household_list = Gtk.ListBox()
        self.household_list.add_css_class("boxed-list")
        outer.append(self.household_list)
        add_row = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
        self.household_name = Gtk.Entry(
            placeholder_text="New household user name", hexpand=True)
        self.household_role = dropdown(["member", "readonly"])
        add_user = Gtk.Button(label="Add user")
        add_user.connect("clicked", lambda *_: self._add_household_user())
        add_row.append(self.household_name)
        add_row.append(self.household_role)
        add_row.append(add_user)
        outer.append(add_row)
        self.backup_label = label("", "dim-label")
        outer.append(self.backup_label)
        outer.append(label("Appearance", "title-3"))
        self.appearance_drop = dropdown(["Follow system", "Light", "Dark"])
        self.appearance_drop.set_selected(
            {"system": 0, "light": 1, "dark": 2}[self.config.appearance])
        self.appearance_drop.set_halign(Gtk.Align.START)
        self.appearance_drop.connect("notify::selected",
                                     lambda *_: self._save_appearance())
        outer.append(self.appearance_drop)
        outer.append(label(
            f"agentic for Linux {__version__} — GTK4/libadwaita client. "
            "Your inventory stays on your own server; this app stores "
            "only the server address, appearance and token.", "dim-label"))
        self.pages["settings"] = scrolled(outer)

    def _update_storage_label(self):
        if self.config.token_storage == "libsecret":
            text = "Token stored in the system keyring (libsecret)."
        elif self.config.token_storage == "file":
            text = ("No keyring available: the token is in "
                    "~/.config/agentic-linux/config.json (mode 0600). "
                    "Install gnome-keyring for keyring storage.")
        else:
            text = ("The token will go to the system keyring (libsecret) "
                    "when available, otherwise a mode-0600 config file.")
        self.storage_label.set_label(text)

    def _save_appearance(self):
        self.config.appearance = ["system", "light", "dark"][
            min(self.appearance_drop.get_selected(), 2)]
        self.apply_appearance()
        # Keyed: rapid changes coalesce to one save of the latest.
        self.run_async(self.config.save, on_done=lambda _r: None,
                       on_error=self.show_error, key="appearance",
                       session_bound=False)

    def _save_settings(self):
        try:
            url = normalise_server_url(self.server_entry.get_text())
        except APIError as exc:
            self.show_error(exc)
            return
        token = self.token_entry.get_text().strip()
        if not token:
            self.show_toast("Enter the token from `agentic token`.")
            return
        if self.config.token and token == self.config.token \
                and url != self.config.server_url:
            # The prefilled token belongs to the previous server;
            # never send it to a different one by inertia.
            self.token_entry.set_text("")
            self.show_toast(
                "Server changed — enter that server's token.")
            return
        self._new_session()
        self.client = None
        # Verify before persisting, like the Mac/Android clients —
        # and only assign into config after verification, so a
        # failed attempt cannot be persisted by an unrelated
        # appearance save in the meantime. Input stays in the
        # entries either way.
        client = APIClient(url, token)
        generation = self._session_generation
        self.connect_button.set_sensitive(False)
        self.forget_button.set_sensitive(False)

        def work():
            if not client.health():
                raise APIError("That server answered but did not "
                               "report healthy.")
            me = client.me()
            if generation != self._session_generation:
                # Forgotten/superseded while verifying: do not
                # resurrect the token into config.
                raise RequestCancelled()
            self.config.server_url = url
            self.config.token = token
            storage = self.config.save()
            return me, storage

        def done(result):
            self.connect_button.set_sensitive(True)
            self.forget_button.set_sensitive(True)
            self.me, _storage = result
            self.client = client
            self._update_storage_label()
            self.header_title.set_subtitle(
                f"{url} · {self.me.get('name', '')} ({self.me.get('role', '')})")
            self.show_toast("Connected and saved.")
            self.refresh_all()

        def failed(exc):
            self.connect_button.set_sensitive(True)
            self.forget_button.set_sensitive(True)
            self.show_error(exc)
        if not self.run_async(work, on_done=done, on_error=failed,
                              key="connect"):
            self.connect_button.set_sensitive(True)
            self.forget_button.set_sensitive(True)
            self.show_toast("Busy — try connecting again in a moment.")

    def _forget_token(self):
        self._new_session()
        self.token_entry.set_text("")
        self.client = None
        self.me = None
        # Clear synchronously so a concurrent appearance save cannot
        # re-persist the token before the worker runs.
        self.config.token = ""
        self.header_title.set_subtitle("not connected")
        # clear_token (not save): only an explicit forget clears the
        # keyring, and a keyring failure must surface instead of
        # toasting "forgotten" while the token resurrects next launch.
        if not self.run_async(
                self.config.clear_token,
                on_done=lambda _r: (self._update_storage_label(),
                                    self.show_toast("Token forgotten.")),
                on_error=lambda exc: self.show_toast(
                    f"Could not forget the token: {exc}"),
                session_bound=False):
            # Not queued: the stored token is still there and
            # would resurrect next launch. Say so; retrying Forget
            # token once the queue drains clears it.
            self.show_toast("Busy — the token has not been forgotten "
                            "yet; try Forget token again in a moment.")


class AgenticApp(Adw.Application):
    def __init__(self, smoke=False):
        super().__init__(application_id=APP_ID,
                         flags=Gio.ApplicationFlags.FLAGS_NONE)
        self.smoke = smoke
        self.smoke_failed = False

    def do_activate(self):
        window = self.props.active_window
        if window is not None:
            window.present()
            return
        if self.smoke:
            # Fail fast, never hang CI: an exception while building
            # the window happens before the window's own smoke-quit
            # timer is armed, and Gtk.Application would otherwise
            # sit in its main loop with no window until the job
            # timeout kills it. The watchdog covers a construction
            # hang the same way.
            GLib.timeout_add_seconds(15, self._smoke_watchdog)
            try:
                window = MainWindow(self, Config(), smoke=True)
            except Exception:
                import traceback
                traceback.print_exc()
                self.smoke_failed = True
                self.quit()
                return
        else:
            window = MainWindow(self, Config(), smoke=False)
        window.present()

    def _smoke_watchdog(self):
        print("agentic-linux smoke test: timed out", flush=True)
        self.smoke_failed = True
        self.quit()
        return False


def main(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    if "--version" in argv:
        print(f"agentic-linux {__version__}")
        return 0
    app = AgenticApp(smoke="--smoke-test" in argv)
    status = app.run([sys.argv[0]])
    return 1 if app.smoke_failed else status


if __name__ == "__main__":
    raise SystemExit(main())
