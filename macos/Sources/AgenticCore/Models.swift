import Foundation

// Domain models mirroring docs/API.md / server/internal/models.
// Decoding is deliberately tolerant (missing fields fall back to
// empty defaults) so an older or newer server does not break the
// whole client over one additive field.
//
// Decoding is also defensive against a malformed/hostile server:
// counts are clamped non-negative, ratings outside 0...5 become
// unrated, non-finite averages become nil, and tag/photo lists are
// de-duplicated and capped at the server's own maxima so duplicate
// identities cannot reach SwiftUI lists. Nothing here traps on
// values like Int64.min.

/// Non-negative clamp that is safe for Int64.min.
func clampedCount(_ value: Int64) -> Int64 { value < 0 ? 0 : value }

/// Finite Double or nil (JSON numbers like 1e999 decode as inf).
func finiteOrNil(_ value: Double?) -> Double? {
    guard let value, value.isFinite else { return nil }
    return value
}

/// Cap a decoded display string. A malformed server must not hand
/// SwiftUI a megabyte label; editors validate the server's own
/// field caps before saving, so an over-long capped value is
/// refused there instead of being written back silently truncated.
func boundedString(_ value: String?, cap: Int = 20_000) -> String {
    guard let value else { return "" }
    return value.count <= cap ? value : String(value.prefix(cap))
}

/// Order-preserving de-duplication (first occurrence wins).
func deduplicated<T: Hashable>(_ values: [T]) -> [T] {
    var seen = Set<T>()
    return values.filter { seen.insert($0).inserted }
}

public struct Me: Codable, Equatable, Identifiable {
    public var id: Int64
    public var name: String
    public var role: String
    public var isAdmin: Bool

    enum CodingKeys: String, CodingKey {
        case id, name, role
        case isAdmin = "is_admin"
    }

    public init(id: Int64, name: String, role: String, isAdmin: Bool) {
        self.id = id
        self.name = name
        self.role = role
        self.isAdmin = isAdmin
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(Int64.self, forKey: .id) ?? 0
        name = boundedString(try c.decodeIfPresent(String.self, forKey: .name), cap: 500)
        role = boundedString(try c.decodeIfPresent(String.self, forKey: .role), cap: 50)
        isAdmin = try c.decodeIfPresent(Bool.self, forKey: .isAdmin) ?? false
    }

    public var isReadOnly: Bool { role == "readonly" }
    public var canWrite: Bool { !isReadOnly }
}

public struct ItemCategory: Codable, Equatable, Identifiable, Hashable {
    public var id: Int64
    public var name: String
    public var icon: String
    public var color: String
    public var createdAt: String

    enum CodingKeys: String, CodingKey {
        case id, name, icon, color
        case createdAt = "created_at"
    }

    public init(id: Int64, name: String, icon: String = "", color: String = "", createdAt: String = "") {
        self.id = id
        self.name = name
        self.icon = icon
        self.color = color
        self.createdAt = createdAt
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        name = boundedString(try c.decodeIfPresent(String.self, forKey: .name), cap: 1000)
        icon = boundedString(try c.decodeIfPresent(String.self, forKey: .icon), cap: 500)
        color = boundedString(try c.decodeIfPresent(String.self, forKey: .color), cap: 100)
        createdAt = boundedString(try c.decodeIfPresent(String.self, forKey: .createdAt), cap: 100)
    }
}

public struct CategoryInput: Codable, Equatable {
    public var name: String
    public var icon: String
    public var color: String
    public init(name: String, icon: String = "", color: String = "") {
        self.name = name
        self.icon = icon
        self.color = color
    }
}

public struct Location: Codable, Equatable, Identifiable, Hashable {
    public var id: Int64
    public var name: String
    public var parentID: Int64?
    public var notes: String
    public var visibility: String
    public var ownerID: Int64?

    enum CodingKeys: String, CodingKey {
        case id, name, notes, visibility
        case parentID = "parent_id"
        case ownerID = "owner_id"
    }

    public init(id: Int64, name: String, parentID: Int64? = nil, notes: String = "",
                visibility: String = "shared", ownerID: Int64? = nil) {
        self.id = id
        self.name = name
        self.parentID = parentID
        self.notes = notes
        self.visibility = visibility
        self.ownerID = ownerID
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        name = boundedString(try c.decodeIfPresent(String.self, forKey: .name), cap: 1000)
        parentID = try c.decodeIfPresent(Int64.self, forKey: .parentID)
        notes = boundedString(try c.decodeIfPresent(String.self, forKey: .notes))
        visibility = boundedString(try c.decodeIfPresent(String.self, forKey: .visibility), cap: 50)
        if visibility.isEmpty { visibility = "shared" }
        ownerID = try c.decodeIfPresent(Int64.self, forKey: .ownerID)
    }

