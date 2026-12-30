import AgenticCore
import AppKit
import Foundation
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
/// locations, tags) every screen needs. Item/loan/stats lists are
/// loaded by their own views through `client`, so a slow stats call
/// never blocks browsing.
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
    @Published var connectionError: String?
    @Published var appearance: Appearance {
        didSet { UserDefaults.standard.set(appearance.rawValue, forKey: "appearance") }
    }
    /// Bumped after any mutation so list/detail views reload.
    @Published var dataVersion = 0

    private(set) var client: APIClient?
    private let keychain = KeychainStore()
    private let photoCache = NSCache<NSNumber, NSImage>()

    init() {
        serverURLText = UserDefaults.standard.string(forKey: "serverURL") ?? "http://127.0.0.1:8471"
        appearance = Appearance(rawValue: UserDefaults.standard.string(forKey: "appearance") ?? "") ?? .system
    }

    var isConnected: Bool { client != nil && me != nil }
    var canWrite: Bool { me?.canWrite ?? false }
    var isAdmin: Bool { me?.isAdmin ?? false }
    var hasStoredToken: Bool { keychain.loadToken() != nil }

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
        guard client == nil, let token = keychain.loadToken(),
              let url = ServerURL.normalize(serverURLText) else { return }
        await connect(url: url, token: token, saveToken: false)
    }

    private func connect(url: URL, token: String, saveToken: Bool) async {
        isConnecting = true
        connectionError = nil
        defer { isConnecting = false }
        let candidate = APIClient(baseURL: url, token: token)
        do {
            _ = try await candidate.health()
            let me = try await candidate.me()
            client = candidate
            self.me = me
            serverURLText = url.absoluteString
            UserDefaults.standard.set(url.absoluteString, forKey: "serverURL")
            if saveToken {
                if !keychain.saveToken(token) {
                    connectionError = "Connected, but the token could not be saved to the Keychain; you will need to enter it again next launch."
                }
            }
            await refreshReferenceData()
            await refreshBackupStatus()
        } catch let error as APIError {
            connectionError = error.userMessage
        } catch {
            connectionError = error.localizedDescription
        }
    }

    func disconnect(forgetToken: Bool) {
        client = nil
        me = nil
        categories = []
        locations = []
        tags = []
        backupStatus = nil
        photoCache.removeAllObjects()
        if forgetToken { keychain.deleteToken() }
    }

    func refreshReferenceData() async {
        guard let client else { return }
        do {
            let fetchedCategories = try await client.categories()
            let fetchedLocations = try await client.locations()
            let fetchedTags = try await client.tags()
            categories = fetchedCategories.sorted {
                $0.name.localizedCaseInsensitiveCompare($1.name) == .orderedAscending
            }
            locations = sortedLocations(fetchedLocations)
            tags = fetchedTags.sorted {
                $0.name.localizedCaseInsensitiveCompare($1.name) == .orderedAscending
            }
        } catch let error as APIError {
            connectionError = error.userMessage
        } catch {
            connectionError = error.localizedDescription
        }
    }

    func refreshBackupStatus() async {
        guard let client else { return }
        backupStatus = try? await client.backupStatus()
    }

    func markDataChanged() {
        dataVersion += 1
        Task {
            await refreshReferenceData()
            await refreshBackupStatus()
        }
    }

    func categoryName(id: Int64?) -> String {
        guard let id else { return "" }
        return categories.first { $0.id == id }?.name ?? ""
    }

    func locationPath(id: Int64?) -> String {
        guard let id, let location = locations.first(where: { $0.id == id }) else { return "" }
        return AgenticCore.locationPath(for: location, in: locations)
    }

    /// Authenticated photo fetch with an in-memory cache (photo bytes
    /// are immutable per ID, per the server's cache headers).
    func photoImage(id: Int64) async -> NSImage? {
        if let cached = photoCache.object(forKey: NSNumber(value: id)) {
            return cached
        }
        guard let client, let data = try? await client.photoData(id: id),
              let image = NSImage(data: data) else { return nil }
        photoCache.setObject(image, forKey: NSNumber(value: id))
        return image
    }

    func evictPhoto(id: Int64) {
        photoCache.removeObject(forKey: NSNumber(value: id))
    }
}

/// Run an async throwing operation, routing API errors into a
/// view-local message binding. Returns true on success.
@MainActor
func perform(_ errorMessage: Binding<String?>, _ operation: () async throws -> Void) async -> Bool {
    do {
        try await operation()
        errorMessage.wrappedValue = nil
        return true
    } catch let error as APIError {
        errorMessage.wrappedValue = error.userMessage
        return false
    } catch {
        errorMessage.wrappedValue = error.localizedDescription
        return false
    }
}
