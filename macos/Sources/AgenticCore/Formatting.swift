import Foundation

/// Date parsing for the server's two shapes: RFC 3339 timestamps
/// (`2026-12-15T22:00:00Z`, optionally with fractional seconds) and
/// plain dates (`2026-01-02`) for purchase/due dates.
///
/// Parsing is strict: `DateFormatter`/`ISO8601DateFormatter` alone
/// normalise some impossible values (e.g. 30 February rolls into
/// March on some OS versions), so the calendar fields are validated
/// by hand before any formatter sees the string. A malformed server
/// value must display as-is / fail validation, never silently turn
/// into a different date.
public enum AgenticDate {
    /// Days in `month` of `year` (proleptic Gregorian), or nil for a
    /// month outside 1...12.
    static func daysInMonth(year: Int, month: Int) -> Int? {
        switch month {
        case 1, 3, 5, 7, 8, 10, 12: return 31
        case 4, 6, 9, 11: return 30
        case 2:
            let leap = (year % 4 == 0 && year % 100 != 0) || year % 400 == 0
            return leap ? 29 : 28
        default: return nil
        }
    }

    /// Strict `yyyy-MM-dd` fields, or nil. Exactly ten ASCII
    /// characters, real calendar date, year 0001...9999.
    static func plainDateFields(_ text: String) -> (year: Int, month: Int, day: Int)? {
        let chars = Array(text.utf8)
        guard chars.count == 10, chars[4] == 45, chars[7] == 45 else { return nil } // '-'
        func number(_ range: Range<Int>) -> Int? {
            var value = 0
            for index in range {
                let byte = chars[index]
                guard (48...57).contains(byte) else { return nil }
                value = value * 10 + Int(byte - 48)
            }
            return value
        }
        guard let year = number(0..<4), let month = number(5..<7),
              let day = number(8..<10), year >= 1,
              let maxDay = daysInMonth(year: year, month: month),
              (1...maxDay).contains(day) else { return nil }
        return (year, month, day)
    }

    public static func isPlainDate(_ string: String) -> Bool {
        plainDateFields(string.trimmingCharacters(in: .whitespaces)) != nil
    }

    public static func parse(_ string: String) -> Date? {
        let trimmed = string.trimmingCharacters(in: .whitespaces)
        if trimmed.isEmpty { return nil }
        if let fields = plainDateFields(trimmed) {
            var calendar = Calendar(identifier: .gregorian)
            calendar.timeZone = TimeZone.gmt
            var components = DateComponents()
            components.year = fields.year
            components.month = fields.month
            components.day = fields.day
            return calendar.date(from: components)
        }
        guard isStrictTimestamp(trimmed) else { return nil }
        return timestampDate(trimmed)
    }

    /// Date for a string `isStrictTimestamp` has already validated,
    /// computed from its fields rather than via
    /// `ISO8601DateFormatter`: the formatter rejects some shapes the
    /// validator (and RFC 3339 / the Go server) accept — offsets
    /// without a colon (`-0530`, `+05`), lowercase `t`/`z`, and
    /// fractional seconds beyond millisecond precision
    /// (RFC3339Nano emits up to nine digits) — which made `parse`
    /// return nil for valid server timestamps.
    static func timestampDate(_ text: String) -> Date? {
        let chars = Array(text)
        guard let fields = plainDateFields(String(chars[0..<10])) else {
            return nil
        }
        func digits(_ range: Range<Int>) -> Int {
            range.reduce(0) { $0 * 10 + (chars[$1].wholeNumberValue ?? 0) }
        }
        var index = 19
        var fraction = 0.0
        if index < chars.count, chars[index] == "." {
            index += 1
            var numerator = 0
            var scale = 1.0
            // Nanosecond precision is plenty; further digits are
            // validated but cannot move the instant.
            while index < chars.count, chars[index].isASCII,
                  let digit = chars[index].wholeNumberValue {
                if scale < 1_000_000_000 {
                    numerator = numerator * 10 + digit
                    scale *= 10
                }
                index += 1
            }
            fraction = Double(numerator) / scale
        }
        var offsetSeconds = 0
        if index < chars.count, chars[index] == "+" || chars[index] == "-" {
            let sign = chars[index] == "-" ? -1 : 1
            let offsetDigits = chars[(index + 1)...]
                .filter { $0 != ":" }
                .compactMap(\.wholeNumberValue)
            let offsetHour = offsetDigits.count >= 2
                ? offsetDigits[0] * 10 + offsetDigits[1] : 0
            let offsetMinute = offsetDigits.count == 4
                ? offsetDigits[2] * 10 + offsetDigits[3] : 0
            offsetSeconds = sign * (offsetHour * 3600 + offsetMinute * 60)
        }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone.gmt
        var components = DateComponents()
        components.year = fields.year
        components.month = fields.month
        components.day = fields.day
        components.hour = digits(11..<13)
        components.minute = digits(14..<16)
        components.second = digits(17..<19)
        guard let wallClockAsUTC = calendar.date(from: components) else {
            return nil
        }
        return wallClockAsUTC.addingTimeInterval(
            fraction - Double(offsetSeconds))
    }