    public var isPrivate: Bool { visibility == "private" }
}

public struct LocationInput: Codable, Equatable {
    public var name: String
    public var parentID: Int64?
    public var notes: String
    public var visibility: String?

    enum CodingKeys: String, CodingKey {
        case name, notes, visibility
        case parentID = "parent_id"
    }

    public init(name: String, parentID: Int64? = nil, notes: String = "", visibility: String? = nil) {
        self.name = name
        self.parentID = parentID
        self.notes = notes
        self.visibility = visibility
    }

    // parent_id must be sent explicitly (null clears the parent on
    // PUT), while visibility is omitted when nil (absent = unchanged
    // on PUT, shared on create).
    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(name, forKey: .name)
        try c.encode(parentID, forKey: .parentID)
        try c.encode(notes, forKey: .notes)
        try c.encodeIfPresent(visibility, forKey: .visibility)
    }
}

public struct Tag: Codable, Equatable, Identifiable, Hashable {
    public var id: Int64
    public var name: String
    public var count: Int64
    public init(id: Int64, name: String, count: Int64 = 0) {
        self.id = id
        self.name = name
        self.count = count
    }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        name = boundedString(try c.decodeIfPresent(String.self, forKey: .name), cap: 500)
        count = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .count) ?? 0)
    }
    enum CodingKeys: String, CodingKey { case id, name, count }
}

public struct Loan: Codable, Equatable, Identifiable, Hashable {
    public var id: Int64
    public var itemID: Int64
    public var itemTitle: String
    public var borrower: String
    public var loanedAt: String
    public var dueAt: String?
    public var returnedAt: String?
    public var notes: String

    enum CodingKeys: String, CodingKey {
        case id, borrower, notes
        case itemID = "item_id"
        case itemTitle = "item_title"
        case loanedAt = "loaned_at"
        case dueAt = "due_at"
        case returnedAt = "returned_at"
    }

    public init(id: Int64, itemID: Int64, itemTitle: String = "", borrower: String,
                loanedAt: String = "", dueAt: String? = nil, returnedAt: String? = nil, notes: String = "") {
        self.id = id
        self.itemID = itemID
        self.itemTitle = itemTitle
        self.borrower = borrower
        self.loanedAt = loanedAt
        self.dueAt = dueAt
        self.returnedAt = returnedAt
        self.notes = notes
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        itemID = try c.decodeIfPresent(Int64.self, forKey: .itemID) ?? 0
        itemTitle = boundedString(try c.decodeIfPresent(String.self, forKey: .itemTitle), cap: 1000)
        borrower = boundedString(try c.decodeIfPresent(String.self, forKey: .borrower), cap: 1000)
        loanedAt = boundedString(try c.decodeIfPresent(String.self, forKey: .loanedAt), cap: 100)
        dueAt = try c.decodeIfPresent(String.self, forKey: .dueAt)
            .map { boundedString($0, cap: 100) }
        returnedAt = try c.decodeIfPresent(String.self, forKey: .returnedAt)
            .map { boundedString($0, cap: 100) }
        notes = boundedString(try c.decodeIfPresent(String.self, forKey: .notes))
    }

    public var isActive: Bool { returnedAt == nil }

    public var isOverdue: Bool {
        guard isActive, let dueAt else { return false }
        return AgenticDate.isPastDue(dueAt)
    }
}

public struct LoanInput: Codable, Equatable {
    public var borrower: String
    public var dueAt: String?
    public var notes: String
    enum CodingKeys: String, CodingKey {
        case borrower, notes
        case dueAt = "due_at"
    }
    public init(borrower: String, dueAt: String? = nil, notes: String = "") {
        self.borrower = borrower
        self.dueAt = dueAt
        self.notes = notes
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(borrower, forKey: .borrower)
        // Empty string is stored as null by the server; sending null
        // directly is equally valid.
        try c.encode(dueAt, forKey: .dueAt)
        try c.encode(notes, forKey: .notes)
    }
}

