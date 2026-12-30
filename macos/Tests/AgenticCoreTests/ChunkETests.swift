import XCTest
@testable import AgenticCore

/// Regression tests for the chunk E macOS audit fixes: bounded
/// responses, cancellation, pagination clamping, date/money edge
/// cases (including the Int64.min trap), malformed-server decoding,
/// and linear-time location paths.
final class BoundedResponseTests: XCTestCase {
    func testAccumulatorCapsAndTruncates() {
        var accumulator = BoundedDataAccumulator(limit: 10)
        XCTAssertTrue(accumulator.append(Data(repeating: 1, count: 6)))
        XCTAssertFalse(accumulator.overflowed)
        XCTAssertFalse(accumulator.append(Data(repeating: 2, count: 6)))
        XCTAssertTrue(accumulator.overflowed)
        XCTAssertEqual(accumulator.data.count, 10)
        // Further chunks never grow it.
        XCTAssertFalse(accumulator.append(Data(repeating: 3, count: 100)))
        XCTAssertEqual(accumulator.data.count, 10)
    }

    func testAccumulatorExactLimitAndZeroLimit() {
        var exact = BoundedDataAccumulator(limit: 4)
        XCTAssertTrue(exact.append(Data(repeating: 1, count: 4)))
        XCTAssertFalse(exact.overflowed)
        var zero = BoundedDataAccumulator(limit: 0)
        XCTAssertFalse(zero.append(Data([1])))
        XCTAssertEqual(zero.data.count, 0)
    }

    func testLimitsMatchServerCaps() {
        XCTAssertEqual(APILimits.photoBytes, 10 << 20)
        XCTAssertGreaterThan(APILimits.jsonBytes, APILimits.photoBytes)
        XCTAssertGreaterThan(APILimits.exportBytes, APILimits.jsonBytes)
    }

    func testUploadRejectsOversizedPhotoBeforeNetwork() async {
        let client = APIClient(baseURL: URL(string: "http://127.0.0.1:8471")!,
                               token: "t")
        do {
            _ = try await client.uploadPhoto(
                itemID: 1,
                data: Data(repeating: 0, count: APILimits.photoBytes + 1),
                filename: "x.jpg", mimeType: "image/jpeg")
            XCTFail("oversized upload should throw")
        } catch let error as APIError {
            XCTAssertEqual(error, .responseTooLarge(limitBytes: APILimits.photoBytes))
        } catch {
            XCTFail("unexpected error \(error)")
        }
    }

    func testSameOriginRedirectPolicy() {
        let base = URL(string: "http://pi.local:8471/api/v1/items")!
        XCTAssertTrue(APIClient.isSameOrigin(
            base, URL(string: "http://pi.local:8471/api/v1/items/")!))
        XCTAssertFalse(APIClient.isSameOrigin(
            base, URL(string: "http://evil.example:8471/api/v1/items")!))
        XCTAssertFalse(APIClient.isSameOrigin(
            base, URL(string: "https://pi.local:8471/api/v1/items")!))
        XCTAssertFalse(APIClient.isSameOrigin(
            base, URL(string: "http://pi.local:9999/api/v1/items")!))
        // Default ports normalise.
        XCTAssertTrue(APIClient.isSameOrigin(
            URL(string: "https://example.com/a")!,
            URL(string: "https://example.com:443/b")!))
    }

    func testCancellationIsDistinct() {
        XCTAssertTrue(APIError.cancelled.isCancellation)
        XCTAssertTrue(APIError.isCancellation(CancellationError()))
        XCTAssertTrue(APIError.isCancellation(URLError(.cancelled)))
        XCTAssertFalse(APIError.transport("x").isCancellation)
        XCTAssertFalse(APIError.cancelled.userMessage.contains("Could not reach"))
    }
}

final class PaginationClampTests: XCTestCase {
    func testItemQueryClampsLimitOffsetAndSort() {
        var query = APIClient.ItemQuery()
        query.limit = 100_000
        query.offset = -5
        query.sort = "title; DROP TABLE items"
        let items = Dictionary(uniqueKeysWithValues: query.queryItems().map { ($0.name, $0.value) })
        XCTAssertEqual(items["limit"], "500")
        XCTAssertEqual(items["offset"], "0")
        XCTAssertEqual(items["sort"], "title")
        query.limit = 0
        query.offset = 2_000_000
        XCTAssertEqual(query.clampedLimit, 1)
        XCTAssertEqual(query.clampedOffset, 1_000_000)
    }
}

