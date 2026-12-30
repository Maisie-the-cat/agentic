import Foundation
#if canImport(Security)
import Security
#endif

/// The API token lives in the macOS Keychain, never in UserDefaults
/// or a file. Only the (non-secret) server URL is kept in defaults.
///
/// The app is not sandboxed and is ad-hoc signed when built locally
/// (see build-app.sh). The Keychain item requires user presence
/// (Touch ID or account password) to read, is readable only while
/// this Mac is unlocked, and never syncs or backs up to another
/// machine.
public struct KeychainStore {
    public var service: String
    public var account: String

    public init(service: String = "cat.maisie.agentic.mac", account: String = "api-token") {
        self.service = service
        self.account = account
    }

    public func loadToken() -> String? {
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

    /// Returns true on success. An empty token deletes the item.
    @discardableResult
    public func saveToken(_ token: String) -> Bool {
        let trimmed = token.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { return deleteToken() }
        #if canImport(Security)
        let data = Data(trimmed.utf8)
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        var attributes: [String: Any] = [
            kSecValueData as String: data,
            kSecAttrLabel as String: "agentic API token",
        ]
        // Require user presence (Touch ID / password) to use the
        // token, and keep it on this device only.
        var accessError: Unmanaged<CFError>?
        if let access = SecAccessControlCreateWithFlags(
            nil, kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
            .userPresence, &accessError) {
            attributes[kSecAttrAccessControl as String] = access
        } else {
            attributes[kSecAttrAccessible as String] =
                kSecAttrAccessibleWhenUnlockedThisDeviceOnly
        }
        let updateStatus = SecItemUpdate(query as CFDictionary, attributes as CFDictionary)
        if updateStatus == errSecSuccess { return true }
        if updateStatus != errSecItemNotFound { return false }
        var addQuery = query
        for (key, value) in attributes { addQuery[key] = value }
        return SecItemAdd(addQuery as CFDictionary, nil) == errSecSuccess
        #else
        return false
        #endif
    }

    @discardableResult
    public func deleteToken() -> Bool {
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
