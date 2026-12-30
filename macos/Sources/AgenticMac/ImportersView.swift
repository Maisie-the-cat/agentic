import AgenticCore
import SwiftUI
import UniformTypeIdentifiers

/// Import entry point. The library importers (Steam, Goodreads,
/// Discogs, Trakt, generic CSV) currently live in the Android app
/// (Settings → Import) — they are not duplicated here, and this
/// screen says so plainly rather than pretending. What the Mac app
/// does offer is the admin-only JSON/CSV export download, since an
/// export is the safe companion to any import (and JSON import
/// itself is deliberately not offered: it replaces all data and
/// deletes photo files — see docs/API.md).
struct ImportersView: View {
    @EnvironmentObject private var state: AppState
    @State private var errorMessage: String?
    @State private var isExporting = false
    @State private var exportDocument: ExportDocument?
    @State private var exportContentType: UTType = .json
    @State private var showingExporter = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 20) {
                if let errorMessage { ErrorBanner(message: errorMessage) }

                VStack(alignment: .leading, spacing: 10) {
                    Label("Library importers are in the Android app", systemImage: "iphone")
                        .font(.headline)
                    Text("Steam, Goodreads, Discogs, Trakt and generic CSV imports run from "
                         + "Settings → Import in the Android client, which talks to the same "
                         + "server — anything imported there appears here immediately. "
                         + "They have not been ported to the Mac app yet; this page will grow "
                         + "native importers rather than link out to a half-working copy.")
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    importerRow("Steam games", detail: "OpenID sign-in + your Steam Web API key", systemImage: "gamecontroller")
                    importerRow("Goodreads books", detail: "Official CSV export from Goodreads", systemImage: "book")
                    importerRow("Discogs collection", detail: "Personal access token", systemImage: "opticaldisc")
                    importerRow("Trakt collection", detail: "Public film/TV collection, free client ID", systemImage: "film")
                    importerRow("Generic CSV", detail: "Any spreadsheet with a title column", systemImage: "tablecells")
                    Text("Re-running an import skips items already present (stable source tag per item), "
                         + "and covers are fetched from the source where available.")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                .padding(16)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.secondary.opacity(0.06), in: RoundedRectangle(cornerRadius: 12))

                VStack(alignment: .leading, spacing: 10) {
                    Label("Export (admin only)", systemImage: "square.and.arrow.up")
                        .font(.headline)
                    if state.isAdmin {
                        Text("Download a copy of the whole inventory. JSON carries categories, "
                             + "locations, tags, items and loans (photos are metadata-only — photo "
                             + "files travel in an `agentic backup` tarball, not the export). "
                             + "CSV is items only, for spreadsheets.")
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                        HStack {
                            Button {
                                Task { await export(format: "json") }
                            } label: {
                                Label("Export JSON", systemImage: "doc.text")
                            }
                            Button {
                                Task { await export(format: "csv") }
                            } label: {
                                Label("Export CSV", systemImage: "tablecells")
                            }
                            if isExporting { ProgressView().controlSize(.small) }
                        }
                        .disabled(isExporting)
                        if let backup = state.backupStatus {
                            Text("Last export: \(AgenticDate.display(backup.lastExportAt))"
                                 + (backup.exportReminderDue ? " — an export is due." : ""))
                                .font(.caption)
                                .foregroundStyle(backup.exportReminderDue ? Color.orange : Color.secondary)
                        }
                    } else {
                        Text("Export contains every household member's private data, so the server "
                             + "only allows the admin token to export. You are signed in as "
                             + "\(state.me?.name ?? "a household member") (\(state.me?.role ?? "")).")
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    Divider()
                    Label("JSON import is not offered here", systemImage: "exclamationmark.triangle")
                        .font(.callout.weight(.medium))
                    Text("Importing a JSON export replaces all inventory data and deletes existing "
                         + "photo files. That is a server-admin operation (`POST /api/v1/import`, "
                         + "see docs/API.md) best done deliberately with a fresh `agentic backup` "
                         + "in hand, not from a casual file picker.")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .padding(16)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.secondary.opacity(0.06), in: RoundedRectangle(cornerRadius: 12))
            }
            .padding(20)
        }
        .navigationTitle("Import")
        .fileExporter(isPresented: $showingExporter,
                      document: exportDocument,
                      contentType: exportContentType,
                      defaultFilename: exportContentType == .json ? "agentic-export" : "agentic-items") { result in
            // Clear the in-memory export either way: it is the whole
            // inventory and must not linger in view state.
            exportDocument = nil
            switch result {
            case .success:
                Task { await state.refreshBackupStatus(force: true) }
            case .failure(let error):
                errorMessage = error.localizedDescription
            }
        }
    }

    private func importerRow(_ title: String, detail: String, systemImage: String) -> some View {
        HStack(spacing: 10) {
            Image(systemName: systemImage)
                .frame(width: 22)
                .foregroundStyle(.secondary)
            VStack(alignment: .leading, spacing: 1) {
                Text(title).font(.callout.weight(.medium))
                Text(detail).font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            Text("Android")
                .font(.caption2.weight(.medium))
                .padding(.horizontal, 7)
                .padding(.vertical, 3)
                .background(Color.secondary.opacity(0.14), in: Capsule())
        }
    }

    private func export(format: String) async {
        guard !isExporting, let client = state.client else { return }
        let session = state.currentSession
        isExporting = true
        defer { isExporting = false }
        var data: Data?
        let ok = await perform($errorMessage) {
            data = try await client.exportData(format: format)
        }
        // A disconnect/server-switch during the download must not
        // present the previous server's export for saving.
        if ok, let data, session == state.currentSession {
            exportDocument = ExportDocument(data: data)
            exportContentType = format == "json" ? .json : .commaSeparatedText
            showingExporter = true
            await state.refreshBackupStatus(force: true)
        }
    }
}

struct ExportDocument: FileDocument {
    static var readableContentTypes: [UTType] { [.json, .commaSeparatedText] }
    var data: Data

    init(data: Data) {
        self.data = data
    }

    init(configuration: ReadConfiguration) throws {
        data = configuration.file.regularFileContents ?? Data()
    }

    func fileWrapper(configuration: WriteConfiguration) throws -> FileWrapper {
        FileWrapper(regularFileWithContents: data)
    }
}