public struct Item: Codable, Equatable, Identifiable, Hashable {
    public var id: Int64
    public var title: String
    public var creator: String
    public var categoryID: Int64?
    public var categoryName: String
    public var format: String
    public var platform: String
    public var condition: String
    public var locationID: Int64?
    public var locationName: String
    public var barcode: String
    public var isbn: String
    public var purchasePriceCents: Int64?
    public var purchaseDate: String
    public var purchaseSource: String
    public var notes: String
    public var rating: Int?
    public var tags: [String]
    public var photoIDs: [Int64]
    public var activeLoan: Loan?
    public var visibility: String
    public var ownerID: Int64?
    public var createdAt: String
    public var updatedAt: String

    enum CodingKeys: String, CodingKey {
        case id, title, creator, format, platform, condition, barcode, isbn, notes, rating, tags, visibility
        case categoryID = "category_id"
        case categoryName = "category_name"
        case locationID = "location_id"
        case locationName = "location_name"
        case purchasePriceCents = "purchase_price_cents"
        case purchaseDate = "purchase_date"
        case purchaseSource = "purchase_source"
        case photoIDs = "photo_ids"
        case activeLoan = "active_loan"
        case ownerID = "owner_id"
        case createdAt = "created_at"
        case updatedAt = "updated_at"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        title = boundedString(try c.decodeIfPresent(String.self, forKey: .title))
        creator = boundedString(try c.decodeIfPresent(String.self, forKey: .creator))
        categoryID = try c.decodeIfPresent(Int64.self, forKey: .categoryID)
        categoryName = boundedString(try c.decodeIfPresent(String.self, forKey: .categoryName), cap: 1000)
        format = boundedString(try c.decodeIfPresent(String.self, forKey: .format), cap: 1000)
        platform = boundedString(try c.decodeIfPresent(String.self, forKey: .platform), cap: 1000)
        condition = boundedString(try c.decodeIfPresent(String.self, forKey: .condition), cap: 1000)
        locationID = try c.decodeIfPresent(Int64.self, forKey: .locationID)
        locationName = boundedString(try c.decodeIfPresent(String.self, forKey: .locationName), cap: 1000)
        barcode = boundedString(try c.decodeIfPresent(String.self, forKey: .barcode), cap: 500)
        isbn = boundedString(try c.decodeIfPresent(String.self, forKey: .isbn), cap: 500)
        // Negative prices are malformed (server range is
        // 0...100_000_000_000); keep the value out of money
        // formatting/editing rather than showing a negative price.
        // Int64.min in particular must never reach abs().
        purchasePriceCents = try c.decodeIfPresent(Int64.self, forKey: .purchasePriceCents)
            .flatMap { (0...100_000_000_000).contains($0) ? $0 : nil }
        purchaseDate = boundedString(try c.decodeIfPresent(String.self, forKey: .purchaseDate), cap: 100)
        purchaseSource = boundedString(try c.decodeIfPresent(String.self, forKey: .purchaseSource), cap: 1000)
        notes = boundedString(try c.decodeIfPresent(String.self, forKey: .notes))
        rating = try c.decodeIfPresent(Int.self, forKey: .rating)
            .flatMap { (1...5).contains($0) ? $0 : nil }
        // Server maxima: 50 tags, 100 photos per item. More than
        // that is malformed: refuse rather than silently truncating,
        // because an editor save would then drop the unseen extras.
        // De-duplicate so SwiftUI identity stays unique.
        let rawTags = try c.decodeIfPresent([String].self, forKey: .tags) ?? []
        let rawPhotoIDs = try c.decodeIfPresent([Int64].self, forKey: .photoIDs) ?? []
        guard rawTags.count <= 50, rawPhotoIDs.count <= 100 else {
            throw DecodingError.dataCorruptedError(
                forKey: .tags, in: c,
                debugDescription: "item exceeds server tag/photo maxima")
        }
        // Cap above the editor's 100-char tag limit, so an
        // over-long stored tag is refused there, not truncated.
        tags = deduplicated(rawTags.map { boundedString($0, cap: 500) })
        photoIDs = deduplicated(rawPhotoIDs.filter { $0 > 0 })
        activeLoan = try c.decodeIfPresent(Loan.self, forKey: .activeLoan)
        visibility = boundedString(try c.decodeIfPresent(String.self, forKey: .visibility), cap: 50)
        if visibility.isEmpty { visibility = "shared" }
        ownerID = try c.decodeIfPresent(Int64.self, forKey: .ownerID)
        createdAt = boundedString(try c.decodeIfPresent(String.self, forKey: .createdAt), cap: 100)
        updatedAt = boundedString(try c.decodeIfPresent(String.self, forKey: .updatedAt), cap: 100)
    }