final class MoneyEdgeCaseTests: XCTestCase {
    func testEditableTextInt64MinDoesNotTrap() {
        // abs(Int64.min) traps; magnitude must be used.
        XCTAssertEqual(Money.editableText(cents: Int64.min),
                       "-92233720368547758.08")
        XCTAssertEqual(Money.editableText(cents: -5), "-0.05")
        XCTAssertEqual(Money.editableText(cents: -100), "-1.00")
        XCTAssertEqual(Money.editableText(cents: 0), "0.00")
    }

    func testFormatInt64ExtremesDoesNotTrap() {
        XCTAssertFalse(Money.format(cents: Int64.min).isEmpty)
        XCTAssertFalse(Money.format(cents: Int64.max).isEmpty)
        XCTAssertEqual(Money.format(cents: Double.nan), "—")
        XCTAssertEqual(Money.format(cents: Double.infinity), "—")
        XCTAssertEqual(Money.format(cents: -Double.infinity), "—")
    }

    func testParseRejectsMalformedMoney() {
        for text in ["12,99", "12£99", "£12£", "1,23,456", "12.", ".",
                     "--5", "5-", "1-2", "1 2", "12.34.56", "£", "-",
                     "1,2345", ",123", "123,", "0x10", "1e3"] {
            if case .success(let value) = Money.parseCents(text) {
                XCTFail("\(text) should not parse, got \(String(describing: value))")
            }
        }
    }

    func testParseAcceptsGroupedAndSuffixedMoney() throws {
        XCTAssertEqual(try Money.parseCents("1,299.99").get(), 129_999)
        XCTAssertEqual(try Money.parseCents("12.99£").get(), 1299)
        XCTAssertEqual(try Money.parseCents(".99").get(), 99)
        XCTAssertEqual(try Money.parseCents("+12").get(), 1200)
        XCTAssertEqual(try Money.parseCents("0.004").get(), 0)
    }

    func testParseHugeInputIsTooLargeNotUndefined() {
        let huge = String(repeating: "9", count: 200)
        if case .failure(let error) = Money.parseCents(huge) {
            XCTAssertEqual(error, .tooLarge)
        } else {
            XCTFail("huge input should be tooLarge")
        }
        // Just over the server cap (100,000,000,000 cents).
        if case .failure(let error) = Money.parseCents("1000000000.01") {
            XCTAssertEqual(error, .tooLarge)
        } else {
            XCTFail("over-cap input should be tooLarge")
        }
        XCTAssertEqual(try? Money.parseCents("1000000000.00").get(),
                       100_000_000_000)
    }

    func testParseNegativeTinyIsNegative() {
        if case .failure(let error) = Money.parseCents("-0.001") {
            XCTAssertEqual(error, .negative)
        } else {
            XCTFail("-0.001 should be negative")
        }
    }
}

final class DateEdgeCaseTests: XCTestCase {
    func testStrictPlainDates() {
        XCTAssertNotNil(AgenticDate.parse("2024-02-29")) // leap year
        XCTAssertNil(AgenticDate.parse("2026-02-29"))    // not a leap year
        XCTAssertNil(AgenticDate.parse("2026-02-30"))
        XCTAssertNil(AgenticDate.parse("2026-04-31"))
        XCTAssertNil(AgenticDate.parse("2026-13-01"))
        XCTAssertNil(AgenticDate.parse("2026-00-10"))
        XCTAssertNil(AgenticDate.parse("2026-01-00"))
        XCTAssertNil(AgenticDate.parse("2026-1-02"))
        XCTAssertNil(AgenticDate.parse("0000-01-01"))
        XCTAssertNil(AgenticDate.parse("2026/01/02"))
        XCTAssertTrue(AgenticDate.isPlainDate("2026-01-02"))
        XCTAssertFalse(AgenticDate.isPlainDate("2026-01-02T00:00:00Z"))
    }

