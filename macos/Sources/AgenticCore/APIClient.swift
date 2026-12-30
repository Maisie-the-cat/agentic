import Foundation

/// Errors surfaced to the user. Server errors keep their stable
/// machine-readable `code` (docs/API.md) alongside the message.
/// Cancellation is its own case: a superseded search/refresh being
/// cancelled must never be shown as "could not reach the server".
public enum APIError: Error, Equatable {
    case invalidServerURL
    case notConnected
    case cancelled
    case responseTooLarge(limitBytes: Int)
    case tooManyResults(limit: Int)
    case http(status: Int, code: String, message: String)
    case transport(String)
    case decoding(String)

    public var userMessage: String {
        switch self {
        case .invalidServerURL:
            return "That server address does not look valid. Use e.g. http://your-server.local:8471"
        case .notConnected:
            return "Not connected to a server yet."
        case .cancelled:
            return "The request was cancelled."
        case .responseTooLarge(let limitBytes):
            return "The server sent a response larger than this app will accept "
                + "(\(limitBytes / (1024 * 1024)) MiB limit). Nothing was loaded from it."
        case .tooManyResults(let limit):
            return "The server returned more than \(limit) records in one response, "
                + "so the list would be incomplete. Nothing was loaded from it."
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

    /// True for every flavour of cancellation (ours, Swift task
    /// cancellation, URLSession's), so callers can stay silent.
    public var isCancellation: Bool {
        self == .cancelled
    }

    public static func isCancellation(_ error: Error) -> Bool {
        if let apiError = error as? APIError { return apiError.isCancellation }
        if error is CancellationError { return true }
        if let urlError = error as? URLError, urlError.code == .cancelled { return true }
        return Task.isCancelled
    }
}

/// Hard caps on what this client will buffer from a server, however
/// malformed or hostile. JSON gets generous headroom over the
/// server's own limits (100k reference rows, 500-item pages); photos
/// match the server's 10 MiB upload cap; export is the one legitimately
/// large download and is capped well above a 100k-row inventory.
public enum APILimits {
    public static let jsonBytes = 32 << 20
    public static let photoBytes = 10 << 20
    public static let exportBytes = 128 << 20
    public static let errorBytes = 64 << 10
    public static let healthBytes = 64 << 10
    /// Server-side list maxima (categories/locations/tags are
    /// `LIMIT 100000` server-side; there is no paging for them).
    public static let referenceListCount = 100_000
    public static let statsBucketCount = 200_000
}

/// Accumulates a response body up to a hard cap. Pure value type so
/// the cap logic is unit-testable without a network.
public struct BoundedDataAccumulator: Equatable {
    public let limit: Int
    public private(set) var data = Data()
    public private(set) var overflowed = false

    public init(limit: Int) {
        self.limit = max(0, limit)
    }

    /// Append a chunk. Returns false once the cap is exceeded; the
    /// stored data is truncated at the cap and never grows past it,
    /// so a hostile server cannot exhaust memory chunk by chunk.
    @discardableResult
    public mutating func append(_ chunk: Data) -> Bool {
        if overflowed { return false }
        let remaining = limit - data.count
        if chunk.count <= remaining {
            data.append(chunk)
            return true
        }
        if remaining > 0 {
            data.append(chunk.prefix(remaining))
        }
        overflowed = true
        return false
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
///
/// Every response is downloaded through a delegate that enforces a
/// byte cap while streaming (never `session.data(for:)`, which
/// buffers an unbounded body before anyone can check its size),
/// refuses cross-origin redirects (the bearer token must not follow
/// a redirect to another host), and maps cancellation to
/// `APIError.cancelled`.
public final class APIClient {
    public let baseURL: URL
    private let token: String
    private let session: URLSession

    /// Ephemeral (nothing cached to disk — responses carry private
    /// inventory data), bounded connection fan-out, and a resource
    /// timeout so a server dripping bytes slowly cannot hang a
    /// request forever under the byte cap.
    static func makeDefaultSession() -> URLSession {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.timeoutIntervalForRequest = 30
        configuration.timeoutIntervalForResource = 300
        configuration.httpMaximumConnectionsPerHost = 6
        configuration.requestCachePolicy = .reloadIgnoringLocalCacheData
        return URLSession(configuration: configuration)
    }

    // `session` is optional rather than defaulted to
    // `makeDefaultSession()`: a public initializer's default
    // argument cannot rely on an internal helper.
    public init(baseURL: URL, token: String,
                session: URLSession? = nil) {
        self.baseURL = baseURL
        self.token = token
        self.session = session ?? APIClient.makeDefaultSession()
    }

    /// Cancel every in-flight request. Called when the session is
    /// disconnected/replaced so a mutation queued against the old
    /// server does not land after the user has left it. The client
    /// is discarded afterwards (the session is invalidated).
    public func cancelAllRequests() {
        session.invalidateAndCancel()
    }

    // MARK: - Request plumbing

    private func url(path: String, query: [URLQueryItem] = []) throws -> URL {
        // Enforce the cleartext policy here, not only in
        // ServerURL.normalize: this client holds the bearer token,
        // so no construction path may send it over plain HTTP to a
        // public host (or to a URL carrying credentials), whatever
        // the caller passed in. Local/LAN/Tailscale HTTP and public
        // HTTPS are the only shapes allowed.
        guard let scheme = baseURL.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = baseURL.host, !host.isEmpty,
              baseURL.user == nil, baseURL.password == nil,
              scheme == "https" || ServerURL.isLocalHost(host),
              baseURL.port.map({ (1...65535).contains($0) }) ?? true else {
            throw APIError.invalidServerURL
        }
        guard var components = URLComponents(
            url: baseURL.appendingPathComponent("api").appendingPathComponent("v1"),
            resolvingAgainstBaseURL: false
        ) else {
            throw APIError.invalidServerURL
        }
        let suffix = path.hasPrefix("/") ? String(path.dropFirst()) : path
        components.path += "/" + suffix
        if !query.isEmpty { components.queryItems = query }
        guard let url = components.url else {
            throw APIError.invalidServerURL
        }
        return url
    }

    private func request(path: String, method: String = "GET",
                         query: [URLQueryItem] = [], body: Data? = nil,
                         contentType: String? = nil,
                         idempotencyKey: String? = nil) throws -> URLRequest {
        var request = URLRequest(url: try url(path: path, query: query))
        request.httpMethod = method
        request.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        if let body {
            request.httpBody = body
            request.setValue(contentType ?? "application/json", forHTTPHeaderField: "Content-Type")
        }
        if let idempotencyKey {
            request.setValue(idempotencyKey, forHTTPHeaderField: "Idempotency-Key")
        }
        request.timeoutInterval = 30
        return request
    }

    private func perform(_ request: URLRequest,
                         limit: Int = APILimits.jsonBytes) async throws -> (Data, HTTPURLResponse) {
        if Task.isCancelled { throw APIError.cancelled }
        let delegate = BoundedDownloadDelegate(limit: limit)
        let task = session.dataTask(with: request)
        task.delegate = delegate
        let result: BoundedDownloadDelegate.Result
        do {
            result = try await withTaskCancellationHandler {
                try await withCheckedThrowingContinuation {
                    (continuation: CheckedContinuation<
                        BoundedDownloadDelegate.Result, Error>) in
                    delegate.start(task: task, continuation: continuation)
                }
            } onCancel: {
                delegate.cancel()
            }
        } catch let error as APIError {
            throw error
        } catch {
            if APIError.isCancellation(error) { throw APIError.cancelled }
            throw APIError.transport(error.localizedDescription)
        }
        if Task.isCancelled { throw APIError.cancelled }
        let http = result.response
        if (200..<300).contains(http.statusCode) {
            return (result.data, http)
        }
        // Error bodies are capped much lower while streaming; an
        // oversized one still reports the HTTP status, just without
        // the server's envelope.
        if !result.truncated,
           let envelope = try? JSONDecoder().decode(ErrorEnvelope.self, from: result.data) {
            throw APIError.http(status: http.statusCode,
                                code: String(envelope.error.code.prefix(100)),
                                message: String(envelope.error.message.prefix(500)))
        }
        throw APIError.http(status: http.statusCode, code: "http_\(http.statusCode)",
                            message: HTTPURLResponse.localizedString(forStatusCode: http.statusCode))
    }

    private func get<T: Decodable>(_ path: String,
                                   query: [URLQueryItem] = []) async throws -> T {
        let (data, _) = try await perform(try request(path: path, query: query))
        return try decode(data)
    }

    private func send<T: Decodable, B: Encodable>(_ path: String, method: String,
                                                   body: B,
                                                   idempotencyKey: String? = nil) async throws -> T {
        let data = try encode(body)
        let (responseData, _) = try await perform(
            try request(path: path, method: method, body: data,
                        idempotencyKey: idempotencyKey))
        return try decode(responseData)
    }

    private func sendNoContent<B: Encodable>(_ path: String, method: String,
                                             body: B? = nil) async throws {
        var bodyData: Data?
        if let body { bodyData = try encode(body) }
        _ = try await perform(try request(path: path, method: method, body: bodyData))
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

    /// De-duplicate by ID (first wins) and enforce a count cap, so a
    /// malformed server cannot hand SwiftUI duplicate identities or
    /// an unbounded list. Exceeding the cap is an error, never a
    /// silent truncation.
    private func validatedList<T: Identifiable>(_ list: [T],
                                                limit: Int) throws -> [T]
        where T.ID == Int64 {
        guard list.count <= limit else {
            throw APIError.tooManyResults(limit: limit)
        }
        var seen = Set<Int64>()
        return list.filter { seen.insert($0.id).inserted }
    }

    // MARK: - Connection

    /// Unauthenticated liveness check (GET /health).
    public func health() async throws -> Bool {
        struct Health: Decodable { var status: String }
        var request = URLRequest(url: try url(path: "health"))
        request.timeoutInterval = 10
        let (data, _) = try await perform(request, limit: APILimits.healthBytes)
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
        return try validatedList(response.users, limit: APILimits.referenceListCount)
    }

    private func householdInput(name: String, role: String,
                                revoked: Bool? = nil) throws -> HouseholdUserInput {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed.count <= 200,
              role == "member" || role == "readonly" else {
            throw APIError.http(status: 400, code: "validation",
                                message: "Enter a household user name and a member/readonly role.")
        }
        return HouseholdUserInput(name: trimmed, role: role, revoked: revoked)
    }

    public func createHouseholdUser(name: String, role: String,
                                    idempotencyKey: String = UUID().uuidString) async throws -> HouseholdUser {
        try await send("household/users", method: "POST",
                       body: try householdInput(name: name, role: role),
                       idempotencyKey: idempotencyKey)
    }

    public func updateHouseholdUser(id: Int64, name: String, role: String,
                                    revoked: Bool) async throws -> HouseholdUser {
        try await send("household/users/\(id)", method: "PUT",
                       body: try householdInput(name: name, role: role,
                                                revoked: revoked))
    }

    public func rotateHouseholdToken(id: Int64) async throws -> HouseholdTokenResponse {
        let (data, _) = try await perform(
            try request(path: "household/users/\(id)/token", method: "POST"))
        let response: HouseholdTokenResponse = try decode(data)
        guard !response.token.isEmpty else {
            throw APIError.decoding("server did not return a new token")
        }
        return response
    }

    public func deleteHouseholdUser(id: Int64) async throws {
        try await sendNoContent("household/users/\(id)", method: "DELETE",
                                body: Optional<String>.none)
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

        /// Server clamps limit to 500 and offset to 1,000,000;
        /// clamp here too so the caller's page arithmetic matches
        /// what was actually requested.
        public var clampedLimit: Int { min(max(limit, 1), 500) }
        public var clampedOffset: Int { min(max(offset, 0), 1_000_000) }

        public func queryItems() -> [URLQueryItem] {
            var items: [URLQueryItem] = []
            let q = search.trimmingCharacters(in: .whitespaces)
            if !q.isEmpty { items.append(URLQueryItem(name: "q", value: q)) }
            if let categoryID { items.append(URLQueryItem(name: "category_id", value: String(categoryID))) }
            if let locationID { items.append(URLQueryItem(name: "location_id", value: String(locationID))) }
            if let tag, !tag.isEmpty { items.append(URLQueryItem(name: "tag", value: tag)) }
            if let loaned { items.append(URLQueryItem(name: "loaned", value: loaned ? "true" : "false")) }
            let safeSort = ["title", "created", "updated"].contains(sort) ? sort : "title"
            items.append(URLQueryItem(name: "sort", value: safeSort))
            items.append(URLQueryItem(name: "limit", value: String(clampedLimit)))
            items.append(URLQueryItem(name: "offset", value: String(clampedOffset)))
            return items
        }
    }

    public func items(query: ItemQuery) async throws -> ItemPage {
        let page: ItemPage = try await get("items", query: query.queryItems())
        guard page.items.count <= query.clampedLimit else {
            throw APIError.tooManyResults(limit: query.clampedLimit)
        }
        guard page.total <= 10_000_000 else {
            throw APIError.tooManyResults(limit: 10_000_000)
        }
        return ItemPage(items: try validatedList(page.items, limit: query.clampedLimit),
                        total: page.total, receivedCount: page.items.count)
    }

    public func item(id: Int64) async throws -> Item {
        try await get("items/\(id)")
    }

    public func createItem(_ input: ItemInput,
                           idempotencyKey: String = UUID().uuidString) async throws -> Item {
        try await send("items", method: "POST", body: input,
                       idempotencyKey: idempotencyKey)
    }

    public func updateItem(id: Int64, _ input: ItemInput) async throws -> Item {
        try await send("items/\(id)", method: "PUT", body: input)
    }

    public func deleteItem(id: Int64) async throws {
        try await sendNoContent("items/\(id)", method: "DELETE", body: Optional<String>.none)
    }

    // MARK: - Photos

    /// Raw image bytes, capped at the server's 10 MiB photo maximum
    /// while streaming. Photos need the bearer token, so AsyncImage
    /// cannot be used directly; the app fetches and caches NSImages.
    public func photoData(id: Int64) async throws -> Data {
        let (data, _) = try await perform(try request(path: "photos/\(id)"),
                                          limit: APILimits.photoBytes)
        return data
    }

    public func uploadPhoto(itemID: Int64, data: Data, filename: String,
                            mimeType: String,
                            idempotencyKey: String = UUID().uuidString) async throws -> Photo {
        guard !data.isEmpty, data.count <= APILimits.photoBytes else {
            throw APIError.responseTooLarge(limitBytes: APILimits.photoBytes)
        }
        let boundary = "agentic-\(UUID().uuidString)"
        var body = Data()
        body.reserveCapacity(data.count + 256)
        body.append(Data("--\(boundary)\r\n".utf8))
        // Filename/MIME are user-controlled; strip quotes, CR/LF and
        // path separators so neither can break out of the multipart
        // header, and bound their length.
        let safeName = String(filename
            .components(separatedBy: CharacterSet(charactersIn: "\"\r\n/\\"))
            .joined()
            .prefix(255))
        let safeMime = String(mimeType
            .components(separatedBy: CharacterSet(charactersIn: "\"\r\n;"))
            .joined()
            .prefix(127))
        body.append(Data("Content-Disposition: form-data; name=\"file\"; filename=\"\(safeName.isEmpty ? "photo" : safeName)\"\r\n".utf8))
        body.append(Data("Content-Type: \(safeMime.isEmpty ? "application/octet-stream" : safeMime)\r\n\r\n".utf8))
        body.append(data)
        body.append(Data("\r\n--\(boundary)--\r\n".utf8))
        let request = try request(path: "items/\(itemID)/photos", method: "POST", body: body,
                                  contentType: "multipart/form-data; boundary=\(boundary)",
                                  idempotencyKey: idempotencyKey)
        let (responseData, _) = try await perform(request)
        return try decode(responseData)
    }

    public func deletePhoto(id: Int64) async throws {
        try await sendNoContent("photos/\(id)", method: "DELETE", body: Optional<String>.none)
    }

    // MARK: - Categories / locations / tags

    public func categories() async throws -> [ItemCategory] {
        let list: [ItemCategory] = try await get("categories")
        return try validatedList(list, limit: APILimits.referenceListCount)
    }

    public func createCategory(_ input: CategoryInput,
                               idempotencyKey: String = UUID().uuidString) async throws -> ItemCategory {
        try await send("categories", method: "POST", body: input,
                       idempotencyKey: idempotencyKey)
    }

    public func updateCategory(id: Int64, _ input: CategoryInput) async throws -> ItemCategory {
        try await send("categories/\(id)", method: "PUT", body: input)
    }

    public func deleteCategory(id: Int64, force: Bool = false) async throws {
        let query = force ? [URLQueryItem(name: "force", value: "true")] : []
        _ = try await perform(try request(path: "categories/\(id)",
                                          method: "DELETE", query: query))
    }

    public func locations() async throws -> [Location] {
        let list: [Location] = try await get("locations")
        return try validatedList(list, limit: APILimits.referenceListCount)
    }

    public func createLocation(_ input: LocationInput,
                               idempotencyKey: String = UUID().uuidString) async throws -> Location {
        try await send("locations", method: "POST", body: input,
                       idempotencyKey: idempotencyKey)
    }

    public func updateLocation(id: Int64, _ input: LocationInput) async throws -> Location {
        try await send("locations/\(id)", method: "PUT", body: input)
    }

    public func deleteLocation(id: Int64, force: Bool = false) async throws {
        let query = force ? [URLQueryItem(name: "force", value: "true")] : []
        _ = try await perform(try request(path: "locations/\(id)",
                                          method: "DELETE", query: query))
    }

    public func tags() async throws -> [Tag] {
        let list: [Tag] = try await get("tags")
        return try validatedList(list, limit: APILimits.referenceListCount)
    }

    public func deleteTag(id: Int64) async throws {
        try await sendNoContent("tags/\(id)", method: "DELETE", body: Optional<String>.none)
    }

    // MARK: - Loans

    public func loans(active: Bool? = nil, limit: Int = 200,
                      offset: Int = 0) async throws -> LoanPage {
        let clampedLimit = min(max(limit, 1), 1000)
        let clampedOffset = min(max(offset, 0), 1_000_000)
        var query: [URLQueryItem] = [
            URLQueryItem(name: "limit", value: String(clampedLimit)),
            URLQueryItem(name: "offset", value: String(clampedOffset)),
        ]
        if let active {
            query.append(URLQueryItem(name: "active", value: active ? "true" : "false"))
        }
        let page: [Loan] = try await get("loans", query: query)
        guard page.count <= clampedLimit else {
            throw APIError.tooManyResults(limit: clampedLimit)
        }
        return LoanPage(loans: try validatedList(page, limit: clampedLimit),
                        receivedCount: page.count)
    }

    public func loanItem(itemID: Int64, _ input: LoanInput,
                         idempotencyKey: String = UUID().uuidString) async throws -> Loan {
        try await send("items/\(itemID)/loan", method: "POST", body: input,
                       idempotencyKey: idempotencyKey)
    }

    public func returnLoan(id: Int64) async throws -> Loan {
        let (data, _) = try await perform(try request(path: "loans/\(id)/return",
                                                      method: "POST"))
        return try decode(data)
    }

    // MARK: - Stats / export

    public func stats() async throws -> Stats {
        let stats: Stats = try await get("stats")
        let bucketCount = stats.byCategory.count + stats.byLocation.count
            + stats.byTag.count + stats.byFormat.count + stats.byPlatform.count
            + stats.byCondition.count + stats.byPurchaseYear.count
            + stats.topCreators.count + stats.addedByMonth.count
        guard bucketCount <= APILimits.statsBucketCount else {
            throw APIError.tooManyResults(limit: APILimits.statsBucketCount)
        }
        // Per-list cap too: one list of 200,000 buckets is a
        // rendering/memory problem even under the total cap, and
        // silently showing the first 50 would misrepresent it.
        let lists = [stats.byCategory, stats.byLocation, stats.byTag,
                     stats.byFormat, stats.byPlatform, stats.byCondition,
                     stats.byPurchaseYear, stats.topCreators,
                     stats.addedByMonth]
        guard lists.allSatisfy({ $0.count <= 20_000 }) else {
            throw APIError.tooManyResults(limit: 20_000)
        }
        return stats
    }

    /// Admin-only export download (JSON or CSV bytes for a save
    /// panel), capped while streaming.
    public func exportData(format: String) async throws -> Data {
        let safeFormat = format == "csv" ? "csv" : "json"
        let (data, _) = try await perform(
            try request(path: "export",
                        query: [URLQueryItem(name: "format", value: safeFormat)]),
            limit: APILimits.exportBytes)
        return data
    }

    /// Same scheme/host/port (default ports normalised). Redirects
    /// are only followed within the origin the user connected to.
    static func isSameOrigin(_ lhs: URL, _ rhs: URL) -> Bool {
        func origin(_ url: URL) -> (String, String, Int)? {
            guard let scheme = url.scheme?.lowercased(),
                  let host = url.host?.lowercased() else { return nil }
            let port = url.port ?? (scheme == "https" ? 443 : 80)
            return (scheme, host, port)
        }
        guard let left = origin(lhs), let right = origin(rhs) else { return false }
        return left == right
    }
}

/// Streaming download delegate enforcing a byte cap, a redirect
/// policy and exactly-once continuation resumption. All mutable
/// state is guarded by one lock; URLSession calls delegate methods
/// on its own queue and cancellation can arrive from any thread.
private final class BoundedDownloadDelegate: NSObject, URLSessionDataDelegate,
    @unchecked Sendable {
    struct Result {
        var data: Data
        var response: HTTPURLResponse
        var truncated: Bool
    }

    private let limit: Int
    private let lock = NSLock()
    private var accumulator: BoundedDataAccumulator
    private var response: HTTPURLResponse?
    private var continuation: CheckedContinuation<Result, Error>?
    private var task: URLSessionDataTask?
    private var finished = false
    private var cancelled = false
    private var tooLarge = false
    private var redirectCount = 0

    init(limit: Int) {
        self.limit = limit
        self.accumulator = BoundedDataAccumulator(limit: limit)
    }

    func start(task: URLSessionDataTask,
               continuation: CheckedContinuation<Result, Error>) {
        lock.lock()
        self.task = task
        self.continuation = continuation
        let alreadyCancelled = cancelled
        lock.unlock()
        // Always resume first: cancelling a never-resumed task is
        // not guaranteed to deliver didCompleteWithError, which
        // would hang the continuation.
        task.resume()
        if alreadyCancelled {
            task.cancel()
        }
    }

    func cancel() {
        lock.lock()
        cancelled = true
        let task = self.task
        lock.unlock()
        task?.cancel()
    }

    private func finish(with result: Swift.Result<Result, Error>) {
        lock.lock()
        guard !finished else {
            lock.unlock()
            return
        }
        finished = true
        let continuation = self.continuation
        self.continuation = nil
        lock.unlock()
        continuation?.resume(with: result)
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask,
                    didReceive response: URLResponse,
                    completionHandler: @escaping (URLSession.ResponseDisposition) -> Void) {
        guard let http = response as? HTTPURLResponse else {
            finish(with: .failure(APIError.transport("unexpected response type")))
            completionHandler(.cancel)
            return
        }
        let isSuccess = (200..<300).contains(http.statusCode)
        // Error envelopes are small; cap them hard so an error page
        // cannot stream unbounded either.
        let effectiveLimit = isSuccess ? limit : min(limit, APILimits.errorBytes)
        lock.lock()
        self.response = http
        accumulator = BoundedDataAccumulator(limit: effectiveLimit)
        lock.unlock()
        if http.expectedContentLength > Int64(effectiveLimit) {
            if isSuccess {
                lock.lock()
                tooLarge = true
                lock.unlock()
                finish(with: .failure(APIError.responseTooLarge(limitBytes: limit)))
            } else {
                // Still report the HTTP status: synthesise the result
                // with an empty, truncated body.
                finish(with: .success(Result(data: Data(), response: http,
                                             truncated: true)))
            }
            completionHandler(.cancel)
            return
        }
        completionHandler(.allow)
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask,
                    didReceive data: Data) {
        lock.lock()
        let accepted = accumulator.append(data)
        let isSuccess = response.map { (200..<300).contains($0.statusCode) } ?? false
        if !accepted, isSuccess { tooLarge = true }
        lock.unlock()
        if !accepted {
            // Cap exceeded mid-stream: stop the download now rather
            // than buffering (or even receiving) the rest.
            dataTask.cancel()
        }
    }

    func urlSession(_ session: URLSession, task: URLSessionTask,
                    willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest,
                    completionHandler: @escaping (URLRequest?) -> Void) {
        lock.lock()
        redirectCount += 1
        let count = redirectCount
        lock.unlock()
        guard count <= 5,
              let original = task.originalRequest?.url,
              let target = request.url,
              APIClient.isSameOrigin(original, target) else {
            // Refuse: the redirect response itself is delivered as
            // the final response and surfaces as an HTTP error.
            completionHandler(nil)
            return
        }
        completionHandler(request)
    }

    func urlSession(_ session: URLSession, task: URLSessionTask,
                    didCompleteWithError error: Error?) {
        lock.lock()
        let wasCancelled = cancelled
        let wasTooLarge = tooLarge
        let overflowed = accumulator.overflowed
        let data = accumulator.data
        let http = response
        lock.unlock()

        if wasTooLarge {
            finish(with: .failure(APIError.responseTooLarge(limitBytes: limit)))
            return
        }
        if let error {
            if wasCancelled || APIError.isCancellation(error) {
                finish(with: .failure(APIError.cancelled))
            } else if overflowed, let http,
                      !(200..<300).contains(http.statusCode) {
                // We cancelled an oversized error body ourselves.
                finish(with: .success(Result(data: Data(), response: http,
                                             truncated: true)))
            } else {
                finish(with: .failure(error))
            }
            return
        }
        guard let http else {
            finish(with: .failure(APIError.transport("unexpected response type")))
            return
        }
        if overflowed, (200..<300).contains(http.statusCode) {
            finish(with: .failure(APIError.responseTooLarge(limitBytes: limit)))
            return
        }
        finish(with: .success(Result(data: data, response: http,
                                     truncated: overflowed)))
    }
}