    // Memberwise init for previews/tests (decoding is the real path).
    public init(id: Int64, title: String, creator: String = "", categoryID: Int64? = nil,
                categoryName: String = "", format: String = "", platform: String = "",
                condition: String = "", locationID: Int64? = nil, locationName: String = "",
                barcode: String = "", isbn: String = "", purchasePriceCents: Int64? = nil,
                purchaseDate: String = "", purchaseSource: String = "", notes: String = "",
                rating: Int? = nil, tags: [String] = [], photoIDs: [Int64] = [],
                activeLoan: Loan? = nil, visibility: String = "shared", ownerID: Int64? = nil,
                createdAt: String = "", updatedAt: String = "") {
        self.id = id; self.title = title; self.creator = creator
        self.categoryID = categoryID; self.categoryName = categoryName
        self.format = format; self.platform = platform; self.condition = condition
        self.locationID = locationID; self.locationName = locationName
        self.barcode = barcode; self.isbn = isbn
        self.purchasePriceCents = purchasePriceCents; self.purchaseDate = purchaseDate
        self.purchaseSource = purchaseSource; self.notes = notes; self.rating = rating
        self.tags = tags; self.photoIDs = photoIDs; self.activeLoan = activeLoan
        self.visibility = visibility; self.ownerID = ownerID
        self.createdAt = createdAt; self.updatedAt = updatedAt
    }

    public var isPrivate: Bool { visibility == "private" }
    public var isOnLoan: Bool { activeLoan != nil }
}

/// Create/update payload. PUT is a full replacement on the server, so
/// every field is always sent (nulls included) except the optional
/// household fields, which are omitted when nil (absent = unchanged).
public struct ItemInput: Codable, Equatable {
    public var title: String
    public var creator: String
    public var categoryID: Int64?
    public var format: String
    public var platform: String
    public var condition: String
    public var locationID: Int64?
    public var barcode: String
    public var isbn: String
    public var purchasePriceCents: Int64?
    public var purchaseDate: String
    public var purchaseSource: String
    public var notes: String
    public var rating: Int?
    public var tags: [String]
    public var expectedUpdatedAt: String?
    public var visibility: String?
    public var ownerID: Int64?

    enum CodingKeys: String, CodingKey {
        case title, creator, format, platform, condition, barcode, isbn, notes, rating, tags, visibility
        case categoryID = "category_id"
        case locationID = "location_id"
        case purchasePriceCents = "purchase_price_cents"
        case purchaseDate = "purchase_date"
        case purchaseSource = "purchase_source"
        case expectedUpdatedAt = "expected_updated_at"
        case ownerID = "owner_id"
    }

    public init(title: String, creator: String = "", categoryID: Int64? = nil, format: String = "",
                platform: String = "", condition: String = "", locationID: Int64? = nil,
                barcode: String = "", isbn: String = "", purchasePriceCents: Int64? = nil,
                purchaseDate: String = "", purchaseSource: String = "", notes: String = "",
                rating: Int? = nil, tags: [String] = [], expectedUpdatedAt: String? = nil,
                visibility: String? = nil, ownerID: Int64? = nil) {
        self.title = title; self.creator = creator; self.categoryID = categoryID
        self.format = format; self.platform = platform; self.condition = condition
        self.locationID = locationID; self.barcode = barcode; self.isbn = isbn
        self.purchasePriceCents = purchasePriceCents; self.purchaseDate = purchaseDate
        self.purchaseSource = purchaseSource; self.notes = notes; self.rating = rating
        self.tags = tags; self.expectedUpdatedAt = expectedUpdatedAt
        self.visibility = visibility; self.ownerID = ownerID
    }