    /// Structural RFC 3339 check: valid plain date, `T`, hh:mm:ss
    /// within range (no leap-second 60 — the server never emits it),
    /// optional fractional seconds, and `Z` or a ±hh:mm / ±hhmm / ±hh
    /// offset within range.
    static func isStrictTimestamp(_ text: String) -> Bool {
        let chars = Array(text)
        guard chars.count >= 20, chars[10] == "T" || chars[10] == "t" else { return false }
        guard plainDateFields(String(chars[0..<10])) != nil else { return false }
        func digits(_ range: Range<Int>) -> Int? {
            var value = 0
            for index in range {
                guard let digit = chars[index].wholeNumberValue,
                      chars[index].isASCII else { return nil }
                value = value * 10 + digit
            }
            return value
        }
        guard chars[13] == ":", chars[16] == ":",
              let hour = digits(11..<13), hour <= 23,
              let minute = digits(14..<16), minute <= 59,
              let second = digits(17..<19), second <= 59 else { return false }
        var index = 19
        if index < chars.count, chars[index] == "." {
            index += 1
            let start = index
            while index < chars.count, chars[index].isASCII,
                  chars[index].wholeNumberValue != nil { index += 1 }
            guard index > start else { return false }
        }
        guard index < chars.count else { return false }
        if chars[index] == "Z" || chars[index] == "z" {
            return index == chars.count - 1
        }
        guard chars[index] == "+" || chars[index] == "-" else { return false }
        let offset = Array(chars[(index + 1)...])
        let offsetDigits: [Character]
        if offset.count == 5, offset[2] == ":" {
            offsetDigits = [offset[0], offset[1], offset[3], offset[4]]
        } else if offset.count == 4 || offset.count == 2 {
            offsetDigits = offset
        } else {
            return false
        }
        guard offsetDigits.allSatisfy({ $0.isASCII && $0.wholeNumberValue != nil }) else {
            return false
        }
        let offsetHour = (offsetDigits[0].wholeNumberValue ?? 99) * 10
            + (offsetDigits[1].wholeNumberValue ?? 99)
        let offsetMinute = offsetDigits.count == 4
            ? (offsetDigits[2].wholeNumberValue ?? 99) * 10
                + (offsetDigits[3].wholeNumberValue ?? 99)
            : 0
        return offsetHour <= 23 && offsetMinute <= 59
    }

    public static func display(_ string: String?) -> String {
        guard let string else { return "—" }
        let trimmed = string.trimmingCharacters(in: .whitespaces)
        if trimmed.isEmpty { return "—" }
        guard let date = parse(trimmed) else { return trimmed }
        // Plain dates stay plain; timestamps get a time too. A plain
        // date is a calendar day, not an instant: it was parsed at
        // UTC midnight, so format it in UTC too or users west of UTC
        // see the previous day.
        if isPlainDate(trimmed) {
            let formatter = DateFormatter()
            formatter.locale = Locale.current
            formatter.timeZone = TimeZone(secondsFromGMT: 0)
            formatter.dateStyle = .medium
            formatter.timeStyle = .none
            return formatter.string(from: date)
        }
        return date.formatted(date: .abbreviated, time: .shortened)
    }

