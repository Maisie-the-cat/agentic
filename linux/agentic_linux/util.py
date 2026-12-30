"""Pure formatting/parsing helpers (unit-tested, no GTK)."""
from __future__ import annotations

import re
from datetime import datetime, timezone


def format_money(cents):
    if cents is None:
        return ""
    sign = "-" if cents < 0 else ""
    cents = abs(int(cents))
    return f"{sign}£{cents // 100:,}.{cents % 100:02d}"


def parse_money(text):
    """'12', '12.5', '£1,234.56' -> cents; '' -> None; junk raises."""
    text = (text or "").strip().replace("£", "").replace(",", "")
    if not text:
        return None
    if not re.fullmatch(r"-?\d+(\.\d{1,2})?", text):
        raise ValueError("Price must be a number like 12.50")
    negative = text.startswith("-")
    pounds, _, pence = text.lstrip("-").partition(".")
    value = int(pounds) * 100 + int((pence + "00")[:2])
    return -value if negative else value


def parse_tags(text):
    seen, out = set(), []
    for part in (text or "").split(","):
        tag = part.strip()
        if tag and tag.lower() not in seen:
            seen.add(tag.lower())
            out.append(tag)
    return out


def format_date(value):
    """RFC3339/date string -> '30 Dec 2026'; passes junk through."""
    if not value:
        return ""
    text = str(value)
    try:
        parsed = datetime.fromisoformat(text.replace("Z", "+00:00"))
        return parsed.strftime("%d %b %Y")
    except ValueError:
        return text[:10]


def is_overdue(loan, now=None):
    if not loan or loan.get("returned_at") or not loan.get("due_at"):
        return False
    try:
        due = datetime.fromisoformat(str(loan["due_at"]).replace("Z", "+00:00"))
    except ValueError:
        return False
    if due.tzinfo is None:
        due = due.replace(tzinfo=timezone.utc)
    return due < (now or datetime.now(timezone.utc))


def item_subtitle(item):
    parts = [item.get("creator", ""), item.get("category_name", ""),
             item.get("location_name", ""), item.get("format", "")]
    return " · ".join(p for p in parts if p)


def location_path(location, by_id):
    """'House › Living room › Shelf 2', cycle-safe."""
    names, seen, current = [], set(), location
    while current and current.get("id") not in seen:
        seen.add(current.get("id"))
        names.append(current.get("name", ""))
        current = by_id.get(current.get("parent_id"))
    return " › ".join(reversed([n for n in names if n]))


def item_payload(fields):
    """Build a full-replacement ItemInput dict from editor fields."""
    return {
        "title": fields["title"].strip(),
        "creator": fields.get("creator", "").strip(),
        "category_id": fields.get("category_id"),
        "format": fields.get("format", "").strip(),
        "platform": fields.get("platform", "").strip(),
        "condition": fields.get("condition", "").strip(),
        "location_id": fields.get("location_id"),
        "barcode": fields.get("barcode", "").strip(),
        "isbn": fields.get("isbn", "").strip(),
        "purchase_price_cents": fields.get("purchase_price_cents"),
        "purchase_date": fields.get("purchase_date", "").strip(),
        "purchase_source": fields.get("purchase_source", "").strip(),
        "notes": fields.get("notes", "").strip(),
        "rating": fields.get("rating") or None,
        "tags": fields.get("tags", []),
    }