    public init(item: Item, includeVisibility: Bool) {
        self.init(
            title: item.title, creator: item.creator, categoryID: item.categoryID,
            format: item.format, platform: item.platform, condition: item.condition,
            locationID: item.locationID, barcode: item.barcode, isbn: item.isbn,
            purchasePriceCents: item.purchasePriceCents, purchaseDate: item.purchaseDate,
            purchaseSource: item.purchaseSource, notes: item.notes, rating: item.rating,
            tags: item.tags,
            expectedUpdatedAt: item.updatedAt.isEmpty ? nil : item.updatedAt,
            visibility: includeVisibility ? item.visibility : nil,
            ownerID: nil
        )
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(title, forKey: .title)
        try c.encode(creator, forKey: .creator)
        try c.encode(categoryID, forKey: .categoryID)
        try c.encode(format, forKey: .format)
        try c.encode(platform, forKey: .platform)
        try c.encode(condition, forKey: .condition)
        try c.encode(locationID, forKey: .locationID)
        try c.encode(barcode, forKey: .barcode)
        try c.encode(isbn, forKey: .isbn)
        try c.encode(purchasePriceCents, forKey: .purchasePriceCents)
        try c.encode(purchaseDate, forKey: .purchaseDate)
        try c.encode(purchaseSource, forKey: .purchaseSource)
        try c.encode(notes, forKey: .notes)
        try c.encode(rating, forKey: .rating)
        try c.encode(tags, forKey: .tags)
        try c.encodeIfPresent(expectedUpdatedAt, forKey: .expectedUpdatedAt)
        try c.encodeIfPresent(visibility, forKey: .visibility)
        try c.encodeIfPresent(ownerID, forKey: .ownerID)
    }
}

public struct ItemPage: Codable, Equatable {
    public var items: [Item]
    public var total: Int64
    /// Raw rows the server sent, before duplicate-ID removal.
    /// Pagination advances its offset by this, not by `items.count`,
    /// or a page containing duplicates is re-requested and paging
    /// stalls short of the total. Not a wire field.
    public var receivedCount: Int
    public init(items: [Item], total: Int64, receivedCount: Int? = nil) {
        self.items = items
        self.total = clampedCount(total)
        self.receivedCount = max(receivedCount ?? items.count, items.count)
    }
    enum CodingKeys: String, CodingKey { case items, total }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        items = try c.decodeIfPresent([Item].self, forKey: .items) ?? []
        total = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .total) ?? 0)
        receivedCount = items.count
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(items, forKey: .items)
        try c.encode(total, forKey: .total)
    }
}

/// One page of loans (the endpoint has no total) plus the raw row
/// count, for the same pagination reason as `ItemPage`.
public struct LoanPage: Equatable {
    public var loans: [Loan]
    public var receivedCount: Int
    public init(loans: [Loan], receivedCount: Int? = nil) {
        self.loans = loans
        self.receivedCount = max(receivedCount ?? loans.count, loans.count)
    }
}

public struct Photo: Codable, Equatable, Identifiable {
    public var id: Int64
    public var itemID: Int64
    public var filename: String
    public var mime: String
    public var size: Int64
    public var createdAt: String
    enum CodingKeys: String, CodingKey {
        case id, filename, mime, size
        case itemID = "item_id"
        case createdAt = "created_at"
    }
    public init(id: Int64, itemID: Int64 = 0, filename: String = "",
                mime: String = "", size: Int64 = 0, createdAt: String = "") {
        self.id = id; self.itemID = itemID; self.filename = filename
        self.mime = mime; self.size = clampedCount(size); self.createdAt = createdAt
    }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        itemID = try c.decodeIfPresent(Int64.self, forKey: .itemID) ?? 0
        filename = boundedString(try c.decodeIfPresent(String.self, forKey: .filename), cap: 500)
        mime = boundedString(try c.decodeIfPresent(String.self, forKey: .mime), cap: 127)
        size = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .size) ?? 0)
        createdAt = try c.decodeIfPresent(String.self, forKey: .createdAt) ?? ""
    }
}

public struct HouseholdUser: Codable, Equatable, Identifiable, Hashable {
    public var id: Int64
    public var name: String
    public var role: String
    public var createdAt: String
    public var revoked: Bool
    /// Present only in create/rotate responses (shown once).
    public var token: String?
    enum CodingKeys: String, CodingKey {
        case id, name, role, revoked, token
        case createdAt = "created_at"
    }
    public init(id: Int64, name: String, role: String,
                createdAt: String = "", revoked: Bool = false,
                token: String? = nil) {
        self.id = id; self.name = name; self.role = role
        self.createdAt = createdAt; self.revoked = revoked
        self.token = token
    }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        name = boundedString(try c.decodeIfPresent(String.self, forKey: .name), cap: 1000)
        role = boundedString(try c.decodeIfPresent(String.self, forKey: .role), cap: 50)
        createdAt = boundedString(try c.decodeIfPresent(String.self, forKey: .createdAt), cap: 100)
        revoked = try c.decodeIfPresent(Bool.self, forKey: .revoked) ?? false
        token = try c.decodeIfPresent(String.self, forKey: .token)