    /// Local calendar day for a date-picker value (`yyyy-MM-dd`).
    public static func dayString(_ date: Date) -> String {
        let day = DateFormatter()
        day.locale = Locale(identifier: "en_US_POSIX")
        day.calendar = Calendar(identifier: .gregorian)
        day.timeZone = TimeZone.current
        day.dateFormat = "yyyy-MM-dd"
        return day.string(from: date)
    }

    /// Whether a due value is in the past. A plain due date means
    /// "due that day", so it only becomes overdue the next local
    /// day — not at UTC midnight part-way through the due day.
    /// Timestamps compare as instants. Unparseable values are never
    /// overdue.
    public static func isPastDue(_ string: String, now: Date = Date()) -> Bool {
        let trimmed = string.trimmingCharacters(in: .whitespaces)
        if let fields = plainDateFields(trimmed) {
            var calendar = Calendar(identifier: .gregorian)
            calendar.timeZone = TimeZone.current
            let today = calendar.dateComponents([.year, .month, .day], from: now)
            guard let todayYear = today.year, let todayMonth = today.month,
                  let todayDay = today.day else { return false }
            if fields.year != todayYear { return fields.year < todayYear }
            if fields.month != todayMonth { return fields.month < todayMonth }
            return fields.day < todayDay
        }
        guard let due = parse(trimmed) else { return false }
        return due < now
    }
}

/// Money is stored as integer cents server-side. The currency itself
/// is not recorded, so formatting uses the user's locale currency
/// purely as a display convention (documented in macos/README.md).
public enum Money {
    /// Exact for every Int64, including Int64.min: goes through
    /// Decimal, never Double (which cannot represent large cent
    /// values) and never `abs` (which traps on Int64.min).
    public static func format(cents: Int64) -> String {
        // mantissa/exponent form: `NSDecimalNumber(value:)` has no
        // UInt64 overload (only Int/UInt/Double/Bool), so passing
        // `cents.magnitude` (UInt64) does not compile, and routing
        // through UInt/Double would lose exactness at the extremes.
        let amount = NSDecimalNumber(mantissa: cents.magnitude,
                                     exponent: -2,
                                     isNegative: cents < 0)
        return format(amount: amount)
    }

    public static func format(cents: Double) -> String {
        // A malformed server average (NaN/inf/absurd) must not render
        // as "NaN" or trap a formatter.
        guard cents.isFinite, abs(cents) <= 9.0e18 else { return "—" }
        return format(amount: NSNumber(value: cents / 100))
    }

    private static func format(amount: NSNumber) -> String {
        let formatter = NumberFormatter()
        formatter.numberStyle = .currency
        formatter.locale = Locale.current
        return formatter.string(from: amount)
            ?? String(format: "%.2f", amount.doubleValue)
    }

    /// Editable text for a cents value: `1299` -> `"12.99"`, nil -> `""`.
    /// Safe for Int64.min (`magnitude`, not `abs`).
    public static func editableText(cents: Int64?) -> String {
        guard let cents else { return "" }
        let sign = cents < 0 ? "-" : ""
        let magnitude = cents.magnitude
        let remainder = magnitude % 100
        return "\(sign)\(magnitude / 100).\(remainder < 10 ? "0" : "")\(remainder)"
    }

