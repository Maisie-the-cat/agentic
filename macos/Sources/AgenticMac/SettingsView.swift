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
    @State private var newUserName = ""
    @State private var newUserRole = "member"
    @State private var newUserKey = UUID().uuidString
    @State private var shownToken: (name: String, token: String)?
    @State private var householdBusy = false
    @State private var deleteUserTarget: HouseholdUser?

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
                        Text("No household users yet. Each person gets their own "
                             + "token instead of sharing the admin token.")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                    } else {
                        ForEach(Array(householdUsers.prefix(1000))) { user in
                            HStack {
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(user.name)
                                    Text(user.role + (user.revoked ? " · revoked" : ""))
                                        .font(.caption)
                                        .foregroundStyle(.secondary)
                                }
                                Spacer()
                                Menu("Manage") {
                                    Button("Rotate Token") {
                                        Task { await rotate(user) }
                                    }
                                    Button(user.revoked ? "Unrevoke" : "Revoke") {
                                        Task { await update(user, revoked: !user.revoked) }
                                    }
                                    Button(user.role == "member"
                                           ? "Make Read-only" : "Make Member") {
                                        Task {
                                            await update(
                                                user,
                                                role: user.role == "member"
                                                    ? "readonly" : "member")
                                        }
                                    }
                                    Button("Delete", role: .destructive) {
                                        deleteUserTarget = user
                                    }
                                }
                                .disabled(householdBusy)
                            }
                        }
                        if householdUsers.count > 1000 {
                            Text("Showing the first 1000 of \(householdUsers.count) household users.")
                                .font(.caption)
                                .foregroundStyle(.orange)
                        }
                    }
                    HStack {
                        TextField("New user name", text: $newUserName)
                        Picker("Role", selection: $newUserRole) {
                            Text("Member").tag("member")
                            Text("Read-only").tag("readonly")
                        }
                        .labelsHidden()
                        Button("Add User") { Task { await addUser() } }
                            .disabled(householdBusy
                                      || newUserName.trimmingCharacters(in: .whitespaces).isEmpty)
                    }
                    Text("Tokens are shown once, at creation or rotation; only "
                         + "their hashes are stored on the server.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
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
        .confirmationDialog(
            "Delete household user \(deleteUserTarget?.name ?? "")?",
            isPresented: Binding(get: { deleteUserTarget != nil },
                                 set: { if !$0 { deleteUserTarget = nil } }),
            titleVisibility: .visible) {
            Button("Delete", role: .destructive) {
                if let deleteUserTarget {
                    Task { await deleteUser(deleteUserTarget) }
                }
                deleteUserTarget = nil
            }
            Button("Cancel", role: .cancel) { deleteUserTarget = nil }
        } message: {
            Text("Their token stops working. Their private items become "
                 + "admin-only private (never silently shared); shared "
                 + "items stay shared.")
        }
        .sheet(isPresented: Binding(get: { shownToken != nil },
                                    set: { if !$0 { shownToken = nil } })) {
            VStack(alignment: .leading, spacing: 14) {
                Text("Token for \(shownToken?.name ?? "")").font(.headline)
                Text("Copy it now: it is shown once and only its hash is "
                     + "stored on the server. Rotating replaces it.")
                    .foregroundStyle(.secondary)
                TextField("Token", text: .constant(shownToken?.token ?? ""))
                    .textSelection(.enabled)
                HStack {
                    Spacer()
                    Button("Done") { shownToken = nil }
                        .keyboardShortcut(.defaultAction)
                }
            }
            .padding(20)
            .frame(width: 460)
        }
    }

    private func addUser() async {
        guard !householdBusy, let client = state.client else { return }
        householdBusy = true
        defer { householdBusy = false }
        let session = state.currentSession
        var created: HouseholdUser?
        let ok = await perform($errorMessage) {
            created = try await client.createHouseholdUser(
                name: newUserName, role: newUserRole,
                idempotencyKey: newUserKey)
        }
        if ok, let created {
            newUserName = ""
            newUserKey = UUID().uuidString
            if let token = created.token {
                shownToken = (created.name, token)
            }
            state.markDataChanged(from: session)
        }
    }

    private func rotate(_ user: HouseholdUser) async {
        guard !householdBusy, let client = state.client else { return }
        householdBusy = true
        defer { householdBusy = false }
        let session = state.currentSession
        var token: String?
        let ok = await perform($errorMessage) {
            token = try await client.rotateHouseholdToken(id: user.id).token
        }
        if ok, let token {
            shownToken = (user.name, token)
            state.markDataChanged(from: session)
        }
    }

    private func update(_ user: HouseholdUser, role: String? = nil,
                        revoked: Bool? = nil) async {
        guard !householdBusy, let client = state.client else { return }
        householdBusy = true
        defer { householdBusy = false }
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            _ = try await client.updateHouseholdUser(
                id: user.id, name: user.name, role: role ?? user.role,
                revoked: revoked ?? user.revoked)
        }
        if ok { state.markDataChanged(from: session) }
    }

    private func deleteUser(_ user: HouseholdUser) async {
        guard !householdBusy, let client = state.client else { return }
        householdBusy = true
        defer { householdBusy = false }
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            try await client.deleteHouseholdUser(id: user.id)
        }
        if ok { state.markDataChanged(from: session) }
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