        if let token, token.count > 512 {

            throw DecodingError.dataCorruptedError(

                forKey: .token, in: c,

                debugDescription: \"household token implausibly long\")

        }
    }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(id, forKey: .id)
        try c.encode(name, forKey: .name)
        try c.encode(role, forKey: .role)
        try c.encode(createdAt, forKey: .createdAt)
        try c.encode(revoked, forKey: .revoked)
        try c.encodeIfPresent(token, forKey: .token)
    }
}

public struct HouseholdUserInput: Codable, Equatable {
    public var name: String
    public var role: String
    public var revoked: Bool?
    public init(name: String, role: String, revoked: Bool? = nil) {
        self.name = name; self.role = role; self.revoked = revoked
    }
    enum CodingKeys: String, CodingKey { case name, role, revoked }
    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(name, forKey: .name)
        try c.encode(role, forKey: .role)
        try c.encodeIfPresent(revoked, forKey: .revoked)
    }
}

public struct HouseholdTokenResponse: Codable, Equatable {
    public var id: Int64
    public var token: String
    enum CodingKeys: String, CodingKey { case id, token }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(Int64.self, forKey: .id) ?? 0
        token = try c.decodeIfPresent(String.self, forKey: .token) ?? ""
        if token.count > 512 {
            throw DecodingError.dataCorruptedError(
                forKey: .token, in: c,
                debugDescription: "household token implausibly long")
        }
    }
}

public struct HouseholdUsersResponse: Codable, Equatable {
    public var users: [HouseholdUser]
    enum CodingKeys: String, CodingKey { case users }
    public init(users: [HouseholdUser]) { self.users = users }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        users = try c.decodeIfPresent([HouseholdUser].self, forKey: .users) ?? []
    }
}

public struct BackupStatus: Codable, Equatable {
    public var lastBackupAt: String?
    public var lastRestoreTestAt: String?
    public var lastExportAt: String?
    public var backupDue: Bool
    public var restoreTestDue: Bool
    public var exportReminderDue: Bool
    public var backupIntervalHours: Double
    public var exportReminderDays: Int
    public var lastBackupError: String?
    public var lastRestoreTestError: String?
    public var lastBackupPath: String?

    enum CodingKeys: String, CodingKey {
        case lastBackupAt = "last_backup_at"
        case lastRestoreTestAt = "last_restore_test_at"
        case lastExportAt = "last_export_at"
        case backupDue = "backup_due"
        case restoreTestDue = "restore_test_due"
        case exportReminderDue = "export_reminder_due"
        case backupIntervalHours = "backup_interval_hours"
        case exportReminderDays = "export_reminder_days"
        case lastBackupError = "last_backup_error"
        case lastRestoreTestError = "last_restore_test_error"
        case lastBackupPath = "last_backup_path"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        lastBackupAt = try c.decodeIfPresent(String.self, forKey: .lastBackupAt)
            .map { boundedString($0, cap: 100) }
        lastRestoreTestAt = try c.decodeIfPresent(String.self, forKey: .lastRestoreTestAt)
            .map { boundedString($0, cap: 100) }
        lastExportAt = try c.decodeIfPresent(String.self, forKey: .lastExportAt)
            .map { boundedString($0, cap: 100) }
        backupDue = try c.decodeIfPresent(Bool.self, forKey: .backupDue) ?? false
        restoreTestDue = try c.decodeIfPresent(Bool.self, forKey: .restoreTestDue) ?? false
        exportReminderDue = try c.decodeIfPresent(Bool.self, forKey: .exportReminderDue) ?? false
        backupIntervalHours = finiteOrNil(
            try c.decodeIfPresent(Double.self, forKey: .backupIntervalHours))
            .map { min(max($0, 0), 24 * 366) } ?? 24
        exportReminderDays = min(max(
            try c.decodeIfPresent(Int.self, forKey: .exportReminderDays) ?? 30, 0), 36500)
        lastBackupError = try c.decodeIfPresent(String.self, forKey: .lastBackupError).map { boundedString($0, cap: 500) }
        lastRestoreTestError = try c.decodeIfPresent(String.self, forKey: .lastRestoreTestError).map { boundedString($0, cap: 500) }
        lastBackupPath = try c.decodeIfPresent(String.self, forKey: .lastBackupPath).map { boundedString($0, cap: 500) }
    }
}

// MARK: - Stats

