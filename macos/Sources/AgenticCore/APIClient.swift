import Foundation

/// Errors surfaced to the user. Server errors keep their stable
/// machine-readable `code` (docs/API.md) alongside the message.
public enum APIError: Error, Equatable {
    case invalidServerURL
    case notConnected
    case http(status: Int, code: String, message: String)
    case transport(String)
    case decoding(String)

    public var userMessage: String {
        switch self {
        case .invalidServerURL:
            return "That server address does not look valid. Use e.g. http://your-server.local:8471"
        case .notConnected:
            return "Not connected to a server yet."
        case .http(let status, let code, let message):
            if status == 401 {
                return "The server rejected the token (401). Check it with `agentic token` on the server."
            }
            if status == 403 {
                return "Not allowed for this token (403): \(message)"
            }
            if status == 409 {
                return "Conflict: \(message)"
            }
            if status == 429 {
                return "Too many failed attempts — the server is rate-limiting this Mac. Wait a minute and try again."
            }
            return "\(message) (\(code), HTTP \(status))"
        case .transport(let detail):
            return "Could not reach the server: \(detail)"
        case .decoding(let detail):
            return "The server sent a response this app could not read: \(detail)"
        }
    }
}

private struct ErrorEnvelope: Decodable {
    struct Body: Decodable {
        var code: String
        var message: String
    }
    var error: Body
}

/// Async client for the agentic REST API (`/api/v1`, bearer token).
/// One instance per (server, token) pair; AppState rebuilds it when
/// the connection settings change. All POST creates send an
/// Idempotency-Key so a retry after a lost response cannot duplicate.
public final class APIClient {
    public let baseURL: URL
    private let token: String
    private let session: URLSession

    public init(baseURL: URL, token: String, session: URLSession = .shared) {
        self.baseURL = baseURL
        self.token = token
        self.session = session
    }

    // MARK: - Request plumbing

    private func url(path: String, query: [URLQueryItem] = []) -> URL {
        var components = URLComponents(
            url: baseURL.appendingPathComponent("api").appendingPathComponent("v1"),
            resolvingAgainstBaseURL: false
        )!
        let suffix = path.hasPrefix("/") ? String(path.dropFirst()) : path
        components.path += "/" + suffix
        if !query.isEmpty { components.queryItems = query }
        return components.url!
    }

    private func request(path: String, method: String = "GET",
                         query: [URLQueryItem] = [], body: Data? = nil,
                         contentType: String? = nil, idempotent: Bool = false) -> URLRequest {
        var request = URLRequest(url: url(path: path, query: query))
        request.httpMethod = method
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let body {
            request.httpBody = body
            request.setValue(contentType ?? "application/json", forHTTPHeaderField: "Content-Type")
        }
        if idempotent {
            request.setValue(UUID().uuidString, forHTTPHeaderField: "Idempotency-Key")
        }
        request.timeoutInterval = 30
        return request
    }

    private func perform(_ request: URLRequest) async throws -> (Data, HTTPURLResponse) {
        let data: Data
        let response: URLResponse
        do {
            (data, response) = try await session.data(for: request)
        } catch {
            throw APIError.transport(error.localizedDescription)
        }
        guard let http = response as? HTTPURLResponse else {
            throw APIError.transport("unexpected response type")
        }
        if (200..<300).contains(http.statusCode) {
            return (data, http)
        }
        if let envelope = try? JSONDecoder().decode(ErrorEnvelope.self, from: data) {
            throw APIError.http(status: http.statusCode, code: envelope.error.code,
                                message: envelope.error.message)
        }
        throw APIError.http(status: http.statusCode, code: "http_\(http.statusCode)",
                            message: HTTPURLResponse.localizedString(forStatusCode: http.statusCode))
    }

    private func get<T: Decodable>(_ path: String, query: [URLQueryItem] = []) async throws -> T {
        let (data, _) = try await perform(request(path: path, query: query))
        return try decode(data)
    }

