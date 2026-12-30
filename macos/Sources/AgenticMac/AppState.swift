import AgenticCore
import AppKit
import Foundation
import ImageIO
import SwiftUI

enum Appearance: String, CaseIterable, Identifiable {
    case system, light, dark
    var id: String { rawValue }
    var label: String {
        switch self {
        case .system: return "System"
        case .light: return "Light"
        case .dark: return "Dark"
        }
    }
    var colorScheme: ColorScheme? {
        switch self {
        case .system: return nil
        case .light: return .light
        case .dark: return .dark
        }
    }
}

enum SidebarSection: String, CaseIterable, Identifiable, Hashable {
    case dashboard, items, categories, locations, loans, importers, settings
    var id: String { rawValue }
    var title: String {
        switch self {
        case .dashboard: return "Dashboard"
        case .items: return "Items"
        case .categories: return "Categories"
        case .locations: return "Locations"
        case .loans: return "Loans"
        case .importers: return "Import"
        case .settings: return "Settings"
        }
    }
    var systemImage: String {
        switch self {
        case .dashboard: return "chart.bar.xaxis"
        case .items: return "books.vertical"
        case .categories: return "tag"
        case .locations: return "mappin.and.ellipse"
        case .loans: return "arrow.left.arrow.right"
        case .importers: return "square.and.arrow.down"
        case .settings: return "gearshape"
        }
    }
}

/// Single source of truth for the window. Holds the API client, the
/// signed-in principal (`/me`), and the reference data (categories,
/// locations, tags) every screen needs. Item/loan lists are loaded
/// by their own views through `client`, so a slow call never blocks
/// browsing; stats and backup status are fetched through here so
/// several views asking at once share one request instead of
/// fanning out (every mutation bumps `dataVersion`, which re-runs
/// every mounted view's `.task`).
@MainActor
final class AppState: ObservableObject {
    @Published var section: SidebarSection = .dashboard
    @Published var serverURLText: String
    @Published var me: Me?
    @Published var categories: [ItemCategory] = []
    @Published var locations: [Location] = []
    @Published var tags: [Tag] = []
    @Published var backupStatus: BackupStatus?
    @Published var isConnecting = false
    /// Cached existence only. Reading the token itself on every
    /// Settings render could prompt for user presence repeatedly.
    @Published private(set) var hasStoredToken = false
    @Published var connectionError: String?
    @Published var appearance: Appearance {
        didSet { UserDefaults.standard.set(appearance.rawValue, forKey: "appearance") }
    }
    /// Bumped after any mutation so list/detail views reload.
    @Published var dataVersion = 0

    private(set) var client: APIClient?
    private let keychain = KeychainStore()
    private let photoCache = NSCache<NSString, NSImage>()
    private var sessionGeneration = 0

    /// Precomputed once per reference-data refresh, so rendering a
    /// location row/picker option is O(1), not an index rebuild and
    /// ancestor walk per row.
    private var locationPathsByID: [Int64: String] = [:]
    private var categoryNamesByID: [Int64: String] = [:]

    // Coalescing state: at most one in-flight fetch of each kind; a
    // request arriving during a fetch marks it dirty and the owner
    // runs exactly one follow-up, instead of N overlapping fetches
    // racing to overwrite each other.
    private var referenceRefreshTask: Task<Void, Never>?
    private var referenceRefreshPending = false
    private var backupRefreshTask: Task<Void, Never>?
    private var backupRefreshPending = false
    private var backupFetchedAt: Date?
    private var statsTask: Task<Stats, Error>?
    private var statsTaskKey: String?
    private var cachedStats: Stats?
    private var cachedStatsKey: String?
    private var photoTasks: [String: (token: UUID, task: Task<NSImage?, Never>)] = [:]

    init() {
        serverURLText = UserDefaults.standard.string(forKey: "serverURL") ?? "http://127.0.0.1:8471"
        appearance = Appearance(rawValue: UserDefaults.standard.string(forKey: "appearance") ?? "") ?? .system
        // Bounded photo cache: count and (approximate decoded) cost.
        photoCache.countLimit = 200
        photoCache.totalCostLimit = 64 << 20
        if let url = ServerURL.normalize(serverURLText) {
            hasStoredToken = keychain.hasToken(forServer: url)
        }
    }