public struct StatsBucket: Codable, Equatable, Hashable {
    public var id: Int64?
    public var name: String
    public var count: Int64
    public var valueCents: Int64
    enum CodingKeys: String, CodingKey {
        case id, name, count
        case valueCents = "value_cents"
    }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(Int64.self, forKey: .id)
        name = boundedString(try c.decodeIfPresent(String.self, forKey: .name), cap: 500)
        count = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .count) ?? 0)
        valueCents = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .valueCents) ?? 0)
    }
    // Identifiable for charts/lists: name is unique within a bucket list.
    public var chartID: String { name }
}

public struct Stats: Codable, Equatable {
    public var totalItems: Int64
    public var byCategory: [StatsBucket]
    public var byLocation: [StatsBucket]
    public var totalValueCents: Int64
    public var activeLoans: Int64
    public var byTag: [StatsBucket]
    public var byFormat: [StatsBucket]
    public var byPlatform: [StatsBucket]
    public var byCondition: [StatsBucket]
    public var byPurchaseYear: [StatsBucket]
    public var topCreators: [StatsBucket]
    public var ratings: Ratings
    public var value: Value
    public var completeness: Completeness
    public var visibility: Visibility
    public var added: Added
    public var addedByMonth: [StatsBucket]
    public var loans: LoanStats

