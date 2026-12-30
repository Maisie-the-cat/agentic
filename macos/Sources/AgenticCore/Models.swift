import Foundation

// Domain models mirroring docs/API.md / server/internal/models.
// Decoding is deliberately tolerant (missing fields fall back to
// empty defaults) so an older or newer server does not break the
// whole client over one additive field.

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
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        icon = try c.decodeIfPresent(String.self, forKey: .icon) ?? ""
        color = try c.decodeIfPresent(String.self, forKey: .color) ?? ""
        createdAt = try c.decodeIfPresent(String.self, forKey: .createdAt) ?? ""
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
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        parentID = try c.decodeIfPresent(Int64.self, forKey: .parentID)
        notes = try c.decodeIfPresent(String.self, forKey: .notes) ?? ""
        visibility = try c.decodeIfPresent(String.self, forKey: .visibility) ?? "shared"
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
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        count = try c.decodeIfPresent(Int64.self, forKey: .count) ?? 0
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
        itemTitle = try c.decodeIfPresent(String.self, forKey: .itemTitle) ?? ""
        borrower = try c.decodeIfPresent(String.self, forKey: .borrower) ?? ""
        loanedAt = try c.decodeIfPresent(String.self, forKey: .loanedAt) ?? ""
        dueAt = try c.decodeIfPresent(String.self, forKey: .dueAt)
        returnedAt = try c.decodeIfPresent(String.self, forKey: .returnedAt)
        notes = try c.decodeIfPresent(String.self, forKey: .notes) ?? ""
    }

    public var isActive: Bool { returnedAt == nil }

    public var isOverdue: Bool {
        guard isActive, let dueAt, let due = AgenticDate.parse(dueAt) else { return false }
        return due < Date()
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
        title = try c.decodeIfPresent(String.self, forKey: .title) ?? ""
        creator = try c.decodeIfPresent(String.self, forKey: .creator) ?? ""
        categoryID = try c.decodeIfPresent(Int64.self, forKey: .categoryID)
        categoryName = try c.decodeIfPresent(String.self, forKey: .categoryName) ?? ""
        format = try c.decodeIfPresent(String.self, forKey: .format) ?? ""
        platform = try c.decodeIfPresent(String.self, forKey: .platform) ?? ""
        condition = try c.decodeIfPresent(String.self, forKey: .condition) ?? ""
        locationID = try c.decodeIfPresent(Int64.self, forKey: .locationID)
        locationName = try c.decodeIfPresent(String.self, forKey: .locationName) ?? ""
        barcode = try c.decodeIfPresent(String.self, forKey: .barcode) ?? ""
        isbn = try c.decodeIfPresent(String.self, forKey: .isbn) ?? ""
        purchasePriceCents = try c.decodeIfPresent(Int64.self, forKey: .purchasePriceCents)
        purchaseDate = try c.decodeIfPresent(String.self, forKey: .purchaseDate) ?? ""
        purchaseSource = try c.decodeIfPresent(String.self, forKey: .purchaseSource) ?? ""
        notes = try c.decodeIfPresent(String.self, forKey: .notes) ?? ""
        rating = try c.decodeIfPresent(Int.self, forKey: .rating)
        tags = try c.decodeIfPresent([String].self, forKey: .tags) ?? []
        photoIDs = try c.decodeIfPresent([Int64].self, forKey: .photoIDs) ?? []
        activeLoan = try c.decodeIfPresent(Loan.self, forKey: .activeLoan)
        visibility = try c.decodeIfPresent(String.self, forKey: .visibility) ?? "shared"
        ownerID = try c.decodeIfPresent(Int64.self, forKey: .ownerID)
        createdAt = try c.decodeIfPresent(String.self, forKey: .createdAt) ?? ""
        updatedAt = try c.decodeIfPresent(String.self, forKey: .updatedAt) ?? ""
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
    public init(items: [Item], total: Int64) {
        self.items = items
        self.total = total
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
}

public struct HouseholdUser: Codable, Equatable, Identifiable, Hashable {
    public var id: Int64
    public var name: String
    public var role: String
    public var createdAt: String
    enum CodingKeys: String, CodingKey {
        case id, name, role
        case createdAt = "created_at"
    }
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        role = try c.decodeIfPresent(String.self, forKey: .role) ?? ""
        createdAt = try c.decodeIfPresent(String.self, forKey: .createdAt) ?? ""
    }
}