    /// Parse user-typed money (`"12.99"`, `"£12.99"`, `"12"`, `"12.9"`,
    /// `"1,299.99"`) into cents. Empty means "no price" (nil, not an
    /// error); anything unparseable or negative returns `.failure` so
    /// the editor can refuse to save rather than silently dropping
    /// the price. The grammar is validated in full first:
    /// `Decimal(string:)` parses a numeric prefix and ignores the
    /// rest, and stripping every comma/symbol anywhere would turn
    /// `"12,99"` or `"12£99"` into 1299 pounds.
    public static func parseCents(_ text: String) -> Result<Int64?, MoneyError> {
        var cleaned = text.trimmingCharacters(in: .whitespaces)
        if cleaned.isEmpty { return .success(nil) }
        // Bound the work (and Decimal's range) before anything else:
        // a pasted megabyte of digits is not a price.
        guard cleaned.count <= 32 else { return .failure(.tooLarge) }
        // One optional currency symbol, prefix or suffix only.
        for symbol in ["£", "$", "€"] {
            if cleaned.hasPrefix(symbol) {
                cleaned = String(cleaned.dropFirst())
                    .trimmingCharacters(in: .whitespaces)
                break
            }
            if cleaned.hasSuffix(symbol) {
                cleaned = String(cleaned.dropLast())
                    .trimmingCharacters(in: .whitespaces)
                break
            }
        }
        guard !cleaned.isEmpty else { return .failure(.invalid) }

        var body = cleaned
        var negative = false
        if body.hasPrefix("-") {
            negative = true
            body = String(body.dropFirst())
        } else if body.hasPrefix("+") {
            body = String(body.dropFirst())
        }
        // Integer part (digits, optional thousands commas in proper
        // groups) and an optional fraction of 1+ digits; at least one
        // digit overall. ".99" and "12." — the latter is rejected:
        // a trailing dot is more likely a typo than a price.
        let parts = body.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 1 || parts.count == 2 else { return .failure(.invalid) }
        let integerPart = String(parts[0])
        let fractionPart = parts.count == 2 ? String(parts[1]) : ""
        if parts.count == 2 {
            guard !fractionPart.isEmpty,
                  fractionPart.allSatisfy({ $0.isASCII && $0.isNumber }) else {
                return .failure(.invalid)
            }
        }
        let integerDigits: String
        if integerPart.isEmpty {
            guard parts.count == 2 else { return .failure(.invalid) }
            integerDigits = "0"
        } else if integerPart.contains(",") {
            let groups = integerPart.split(separator: ",", omittingEmptySubsequences: false)
            guard let first = groups.first, (1...3).contains(first.count),
                  groups.dropFirst().allSatisfy({ $0.count == 3 }),
                  groups.allSatisfy({ $0.allSatisfy({ $0.isASCII && $0.isNumber }) }) else {
                return .failure(.invalid)
            }
            integerDigits = groups.joined()
        } else {
            guard integerPart.allSatisfy({ $0.isASCII && $0.isNumber }) else {
                return .failure(.invalid)
            }
            integerDigits = integerPart
        }
        let normalised = (negative ? "-" : "") + integerDigits
            + (fractionPart.isEmpty ? "" : "." + fractionPart)
        guard let value = Decimal(string: normalised,
                                  locale: Locale(identifier: "en_US_POSIX")),
              !value.isNaN else {
            return .failure(.invalid)
        }
        if value < 0 { return .failure(.negative) }
        let cents = value * 100
        var rounded = Decimal()
        var copy = cents
        NSDecimalRound(&rounded, &copy, 0, .plain)
        // Server cap: 100,000,000,000 cents. NaN comparisons are
        // false, so check that first — a NaN reaching int64Value is
        // undefined.
        if rounded.isNaN || rounded > Decimal(100_000_000_000) {
            return .failure(.tooLarge)
        }
        return .success(NSDecimalNumber(decimal: rounded).int64Value)
    }

    public enum MoneyError: Error, Equatable {
        case invalid, negative, tooLarge
        public var message: String {
            switch self {
            case .invalid: return "Price must be a number, e.g. 12.99."
            case .negative: return "Price cannot be negative."
            case .tooLarge: return "Price is too large."
            }
        }
    }
}

/// Server URL handling. Users type things like `your-server.local:8471`,
/// `http://your-server.local:8471/` or paste the API base
/// `http://host:8471/api/v1`; all normalise to the server root.
/// Plain HTTP is allowed only for local/LAN/Tailscale hosts, because
/// the bearer token travels in a header.
public enum ServerURL {
    /// Strict dotted-quad fields, or nil. Leading zeroes are
    /// rejected: some resolvers read `010.0.0.1` as octal, so the
    /// address the user sees is not necessarily the one contacted.
    static func ipv4Fields(_ host: String) -> [Int]? {
        let parts = host.split(separator: ".", omittingEmptySubsequences: false)
        guard parts.count == 4 else { return nil }
        var fields: [Int] = []
        for part in parts {
            guard !part.isEmpty, part.count <= 3,
                  part.allSatisfy({ $0.isASCII && $0.isNumber }),
                  part.count == 1 || !part.hasPrefix("0"),
                  let value = Int(part), (0...255).contains(value) else { return nil }
            fields.append(value)
        }
        return fields
    }