    /// Capture before a mutation; pass to markDataChanged(from:) so
    /// a completion landing after disconnect/server-switch cannot
    /// refresh (or appear to belong to) the new session.
    var currentSession: Int { sessionGeneration }

    var isConnected: Bool { client != nil && me != nil }
    var canWrite: Bool { me?.canWrite ?? false }
    var isAdmin: Bool { me?.isAdmin ?? false }

    /// Connect with an explicitly entered token (saved to Keychain on
    /// success only, so a typo never overwrites a working token).
    func connect(serverURL: String, token: String) async {
        guard let url = ServerURL.normalize(serverURL) else {
            connectionError = APIError.invalidServerURL.userMessage
            return
        }
        let trimmedToken = token.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedToken.isEmpty else {
            connectionError = "Enter the API token from `agentic token` on the server."
            return
        }
        await connect(url: url, token: trimmedToken, saveToken: true)
    }

    /// Reconnect on launch from the saved URL + Keychain token.
    func reconnectIfPossible() async {
        guard client == nil, !isConnecting,
              let url = ServerURL.normalize(serverURLText) else { return }
        if let token = keychain.loadToken(forServer: url) {
            hasStoredToken = true
            await connect(url: url, token: token, saveToken: false)
        } else if let legacy = keychain.loadLegacyToken() {
            // Stored alongside this saved URL by an older build:
            // verify against it, then migrate to the bound item.
            hasStoredToken = true
            await connect(url: url, token: legacy, saveToken: true,
                          migrateLegacy: true)
        } else {
            hasStoredToken = false
        }
    }

    private func connect(url: URL, token: String, saveToken: Bool,
                         migrateLegacy: Bool = false) async {
        sessionGeneration += 1
        let generation = sessionGeneration
        resetSessionState()
        isConnecting = true
        connectionError = nil
        defer {
            // A newer connect/disconnect owns the flag now.
            if generation == sessionGeneration { isConnecting = false }
        }
        let candidate = APIClient(baseURL: url, token: token)
        do {
            _ = try await candidate.health()
            let me = try await candidate.me()
            guard generation == sessionGeneration else { return }
            client = candidate
            self.me = me
            serverURLText = url.absoluteString
            if saveToken {
                if keychain.saveToken(token, forServer: url) {
                    hasStoredToken = true
                    if migrateLegacy { _ = keychain.deleteLegacyToken() }
                    // Persist the URL only once its token is stored
                    // bound to it: persisting first could pair the
                    // previous server's token with this URL on the
                    // next launch.
                    UserDefaults.standard.set(url.absoluteString,
                                              forKey: "serverURL")
                } else {
                    hasStoredToken = keychain.hasToken(forServer: url)
                    connectionError = "Connected, but the token could not be saved to the Keychain; you will need to enter it again next launch."
                }
            } else {
                hasStoredToken = true
                UserDefaults.standard.set(url.absoluteString,
                                          forKey: "serverURL")
            }
            async let reference: Void = refreshReferenceData()
            async let backup: Void = refreshBackupStatus(force: true)
            _ = await (reference, backup)
        } catch {
            guard generation == sessionGeneration,
                  !APIError.isCancellation(error) else { return }
            connectionError = (error as? APIError)?.userMessage
                ?? error.localizedDescription
        }
    }

    func disconnect(forgetToken: Bool) {
        sessionGeneration += 1
        resetSessionState()
        isConnecting = false
        if forgetToken {
            let url = ServerURL.normalize(serverURLText)
            let removed = url.map { keychain.deleteToken(forServer: $0) }
                ?? keychain.deleteLegacyToken()
            if removed {
                hasStoredToken = false
            } else {
                // Never claim forgotten while a copy may resurrect.
                connectionError = "Could not remove the token from the Keychain; it may still be stored."
                hasStoredToken = url.map { keychain.hasToken(forServer: $0) } ?? true
            }
        }
    }

