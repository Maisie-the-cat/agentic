"""Pure formatting/parsing helpers (unit-tested, no GTK).

Every helper tolerates malformed server data (wrong JSON types,
out-of-range numbers, junk dates) by returning a safe display value
instead of raising: a hostile or buggy server must not crash the UI.
Input parsers are the opposite — they raise ValueError with a
user-facing message so the editor can keep the dialog open.
"""
from __future__ import annotations

import math
import re
from datetime import date, datetime, time, timezone

# Server caps (docs/API.md): price 0..100,000,000,000 cents,
# rating 0..5, at most 50 tags of 1..100 chars.
MAX_PRICE_CENTS = 100_000_000_000
MAX_TAGS = 50
MAX_TAG_CHARS = 100


def _as_int(value):
    """int for genuine ints (and integral floats), else None.

    Booleans are not numbers here, and absurd magnitudes from a
    malformed server are rejected rather than formatted."""
    if isinstance(value, bool):
        return None
    if isinstance(value, int):
        return value if abs(value) <= 10**15 else None
    if isinstance(value, float) and math.isfinite(value) and value.is_integer():
        return int(value) if abs(value) <= 10**15 else None
    return None


def format_money(cents):
    cents = _as_int(cents)
    if cents is None:
        return ""
    sign = "-" if cents < 0 else ""
    cents = abs(cents)
    return f"{sign}£{cents // 100:,}.{cents % 100:02d}"


def format_money_input(cents):
    """Exact editor text for a cents value (no float division, so
    large prices round-trip precisely); '' when unset/malformed."""
    cents = _as_int(cents)
    if cents is None:
        return ""
    sign = "-" if cents < 0 else ""
    cents = abs(cents)
    return f"{sign}{cents // 100}.{cents % 100:02d}"


_MONEY_RE = re.compile(
    r"(?:£\s*)?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d{0,2})?|(?:£\s*)?\.\d{1,2}")


def parse_money(text):
    """'12', '12.5', '£1,234.56', '.50' -> cents; '' -> None.

    Rejects negatives, misplaced commas, junk and amounts over the
    server cap instead of silently rounding or truncating."""
    text = (text or "").strip() if isinstance(text, str) else ""
    if not text:
        return None
    # Bound the work first: a pasted megabyte of digits is not a
    # price, and int() on thousands of digits raises its own
    # confusing limit error instead of this message.
    if len(text) > 64 or not _MONEY_RE.fullmatch(text):
        raise ValueError("Price must be a number like 12.50")
    cleaned = text.replace("£", "").replace(",", "").strip()
    pounds, _, pence = cleaned.partition(".")
    value = int(pounds or "0") * 100 + int((pence + "00")[:2])
    if value > MAX_PRICE_CENTS:
        raise ValueError("Price is too large (maximum £1,000,000,000.00)")
    return value


def parse_tags(text):
    if isinstance(text, str) and len(text) > 100_000:
        raise ValueError("Tags field is too long")
    seen, out = set(), []
    for part in (text or "").split(",") if isinstance(text, str) else []:
        tag = part.strip()
        if tag and tag.lower() not in seen:
            if len(tag) > MAX_TAG_CHARS:
                raise ValueError(f"Tags can be at most {MAX_TAG_CHARS} characters")
            seen.add(tag.lower())
            out.append(tag)
            if len(out) > MAX_TAGS:
                raise ValueError(f"At most {MAX_TAGS} tags per item")
    if len(out) > MAX_TAGS:
        raise ValueError(f"At most {MAX_TAGS} tags per item")
    return out


def _parse_datetime(value):
    """Aware datetime for an RFC3339/date string, else None.

    Date-only values parse as midnight UTC; callers that care about
    end-of-day semantics handle that themselves."""
    if not isinstance(value, str) or not value.strip():
        return None
    text = value.strip()
    try:
        parsed = datetime.fromisoformat(text.replace("Z", "+00:00")
                                        .replace("z", "+00:00"))
    except ValueError:
        return None
    if parsed.tzinfo is None:
        # A bare date is a calendar day, not an instant; keep it as
        # midnight UTC and let format_date special-case it. A naive
        # datetime from the server is treated as UTC (server stores
        # UTC timestamps).
        parsed = parsed.replace(tzinfo=timezone.utc)
    return parsed