    static func isLocalIPv4(_ v4: [Int]) -> Bool {
        v4[0] == 10 || v4[0] == 127
            || (v4[0] == 172 && (16...31).contains(v4[1]))
            || (v4[0] == 192 && v4[1] == 168)
            || (v4[0] == 169 && v4[1] == 254)
            // 100.64.0.0/10 shared address space — Tailscale assigns
            // from this range, and the docs promise Tailscale works.
            || (v4[0] == 100 && (64...127).contains(v4[1]))
    }

    /// Strict IPv6 literal fields (1-4 hex digits per group, at
    /// most one "::", optional embedded dotted quad last), or nil.
    /// Checking only the first group would call "fd00:zzzz" local:
    /// it is not an address at all, and cleartext policy must not
    /// be decided by a prefix.
    static func ipv6Groups(_ host: String) -> [Int]? {
        var text = host
        var embeddedV4: [Int]?
        if text.contains(".") {
            guard let colon = text.lastIndex(of: ":"),
                  let v4 = ipv4Fields(String(text[text.index(after: colon)...]))
            else { return nil }
            embeddedV4 = v4
            text = String(text[...colon]) + "0:0"
        }
        let halves = text.components(separatedBy: "::")
        guard halves.count <= 2 else { return nil }
        func groups(_ part: String) -> [Int]? {
            if part.isEmpty { return [] }
            var values: [Int] = []
            for group in part.split(separator: ":", omittingEmptySubsequences: false) {
                guard (1...4).contains(group.count),
                      group.allSatisfy({ $0.isASCII && $0.isHexDigit }),
                      let value = Int(group, radix: 16) else { return nil }
                values.append(value)
            }
            return values
        }
        guard let head = groups(halves[0]) else { return nil }
        var result: [Int]
        if halves.count == 2 {
            guard let tail = groups(halves[1]),
                  head.count + tail.count < 8 else { return nil }
            result = head + Array(repeating: 0,
                                  count: 8 - head.count - tail.count) + tail
        } else {
            guard head.count == 8 else { return nil }
            result = head
        }
        if let embeddedV4 {
            result[6] = embeddedV4[0] << 8 | embeddedV4[1]
            result[7] = embeddedV4[2] << 8 | embeddedV4[3]
        }
        return result
    }

    public static func isLocalHost(_ rawHost: String) -> Bool {
        var host = rawHost.lowercased().trimmingCharacters(in: .whitespaces)
        if host.hasSuffix(".") { host.removeLast() } // FQDN root dot
        if host == "localhost" { return true }
        for suffix in [".local", ".lan", ".home.arpa", ".ts.net"]
        where host.hasSuffix(suffix) {
            // A bare suffix (".local") or an empty label
            // ("pi..local") is not a hostname at all.
            let labels = host.dropLast(suffix.count)
                .split(separator: ".", omittingEmptySubsequences: false)
            return !labels.isEmpty && labels.allSatisfy { !$0.isEmpty }
        }
        if let v4 = ipv4Fields(host) { return isLocalIPv4(v4) }
        if host.contains(":") {
            // Strip any zone identifier (fe80::1%en0).
            let bare = String(host.split(separator: "%").first ?? "")
            guard let groups = ipv6Groups(bare) else { return false }
            if groups == [0, 0, 0, 0, 0, 0, 0, 1] { return true } // ::1
            // IPv4-mapped ::ffff:a.b.c.d (either spelling).
            if groups[0..<5].allSatisfy({ $0 == 0 }), groups[5] == 0xffff {
                return isLocalIPv4([groups[6] >> 8, groups[6] & 0xff,
                                    groups[7] >> 8, groups[7] & 0xff])
            }
            // fc00::/7 unique-local, fe80::/10 link-local.
            return (0xfc00...0xfdff).contains(groups[0])
                || (0xfe80...0xfebf).contains(groups[0])
        }
        return false
    }