    private func send<T: Decodable, B: Encodable>(_ path: String, method: String,
                                                   body: B, idempotent: Bool = false) async throws -> T {
        let data = try encode(body)
        let (responseData, _) = try await perform(
            request(path: path, method: method, body: data, idempotent: idempotent))
        return try decode(responseData)
    }

    private func sendNoContent<B: Encodable>(_ path: String, method: String, body: B? = nil) async throws {
        var bodyData: Data?
        if let body { bodyData = try encode(body) }
        _ = try await perform(request(path: path, method: method, body: bodyData))
    }

    private func encode<B: Encodable>(_ body: B) throws -> Data {
        do {
            return try JSONEncoder().encode(body)
        } catch {
            throw APIError.decoding("could not encode request: \(error.localizedDescription)")
        }
    }

    private func decode<T: Decodable>(_ data: Data) throws -> T {
        do {
            return try JSONDecoder().decode(T.self, from: data)
        } catch {
            throw APIError.decoding(error.localizedDescription)
        }
    }

    // MARK: - Connection

    /// Unauthenticated liveness check (GET /health).
    public func health() async throws -> Bool {
        struct Health: Decodable { var status: String }
        var request = URLRequest(url: url(path: "health"))
        request.timeoutInterval = 10
        let (data, _) = try await perform(request)
        return (try decode(data) as Health).status == "ok"
    }

    /// Who this token belongs to (admin or household member/readonly).
    public func me() async throws -> Me {
        try await get("me")
    }

    public func backupStatus() async throws -> BackupStatus {
        try await get("backup-status")
    }

    public func householdUsers() async throws -> [HouseholdUser] {
        let response: HouseholdUsersResponse = try await get("household/users")
        return response.users
    }

    // MARK: - Items

    public struct ItemQuery {
        public var search: String = ""
        public var categoryID: Int64?
        public var locationID: Int64?
        public var tag: String?
        public var loaned: Bool?
        public var sort: String = "title" // title | created | updated
        public var limit: Int = 100
        public var offset: Int = 0
        public init() {}

        public func queryItems() -> [URLQueryItem] {
            var items: [URLQueryItem] = []
            let q = search.trimmingCharacters(in: .whitespaces)
            if !q.isEmpty { items.append(URLQueryItem(name: "q", value: q)) }
            if let categoryID { items.append(URLQueryItem(name: "category_id", value: String(categoryID))) }
            if let locationID { items.append(URLQueryItem(name: "location_id", value: String(locationID))) }
            if let tag, !tag.isEmpty { items.append(URLQueryItem(name: "tag", value: tag)) }
            if let loaned { items.append(URLQueryItem(name: "loaned", value: loaned ? "true" : "false")) }
            items.append(URLQueryItem(name: "sort", value: sort))
            items.append(URLQueryItem(name: "limit", value: String(limit)))
            items.append(URLQueryItem(name: "offset", value: String(offset)))
            return items
        }
    }

    public func items(query: ItemQuery) async throws -> ItemPage {
        try await get("items", query: query.queryItems())
    }

    public func item(id: Int64) async throws -> Item {
        try await get("items/\(id)")
    }

    public func createItem(_ input: ItemInput) async throws -> Item {
        try await send("items", method: "POST", body: input, idempotent: true)
    }

    public func updateItem(id: Int64, _ input: ItemInput) async throws -> Item {
        try await send("items/\(id)", method: "PUT", body: input)
    }

    public func deleteItem(id: Int64) async throws {
        try await sendNoContent("items/\(id)", method: "DELETE", body: Optional<String>.none)
    }

    // MARK: - Photos

    /// Raw image bytes. Photos need the bearer header, so AsyncImage
    /// cannot be used directly; the app fetches and caches NSImages.
    public func photoData(id: Int64) async throws -> Data {
        let (data, _) = try await perform(request(path: "photos/\(id)"))
        return data
    }