    func testStrictTimestamps() {
        XCTAssertNotNil(AgenticDate.parse("2026-12-15T22:00:00Z"))
        XCTAssertNotNil(AgenticDate.parse("2026-12-15T22:00:00.123456Z"))
        XCTAssertNotNil(AgenticDate.parse("2026-12-15T22:00:00+01:00"))
        XCTAssertNotNil(AgenticDate.parse("2026-12-15T22:00:00-0530"))
        // Shapes ISO8601DateFormatter rejects but the validator and
        // RFC 3339 accept: hour-only offset, lowercase t/z, and
        // nanosecond fractional seconds (Go RFC3339Nano).
        XCTAssertNotNil(AgenticDate.parse("2026-12-15T22:00:00+05"))
        XCTAssertNotNil(AgenticDate.parse("2026-12-15t22:00:00z"))
        XCTAssertNotNil(AgenticDate.parse("2026-12-15T22:00:00.123456789Z"))
        // The same instant in different offsets parses equally.
        XCTAssertEqual(AgenticDate.parse("2026-12-15T22:00:00Z"),
                       AgenticDate.parse("2026-12-15T23:00:00+01:00"))
        XCTAssertEqual(AgenticDate.parse("2026-12-15T22:00:00Z"),
                       AgenticDate.parse("2026-12-15T16:30:00-0530"))
        XCTAssertNil(AgenticDate.parse("2026-02-30T22:00:00Z"))
        XCTAssertNil(AgenticDate.parse("2026-12-15T24:00:00Z"))
        XCTAssertNil(AgenticDate.parse("2026-12-15T22:60:00Z"))
        XCTAssertNil(AgenticDate.parse("2026-12-15T22:00:60Z"))
        XCTAssertNil(AgenticDate.parse("2026-12-15 22:00:00Z"))
        XCTAssertNil(AgenticDate.parse("2026-12-15T22:00:00")) // no offset
        XCTAssertNil(AgenticDate.parse("2026-12-15T22:00:00+99:99"))
        XCTAssertNil(AgenticDate.parse("2026-12-15T22:00:00Zjunk"))
    }

    func testDisplayMalformedAndWhitespace() {
        XCTAssertEqual(AgenticDate.display("  "), "—")
        XCTAssertEqual(AgenticDate.display("not a date"), "not a date")
        // Plain date with surrounding whitespace is still plain.
        XCTAssertEqual(AgenticDate.display(" 2026-01-02 "),
                       AgenticDate.display("2026-01-02"))
    }

    func testPlainDueDateOverdueOnlyNextDay() {
        // Due today (local) is not overdue; due yesterday is.
        let today = AgenticDate.dayString(Date())
        XCTAssertFalse(AgenticDate.isPastDue(today))
        XCTAssertTrue(AgenticDate.isPastDue("2000-01-01"))
        XCTAssertFalse(AgenticDate.isPastDue("2999-01-01"))
        XCTAssertFalse(AgenticDate.isPastDue("garbage"))
        let loan = Loan(id: 1, itemID: 1, borrower: "Ada", dueAt: today)
        XCTAssertFalse(loan.isOverdue)
    }
}

final class MalformedServerDecodingTests: XCTestCase {
    func testItemSanitisesRatingPriceTagsPhotos() throws {
        let json = """
        {"id": 1, "title": "X", "rating": 999,
         "purchase_price_cents": -9223372036854775808,
         "tags": ["a", "a", "b"], "photo_ids": [3, 3, -1, 0, 4]}
        """
        let item = try JSONDecoder().decode(Item.self, from: Data(json.utf8))
        XCTAssertNil(item.rating)
        XCTAssertNil(item.purchasePriceCents)
        XCTAssertEqual(item.tags, ["a", "b"])
        XCTAssertEqual(item.photoIDs, [3, 4])
    }

    func testItemCapsTagsAndPhotos() throws {
        let tags = (0..<200).map { "\"t\($0)\"" }.joined(separator: ",")
        let photos = (1...200).map(String.init).joined(separator: ",")
        let json = "{\"id\":1,\"tags\":[\(tags)],\"photo_ids\":[\(photos)]}"
        // Chunk M: over-maxima tags/photos are refused, not truncated.
        XCTAssertThrowsError(
            try JSONDecoder().decode(Item.self, from: Data(json.utf8)))
    }