    public static func normalize(_ raw: String) -> URL? {
        var text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if text.isEmpty { return nil }
        // No embedded whitespace/control characters anywhere.
        guard text.rangeOfCharacter(from: .whitespacesAndNewlines) == nil,
              text.rangeOfCharacter(from: .controlCharacters) == nil else { return nil }
        if !text.contains("://") {
            let hostPart = text.split(separator: "/").first.map(String.init) ?? text
            let host = hostPart.hasPrefix("[")
                ? String(hostPart.dropFirst().split(separator: "]").first ?? "")
                : String(hostPart.split(separator: ":").first ?? "")
            text = (isLocalHost(host) ? "http://" : "https://") + text
        }
        guard var components = URLComponents(string: text),
              let scheme = components.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = components.host, !host.isEmpty,
              !host.hasPrefix("."), !host.contains(".."),
              components.user == nil, components.password == nil,
              scheme == "https" || isLocalHost(host)
        else { return nil }
        if let port = components.port, !(1...65535).contains(port) { return nil }
        components.scheme = scheme
        components.user = nil
        components.password = nil
        // Strip a pasted API base / trailing slashes down to the root,
        // keeping any genuine reverse-proxy path prefix before /api/v1.
        var path = components.path
        while path.hasSuffix("/") { path.removeLast() }
        if path.hasSuffix("/api/v1") {
            path = String(path.dropLast("/api/v1".count))
        }
        components.path = path
        components.query = nil
        components.fragment = nil
        return components.url
    }

    public static func isLoopback(_ url: URL) -> Bool {
        guard var host = url.host?.lowercased() else { return false }
        if host.hasSuffix(".") { host.removeLast() }
        if host == "localhost" { return true }
        if host.contains(":"),
           ipv6Groups(String(host.split(separator: "%").first ?? ""))
               == [0, 0, 0, 0, 0, 0, 0, 1] { return true }
        // 127.0.0.0/8, as a strict dotted quad — "127.evil.com" is a
        // public DNS name, not loopback.
        if let v4 = ipv4Fields(host) { return v4[0] == 127 }
        return false
    }
}

/// Split a comma-separated tags field into clean tag names
/// (trimmed, empties dropped, case-insensitive duplicates removed,
/// first spelling kept).
public func parseTags(_ text: String) -> [String] {
    var seen = Set<String>()
    var result: [String] = []
    // Bound the scan: a pasted megabyte is not a tags field. The
    // editor rejects >50 tags, so stopping early still errors there.
    for part in text.prefix(100_000).split(separator: ",") {
        let tag = part.trimmingCharacters(in: .whitespaces)
        if tag.isEmpty { continue }
        let key = tag.lowercased()
        if seen.insert(key).inserted {
            result.append(tag)
        }
    }
    return result
}

/// First occurrence wins for duplicate IDs. A malformed server
/// sending the same ID twice must never trap
/// (`Dictionary(uniqueKeysWithValues:)` would).
func locationsByID(_ locations: [Location]) -> [Int64: Location] {
    var byID: [Int64: Location] = [:]
    byID.reserveCapacity(locations.count)
    for location in locations where byID[location.id] == nil {
        byID[location.id] = location
    }
    return byID
}

/// "Living room › Shelf 2" style path for a nested location, with a
/// cycle guard (the server rejects cycles, but never trust input).
/// O(n) to build the index plus O(depth) to walk; callers rendering
/// many locations should use `locationPaths(for:)` once instead of
/// calling this per row.
public func locationPath(for location: Location, in locations: [Location]) -> String {
    let byID = locationsByID(locations)
    var names: [String] = []
    var current: Location? = location
    var visited = Set<Int64>()
    while let node = current, visited.insert(node.id).inserted {
        names.append(node.name)
        current = node.parentID.flatMap { byID[$0] }
    }
    return names.reversed().joined(separator: " › ")
}

