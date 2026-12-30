import AgenticCore
import SwiftUI

struct SettingsView: View {
    @EnvironmentObject private var state: AppState

    @State private var serverURL = ""
    @State private var token = ""
    @State private var householdUsers: [HouseholdUser] = []
    @State private var errorMessage: String?
    @State private var showingForgetConfirm = false
    @State private var loadGeneration = 0

    var body: some View {
        Form {
            Section("Appearance") {
                Picker("Theme", selection: $state.appearance) {
                    ForEach(Appearance.allCases) { appearance in
                        Text(appearance.label).tag(appearance)
                    }
                }
                .pickerStyle(.segmented)
                Text("Dark mode follows this setting in both the main window and Settings; "
                     + "System follows macOS.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            Section("Server connection") {
                if let me = state.me {
                    LabeledContent("Signed in as",
                                   value: me.isAdmin ? "Admin (full access)" : "\(me.name) (\(me.role))")
                    LabeledContent("Server", value: state.serverURLText)
                } else {
                    Text("Not connected.")
                        .foregroundStyle(.secondary)
                }
                TextField("Server address", text: $serverURL, prompt: Text("http://your-server.local:8471"))
                SecureField("API token", text: $token,
                            prompt: Text(state.hasStoredToken ? "Stored in Keychain — enter to replace" : "Token from `agentic token`"))
                HStack {
                    Button(state.isConnected ? "Reconnect" : "Connect") {
                        Task {
                            await state.connect(serverURL: serverURL, token: token)
                            if state.isConnected { token = "" }
                        }
                    }
                    .disabled(state.isConnecting
                              || token.trimmingCharacters(in: .whitespaces).isEmpty)
                    if state.isConnecting { ProgressView().controlSize(.small) }
                    Spacer()
                    if state.isConnected {
                        Button("Disconnect") {
                            state.disconnect(forgetToken: false)
                        }
                    }
                    Button("Forget Token", role: .destructive) {
                        showingForgetConfirm = true
                    }
                    .disabled(!state.hasStoredToken)
                }
                if let error = state.connectionError ?? errorMessage {
                    ErrorBanner(message: error)
                }
                Text("The token is verified against the server before it replaces the stored "
                     + "one, and is kept in this Mac's Keychain — never in preferences or a file. "
                     + "Traffic is plain HTTP with a bearer token: trusted LAN or Tailscale only, "
                     + "never the open internet.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            if state.isAdmin {
                Section("Household") {
                    if householdUsers.isEmpty {
                        Text("No household users. Create them on the server with "
                             + "`agentic user add <name> [--role readonly]`; each person gets "
                             + "their own token instead of sharing the admin token.")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                    } else {
                        ForEach(householdUsers) { user in
                            LabeledContent(user.name, value: user.role)
                        }
                        Text("Tokens are shown once at creation and managed on the server "
                             + "(`agentic user list|rotate|remove`). This list is read-only here.")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                }
            }

            if let backup = state.backupStatus {
                Section("Backups & export") {
                    LabeledContent("Last automatic backup",
                                   value: AgenticDate.display(backup.lastBackupAt))
                    LabeledContent("Last restore test",
                                   value: AgenticDate.display(backup.lastRestoreTestAt))
                    LabeledContent("Last export",
                                   value: AgenticDate.display(backup.lastExportAt))
                    if let error = backup.lastBackupError {
                        Label("Backup error: \(error)", systemImage: "exclamationmark.triangle.fill")
                            .foregroundStyle(.red)
                            .font(.callout)
                    }
                    if backup.exportReminderDue {
                        Label("Export reminder due — export a copy from the Import section.",
                              systemImage: "clock.badge.exclamationmark")
                            .font(.callout)
                            .foregroundStyle(.orange)
                    }
                }
            }

            Section("About") {
                LabeledContent("App", value: "agentic for Mac (SwiftUI, Apple silicon)")
                LabeledContent("Server API", value: "/api/v1 — see docs/API.md")
                Text("Library importers (Steam, Goodreads, Discogs, Trakt, CSV) are currently "
                     + "in the Android app; see the Import section.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
        .formStyle(.grouped)
        .navigationTitle("Settings")
        .onAppear {
            if serverURL.isEmpty { serverURL = state.serverURLText }
        }
        .task(id: state.dataVersion) {
            await loadHousehold()
            await state.refreshBackupStatus()
        }
        .confirmationDialog("Forget the stored token?",
                            isPresented: $showingForgetConfirm, titleVisibility: .visible) {
            Button("Forget Token", role: .destructive) {
                state.disconnect(forgetToken: true)
                token = ""
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("The token is removed from this Mac's Keychain and you will be disconnected. "
                 + "The token itself stays valid on the server until rotated with `agentic token`.")
        }
    }

    private func loadHousehold() async {
        loadGeneration += 1
        let generation = loadGeneration
        guard state.isAdmin, let client = state.client else {
            householdUsers = []
            return
        }
        // A failure must not look like "no household users".
        _ = await perform($errorMessage) {
            let users = try await client.householdUsers()
            if generation == loadGeneration { householdUsers = users }
        }
    }
}
