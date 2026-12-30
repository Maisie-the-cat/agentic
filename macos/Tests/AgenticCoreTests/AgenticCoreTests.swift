import XCTest
@testable import AgenticCore

final class ModelDecodingTests: XCTestCase {
    func testItemDecodesFullServerShape() throws {
        let json = """
        {
          "id": 1, "title": "Dune", "creator": "Frank Herbert",
          "category_id": 1, "category_name": "Books",
          "format": "Paperback", "platform": "", "condition": "Good",
          "location_id": 3, "location_name": "Shelf A",
          "barcode": "9780441172719", "isbn": "9780441172719",
          "purchase_price_cents": 1299, "purchase_date": "2026-01-02",
          "purchase_source": "Bookshop", "notes": "", "rating": 5,
          "tags": ["sci-fi"], "photo_ids": [7],
          "active_loan": null, "visibility": "shared", "owner_id": null,
          "created_at": "2026-12-15T22:00:00Z", "updated_at": "2026-12-15T22:00:00Z"
        }
        """
        let item = try JSONDecoder().decode(Item.self, from: Data(json.utf8))
        XCTAssertEqual(item.title, "Dune")
        XCTAssertEqual(item.purchasePriceCents, 1299)
        XCTAssertEqual(item.photoIDs, [7])
        XCTAssertNil(item.activeLoan)
        XCTAssertFalse(item.isPrivate)
    }