/// Paths for every location, computed once with memoisation:
/// O(n + total path length) instead of rebuilding an index and
/// re-walking ancestors for every row/comparison (which made
/// sorting O(n² log n) and list rendering O(n²)). Duplicate IDs
/// keep the first occurrence. Cycles terminate: members of a cycle
/// get the path obtained by walking until the repeat, matching
/// `locationPath(for:in:)`.
/// Display cap for a location path: every full path of a
/// 20,000-deep chain is O(n^2) characters. Keep the leaf end.
func cappedPath(_ path: String) -> String {
    path.count <= 1000 ? path : "…" + String(path.suffix(999))
}

public func locationPaths(for locations: [Location]) -> [Int64: String] {
    let byID = locationsByID(locations)
    var paths: [Int64: String] = [:]
    paths.reserveCapacity(byID.count)
    // Nodes whose memoised path came from a cycle walk: their path
    // is only valid for themselves, so other walks must pass
    // through them rather than using them as a prefix.
    var cycleTainted = Set<Int64>()
    for location in locations where paths[location.id] == nil {
        // Walk up collecting the unresolved chain.
        var chain: [Location] = []
        var inChain = Set<Int64>()
        var current: Location? = location
        var resolvedPrefix: String?
        var hitCycle = false
        while let node = current {
            if let known = paths[node.id], !cycleTainted.contains(node.id) {
                resolvedPrefix = known
                break
            }
            if !inChain.insert(node.id).inserted {
                hitCycle = true
                break
            }
            chain.append(node)
            current = node.parentID.flatMap { byID[$0] }
        }
        if hitCycle {
            // Only the starting node's path is well-defined by the
            // walk-until-repeat rule; do not memoise cycle members
            // from this walk or their paths would differ from a
            // direct walk. (Cycles are malformed input; correctness
            // and termination matter, not speed.) A huge cycle is
            // bounded to a short label instead of an O(n^2) rotation
            // per member.
            if chain.count > 64 {
                let parentName = location.parentID
                    .flatMap { byID[$0]?.name } ?? "?"
                paths[location.id] = "… › \(String(parentName.prefix(200)))"
                    + " › \(String(location.name.prefix(200)))"
            } else {
                paths[location.id] = cappedPath(
                    chain.reversed().map { String($0.name.prefix(200)) }
                        .joined(separator: " › "))
            }
            cycleTainted.formUnion(chain.map(\.id))
            continue
        }
        var prefix = resolvedPrefix
        for node in chain.reversed() {
            let name = String(node.name.prefix(200))
            let path = cappedPath(prefix.map { $0 + " › " + name } ?? name)
            paths[node.id] = path
            prefix = path
        }
    }
    return paths
}

/// Locations sorted for pickers: by full path, so children sit
/// under their parents. Paths are computed once, not per
/// comparison. Ties (duplicate names/IDs) break by ID then name so
/// the order is deterministic.
public func sortedLocations(_ locations: [Location]) -> [Location] {
    let paths = locationPaths(for: locations)
    return locations.sorted { lhs, rhs in
        let left = paths[lhs.id] ?? lhs.name
        let right = paths[rhs.id] ?? rhs.name
        let order = left.localizedCaseInsensitiveCompare(right)
        if order != .orderedSame { return order == .orderedAscending }
        if lhs.id != rhs.id { return lhs.id < rhs.id }
        return lhs.name.localizedCaseInsensitiveCompare(rhs.name) == .orderedAscending
    }
}

/// Locations that may be chosen as the parent of `existingID`:
/// everything except the location itself and its descendants (a
/// location cannot be its own ancestor; the server rejects cycles
/// too, this just keeps the picker honest). O(n) via a children
/// index and one DFS, instead of rescanning the whole list until
/// no change (O(n²) on a deep chain).
public func locationParentCandidates(_ locations: [Location],
                                     excluding existingID: Int64?) -> [Location] {
    guard let existingID else { return locations }
    var children: [Int64: [Int64]] = [:]
    for location in locations {
        if let parentID = location.parentID {
            children[parentID, default: []].append(location.id)
        }
    }
    var excluded: Set<Int64> = [existingID]
    var stack = [existingID]
    while let id = stack.popLast() {
        for child in children[id] ?? [] where excluded.insert(child).inserted {
            stack.append(child)
        }
    }
    return locations.filter { !excluded.contains($0.id) }
}