def is_date_only(value):
    return isinstance(value, str) and re.fullmatch(
        r"\d{4}-\d{2}-\d{2}", value.strip()) is not None


def format_date(value):
    """RFC3339/date string -> '30 Dec 2026' in local time.

    Date-only values are shown as that calendar day (no timezone
    shift); datetimes are converted to local time so an evening UTC
    timestamp does not show the wrong day. Junk returns ''."""
    if is_date_only(value):
        try:
            return date.fromisoformat(value.strip()).strftime("%d %b %Y")
        except ValueError:
            return ""
    parsed = _parse_datetime(value)
    if parsed is None:
        return ""
    return parsed.astimezone().strftime("%d %b %Y")


def normalise_date_input(text, field="Date"):
    """Validate an editor date field; '' stays ''.

    Accepts YYYY-MM-DD (returned as-is) or a full RFC3339 datetime
    (kept, so editing an item whose purchase_date the server stored
    as a timestamp does not force a rewrite). Anything else raises
    ValueError so the dialog stays open with the input intact."""
    text = text.strip() if isinstance(text, str) else ""
    if not text:
        return ""
    if is_date_only(text):
        try:
            date.fromisoformat(text)
        except ValueError:
            raise ValueError(f"{field} must be a real date like 2026-01-31") from None
        return text
    if _parse_datetime(text) is not None and "T" in text:
        return text
    raise ValueError(f"{field} must be a date like 2026-01-31")


def due_at_from_input(text):
    """Lend-dialog due date -> RFC3339 string or None.

    A date-only value means the end of that day in local time (not
    23:59 UTC, which is already tomorrow in BST). A full datetime is
    passed through after validation."""
    text = text.strip() if isinstance(text, str) else ""
    if not text:
        return None
    if is_date_only(text):
        try:
            day = date.fromisoformat(text)
        except ValueError:
            raise ValueError("Due date must be a real date like 2026-01-31") from None
        end = datetime.combine(day, time(23, 59, 59)).astimezone()
        return end.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    if _parse_datetime(text) is not None and "T" in text:
        return text
    raise ValueError("Due date must be a date like 2026-01-31")


def is_overdue(loan, now=None):
    if not isinstance(loan, dict) or loan.get("returned_at"):
        return False
    due_raw = loan.get("due_at")
    due = _parse_datetime(due_raw)
    if due is None:
        return False
    if now is None:
        now = datetime.now(timezone.utc)
    elif now.tzinfo is None:
        now = now.replace(tzinfo=timezone.utc)
    if is_date_only(due_raw):
        # Due *on* that calendar day (local): overdue only from
        # the next local day, matching the Mac client. Comparing
        # against UTC midnight made it overdue on the due evening
        # west of UTC and an hour late in BST.
        try:
            due_day = date.fromisoformat(due_raw.strip())
        except ValueError:
            return False
        return due_day < now.astimezone().date()
    return due < now


def stars(rating):
    rating = _as_int(rating)
    if rating is None:
        return ""
    return "★" * max(0, min(5, rating))


def _text(value):
    return value if isinstance(value, str) else ""


def item_subtitle(item):
    if not isinstance(item, dict):
        return ""
    parts = [_text(item.get("creator")), _text(item.get("category_name")),
             _text(item.get("location_name")), _text(item.get("format"))]
    return " · ".join(p for p in parts if p)


def location_path(location, by_id):
    """'House › Living room › Shelf 2', cycle-safe."""
    if not isinstance(location, dict) or not isinstance(by_id, dict):
        return ""
    names, seen, current = [], set(), location
    while isinstance(current, dict) and current.get("id") not in seen:
        seen.add(current.get("id"))
        names.append(_text(current.get("name")))
        current = by_id.get(current.get("parent_id"))
    return " › ".join(reversed([n for n in names if n]))