    public func uploadPhoto(itemID: Int64, data: Data, filename: String, mimeType: String) async throws -> Photo {
        let boundary = "agentic-\(UUID().uuidString)"
        var body = Data()
        body.append(Data("--\(boundary)\r\n".utf8))
        // Filename is user-controlled; strip quotes/CR/LF so it cannot
        // break out of the multipart header.
        let safeName = filename
            .replacingOccurrences(of: "\"", with: "")
            .replacingOccurrences(of: "\r", with: "")
            .replacingOccurrences(of: "\n", with: "")
        body.append(Data("Content-Disposition: form-data; name=\"file\"; filename=\"\(safeName)\"\r\n".utf8))
        body.append(Data("Content-Type: \(mimeType)\r\n\r\n".utf8))
        body.append(data)
        body.append(Data("\r\n--\(boundary)--\r\n".utf8))
        let request = request(path: "items/\(itemID)/photos", method: "POST", body: body,
                              contentType: "multipart/form-data; boundary=\(boundary)",
                              idempotent: true)
        let (responseData, _) = try await perform(request)
        return try decode(responseData)
    }

    public func deletePhoto(id: Int64) async throws {
        try await sendNoContent("photos/\(id)", method: "DELETE", body: Optional<String>.none)
    }

    // MARK: - Categories / locations / tags

    public func categories() async throws -> [ItemCategory] {
        try await get("categories")
    }

    public func createCategory(_ input: CategoryInput) async throws -> ItemCategory {
        try await send("categories", method: "POST", body: input, idempotent: true)
    }

    public func updateCategory(id: Int64, _ input: CategoryInput) async throws -> ItemCategory {
        try await send("categories/\(id)", method: "PUT", body: input)
    }

    public func deleteCategory(id: Int64, force: Bool = false) async throws {
        let query = force ? [URLQueryItem(name: "force", value: "true")] : []
        _ = try await perform(request(path: "categories/\(id)", method: "DELETE", query: query))
    }

    public func locations() async throws -> [Location] {
        try await get("locations")
    }

    public func createLocation(_ input: LocationInput) async throws -> Location {
        try await send("locations", method: "POST", body: input, idempotent: true)
    }

    public func updateLocation(id: Int64, _ input: LocationInput) async throws -> Location {
        try await send("locations/\(id)", method: "PUT", body: input)
    }

    public func deleteLocation(id: Int64, force: Bool = false) async throws {
        let query = force ? [URLQueryItem(name: "force", value: "true")] : []
        _ = try await perform(request(path: "locations/\(id)", method: "DELETE", query: query))
    }

    public func tags() async throws -> [Tag] {
        try await get("tags")
    }

    public func deleteTag(id: Int64) async throws {
        try await sendNoContent("tags/\(id)", method: "DELETE", body: Optional<String>.none)
    }

    // MARK: - Loans

    public func loans(active: Bool? = nil, limit: Int = 200, offset: Int = 0) async throws -> [Loan] {
        var query: [URLQueryItem] = [
            URLQueryItem(name: "limit", value: String(limit)),
            URLQueryItem(name: "offset", value: String(offset)),
        ]
        if let active {
            query.append(URLQueryItem(name: "active", value: active ? "true" : "false"))
        }
        return try await get("loans", query: query)
    }

    public func loanItem(itemID: Int64, _ input: LoanInput) async throws -> Loan {
        try await send("items/\(itemID)/loan", method: "POST", body: input, idempotent: true)
    }

    public func returnLoan(id: Int64) async throws -> Loan {
        let (data, _) = try await perform(request(path: "loans/\(id)/return", method: "POST"))
        return try decode(data)
    }

    // MARK: - Stats / export

    public func stats() async throws -> Stats {
        try await get("stats")
    }

    /// Admin-only export download (JSON or CSV bytes for a save panel).
    public func exportData(format: String) async throws -> Data {
        let (data, _) = try await perform(
            request(path: "export", query: [URLQueryItem(name: "format", value: format)]))
        return data
    }
}
