import XCTest
@testable import AgenticCore

final class ChunkMTests: XCTestCase {
    func testHouseholdUserRevokedAndTokenDecode() throws {
        let json = #"{"id":7,"name":"Ada","role":"readonly","revoked":true,"token":"shown-once","created_at":"2026-01-01T00:00:00Z"}"#
        let user = try JSONDecoder().decode(
            HouseholdUser.self, from: Data(json.utf8))
        XCTAssertTrue(user.revoked)
        XCTAssertEqual(user.token, "shown-once")
    }

    func testHouseholdInputEncodingOmitsRevokedWhenNil() throws {
        let data = try JSONEncoder().encode(
            HouseholdUserInput(name: "Ada", role: "member"))
        let object = try XCTUnwrap(
            JSONSerialization.jsonObject(with: data) as? [String: Any])
        XCTAssertNil(object["revoked"])
        XCTAssertEqual(object["role"] as? String, "member")
    }

    func testItemOverTagMaxRefusedNotTruncated() {
        let tags = (0..<51).map { "\"t\($0)\"" }.joined(separator: ",")
        let json = "{\"id\":1,\"title\":\"x\",\"tags\":[\(tags)]}"
        XCTAssertThrowsError(try JSONDecoder().decode(
            Item.self, from: Data(json.utf8)))
    }

    func testDeepLocationChainPathCapped() {
        let locations = (1...5000).reversed().map {
            Location(id: Int64($0), name: "L\($0)",
                     parentID: $0 > 1 ? Int64($0 - 1) : nil)
        }
        let paths = locationPaths(for: locations)
        XCTAssertTrue(paths[5000]?.hasSuffix("L5000") ?? false)
        XCTAssertLessThanOrEqual(paths[5000]?.count ?? .max, 1000)
    }
}