    private func resetSessionState() {
        dataVersion += 1
        // Cancel coalesced fetches too, and clear their pending
        // flags: otherwise a new session's refresh waits on (or is
        // swallowed by) the previous server's in-flight fetch, and
        // a stale connection error banners the new session.
        referenceRefreshTask?.cancel()
        referenceRefreshTask = nil
        referenceRefreshPending = false
        backupRefreshTask?.cancel()
        backupRefreshTask = nil
        backupRefreshPending = false
        statsTask?.cancel()
        statsTask = nil
        statsTaskKey = nil
        connectionError = nil
        client?.cancelAllRequests()
        client = nil
        me = nil
        categories = []
        locations = []
        tags = []
        locationPathsByID = [:]
        categoryNamesByID = [:]
        backupStatus = nil
        backupFetchedAt = nil
        cachedStats = nil
        cachedStatsKey = nil
        photoCache.removeAllObjects()
        for entry in photoTasks.values { entry.task.cancel() }
        photoTasks.removeAll()
    }

    func refreshReferenceData() async {
        if let inFlight = referenceRefreshTask {
            referenceRefreshPending = true
            await inFlight.value
            return
        }
        let task = Task { await self.fetchReferenceData() }
        referenceRefreshTask = task
        await task.value
        referenceRefreshTask = nil
        if referenceRefreshPending {
            referenceRefreshPending = false
            await refreshReferenceData()
        }
    }

    private func fetchReferenceData() async {
        guard let client else { return }
        let generation = sessionGeneration
        do {
            // Independent lists: fetch concurrently, not serially.
            async let fetchedCategories = client.categories()
            async let fetchedLocations = client.locations()
            async let fetchedTags = client.tags()
            let (categories, locations, tags) = try await (
                fetchedCategories, fetchedLocations, fetchedTags)
            guard generation == sessionGeneration, self.client === client else { return }
            self.categories = categories.sorted {
                $0.name.localizedCaseInsensitiveCompare($1.name) == .orderedAscending
            }
            categoryNamesByID = Dictionary(
                categories.map { ($0.id, $0.name) },
                uniquingKeysWith: { first, _ in first })
            self.locations = sortedLocations(locations)
            locationPathsByID = locationPaths(for: locations)
            self.tags = tags.sorted {
                $0.name.localizedCaseInsensitiveCompare($1.name) == .orderedAscending
            }
        } catch {
            guard generation == sessionGeneration, self.client === client,
                  !APIError.isCancellation(error) else { return }
            connectionError = (error as? APIError)?.userMessage
                ?? error.localizedDescription
        }
    }

    /// Backup status, coalesced and briefly cached: the dashboard,
    /// settings and every mutation all ask for it, and it changes
    /// slowly. `force` (connect, after a mutation/export) bypasses
    /// the cache but still coalesces with an in-flight fetch.
    func refreshBackupStatus(force: Bool = false) async {
        if !force, let backupFetchedAt,
           Date().timeIntervalSince(backupFetchedAt) < 10 {
            return
        }
        if let inFlight = backupRefreshTask {
            backupRefreshPending = true
            await inFlight.value
            return
        }
        let task = Task { await self.fetchBackupStatus() }
        backupRefreshTask = task
        await task.value
        backupRefreshTask = nil
        if backupRefreshPending {
            backupRefreshPending = false
            await refreshBackupStatus(force: true)
        }
    }

    private func fetchBackupStatus() async {
        guard let client else { return }
        let generation = sessionGeneration
        do {
            let status = try await client.backupStatus()
            guard generation == sessionGeneration, self.client === client else { return }
            backupStatus = status
            backupFetchedAt = Date()
        } catch {
            // Keep the last known status; a transient failure (or a
            // cancellation) must not blank the backup banner.
            return
        }
    }

    /// Stats shared by dashboard/categories/locations: one in-flight
    /// request, cached per (session, dataVersion) so the three
    /// screens and repeated `.task` runs do not each refetch.
    func stats() async throws -> Stats {
        guard let client else { throw APIError.notConnected }
        let key = "\(sessionGeneration):\(dataVersion)"
        if cachedStatsKey == key, let cachedStats {
            return cachedStats
        }
        if statsTaskKey == key, let statsTask {
            return try await statsTask.value
        }
        let generation = sessionGeneration
        let version = dataVersion
        let task = Task { try await client.stats() }
        statsTask = task
        statsTaskKey = key
        do {
            let stats = try await task.value
            if generation == sessionGeneration, version == dataVersion {
                cachedStats = stats
                cachedStatsKey = key
            }
            if statsTaskKey == key {
                statsTask = nil
                statsTaskKey = nil
            }
            return stats
        } catch {
            if statsTaskKey == key {
                statsTask = nil
                statsTaskKey = nil
            }
            throw error
        }
    }