    func testItemDecodesMinimalShapeWithDefaults() throws {
        let item = try JSONDecoder().decode(Item.self, from: Data(#"{"id": 9, "title": "X"}"#.utf8))
        XCTAssertEqual(item.id, 9)
        XCTAssertEqual(item.tags, [])
        XCTAssertEqual(item.visibility, "shared")
        XCTAssertNil(item.rating)
    }

    func testMeAdminAndReadonly() throws {
        let admin = try JSONDecoder().decode(
            Me.self, from: Data(#"{"id":0,"name":"admin","role":"admin","is_admin":true}"#.utf8))
        XCTAssertTrue(admin.isAdmin)
        XCTAssertTrue(admin.canWrite)
        let readonly = try JSONDecoder().decode(
            Me.self, from: Data(#"{"id":2,"name":"Ada","role":"readonly","is_admin":false}"#.utf8))
        XCTAssertTrue(readonly.isReadOnly)
        XCTAssertFalse(readonly.canWrite)
    }

    func testStatsDecodesDocumentedShape() throws {
        let json = """
        {
          "total_items": 42,
          "by_category": [{"id":1,"name":"Books","count":30,"value_cents":12345},
                          {"id":null,"name":"Uncategorised","count":2,"value_cents":0}],
          "by_location": [{"id":3,"name":"Shelf A","count":10,"value_cents":999}],
          "total_value_cents": 123456,
          "active_loans": 2,
          "by_tag": [{"name":"sci-fi","count":12}],
          "by_format": [], "by_platform": [], "by_condition": [],
          "by_purchase_year": [{"name":"2024","count":5}],
          "top_creators": [{"name":"Frank Herbert","count":4}],
          "ratings": {"rated":30,"unrated":12,"average":4.2,
                      "distribution":[{"rating":5,"count":10}]},
          "value": {"priced_items":35,"unpriced_items":7,"min_cents":100,
                    "max_cents":9999,"average_cents":3527.4},
          "completeness": {"without_photo":3,"without_location":1,
                    "without_category":2,"without_barcode_or_isbn":9,
                    "photos":51,"duplicate_barcode_groups":1,
                    "duplicate_barcode_items":2},
          "visibility": {"shared":40,"private":2},
          "added": {"last_30_days":3,"last_90_days":8,"last_365_days":42},
          "added_by_month": [{"name":"2026-12","count":3}],
          "loans": {"active":2,"overdue":1,"due_next_7_days":1,"returned":17,
                    "average_loan_days":21.5}
        }
        """
        let stats = try JSONDecoder().decode(Stats.self, from: Data(json.utf8))
        XCTAssertEqual(stats.totalItems, 42)
        XCTAssertEqual(stats.byCategory.first?.valueCents, 12345)
        XCTAssertNil(stats.byCategory.last?.id)
        XCTAssertEqual(stats.ratings.average ?? 0, 4.2, accuracy: 0.001)
        XCTAssertEqual(stats.visibility.privateCount, 2)
        XCTAssertEqual(stats.loans.overdue, 1)
        XCTAssertEqual(stats.completeness.withoutBarcodeOrISBN, 9)
    }

    func testStatsDecodesEmptyObject() throws {
        let stats = try JSONDecoder().decode(Stats.self, from: Data("{}".utf8))
        XCTAssertEqual(stats.totalItems, 0)
        XCTAssertTrue(stats.byCategory.isEmpty)
        XCTAssertNil(stats.ratings.average)
    }

    func testLoanOverdue() {
        let overdue = Loan(id: 1, itemID: 1, borrower: "Ada", dueAt: "2020-01-01")
        XCTAssertTrue(overdue.isOverdue)
        let returned = Loan(id: 2, itemID: 1, borrower: "Ada",
                            dueAt: "2020-01-01", returnedAt: "2020-01-02T00:00:00Z")
        XCTAssertFalse(returned.isOverdue)
        XCTAssertFalse(returned.isActive)
    }
}

final class ItemInputEncodingTests: XCTestCase {
    func testFullReplacementSendsNullsAndOmitsVisibilityWhenNil() throws {
        let input = ItemInput(title: "Dune")
        let data = try JSONEncoder().encode(input)
        let object = try XCTUnwrap(
            JSONSerialization.jsonObject(with: data) as? [String: Any])
        XCTAssertEqual(object["title"] as? String, "Dune")
        // Explicit nulls clear fields on PUT.
        XCTAssertTrue(object["category_id"] is NSNull)
        XCTAssertTrue(object["location_id"] is NSNull)
        XCTAssertTrue(object["rating"] is NSNull)
        XCTAssertTrue(object["purchase_price_cents"] is NSNull)
        // Absent household fields mean "unchanged" — must be omitted,
        // not null (strict JSON + visibility semantics).
        XCTAssertNil(object["visibility"])
        XCTAssertNil(object["owner_id"])
        XCTAssertNil(object["expected_updated_at"])
    }

    func testVisibilitySentWhenSet() throws {
        let input = ItemInput(title: "Diary", visibility: "private")
        let object = try XCTUnwrap(
            JSONSerialization.jsonObject(with: JSONEncoder().encode(input)) as? [String: Any])
        XCTAssertEqual(object["visibility"] as? String, "private")
    }

    func testLocationInputSendsNullParent() throws {
        let input = LocationInput(name: "Shelf")
        let object = try XCTUnwrap(
            JSONSerialization.jsonObject(with: JSONEncoder().encode(input)) as? [String: Any])
        XCTAssertTrue(object["parent_id"] is NSNull)
        XCTAssertNil(object["visibility"])
    }
}

final class FormattingTests: XCTestCase {
    func testMoneyParsing() throws {
        XCTAssertEqual(try? Money.parseCents("12.99").get(), 1299)
        XCTAssertEqual(try? Money.parseCents("£12.99").get(), 1299)
        XCTAssertEqual(try? Money.parseCents("12").get(), 1200)
        XCTAssertEqual(try? Money.parseCents("12.9").get(), 1290)
        XCTAssertEqual(try? Money.parseCents("0.005").get(), 1) // rounds half up
        XCTAssertNil(try Money.parseCents("").get())
        XCTAssertNil(try Money.parseCents("   ").get())
        if case .success = Money.parseCents("12abc") {
            XCTFail("trailing junk should not parse")
        }
        if case .failure(let error) = Money.parseCents("abc") {
            XCTAssertEqual(error, .invalid)
        } else {
            XCTFail("abc should not parse")
        }
        if case .failure(let error) = Money.parseCents("-5") {
            XCTAssertEqual(error, .negative)
        } else {
            XCTFail("negative should not parse")
        }
    }

    func testMoneyEditableText() {
        XCTAssertEqual(Money.editableText(cents: 1299), "12.99")
        XCTAssertEqual(Money.editableText(cents: 1200), "12.00")
        XCTAssertEqual(Money.editableText(cents: 5), "0.05")
        XCTAssertEqual(Money.editableText(cents: nil), "")
    }

    func testServerURLNormalisation() {
        XCTAssertEqual(ServerURL.normalize("your-server.local:8471")?.absoluteString,
                       "http://your-server.local:8471")
        XCTAssertEqual(ServerURL.normalize("http://your-server.local:8471/")?.absoluteString,
                       "http://your-server.local:8471")
        XCTAssertEqual(ServerURL.normalize("http://pi.local:8471/api/v1")?.absoluteString,
                       "http://pi.local:8471")
        XCTAssertNil(ServerURL.normalize("http://example.com:8471"))
        XCTAssertNil(ServerURL.normalize("http://fda.example.com:8471"))
        XCTAssertNil(ServerURL.normalize("https://user:pass@example.com"))
        XCTAssertEqual(ServerURL.normalize("example.com:8471")?.absoluteString,
                       "https://example.com:8471")
        XCTAssertEqual(ServerURL.normalize("https://example.com/agentic/api/v1/")?.absoluteString,
                       "https://example.com/agentic")
        XCTAssertEqual(ServerURL.normalize("http://127.0.0.1:8471")?.absoluteString,
                       "http://127.0.0.1:8471")
        XCTAssertNil(ServerURL.normalize(""))
        XCTAssertNil(ServerURL.normalize("ftp://host"))
        XCTAssertNil(ServerURL.normalize("http://"))
    }

    func testParseTags() {
        XCTAssertEqual(parseTags("sci-fi, classic, Sci-Fi, ,"), ["sci-fi", "classic"])
        XCTAssertEqual(parseTags(""), [])
        XCTAssertEqual(parseTags("one"), ["one"])
    }

    func testLocationPathAndSorting() {
        let room = Location(id: 1, name: "Living room")
        let shelf = Location(id: 2, name: "Shelf 2", parentID: 1)
        let attic = Location(id: 3, name: "Attic")
        let all = [shelf, attic, room]
        XCTAssertEqual(locationPath(for: shelf, in: all), "Living room › Shelf 2")
        XCTAssertEqual(sortedLocations(all).map(\.name), ["Attic", "Living room", "Shelf 2"])
        // Cycle guard: malformed input must terminate.
        let a = Location(id: 10, name: "A", parentID: 11)
        let b = Location(id: 11, name: "B", parentID: 10)
        XCTAssertFalse(locationPath(for: a, in: [a, b]).isEmpty)
    }

    func testDateParsing() {
        XCTAssertNotNil(AgenticDate.parse("2026-12-15T22:00:00Z"))
        XCTAssertNotNil(AgenticDate.parse("2026-12-15T22:00:00.123Z"))
        XCTAssertNotNil(AgenticDate.parse("2026-01-02"))
        XCTAssertNil(AgenticDate.parse(""))
        XCTAssertNil(AgenticDate.parse("not a date"))
        XCTAssertEqual(AgenticDate.display(nil), "—")
    }
}

final class ItemQueryTests: XCTestCase {
    func testQueryItems() {
        var query = APIClient.ItemQuery()
        query.search = " dune "
        query.categoryID = 1
        query.loaned = false
        let items = Dictionary(uniqueKeysWithValues: query.queryItems().map { ($0.name, $0.value) })
        XCTAssertEqual(items["q"], "dune")
        XCTAssertEqual(items["category_id"], "1")
        XCTAssertEqual(items["loaned"], "false")
        XCTAssertEqual(items["sort"], "title")
        XCTAssertNil(items["location_id"] ?? nil)
        XCTAssertNil(items["tag"] ?? nil)
    }

    func testAPIErrorMessages() {
        XCTAssertTrue(APIError.http(status: 401, code: "unauthorized", message: "x")
            .userMessage.contains("rejected the token"))
        XCTAssertTrue(APIError.http(status: 429, code: "rate_limited", message: "x")
            .userMessage.contains("rate-limiting"))
    }
}
