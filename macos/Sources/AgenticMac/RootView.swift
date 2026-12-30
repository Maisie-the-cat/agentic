import AgenticCore
import SwiftUI

struct RootView: View {
    @EnvironmentObject private var state: AppState

    var body: some View {
        Group {
            if state.isConnected {
                NavigationSplitView {
                    sidebar
                } detail: {
                    detail
                }
            } else {
                ConnectionView()
            }
        }
        .task {
            await state.reconnectIfPossible()
        }
    }

    private var sidebar: some View {
        List(selection: Binding(
            get: { state.section },
            set: { if let section = $0 { state.section = section } }
        )) {
            Section {
                ForEach([SidebarSection.dashboard, .items, .categories, .locations, .loans]) { section in
                    Label(section.title, systemImage: section.systemImage)
                        .tag(section)
                }
            }
            Section {
                ForEach([SidebarSection.importers, .settings]) { section in
                    Label(section.title, systemImage: section.systemImage)
                        .tag(section)
                }
            }
            if let me = state.me {
                Section("Signed in") {
                    VStack(alignment: .leading, spacing: 2) {
                        Text(me.isAdmin ? "Admin" : me.name)
                            .font(.callout.weight(.medium))
                        Text(me.isAdmin ? "Full access" : me.role.capitalized)
                            .font(.caption)
                            .foregroundStyle(.secondary)
                        Text(state.serverURLText)
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                    }
                    .padding(.vertical, 2)
                }
            }
        }
        .navigationSplitViewColumnWidth(min: 190, ideal: 220, max: 280)
        .navigationTitle("agentic")
    }

    @ViewBuilder
    private var detail: some View {
        switch state.section {
        case .dashboard:
            DashboardView()
        case .items:
            ItemsView()
        case .categories:
            CategoriesView()
        case .locations:
            LocationsView()
        case .loans:
            LoansView()
        case .importers:
            ImportersView()
        case .settings:
            SettingsView()
        }
    }
}

/// First-run / disconnected screen: server URL + token. The token is
/// verified against /api/v1/me before anything is saved, and then
/// stored in the Keychain (never UserDefaults).
struct ConnectionView: View {
    @EnvironmentObject private var state: AppState
    @State private var serverURL = ""
    @State private var token = ""

    var body: some View {
        VStack(spacing: 18) {
            Image(systemName: "books.vertical.fill")
                .font(.system(size: 52))
                .foregroundStyle(.tint)
            VStack(spacing: 6) {
                Text("agentic")
                    .font(.largeTitle.weight(.semibold))
                Text("Connect to your agentic server to browse your inventory.")
                    .foregroundStyle(.secondary)
            }

            Form {
                TextField("Server address", text: $serverURL, prompt: Text("http://your-server.local:8471"))
                    .textFieldStyle(.roundedBorder)
                SecureField("API token", text: $token, prompt: Text("Token from `agentic token`"))
                    .textFieldStyle(.roundedBorder)
                    .onSubmit { connect() }
            }
            .frame(maxWidth: 420)

            if let error = state.connectionError {
                ErrorBanner(message: error)
                    .frame(maxWidth: 460)
            }

            Button {
                connect()
            } label: {
                if state.isConnecting {
                    ProgressView().controlSize(.small)
                } else {
                    Text("Connect")
                }
            }
            .keyboardShortcut(.defaultAction)
            .disabled(state.isConnecting || token.trimmingCharacters(in: .whitespaces).isEmpty)

            VStack(spacing: 4) {
                Text("Run `agentic token` on the server to get a token, and")
                Text("`agentic serve --addr 0.0.0.0:8471` to reach it over your LAN.")
                Text("The token is stored in this Mac's Keychain. Plain HTTP is allowed only for local/LAN servers; public servers require HTTPS.")
                    .padding(.top, 4)
            }
            .font(.caption)
            .foregroundStyle(.secondary)
            .multilineTextAlignment(.center)
        }
        .padding(32)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .onAppear {
            if serverURL.isEmpty { serverURL = state.serverURLText }
        }
    }

    private func connect() {
        Task { await state.connect(serverURL: serverURL, token: token) }
    }
}