public struct HouseholdUsersResponse: Codable, Equatable {
    public var users: [HouseholdUser]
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
        lastRestoreTestAt = try c.decodeIfPresent(String.self, forKey: .lastRestoreTestAt)
        lastExportAt = try c.decodeIfPresent(String.self, forKey: .lastExportAt)
        backupDue = try c.decodeIfPresent(Bool.self, forKey: .backupDue) ?? false
        restoreTestDue = try c.decodeIfPresent(Bool.self, forKey: .restoreTestDue) ?? false
        exportReminderDue = try c.decodeIfPresent(Bool.self, forKey: .exportReminderDue) ?? false
        backupIntervalHours = try c.decodeIfPresent(Double.self, forKey: .backupIntervalHours) ?? 24
        exportReminderDays = try c.decodeIfPresent(Int.self, forKey: .exportReminderDays) ?? 30
        lastBackupError = try c.decodeIfPresent(String.self, forKey: .lastBackupError)
        lastRestoreTestError = try c.decodeIfPresent(String.self, forKey: .lastRestoreTestError)
        lastBackupPath = try c.decodeIfPresent(String.self, forKey: .lastBackupPath)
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
        name = try c.decodeIfPresent(String.self, forKey: .name) ?? ""
        count = try c.decodeIfPresent(Int64.self, forKey: .count) ?? 0
        valueCents = try c.decodeIfPresent(Int64.self, forKey: .valueCents) ?? 0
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
        }
        enum CodingKeys: String, CodingKey { case rated, unrated, average, distribution }
        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            rated = try c.decodeIfPresent(Int64.self, forKey: .rated) ?? 0
            unrated = try c.decodeIfPresent(Int64.self, forKey: .unrated) ?? 0
            average = try c.decodeIfPresent(Double.self, forKey: .average)
            distribution = try c.decodeIfPresent([RatingCount].self, forKey: .distribution) ?? []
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
            pricedItems = try c.decodeIfPresent(Int64.self, forKey: .pricedItems) ?? 0
            unpricedItems = try c.decodeIfPresent(Int64.self, forKey: .unpricedItems) ?? 0
            minCents = try c.decodeIfPresent(Int64.self, forKey: .minCents)
            maxCents = try c.decodeIfPresent(Int64.self, forKey: .maxCents)
            averageCents = try c.decodeIfPresent(Double.self, forKey: .averageCents)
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
            withoutPhoto = try c.decodeIfPresent(Int64.self, forKey: .withoutPhoto) ?? 0
            withoutLocation = try c.decodeIfPresent(Int64.self, forKey: .withoutLocation) ?? 0
            withoutCategory = try c.decodeIfPresent(Int64.self, forKey: .withoutCategory) ?? 0
            withoutBarcodeOrISBN = try c.decodeIfPresent(Int64.self, forKey: .withoutBarcodeOrISBN) ?? 0
            photos = try c.decodeIfPresent(Int64.self, forKey: .photos) ?? 0
            duplicateBarcodeGroups = try c.decodeIfPresent(Int64.self, forKey: .duplicateBarcodeGroups) ?? 0
            duplicateBarcodeItems = try c.decodeIfPresent(Int64.self, forKey: .duplicateBarcodeItems) ?? 0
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
            shared = try c.decodeIfPresent(Int64.self, forKey: .shared) ?? 0
            privateCount = try c.decodeIfPresent(Int64.self, forKey: .privateCount) ?? 0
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
            last30Days = try c.decodeIfPresent(Int64.self, forKey: .last30Days) ?? 0
            last90Days = try c.decodeIfPresent(Int64.self, forKey: .last90Days) ?? 0
            last365Days = try c.decodeIfPresent(Int64.self, forKey: .last365Days) ?? 0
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
            active = try c.decodeIfPresent(Int64.self, forKey: .active) ?? 0
            overdue = try c.decodeIfPresent(Int64.self, forKey: .overdue) ?? 0
            dueNext7Days = try c.decodeIfPresent(Int64.self, forKey: .dueNext7Days) ?? 0
            returned = try c.decodeIfPresent(Int64.self, forKey: .returned) ?? 0
            averageLoanDays = try c.decodeIfPresent(Double.self, forKey: .averageLoanDays)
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
        totalItems = try c.decodeIfPresent(Int64.self, forKey: .totalItems) ?? 0
        byCategory = try c.decodeIfPresent([StatsBucket].self, forKey: .byCategory) ?? []
        byLocation = try c.decodeIfPresent([StatsBucket].self, forKey: .byLocation) ?? []
        totalValueCents = try c.decodeIfPresent(Int64.self, forKey: .totalValueCents) ?? 0
        activeLoans = try c.decodeIfPresent(Int64.self, forKey: .activeLoans) ?? 0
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
