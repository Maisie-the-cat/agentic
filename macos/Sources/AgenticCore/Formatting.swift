import Foundation

/// Date parsing for the server's two shapes: RFC 3339 timestamps
/// (`2026-12-15T22:00:00Z`, optionally with fractional seconds) and
/// plain dates (`2026-01-02`) for purchase/due dates.
public enum AgenticDate {
    public static func parse(_ string: String) -> Date? {
        let trimmed = string.trimmingCharacters(in: .whitespaces)
        if trimmed.isEmpty { return nil }
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = fractional.date(from: trimmed) { return date }
        let plain = ISO8601DateFormatter()
        plain.formatOptions = [.withInternetDateTime]
        if let date = plain.date(from: trimmed) { return date }
        let day = DateFormatter()
        day.locale = Locale(identifier: "en_US_POSIX")
        day.timeZone = TimeZone(secondsFromGMT: 0)
        day.dateFormat = "yyyy-MM-dd"
        return day.date(from: trimmed)
    }

    public static func display(_ string: String?) -> String {
        guard let string, !string.isEmpty else { return "—" }
        guard let date = parse(string) else { return string }
        // Plain dates stay plain; timestamps get a time too.
        if string.count == 10 {
            return date.formatted(date: .abbreviated, time: .omitted)
        }
        return date.formatted(date: .abbreviated, time: .shortened)
    }

    public static func dayString(_ date: Date) -> String {
        let day = DateFormatter()
        day.locale = Locale(identifier: "en_US_POSIX")
        day.dateFormat = "yyyy-MM-dd"
        return day.string(from: date)
    }
}

/// Money is stored as integer cents server-side. The currency itself
/// is not recorded, so formatting uses the user's locale currency
/// purely as a display convention (documented in macos/README.md).
public enum Money {
    public static func format(cents: Int64) -> String {
        format(amount: Double(cents) / 100)
    }

    public static func format(cents: Double) -> String {
        format(amount: cents / 100)
    }

    private static func format(amount: Double) -> String {
        let formatter = NumberFormatter()
        formatter.numberStyle = .currency
        formatter.locale = Locale.current
        return formatter.string(from: NSNumber(value: amount))
            ?? String(format: "%.2f", amount)
    }

    /// Editable text for a cents value: `1299` -> `"12.99"`, nil -> `""`.
    public static func editableText(cents: Int64?) -> String {
        guard let cents else { return "" }
        let sign = cents < 0 ? "-" : ""
        let absolute = abs(cents)
        return "\(sign)\(absolute / 100).\(String(format: "%02d", absolute % 100))"
    }

    /// Parse user-typed money (`"12.99"`, `"£12.99"`, `"12"`, `"12.9"`)
    /// into cents. Empty means "no price" (nil, not an error); anything
    /// unparseable or negative returns `.failure` so the editor can
    /// refuse to save rather than silently dropping the price.
    public static func parseCents(_ text: String) -> Result<Int64?, MoneyError> {
        var cleaned = text.trimmingCharacters(in: .whitespaces)
        if cleaned.isEmpty { return .success(nil) }
        for symbol in ["£", "$", "€", ","] {
            cleaned = cleaned.replacingOccurrences(of: symbol, with: "")
        }
        cleaned = cleaned.trimmingCharacters(in: .whitespaces)
        // Decimal(string:) parses a numeric prefix and ignores the
        // rest ("12abc" -> 12), so validate the whole string first.
        let allowed = CharacterSet(charactersIn: "0123456789.-")
        guard !cleaned.isEmpty,
              cleaned.unicodeScalars.allSatisfy({ allowed.contains($0) }),
              cleaned.filter({ $0 == "." }).count <= 1,
              let value = Decimal(string: cleaned, locale: Locale(identifier: "en_US_POSIX")) else {
            return .failure(.invalid)
        }
        if value < 0 { return .failure(.negative) }
        let cents = value * 100
        var rounded = Decimal()
        var copy = cents
        NSDecimalRound(&rounded, &copy, 0, .plain)
        // Server cap: 100,000,000,000 cents.
        if rounded > Decimal(100_000_000_000) { return .failure(.tooLarge) }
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
public enum ServerURL {
    public static func normalize(_ raw: String) -> URL? {
        var text = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if text.isEmpty { return nil }
        if !text.contains("://") {
            text = "http://" + text
        }
        guard var components = URLComponents(string: text),
              let scheme = components.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = components.host, !host.isEmpty
        else { return nil }
        components.scheme = scheme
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
        guard let host = url.host?.lowercased() else { return false }
        return host == "localhost" || host == "127.0.0.1" || host == "::1"
            || host.hasPrefix("127.")
    }
}

/// Split a comma-separated tags field into clean tag names
/// (trimmed, empties dropped, case-insensitive duplicates removed,
/// first spelling kept).
public func parseTags(_ text: String) -> [String] {
    var seen = Set<String>()
    var result: [String] = []
    for part in text.split(separator: ",") {
        let tag = part.trimmingCharacters(in: .whitespaces)
        if tag.isEmpty { continue }
        let key = tag.lowercased()
        if seen.insert(key).inserted {
            result.append(tag)
        }
    }
    return result
}

/// "Living room › Shelf 2" style path for a nested location, with a
/// cycle guard (the server rejects cycles, but never trust input).
public func locationPath(for location: Location, in locations: [Location]) -> String {
    let byID = Dictionary(uniqueKeysWithValues: locations.map { ($0.id, $0) })
    var names: [String] = []
    var current: Location? = location
    var visited = Set<Int64>()
    while let node = current, visited.insert(node.id).inserted {
        names.append(node.name)
        current = node.parentID.flatMap { byID[$0] }
    }
    return names.reversed().joined(separator: " › ")
}

/// Locations sorted for pickers: by full path, so children sit
/// under their parents.
public func sortedLocations(_ locations: [Location]) -> [Location] {
    locations.sorted {
        locationPath(for: $0, in: locations)
            .localizedCaseInsensitiveCompare(locationPath(for: $1, in: locations)) == .orderedAscending
    }
}