def location_paths(locations):
    """{id: path} for every location, iteratively (no recursion).

    The previous memoised recursion crashed with RecursionError on a
    deep chain presented leaf-first (a malformed/hostile server can
    send 20,000 nested locations), and copying the trail set per
    level made it O(depth^2). This walk is explicit-stack: each node
    is visited once, then its chain is unwound against the memoised
    prefix. Total work is O(n + total path length) -- the path
    strings themselves are that large on a deep chain, which is
    inherent to returning every full path.

    Cycles: members get the walk-until-repeat path (matching
    location_path), nodes below a cycle get that path as prefix.
    Non-integer ids (malformed server data) are ignored rather than
    crashing on unhashable types. Names are capped for display so a
    megabyte name cannot inflate every descendant path; ids, not
    paths, are what editors save, so nothing is lost.
    """
    by_id = {}
    for loc in locations or []:
        if isinstance(loc, dict):
            loc_id = loc.get("id")
            if isinstance(loc_id, int) and not isinstance(loc_id, bool) \
                    and loc_id not in by_id:
                by_id[loc_id] = loc

    def name_of(loc):
        return _text(loc.get("name"))[:200]

    def parent_of(loc):
        parent = loc.get("parent_id")
        return parent if isinstance(parent, int) \
            and not isinstance(parent, bool) and parent in by_id else None

    def cap(path):
        # Display cap: returning every full path of a 20,000-deep
        # chain is O(n^2) characters. Keep the leaf end (the part
        # that distinguishes rows) and mark the elision.
        return path if len(path) <= 1000 else "…" + path[-999:]

    paths = {}
    for start_id in by_id:
        if start_id in paths:
            continue
        chain, index = [], {}
        current = start_id
        while current is not None and current not in paths \
                and current not in index:
            index[current] = len(chain)
            chain.append(current)
            current = parent_of(by_id[current])
        if current is not None and current in index:
            # Cycle: chain[index[current]:] loops back to current.
            cycle = chain[index[current]:]
            for offset, node_id in enumerate(cycle):
                # Walk-until-repeat from this member: itself, then
                # parents around the loop, reversed for display.
                rotated = cycle[offset:] + cycle[:offset]
                if len(cycle) > 64:
                    # Rotating a huge cycle per member is O(n^2);
                    # a malformed cycle only needs a bounded label.
                    parent = by_id[node_id].get("parent_id")
                    paths[node_id] = cap("… › {} › {}".format(
                        name_of(by_id[parent]) if parent in by_id else "?",
                        name_of(by_id[node_id])))
                else:
                    paths[node_id] = cap(" › ".join(
                        n for n in (name_of(by_id[i])
                                    for i in reversed(rotated)) if n))
            chain = chain[:index[current]]
            prefix = paths[current]
        elif current is not None:
            prefix = paths[current]
        else:
            prefix = ""
        for node_id in reversed(chain):
            name = name_of(by_id[node_id])
            prefix = cap(f"{prefix} › {name}" if prefix and name
                         else prefix or name)
            paths[node_id] = prefix
    return paths

def item_payload(fields):
    """Build a full-replacement ItemInput dict from editor fields."""
    fields = fields if isinstance(fields, dict) else {}

    def text(name):
        value = fields.get(name, "")
        return value.strip() if isinstance(value, str) else ""

    rating = _as_int(fields.get("rating"))
    price = _as_int(fields.get("purchase_price_cents"))
    tags = fields.get("tags", [])
    return {
        "title": text("title"),
        "creator": text("creator"),
        "category_id": _as_int(fields.get("category_id")),
        "format": text("format"),
        "platform": text("platform"),
        "condition": text("condition"),
        "location_id": _as_int(fields.get("location_id")),
        "barcode": text("barcode"),
        "isbn": text("isbn"),
        "purchase_price_cents": price if price is not None
        and 0 <= price <= MAX_PRICE_CENTS else None,
        "purchase_date": text("purchase_date"),
        "purchase_source": text("purchase_source"),
        "notes": text("notes"),
        "rating": rating if rating is not None and 1 <= rating <= 5 else None,
        "tags": [t for t in tags if isinstance(t, str) and t.strip()]
        if isinstance(tags, list) else [],
    }
