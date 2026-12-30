import SwiftUI

@main
struct AgenticMacApp: App {
    @StateObject private var state = AppState()

    var body: some Scene {
        WindowGroup {
            RootView()
                .environmentObject(state)
                .preferredColorScheme(state.appearance.colorScheme)
                .frame(minWidth: 900, minHeight: 600)
        }
        .windowResizability(.contentMinSize)
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("New Item") {
                    state.section = .items
                    NotificationCenter.default.post(name: .newItemRequested, object: nil)
                }
                .keyboardShortcut("n", modifiers: .command)
                .disabled(!state.canWrite)
            }
            CommandMenu("Inventory") {
                Button("Dashboard") { state.section = .dashboard }
                    .keyboardShortcut("1", modifiers: .command)
                Button("Items") { state.section = .items }
                    .keyboardShortcut("2", modifiers: .command)
                Button("Categories") { state.section = .categories }
                    .keyboardShortcut("3", modifiers: .command)
                Button("Locations") { state.section = .locations }
                    .keyboardShortcut("4", modifiers: .command)
                Button("Loans") { state.section = .loans }
                    .keyboardShortcut("5", modifiers: .command)
                Divider()
                Button("Refresh") {
                    state.markDataChanged(from: state.currentSession)
                }
                .keyboardShortcut("r", modifiers: .command)
                .disabled(!state.isConnected)
            }
        }

        Settings {
            SettingsView()
                .environmentObject(state)
                .preferredColorScheme(state.appearance.colorScheme)
                .frame(width: 560, height: 520)
        }
    }
}

extension Notification.Name {
    static let newItemRequested = Notification.Name("agentic.newItemRequested")
}
