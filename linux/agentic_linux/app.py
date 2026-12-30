"""GTK4 / libadwaita UI. Minimum versions: GTK 4.8, libadwaita 1.2
(Raspberry Pi OS Bookworm and newer; Ubuntu 22.04+). All network work
runs on worker threads; results come back via GLib.idle_add.
"""
from __future__ import annotations

import os
import sys
import threading

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gdk, Gio, GLib, Gtk  # noqa: E402

from . import APP_ID, __version__
from .api import APIClient, APIError, normalise_server_url
from .config import Config
from . import util

PAGE_SIZE = 100


def label(text, css=None, wrap=True, xalign=0.0):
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
        self.photo_cache = {}
        self._session_generation = 0
        self._search_timer = None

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

    def run_async(self, work, on_done=None, on_error=None):
        generation = self._session_generation
        def target():
            try:
                result = work()
            except Exception as exc:  # surfaced to the user, not swallowed
                GLib.idle_add(lambda: generation == self._session_generation and (on_error or self.show_error)(exc))
            else:
                if on_done:
                    GLib.idle_add(lambda: generation == self._session_generation and on_done(result))
        threading.Thread(target=target, daemon=True).start()

    def require_client(self):
        if self.client is None:
            self.show_toast("Connect to a server first (Settings).")
            self.stack.set_visible_child_name("settings")
            return None
        return self.client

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
        self.me = None
        self.categories = []; self.locations = []; self.items = []
        self.items_total = 0; self.selected_item = None
        self.photo_cache.clear()

    def connect_client(self, show_errors=True):
        self._new_session()
        try:
            self.client = APIClient(self.config.server_url, self.config.token)
        except APIError as exc:
            if show_errors:
                self.show_error(exc)
            return
        client = self.client
        self.run_async(lambda: (client.health(), client.me()),
                       on_done=self._connected,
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

        def work():
            return (client.categories(), client.locations(), client.stats(),
                    client.loans(active=True))
        self.run_async(work, on_done=self._refreshed)
        self.load_items(reset=True)

    def _refreshed(self, result):
        self.categories, self.locations, stats, loans = result
        self._fill_filter_dropdowns()
        self._render_dashboard(stats, loans)
        self._render_categories()
        self._render_locations()
        self._render_loans(loans)

    # -- dashboard ----------------------------------------------------
    def _build_dashboard(self):
        self.dashboard_box = box(spacing=14, margin=18)
        self.pages["dashboard"] = scrolled(self.dashboard_box)
        self._render_dashboard(None, [])

    def _render_dashboard(self, stats, loans):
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
            for loan in overdue:
                self.dashboard_box.append(label(
                    f"{loan.get('item_title', '')} — {loan.get('borrower', '')}, "
                    f"due {util.format_date(loan.get('due_at'))}"))

    # -- items --------------------------------------------------------
    def _build_items(self):
        outer = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=8)
        toolbar = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
        for setter in (toolbar.set_margin_top, toolbar.set_margin_start,
                       toolbar.set_margin_end):
            setter(12)
        self.search = Gtk.SearchEntry(placeholder_text="Search title, creator, barcode…",
                                      hexpand=True)
        self.search.connect("search-changed", self._search_changed)
        toolbar.append(self.search)
        self.sort_drop = dropdown(["Title", "Recently added", "Recently updated"])
        self.sort_drop.set_tooltip_text("Sort order")
        self.sort_drop.connect("notify::selected", lambda *_: self.load_items(reset=True))
        toolbar.append(self.sort_drop)
        outer.append(toolbar)
        filters = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=8)
        filters.set_margin_start(12); filters.set_margin_end(12)
        self.category_drop = dropdown(["All categories"])
        self.location_drop = dropdown(["All locations"])
        self.loaned_drop = dropdown(["Any loan state", "On loan", "Not on loan"])
        for widget in (self.category_drop, self.location_drop, self.loaned_drop):
            widget.set_hexpand(True)
            widget.connect("notify::selected", lambda *_: self.load_items(reset=True))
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
        self._search_timer = GLib.timeout_add(
            350, lambda: (self.load_items(reset=True), False)[1])

    def _fill_filter_dropdowns(self):
        for widget, entries, first in [
                (self.category_drop, self.categories, "All categories"),
                (self.location_drop, self.locations, "All locations")]:
            selected = widget.get_selected()
            widget.set_model(Gtk.StringList.new(
                [first] + [e.get("name", "") for e in entries]))
            widget.set_selected(min(selected, len(entries)))

    def _selected_id(self, widget, entries):
        index = widget.get_selected()
        if index == 0 or index > len(entries):
            return None
        return entries[index - 1].get("id")

    def load_items(self, reset):
        client = self.client
        if client is None:
            return
        offset = 0 if reset else len(self.items)
        sort = ["title", "created", "updated"][self.sort_drop.get_selected()]
        loaned = [None, True, False][self.loaned_drop.get_selected()]
        kwargs = dict(search=self.search.get_text(),
                      category_id=self._selected_id(self.category_drop, self.categories),
                      location_id=self._selected_id(self.location_drop, self.locations),
                      loaned=loaned, sort=sort, limit=PAGE_SIZE, offset=offset)
        self.run_async(lambda: client.items(**kwargs),
                       on_done=lambda page: self._items_loaded(page, reset))

    def _items_loaded(self, page, reset):
        incoming = page.get("items", [])
        self.items = incoming if reset else self.items + incoming
        self.items_total = page.get("total", len(self.items))
        child = self.item_list.get_first_child()
        while child:
            nxt = child.get_next_sibling()
            self.item_list.remove(child)
            child = nxt
        for item in self.items:
            row = Gtk.ListBoxRow()
            row.item_id = item.get("id")
            inner = box(spacing=2, margin=8)
            title = item.get("title", "(untitled)")
            if item.get("active_loan"):
                title += "  ·  on loan"
            inner.append(label(title, "heading"))
            subtitle = util.item_subtitle(item)
            if subtitle:
                inner.append(label(subtitle, "dim-label"))
            row.set_child(inner)
            self.item_list.append(row)
        self.items_status.set_label(
            f"Showing {len(self.items)} of {self.items_total}")
        self.load_more.set_visible(len(self.items) < self.items_total)

    def _item_activated(self, _list, row):
        client = self.require_client()
        if client is None or row is None:
            return
        item_id = row.item_id
        self.run_async(lambda: client.item(item_id), on_done=self._render_detail)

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
        for photo_id in item.get("photo_ids") or []:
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
            photos.append(holder)
            self._load_photo(photo_id, picture)
        if not item.get("photo_ids"):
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
            ("Rating", "★" * int(item["rating"]) if item.get("rating") else ""),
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

    def _load_photo(self, photo_id, picture):
        cached = self.photo_cache.get((self._session_generation, photo_id))
        if cached is not None:
            picture.set_paintable(cached)
            return
        client = self.client
        if client is None:
            return

        def done(data):
            try:
                texture = Gdk.Texture.new_from_bytes(GLib.Bytes.new(data))
            except GLib.Error:
                return
            self.photo_cache[(self._session_generation, photo_id)] = texture
            picture.set_paintable(texture)
        self.run_async(lambda: client.photo_data(photo_id), on_done=done,
                       on_error=lambda _exc: None)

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
            path = chooser.get_file().get_path()
            client = self.client

            def work():
                with open(path, "rb") as handle:
                    return client.upload_photo(
                        item["id"], handle.read(), os.path.basename(path))
            self.run_async(work, on_done=lambda _p: self._reload_item(item["id"]))
        chooser.connect("response", responded)
        chooser.show()

    def _delete_photo(self, photo_id):
        if not self.guard_write():
            return
        client, item = self.client, self.selected_item
        self.photo_cache.pop((self._session_generation, photo_id), None)
        self.run_async(lambda: client.delete_photo(photo_id),
                       on_done=lambda _r: self._reload_item(item["id"]))

    def _reload_item(self, item_id):
        client = self.client
        self.run_async(lambda: client.item(item_id), on_done=self._render_detail)
        self.load_items(reset=True)

    # -- item editor --------------------------------------------------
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
            widget = Gtk.Entry(text=value or "")
            fields[name] = widget
            form.append(widget)
            return widget

        item = item or {}
        entry("title", "Title *", item.get("title"))
        entry("creator", "Creator", item.get("creator"))
        form.append(label("Category", "dim-label"))
        cat_drop = dropdown(["(none)"] + [c.get("name", "") for c in self.categories])
        cat_drop.set_selected(self._index_of(self.categories, item.get("category_id")))
        form.append(cat_drop)
        form.append(label("Location", "dim-label"))
        by_id = {loc.get("id"): loc for loc in self.locations}
        loc_drop = dropdown(["(none)"] + [
            util.location_path(loc, by_id) for loc in self.locations])
        loc_drop.set_selected(self._index_of(self.locations, item.get("location_id")))
        form.append(loc_drop)
        entry("format", "Format", item.get("format"))
        entry("platform", "Platform", item.get("platform"))
        entry("condition", "Condition", item.get("condition"))
        entry("barcode", "Barcode", item.get("barcode"))
        entry("isbn", "ISBN", item.get("isbn"))
        entry("price", "Purchase price (£)",
              f"{item['purchase_price_cents'] / 100:.2f}"
              if item.get("purchase_price_cents") is not None else "")
        entry("purchase_date", "Purchase date (YYYY-MM-DD)", item.get("purchase_date"))
        entry("purchase_source", "Purchase source", item.get("purchase_source"))
        form.append(label("Rating (0 = unrated)", "dim-label"))
        rating = Gtk.SpinButton.new_with_range(0, 5, 1)
        rating.set_value(item.get("rating") or 0)
        form.append(rating)
        entry("tags", "Tags (comma separated)", ", ".join(item.get("tags") or []))
        form.append(label("Visibility", "dim-label"))
        visibility = dropdown(["shared", "private"])
        visibility.set_selected(1 if item.get("visibility") == "private" else 0)
        form.append(visibility)
        form.append(label("Notes", "dim-label"))
        notes = Gtk.TextView(wrap_mode=Gtk.WrapMode.WORD)
        notes.get_buffer().set_text(item.get("notes") or "")
        notes.set_size_request(-1, 90)
        form.append(notes)
        root.append(scrolled(form))
        dialog.set_content(root)

        def on_save(*_args):
            try:
                price = util.parse_money(fields["price"].get_text())
            except ValueError as exc:
                self.show_toast(str(exc))
                return
            buffer = notes.get_buffer()
            payload = util.item_payload({
                "title": fields["title"].get_text(),
                "creator": fields["creator"].get_text(),
                "category_id": self._drop_id(cat_drop, self.categories),
                "location_id": self._drop_id(loc_drop, self.locations),
                "format": fields["format"].get_text(),
                "platform": fields["platform"].get_text(),
                "condition": fields["condition"].get_text(),
                "barcode": fields["barcode"].get_text(),
                "isbn": fields["isbn"].get_text(),
                "purchase_price_cents": price,
                "purchase_date": fields["purchase_date"].get_text(),
                "purchase_source": fields["purchase_source"].get_text(),
                "rating": int(rating.get_value()),
                "tags": util.parse_tags(fields["tags"].get_text()),
                "notes": buffer.get_text(buffer.get_start_iter(),
                                         buffer.get_end_iter(), False),
            })
            if not payload["title"]:
                self.show_toast("A title is required.")
                return
            chosen = ["shared", "private"][visibility.get_selected()]
            if not item.get("id") or chosen != (item.get("visibility") or "shared"):
                payload["visibility"] = chosen
            if item.get("updated_at"):
                payload["expected_updated_at"] = item["updated_at"]
            client = self.client
            work = (lambda: client.update_item(item["id"], payload)) if item.get("id") \
                else (lambda: client.create_item(payload))
            dialog.close()
            self.run_async(work, on_done=lambda saved: (
                self.show_toast("Saved."), self._render_detail(saved),
                self.load_items(reset=True), self.refresh_all()))
        save.connect("clicked", on_save)
        dialog.present()

    @staticmethod
    def _index_of(entries, wanted):
        for index, entry in enumerate(entries, start=1):
            if entry.get("id") == wanted:
                return index
        return 0

    @staticmethod
    def _drop_id(widget, entries):
        index = widget.get_selected()
        return entries[index - 1].get("id") if 0 < index <= len(entries) else None

    def _confirm(self, heading, body, action_label, callback):
        dialog = Adw.MessageDialog(transient_for=self, heading=heading, body=body)
        dialog.add_response("cancel", "Cancel")
        dialog.add_response("confirm", action_label)
        dialog.set_response_appearance("confirm", Adw.ResponseAppearance.DESTRUCTIVE)
        dialog.set_default_response("cancel")
        dialog.connect("response",
                       lambda _d, response: callback() if response == "confirm" else None)
        dialog.present()

    def _confirm_delete_item(self, item):
        if not self.guard_write():
            return
        client = self.client
        self._confirm("Delete this item?",
                      f"“{item.get('title', '')}” and its photos will be deleted.",
                      "Delete",
                      lambda: self.run_async(
                          lambda: client.delete_item(item["id"]),
                          on_done=lambda _r: (self._render_detail(None),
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

        def on_lend(*_args):
            if not borrower.get_text().strip():
                self.show_toast("A borrower is required.")
                return
            client = self.client
            payload = {"borrower": borrower.get_text().strip(),
                       "due_at": (due.get_text().strip() + "T23:59:59Z")
                       if due.get_text().strip() else None,
                       "notes": notes.get_text().strip()}
            dialog.close()
            self.run_async(lambda: client.loan_item(item["id"], payload),
                           on_done=lambda _r: self._reload_item(item["id"]))
        lend.connect("clicked", on_lend)
        dialog.present()

    def _return_loan(self, loan_id):
        if not self.guard_write():
            return
        client = self.client
        item = self.selected_item
        self.run_async(lambda: client.return_loan(loan_id),
                       on_done=lambda _r: (self.show_toast("Marked returned."),
                                           self._reload_item(item["id"])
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
        self._simple_editor(
            "Edit category" if category else "Add category",
            [("name", "Name *", (category or {}).get("name", "")),
             ("icon", "Icon (name or emoji)", (category or {}).get("icon", "")),
             ("color", "Colour", (category or {}).get("color", ""))],
            lambda values: self._save_category(category, values))

    def _save_category(self, category, values):
        if not values["name"].strip():
            self.show_toast("A name is required.")
            return
        client = self.client
        payload = {k: v.strip() for k, v in values.items()}
        work = (lambda: client.update_category(category["id"], payload)) if category \
            else (lambda: client.create_category(payload))
        self.run_async(work, on_done=lambda _r: self.refresh_all())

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
            self.run_async(lambda: delete(client, force),
                           on_done=lambda _r: self.refresh_all(),
                           on_error=lambda exc: on_error(exc, force))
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
        by_id = {loc.get("id"): loc for loc in self.locations}
        self._fill_simple_list(
            self.location_list, self.locations,
            lambda loc: (util.location_path(loc, by_id),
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
        name = Gtk.Entry(text=location.get("name", ""))
        form.append(name)
        parents = [loc for loc in self.locations if loc.get("id") != location.get("id")]
        by_id = {loc.get("id"): loc for loc in self.locations}
        form.append(label("Parent location", "dim-label"))
        parent_drop = dropdown(["(top level)"] + [
            util.location_path(loc, by_id) for loc in parents])
        parent_drop.set_selected(self._index_of(parents, location.get("parent_id")))
        form.append(parent_drop)
        form.append(label("Visibility", "dim-label"))
        visibility = dropdown(["shared", "private"])
        visibility.set_selected(1 if location.get("visibility") == "private" else 0)
        form.append(visibility)
        form.append(label("Notes", "dim-label"))
        notes = Gtk.Entry(text=location.get("notes", ""))
        form.append(notes)
        root.append(form)
        dialog.set_content(root)

        def on_save(*_args):
            if not name.get_text().strip():
                self.show_toast("A name is required.")
                return
            payload = {"name": name.get_text().strip(),
                       "parent_id": self._drop_id(parent_drop, parents),
                       "notes": notes.get_text().strip()}
            chosen = ["shared", "private"][visibility.get_selected()]
            if not location.get("id") or chosen != (location.get("visibility") or "shared"):
                payload["visibility"] = chosen
            client = self.client
            work = (lambda: client.update_location(location["id"], payload)) \
                if location.get("id") else (lambda: client.create_location(payload))
            dialog.close()
            self.run_async(work, on_done=lambda _r: self.refresh_all())
        save.connect("clicked", on_save)
        dialog.present()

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
        for entry in entries:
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
            widgets[name] = Gtk.Entry(text=value or "")
            form.append(widgets[name])
        root.append(form)
        dialog.set_content(root)
        save.connect("clicked", lambda *_: (
            dialog.close(),
            on_save({k: w.get_text() for k, w in widgets.items()})))
        dialog.present()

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
        self.run_async(lambda: client.loans(active=True if active else None),
                       on_done=self._render_loans)

    def _render_loans(self, loans):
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
        for loan in loans:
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
            path = chooser.get_file().get_path()

            def work():
                data = client.export_data(fmt)
                with open(path, "wb") as handle:
                    handle.write(data)
                return path
            self.run_async(work, on_done=lambda p: self.show_toast(f"Saved to {p}"))
        chooser.connect("response", responded)
        chooser.show()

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
        buttons.append(connect)
        forget = Gtk.Button(label="Forget token")
        forget.add_css_class("destructive-action")
        forget.connect("clicked", lambda *_: self._forget_token())
        buttons.append(forget)
        outer.append(buttons)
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
            self.appearance_drop.get_selected()]
        self.apply_appearance()
        self.run_async(self.config.save, on_done=lambda _r: None,
                       on_error=self.show_error)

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
        self._new_session()
        self.client = None
        self.config.server_url = url
        self.config.token = token
        # Verify before persisting, like the Mac/Android clients.
        client = APIClient(url, token)

        def work():
            client.health()
            me = client.me()
            storage = self.config.save()
            return me, storage

        def done(result):
            self.me, _storage = result
            self.client = client
            self._update_storage_label()
            self.header_title.set_subtitle(
                f"{url} · {self.me.get('name', '')} ({self.me.get('role', '')})")
            self.show_toast("Connected and saved.")
            self.refresh_all()
        self.run_async(work, on_done=done)

    def _forget_token(self):
        self._new_session()
        self.token_entry.set_text("")
        self.client = None
        self.me = None
        self.header_title.set_subtitle("not connected")
        self.run_async(self.config.clear_token,
                       on_done=lambda _r: (self._update_storage_label(),
                                           self.show_toast("Token forgotten.")))


class AgenticApp(Adw.Application):
    def __init__(self, smoke=False):
        super().__init__(application_id=APP_ID,
                         flags=Gio.ApplicationFlags.FLAGS_NONE)
        self.smoke = smoke

    def do_activate(self):
        window = self.props.active_window
        if window is None:
            window = MainWindow(self, Config(), smoke=self.smoke)
        window.present()


def main(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    if "--version" in argv:
        print(f"agentic-linux {__version__}")
        return 0
    app = AgenticApp(smoke="--smoke-test" in argv)
    return app.run([sys.argv[0]])


if __name__ == "__main__":
    raise SystemExit(main())