    public struct Ratings: Codable, Equatable {
        public var rated: Int64
        public var unrated: Int64
        public var average: Double?
        public var distribution: [RatingCount]
        public struct RatingCount: Codable, Equatable, Identifiable {
            public var rating: Int
            public var count: Int64
            public var id: Int { rating }
            public init(rating: Int, count: Int64) {
                self.rating = rating
                self.count = count
            }
        }
        enum CodingKeys: String, CodingKey { case rated, unrated, average, distribution }
        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            rated = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .rated) ?? 0)
            unrated = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .unrated) ?? 0)
            average = finiteOrNil(try c.decodeIfPresent(Double.self, forKey: .average))
                .map { min(max($0, 0), 5) }
            // Only ratings 0...5, first entry per rating wins:
            // duplicates would break chart identity, out-of-range
            // values would break the chart scale.
            var seenRatings = Set<Int>()
            distribution = (try c.decodeIfPresent([RatingCount].self, forKey: .distribution) ?? [])
                .filter { (0...5).contains($0.rating) && seenRatings.insert($0.rating).inserted }
                .map { RatingCount(rating: $0.rating, count: clampedCount($0.count)) }
        }
        public init() { rated = 0; unrated = 0; average = nil; distribution = [] }
    }

    public struct Value: Codable, Equatable {
        public var pricedItems: Int64
        public var unpricedItems: Int64
        public var minCents: Int64?
        public var maxCents: Int64?
        public var averageCents: Double?
        enum CodingKeys: String, CodingKey {
            case pricedItems = "priced_items"
            case unpricedItems = "unpriced_items"
            case minCents = "min_cents"
            case maxCents = "max_cents"
            case averageCents = "average_cents"
        }
        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            pricedItems = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .pricedItems) ?? 0)
            unpricedItems = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .unpricedItems) ?? 0)
            minCents = try c.decodeIfPresent(Int64.self, forKey: .minCents)
                .map(clampedCount)
            maxCents = try c.decodeIfPresent(Int64.self, forKey: .maxCents)
                .map(clampedCount)
            averageCents = finiteOrNil(try c.decodeIfPresent(Double.self, forKey: .averageCents))
                .map { max($0, 0) }
        }
        public init() { pricedItems = 0; unpricedItems = 0; minCents = nil; maxCents = nil; averageCents = nil }
    }

    public struct Completeness: Codable, Equatable {
        public var withoutPhoto: Int64
        public var withoutLocation: Int64
        public var withoutCategory: Int64
        public var withoutBarcodeOrISBN: Int64
        public var photos: Int64
        public var duplicateBarcodeGroups: Int64
        public var duplicateBarcodeItems: Int64
        enum CodingKeys: String, CodingKey {
            case photos
            case withoutPhoto = "without_photo"
            case withoutLocation = "without_location"
            case withoutCategory = "without_category"
            case withoutBarcodeOrISBN = "without_barcode_or_isbn"
            case duplicateBarcodeGroups = "duplicate_barcode_groups"
            case duplicateBarcodeItems = "duplicate_barcode_items"
        }
        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            withoutPhoto = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .withoutPhoto) ?? 0)
            withoutLocation = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .withoutLocation) ?? 0)
            withoutCategory = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .withoutCategory) ?? 0)
            withoutBarcodeOrISBN = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .withoutBarcodeOrISBN) ?? 0)
            photos = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .photos) ?? 0)
            duplicateBarcodeGroups = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .duplicateBarcodeGroups) ?? 0)
            duplicateBarcodeItems = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .duplicateBarcodeItems) ?? 0)
        }
        public init() {
            withoutPhoto = 0; withoutLocation = 0; withoutCategory = 0
            withoutBarcodeOrISBN = 0; photos = 0
            duplicateBarcodeGroups = 0; duplicateBarcodeItems = 0
        }
    }

    public struct Visibility: Codable, Equatable {
        public var shared: Int64
        public var privateCount: Int64
        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            shared = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .shared) ?? 0)
            privateCount = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .privateCount) ?? 0)
        }
        public init() { shared = 0; privateCount = 0 }
        enum CodingKeys: String, CodingKey {
            case shared
            case privateCount = "private"
        }
    }

    public struct Added: Codable, Equatable {
        public var last30Days: Int64
        public var last90Days: Int64
        public var last365Days: Int64
        enum CodingKeys: String, CodingKey {
            case last30Days = "last_30_days"
            case last90Days = "last_90_days"
            case last365Days = "last_365_days"
        }
        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            last30Days = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .last30Days) ?? 0)
            last90Days = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .last90Days) ?? 0)
            last365Days = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .last365Days) ?? 0)
        }
        public init() { last30Days = 0; last90Days = 0; last365Days = 0 }
    }

    public struct LoanStats: Codable, Equatable {
        public var active: Int64
        public var overdue: Int64
        public var dueNext7Days: Int64
        public var returned: Int64
        public var averageLoanDays: Double?
        enum CodingKeys: String, CodingKey {
            case active, overdue, returned
            case dueNext7Days = "due_next_7_days"
            case averageLoanDays = "average_loan_days"
        }
        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            active = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .active) ?? 0)
            overdue = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .overdue) ?? 0)
            dueNext7Days = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .dueNext7Days) ?? 0)
            returned = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .returned) ?? 0)
            averageLoanDays = finiteOrNil(try c.decodeIfPresent(Double.self, forKey: .averageLoanDays)).map { max($0, 0) }
        }
        public init() { active = 0; overdue = 0; dueNext7Days = 0; returned = 0; averageLoanDays = nil }
    }

    enum CodingKeys: String, CodingKey {
        case ratings, value, completeness, visibility, added, loans
        case totalItems = "total_items"
        case byCategory = "by_category"
        case byLocation = "by_location"
        case totalValueCents = "total_value_cents"
        case activeLoans = "active_loans"
        case byTag = "by_tag"
        case byFormat = "by_format"
        case byPlatform = "by_platform"
        case byCondition = "by_condition"
        case byPurchaseYear = "by_purchase_year"
        case topCreators = "top_creators"
        case addedByMonth = "added_by_month"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        totalItems = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .totalItems) ?? 0)
        byCategory = try c.decodeIfPresent([StatsBucket].self, forKey: .byCategory) ?? []
        byLocation = try c.decodeIfPresent([StatsBucket].self, forKey: .byLocation) ?? []
        totalValueCents = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .totalValueCents) ?? 0)
        activeLoans = clampedCount(try c.decodeIfPresent(Int64.self, forKey: .activeLoans) ?? 0)
        byTag = try c.decodeIfPresent([StatsBucket].self, forKey: .byTag) ?? []
        byFormat = try c.decodeIfPresent([StatsBucket].self, forKey: .byFormat) ?? []
        byPlatform = try c.decodeIfPresent([StatsBucket].self, forKey: .byPlatform) ?? []
        byCondition = try c.decodeIfPresent([StatsBucket].self, forKey: .byCondition) ?? []
        byPurchaseYear = try c.decodeIfPresent([StatsBucket].self, forKey: .byPurchaseYear) ?? []
        topCreators = try c.decodeIfPresent([StatsBucket].self, forKey: .topCreators) ?? []
        ratings = try c.decodeIfPresent(Ratings.self, forKey: .ratings) ?? Ratings()
        value = try c.decodeIfPresent(Value.self, forKey: .value) ?? Value()
        completeness = try c.decodeIfPresent(Completeness.self, forKey: .completeness) ?? Completeness()
        visibility = try c.decodeIfPresent(Visibility.self, forKey: .visibility) ?? Visibility()
        added = try c.decodeIfPresent(Added.self, forKey: .added) ?? Added()
        addedByMonth = try c.decodeIfPresent([StatsBucket].self, forKey: .addedByMonth) ?? []
        loans = try c.decodeIfPresent(LoanStats.self, forKey: .loans) ?? LoanStats()
    }
}