    func testStatsClampsCountsAndAverages() throws {
        let json = """
        {"total_items": -5, "total_value_cents": -9223372036854775808,
         "by_category": [{"id":1,"name":"A","count":-2,"value_cents":-3}],
         "ratings": {"rated": -1, "average": 999,
                     "distribution": [{"rating": 5, "count": 2},
                                      {"rating": 5, "count": 9},
                                      {"rating": 99, "count": 1},
                                      {"rating": 3, "count": -4}]},
         "value": {"average_cents": -50, "min_cents": -10}}
        """
        let stats = try JSONDecoder().decode(Stats.self, from: Data(json.utf8))
        XCTAssertEqual(stats.totalItems, 0)
        XCTAssertEqual(stats.totalValueCents, 0)
        XCTAssertEqual(stats.byCategory.first?.count, 0)
        XCTAssertEqual(stats.byCategory.first?.valueCents, 0)
        XCTAssertEqual(stats.ratings.average, 5)
        XCTAssertEqual(stats.ratings.distribution.map(\.rating), [5, 3])
        XCTAssertEqual(stats.ratings.distribution.last?.count, 0)
        XCTAssertEqual(stats.value.averageCents, 0)
        XCTAssertEqual(stats.value.minCents, 0)
    }

    func testTolerantMePhotoItemPageHousehold() throws {
        let me = try JSONDecoder().decode(Me.self, from: Data("{}".utf8))
        XCTAssertEqual(me.id, 0)
        XCTAssertFalse(me.isAdmin)
        let photo = try JSONDecoder().decode(
            Photo.self, from: Data(#"{"id": 7, "size": -1}"#.utf8))
        XCTAssertEqual(photo.size, 0)
        let page = try JSONDecoder().decode(
            ItemPage.self, from: Data(#"{"total": -3}"#.utf8))
        XCTAssertEqual(page.total, 0)
        XCTAssertTrue(page.items.isEmpty)
        let users = try JSONDecoder().decode(
            HouseholdUsersResponse.self, from: Data("{}".utf8))
        XCTAssertTrue(users.users.isEmpty)
    }

    func testDuplicateLocationIDsDoNotTrap() {
        let a = Location(id: 1, name: "A")
        let duplicate = Location(id: 1, name: "A again")
        let child = Location(id: 2, name: "B", parentID: 1)
        XCTAssertEqual(locationPath(for: child, in: [a, duplicate, child]),
                       "A › B")
        XCTAssertEqual(locationPaths(for: [a, duplicate, child])[2], "A › B")
        XCTAssertEqual(sortedLocations([child, a, duplicate]).count, 3)
    }
}

final class LocationPathTests: XCTestCase {
    func testPathsMemoisedAndSorted() {
        let room = Location(id: 1, name: "Room")
        let shelf = Location(id: 2, name: "Shelf", parentID: 1)
        let box = Location(id: 3, name: "Box", parentID: 2)
        let attic = Location(id: 4, name: "Attic")
        let all = [box, attic, shelf, room]
        let paths = locationPaths(for: all)
        XCTAssertEqual(paths[3], "Room › Shelf › Box")
        XCTAssertEqual(paths[4], "Attic")
        XCTAssertEqual(sortedLocations(all).map(\.id), [4, 1, 2, 3])
    }

    func testDeepChainAndCycleTerminate() {
        var locations = [Location(id: 1, name: "L1")]
        for id in 2...2000 {
            locations.append(Location(id: Int64(id), name: "L\(id)",
                                      parentID: Int64(id - 1)))
        }
        let paths = locationPaths(for: locations)
        XCTAssertTrue(paths[2000]?.hasSuffix("L1999 › L2000") ?? false)
        XCTAssertEqual(sortedLocations(locations).count, 2000)

        let a = Location(id: 10, name: "A", parentID: 11)
        let b = Location(id: 11, name: "B", parentID: 10)
        let intoCycle = Location(id: 12, name: "C", parentID: 10)
        let cyclePaths = locationPaths(for: [a, b, intoCycle])
        XCTAssertEqual(cyclePaths[10], "B › A")
        XCTAssertEqual(cyclePaths[11], "A › B")
        XCTAssertFalse(cyclePaths[12]?.isEmpty ?? true)
    }

    func testParentCandidatesExcludesDescendants() {
        let room = Location(id: 1, name: "Room")
        let shelf = Location(id: 2, name: "Shelf", parentID: 1)
        let box = Location(id: 3, name: "Box", parentID: 2)
        let attic = Location(id: 4, name: "Attic")
        let all = [room, shelf, box, attic]
        XCTAssertEqual(locationParentCandidates(all, excluding: 1).map(\.id), [4])
        XCTAssertEqual(locationParentCandidates(all, excluding: 2).map(\.id), [1, 4])
        XCTAssertEqual(locationParentCandidates(all, excluding: nil).count, 4)
        // Cycle in malformed data still terminates.
        let a = Location(id: 10, name: "A", parentID: 11)
        let b = Location(id: 11, name: "B", parentID: 10)
        XCTAssertTrue(locationParentCandidates([a, b], excluding: 10).isEmpty)
    }
}

final class ServerURLEdgeCaseTests: XCTestCase {
    func testLocalHostEdgeCases() {
        XCTAssertTrue(ServerURL.isLocalHost(["100","64","1","2"].joined(separator: ".")))   // Tailscale CGNAT
        XCTAssertTrue(ServerURL.isLocalHost(["100","127","1","2"].joined(separator: ".")))
        XCTAssertFalse(ServerURL.isLocalHost(["100","128","1","2"].joined(separator: ".")))
        XCTAssertTrue(ServerURL.isLocalHost("::ffff:192.168.1.1"))
        XCTAssertFalse(ServerURL.isLocalHost("::ffff:8.8.8.8"))
        XCTAssertTrue(ServerURL.isLocalHost("fe80::1%en0"))
        XCTAssertFalse(ServerURL.isLocalHost(["010","0","0","1"].joined(separator: ".")))   // leading zero
        XCTAssertFalse(ServerURL.isLocalHost("127.1"))
        XCTAssertFalse(ServerURL.isLocalHost("localhost.evil.com"))
        XCTAssertTrue(ServerURL.isLocalHost("pi.local."))
    }

    func testNormalizeRejectsBadPortsAndWhitespace() {
        XCTAssertNil(ServerURL.normalize("https://example.com:99999"))
        XCTAssertNil(ServerURL.normalize("https://example.com:0"))
        XCTAssertNil(ServerURL.normalize("https://exa mple.com"))
        XCTAssertEqual(ServerURL.normalize(["100","64","1","2"].joined(separator: ".") + ":8471")?.absoluteString,
                       "http://" + ["100","64","1","2"].joined(separator: ".") + ":8471")
    }

    func testIsLoopbackStrict() {
        XCTAssertTrue(ServerURL.isLoopback(URL(string: "http://127.0.0.1:8471")!))
        XCTAssertTrue(ServerURL.isLoopback(URL(string: "http://127.5.0.9")!))
        XCTAssertFalse(ServerURL.isLoopback(URL(string: "http://127.evil.com")!))
        XCTAssertFalse(ServerURL.isLoopback(URL(string: "http://" + ["192","168","1","1"].joined(separator: "."))!))
    }
}

final class ChunkJTokenSessionTests: XCTestCase {
    func testKeychainAccountBoundToServer() {
        let a = KeychainStore.account(
            forServer: URL(string: "http://pi.local:8471")!)
        let b = KeychainStore.account(
            forServer: URL(string: "http://other.local:8471")!)
        XCTAssertNotEqual(a, b)
        XCTAssertTrue(a.contains("pi.local"))
    }

    func testLocalSuffixesAllowedForHTTP() {
        for host in ["pi.lan", "pi.home.arpa", "pi.tail1234.ts.net",
                     "100.64.1.2"] {
            XCTAssertNotNil(ServerURL.normalize("http://\(host):8471"), host)
        }
        for host in ["192.0.2.1", "198.18.0.1", "240.0.0.1"] {
            XCTAssertNil(ServerURL.normalize("http://\(host):8471"), host)
        }
    }
}
