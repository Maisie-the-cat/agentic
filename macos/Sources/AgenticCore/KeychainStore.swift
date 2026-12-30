import Foundation
#if canImport(Security)
import Security
#endif

/// The API token lives in the macOS Keychain, never in UserDefaults
/// or a file. Only the (non-secret) server URL is kept in defaults.
///
/// The app is not sandboxed and is ad-hoc signed when built locally
/// (see build-app.sh). The item is created with user-presence
/// access control and this-device-only accessibility; enforcement
/// depends on the signing/entitlements of the build, so this is not
/// claimed as a Touch ID guarantee for ad-hoc builds. It never syncs.
public struct KeychainStore {
    public var service: String
    public var account: String

    public init(service: String = "cat.maisie.agentic.mac", account: String = "api-token") {
        self.service = service
        self.account = account
    }

    /// Keychain account binding a token to one server. A token
    /// verified against server A must never be sent to server B
    /// because the saved URL changed; each server gets its own item.
    public static func account(forServer url: URL) -> String {
        "api-token@\(url.absoluteString)"
    }

    public func loadToken(forServer url: URL) -> String? {
        loadToken(account: Self.account(forServer: url))
    }

    /// Pre-binding item (account "api-token"). Only migrated to a
    /// server-bound item after it verifies against the saved URL it
    /// was stored alongside; never used for a different server.
    public func loadLegacyToken() -> String? { loadToken(account: account) }

    public func hasToken(forServer url: URL) -> Bool {
        hasToken(account: Self.account(forServer: url)) || hasToken(account: account)
    }

    private func hasToken(account: String) -> Bool {
        #if canImport(Security)
        // Attributes only, no secret data: Settings rendering must
        // not load (and potentially prompt for) the token itself.
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnAttributes as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var result: AnyObject?
        return SecItemCopyMatching(query as CFDictionary, &result) == errSecSuccess
        #else
        return false
        #endif
    }

    private func loadToken(account: String) -> String? {
        #if canImport(Security)
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var result: AnyObject?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        guard status == errSecSuccess, let data = result as? Data else { return nil }
        let token = String(decoding: data, as: UTF8.self)
        return token.isEmpty ? nil : token
        #else
        return nil
        #endif
    }

    @discardableResult
    public func saveToken(_ token: String, forServer url: URL) -> Bool {
        saveToken(token, account: Self.account(forServer: url))
    }

    /// Returns true on success. An empty token deletes the item.
    @discardableResult
    private func saveToken(_ token: String, account: String) -> Bool {
        let trimmed = token.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return deleteToken(account: account) }
        #if canImport(Security)
        let data = Data(trimmed.utf8)
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        // Require user presence (Touch ID / password) to use the
        // token, and keep it on this device only.
        var accessError: Unmanaged<CFError>?
        guard let access = SecAccessControlCreateWithFlags(
            nil, kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
            .userPresence, &accessError) else { return false }
        // Replace any existing item so the access control always
        // applies, including to items saved by older builds.
        SecItemDelete(query as CFDictionary)
        let addQuery: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecValueData as String: data,
            kSecAttrLabel as String: "agentic API token",
            kSecAttrAccessControl as String: access,
        ]
        return SecItemAdd(addQuery as CFDictionary, nil) == errSecSuccess
        #else
        return false
        #endif
    }

    @discardableResult
    public func deleteToken(forServer url: URL) -> Bool {
        // Bound item and any legacy item: forgetting must not leave
        // a copy that reconnect would resurrect.
        let bound = deleteToken(account: Self.account(forServer: url))
        let legacy = deleteToken(account: account)
        return bound && legacy
    }

    @discardableResult
    public func deleteLegacyToken() -> Bool { deleteToken(account: account) }

    @discardableResult
    private func deleteToken(account: String) -> Bool {
        #if canImport(Security)
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let status = SecItemDelete(query as CFDictionary)
        return status == errSecSuccess || status == errSecItemNotFound
        #else
        return true
        #endif
    }
}