    func markDataChanged(from session: Int) {
        guard session == sessionGeneration else { return }
        dataVersion += 1
        Task {
            await refreshReferenceData()
            await refreshBackupStatus(force: true)
        }
    }

    func categoryName(id: Int64?) -> String {
        guard let id else { return "" }
        return categoryNamesByID[id] ?? ""
    }

    func locationPath(id: Int64?) -> String {
        guard let id else { return "" }
        return locationPathsByID[id] ?? ""
    }

    /// Authenticated photo fetch with an in-memory cache (photo bytes
    /// are immutable per ID, per the server's cache headers).
    /// Concurrent requests for the same photo (header + gallery
    /// thumbnail) share one download; the image is downsampled to
    /// display size before caching so a 60-megapixel original does
    /// not become a ~240 MB bitmap for a 44-point thumbnail.
    func photoImage(id: Int64) async -> NSImage? {
        let generation = sessionGeneration
        let key = "\(generation):\(id)"
        if let cached = photoCache.object(forKey: key as NSString) {
            return cached
        }
        if let inFlight = photoTasks[key] {
            let image = await inFlight.task.value
            guard generation == sessionGeneration else { return nil }
            return image
        }
        guard let client else { return nil }
        let token = UUID()
        // Detached: decoding/downsampling must not run on the main
        // actor and stall scrolling.
        let task = Task.detached(priority: .userInitiated) { () -> NSImage? in
            guard let data = try? await client.photoData(id: id),
                  let image = Self.downsampledImage(from: data) else { return nil }
            return image
        }
        photoTasks[key] = (token: token, task: task)
        let image = await task.value
        if photoTasks[key]?.token == token {
            photoTasks.removeValue(forKey: key)
        }
        guard generation == sessionGeneration, self.client === client,
              let image else { return nil }
        let cost = Int(image.size.width * image.size.height) * 4
        photoCache.setObject(image, forKey: key as NSString,
                             cost: max(1, cost))
        return image
    }

    func evictPhoto(id: Int64) {
        photoCache.removeObject(forKey: "\(sessionGeneration):\(id)" as NSString)
    }

    /// Decode at most a 512-pixel thumbnail via ImageIO, after
    /// checking the declared dimensions against the server's own
    /// decompression-bomb limits (20,000 px per side, 60 MP).
    nonisolated private static func downsampledImage(from data: Data) -> NSImage? {
        guard let source = CGImageSourceCreateWithData(data as CFData, nil),
              CGImageSourceGetCount(source) > 0 else { return nil }
        if let properties = CGImageSourceCopyPropertiesAtIndex(source, 0, nil)
            as? [String: Any],
           let width = (properties[kCGImagePropertyPixelWidth as String]
                        as? NSNumber)?.intValue,
           let height = (properties[kCGImagePropertyPixelHeight as String]
                         as? NSNumber)?.intValue {
            guard width > 0, height > 0, width <= 20_000, height <= 20_000,
                  Int64(width) * Int64(height) <= 60_000_000 else { return nil }
        }
        let options: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceThumbnailMaxPixelSize: 512,
            kCGImageSourceShouldCacheImmediately: true,
        ]
        guard let cgImage = CGImageSourceCreateThumbnailAtIndex(
            source, 0, options as CFDictionary) else { return nil }
        return NSImage(cgImage: cgImage,
                       size: NSSize(width: cgImage.width, height: cgImage.height))
    }
}

/// Run an async throwing operation, routing API errors into a
/// view-local message binding. Returns true on success.
/// Cancellation is silent and leaves any existing message alone:
/// a superseded load being cancelled is not a network failure.
@MainActor
func perform(_ errorMessage: Binding<String?>,
             _ operation: () async throws -> Void) async -> Bool {
    do {
        try await operation()
        if Task.isCancelled { return false }
        errorMessage.wrappedValue = nil
        return true
    } catch {
        if APIError.isCancellation(error) { return false }
        errorMessage.wrappedValue = (error as? APIError)?.userMessage
            ?? error.localizedDescription
        return false
    }
}
