import XCTest
@testable import AgenticCore

final class ChunkQTests: XCTestCase {
    func testLocalHostStrictSuffixAndIPv6() {
        XCTAssertTrue(ServerURL.isLocalHost("pi.lan"))
        XCTAssertTrue(ServerURL.isLocalHost("pi.home.arpa"))
        XCTAssertTrue(ServerURL.isLocalHost("pi.tail1234.ts.net"))
        XCTAssertTrue(ServerURL.isLocalHost(["100","64","1","2"].joined(separator: ".")))
        XCTAssertTrue(ServerURL.isLocalHost(["fd00","","1"].joined(separator: ":")))
        XCTAssertTrue(ServerURL.isLocalHost("0:0:0:0:0:0:0:1"))
        XCTAssertTrue(ServerURL.isLocalHost(["","","ffff","7f00","1"].joined(separator: ":")))
        XCTAssertFalse(ServerURL.isLocalHost(".local"))
        XCTAssertFalse(ServerURL.isLocalHost("pi..local"))
        XCTAssertFalse(ServerURL.isLocalHost("fd00:zzzz"))
        XCTAssertFalse(ServerURL.isLocalHost("fe80:gggg::1"))
        XCTAssertFalse(ServerURL.isLocalHost("1:2:3:4:5:6:7:8:9"))
        XCTAssertFalse(ServerURL.isLocalHost(["","","ffff",["8","8","8","8"].joined(separator: ".")].joined(separator: ":")))
        XCTAssertFalse(ServerURL.isLocalHost(["100","128","1","2"].joined(separator: ".")))
    }

    func testClientRefusesCleartextPublicHost() async {
        // The client holds the token: policy is enforced at request
        // construction, not only by ServerURL.normalize, and no
        // network is touched for a refused URL.
        let client = APIClient(
            baseURL: URL(string: "http://example.com:8471")!,
            token: "tok")
        do {
            _ = try await client.me()
            XCTFail("expected invalidServerURL")
        } catch let error as APIError {
            XCTAssertEqual(error, .invalidServerURL)
        } catch {
            XCTFail("unexpected error \(error)")
        }
        let credentialed = APIClient(
            baseURL: URL(string: "https://user:pass@example.com")!,
            token: "tok")
        do {
            _ = try await credentialed.health()
            XCTFail("expected invalidServerURL")
        } catch let error as APIError {
            XCTAssertEqual(error, .invalidServerURL)
        } catch {
            XCTFail("unexpected error \(error)")
        }
    }

    func testModelStringsBounded() throws {
        let long = String(repeating: "x", count: 5000)
        let category = try JSONDecoder().decode(
            ItemCategory.self,
            from: Data("{\"id\":1,\"name\":\"\(long)\"}".utf8))
        XCTAssertEqual(category.name.count, 1000)
        let bucket = try JSONDecoder().decode(
            StatsBucket.self,
            from: Data("{\"name\":\"\(long)\",\"count\":-3}".utf8))
        XCTAssertEqual(bucket.name.count, 500)
        XCTAssertEqual(bucket.count, 0)
    }

    func testOverLongTagKeptAboveEditorCap() throws {
        // Cap is above the editor's 100-char limit so saving is
        // refused there instead of silently truncating the tag.
        let tag = String(repeating: "t", count: 150)
        let item = try JSONDecoder().decode(
            Item.self,
            from: Data("{\"id\":1,\"tags\":[\"\(tag)\"]}".utf8))
        XCTAssertEqual(item.tags.first?.count, 150)
    }

    func testHouseholdTokenTooLongRefusedNotTruncated() {
        let long = String(repeating: "t", count: 600)
        XCTAssertThrowsError(try JSONDecoder().decode(
            HouseholdTokenResponse.self,
            from: Data("{\"id\":1,\"token\":\"\(long)\"}".utf8)))
    }

    func testPageReceivedCountDefaultsAndClamps() {
        let page = ItemPage(items: [], total: 5, receivedCount: 3)
        XCTAssertEqual(page.receivedCount, 3)
        let loanPage = LoanPage(loans: [], receivedCount: 0)
        XCTAssertEqual(loanPage.receivedCount, 0)
    }
}
