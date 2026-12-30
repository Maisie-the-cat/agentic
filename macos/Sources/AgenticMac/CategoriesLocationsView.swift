import AgenticCore
import SwiftUI

// MARK: - Categories

struct CategoriesView: View {
    @EnvironmentObject private var state: AppState
    @State private var errorMessage: String?
    @State private var editorTarget: CategoryEditorTarget?
    @State private var deleteTarget: ItemCategory?
    @State private var statsByCategory: [Int64: StatsBucket] = [:]
    @State private var loadGeneration = 0

    private enum CategoryEditorTarget: Identifiable {
        case new
        case edit(ItemCategory)
        var id: String {
            switch self {
            case .new: return "new"
            case .edit(let category): return "edit-\(category.id)"
            }
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            if let errorMessage {
                ErrorBanner(message: errorMessage).padding(12)
            }
            if state.categories.count > 1000 {
                Text("Showing the first 1000 of \(state.categories.count) categories.")
                    .font(.caption).foregroundStyle(.orange).padding(8)
            }
            if state.categories.isEmpty {
                EmptyStateView(title: "No categories", systemImage: "tag",
                               message: state.canWrite ? "Add one with the + button." : "Nothing here yet.")
            } else {
                List(Array(state.categories.prefix(1000))) { category in
                    HStack(spacing: 12) {
                        Circle()
                            .fill(Color(hex: category.color) ?? Color.secondary.opacity(0.4))
                            .frame(width: 14, height: 14)
                        VStack(alignment: .leading, spacing: 2) {
                            Text(category.name).font(.body.weight(.medium))
                            if !category.icon.isEmpty {
                                Text(category.icon)
                                    .font(.caption)
                                    .foregroundStyle(.secondary)
                            }
                        }
                        Spacer()
                        if let bucket = statsByCategory[category.id] {
                            VStack(alignment: .trailing, spacing: 2) {
                                Text(bucket.count == 1 ? "1 item" : "\(bucket.count) items")
                                    .font(.callout)
                                if bucket.valueCents > 0 {
                                    Text(Money.format(cents: bucket.valueCents))
                                        .font(.caption)
                                        .foregroundStyle(.secondary)
                                }
                            }
                        }
                        if state.canWrite {
                            Button("Edit") { editorTarget = .edit(category) }
                                .buttonStyle(.borderless)
                        }
                        if state.isAdmin {
                            Button(role: .destructive) {
                                deleteTarget = category
                            } label: {
                                Image(systemName: "trash")
                            }
                            .buttonStyle(.borderless)
                            .help("Delete category (admin only)")
                        }
                    }
                    .padding(.vertical, 4)
                }
            }
        }
        .navigationTitle("Categories")
        .toolbar {
            if state.canWrite {
                ToolbarItem {
                    Button {
                        editorTarget = .new
                    } label: {
                        Label("Add Category", systemImage: "plus")
                    }
                }
            }
        }
        .sheet(item: $editorTarget) { target in
            CategoryEditorView(existing: {
                if case .edit(let category) = target { return category }
                return nil
            }())
            .environmentObject(state)
        }
        .confirmationDialog("Delete category “\(deleteTarget?.name ?? "")”?",
                            isPresented: Binding(get: { deleteTarget != nil },
                                                 set: { if !$0 { deleteTarget = nil } }),
                            titleVisibility: .visible) {
            Button("Delete", role: .destructive) {
                if let deleteTarget { Task { await delete(deleteTarget, force: false) } }
                deleteTarget = nil
            }
            Button("Delete and uncategorise its items", role: .destructive) {
                if let deleteTarget { Task { await delete(deleteTarget, force: true) } }
                deleteTarget = nil
            }
            Button("Cancel", role: .cancel) { deleteTarget = nil }
        } message: {
            Text("Plain delete fails if items still use the category. Category deletion is admin-only because it can touch other members' private items.")
        }
        .task(id: state.dataVersion) {
            await loadCounts()
        }
    }

    private func loadCounts() async {
        loadGeneration += 1
        let generation = loadGeneration
        // Shared/coalesced stats via AppState; failures surface
        // instead of leaving stale counts looking current.
        _ = await perform($errorMessage) {
            let stats = try await state.stats()
            guard generation == loadGeneration else { return }
            var map: [Int64: StatsBucket] = [:]
            for bucket in stats.byCategory {
                if let id = bucket.id, map[id] == nil { map[id] = bucket }
            }
            statsByCategory = map
        }
    }

    private func delete(_ category: ItemCategory, force: Bool) async {
        guard let client = state.client else { return }
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            try await client.deleteCategory(id: category.id, force: force)
        }
        if ok { state.markDataChanged(from: session) }
    }
}

struct CategoryEditorView: View {
    @EnvironmentObject private var state: AppState
    @Environment(\.dismiss) private var dismiss
    let existing: ItemCategory?

    @State private var name = ""
    @State private var icon = ""
    @State private var colorHex = ""
    @State private var errorMessage: String?
    @State private var isSaving = false
    @State private var didLoad = false
    @State private var idempotencyKey = UUID().uuidString

    private var colorIsValid: Bool {
        let text = colorHex.trimmingCharacters(in: .whitespaces)
        return text.isEmpty || Color(hex: text) != nil
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(existing == nil ? "Add Category" : "Edit Category")
                .font(.headline)
            if let errorMessage { ErrorBanner(message: errorMessage) }
            Form {
                TextField("Name (required)", text: $name)
                TextField("Icon name", text: $icon, prompt: Text("book, disc, gamepad…"))
                HStack {
                    TextField("Colour", text: $colorHex, prompt: Text("#4e79a7"))
                    Circle()
                        .fill(Color(hex: colorHex) ?? Color.secondary.opacity(0.3))
                        .frame(width: 18, height: 18)
                }
                if !colorIsValid {
                    Text("Colour must be empty or a hex colour like #4e79a7.")
                        .font(.caption)
                        .foregroundStyle(.red)
                }
            }
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button(existing == nil ? "Add" : "Save") {
                    Task { await save() }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(name.trimmingCharacters(in: .whitespaces).isEmpty || !colorIsValid || isSaving)
            }
        }
        .padding(20)
        .frame(width: 420)
        .onAppear {
            guard !didLoad else { return }
            didLoad = true
            if let existing {
                name = existing.name
                icon = existing.icon
                colorHex = existing.color
            }
        }
    }

    private func save() async {
        guard !isSaving, let client = state.client else { return }
        if name.trimmingCharacters(in: .whitespaces).count > 200
            || icon.trimmingCharacters(in: .whitespaces).count > 100 {
            errorMessage = "Name can be at most 200 characters and icon at most 100."
            return
        }
        isSaving = true
        defer { isSaving = false }
        let input = CategoryInput(
            name: name.trimmingCharacters(in: .whitespaces),
            icon: icon.trimmingCharacters(in: .whitespaces),
            color: colorHex.trimmingCharacters(in: .whitespaces))
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            if let existing {
                _ = try await client.updateCategory(id: existing.id, input)
            } else {
                _ = try await client.createCategory(input, idempotencyKey: idempotencyKey)
            }
        }
        if ok {
            state.markDataChanged(from: session)
            dismiss()
        }
    }
}

// MARK: - Locations

struct LocationsView: View {
    @EnvironmentObject private var state: AppState
    @State private var errorMessage: String?
    @State private var editorTarget: LocationEditorTarget?
    @State private var deleteTarget: Location?
    @State private var statsByLocation: [Int64: StatsBucket] = [:]
    @State private var loadGeneration = 0

    private enum LocationEditorTarget: Identifiable {
        case new
        case edit(Location)
        var id: String {
            switch self {
            case .new: return "new"
            case .edit(let location): return "edit-\(location.id)"
            }
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            if let errorMessage {
                ErrorBanner(message: errorMessage).padding(12)
            }
            if state.locations.count > 1000 {
                Text("Showing the first 1000 of \(state.locations.count) locations.")
                    .font(.caption).foregroundStyle(.orange).padding(8)
            }
            if state.locations.isEmpty {
                EmptyStateView(title: "No locations", systemImage: "mappin.and.ellipse",
                               message: state.canWrite
                                   ? "Add places like “Living room” and nest shelves inside them."
                                   : "Nothing here yet.")
            } else {
                List(Array(state.locations.prefix(1000))) { location in
                    HStack(spacing: 12) {
                        Image(systemName: location.isPrivate ? "lock.fill" : "mappin")
                            .foregroundStyle(.secondary)
                            .frame(width: 20)
                        VStack(alignment: .leading, spacing: 2) {
                            Text(state.locationPath(id: location.id))
                                .font(.body.weight(.medium))
                            if !location.notes.isEmpty {
                                Text(location.notes)
                                    .font(.caption)
                                    .foregroundStyle(.secondary)
                                    .lineLimit(2)
                            }
                        }
                        Spacer()
                        if let bucket = statsByLocation[location.id] {
                            Text(bucket.count == 1 ? "1 item" : "\(bucket.count) items")
                                .font(.callout)
                                .foregroundStyle(.secondary)
                        }
                        if state.canWrite {
                            Button("Edit") { editorTarget = .edit(location) }
                                .buttonStyle(.borderless)
                        }
                        if state.canWrite {
                            Button(role: .destructive) {
                                deleteTarget = location
                            } label: {
                                Image(systemName: "trash")
                            }
                            .buttonStyle(.borderless)
                        }
                    }
                    .padding(.vertical, 4)
                }
            }
        }
        .navigationTitle("Locations")
        .toolbar {
            if state.canWrite {
                ToolbarItem {
                    Button {
                        editorTarget = .new
                    } label: {
                        Label("Add Location", systemImage: "plus")
                    }
                }
            }
        }
        .sheet(item: $editorTarget) { target in
            LocationEditorView(existing: {
                if case .edit(let location) = target { return location }
                return nil
            }())
            .environmentObject(state)
        }
        .confirmationDialog("Delete location “\(deleteTarget?.name ?? "")”?",
                            isPresented: Binding(get: { deleteTarget != nil },
                                                 set: { if !$0 { deleteTarget = nil } }),
                            titleVisibility: .visible) {
            Button("Delete", role: .destructive) {
                if let deleteTarget { Task { await delete(deleteTarget, force: false) } }
                deleteTarget = nil
            }
            if state.isAdmin {
                Button("Delete and clear references", role: .destructive) {
                    if let deleteTarget { Task { await delete(deleteTarget, force: true) } }
                    deleteTarget = nil
                }
            }
            Button("Cancel", role: .cancel) { deleteTarget = nil }
        } message: {
            Text("Plain delete fails if items or child locations still use it."
                 + (state.isAdmin ? " Force-delete clears those references and is admin-only." : ""))
        }
        .task(id: state.dataVersion) {
            await loadCounts()
        }
    }

    private func loadCounts() async {
        loadGeneration += 1
        let generation = loadGeneration
        _ = await perform($errorMessage) {
            let stats = try await state.stats()
            guard generation == loadGeneration else { return }
            var map: [Int64: StatsBucket] = [:]
            for bucket in stats.byLocation {
                if let id = bucket.id, map[id] == nil { map[id] = bucket }
            }
            statsByLocation = map
        }
    }

    private func delete(_ location: Location, force: Bool) async {
        guard let client = state.client else { return }
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            try await client.deleteLocation(id: location.id, force: force)
        }
        if ok { state.markDataChanged(from: session) }
    }
}

struct LocationEditorView: View {
    @EnvironmentObject private var state: AppState
    @Environment(\.dismiss) private var dismiss
    let existing: Location?

    @State private var name = ""
    @State private var parentID: Int64?
    @State private var notes = ""
    @State private var visibility = "shared"
    @State private var errorMessage: String?
    @State private var isSaving = false
    @State private var didLoad = false
    @State private var idempotencyKey = UUID().uuidString

    /// A location cannot be its own ancestor; the server rejects
    /// cycles too, this just keeps the picker honest. O(n) in
    /// AgenticCore (children index + DFS).
    private var parentCandidates: [Location] {
        locationParentCandidates(state.locations, excluding: existing?.id)
    }

    /// First 1000 candidates plus the current parent if beyond
    /// them (see ItemEditorView.categoryOptions).
    private var parentOptions: [Location] {
        var options = Array(parentCandidates.prefix(1000))
        if let parentID,
           !options.contains(where: { $0.id == parentID }),
           let selected = parentCandidates.first(where: { $0.id == parentID }) {
            options.append(selected)
        }
        return options
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(existing == nil ? "Add Location" : "Edit Location")
                .font(.headline)
            if let errorMessage { ErrorBanner(message: errorMessage) }
            Form {
                TextField("Name (required)", text: $name, prompt: Text("Shelf A"))
                Picker("Inside", selection: $parentID) {
                    Text("Top level").tag(Int64?.none)
                    if let parentID, !parentCandidates.contains(where: { $0.id == parentID }) {
                        // Current parent not in the list (private /
                        // deleted elsewhere): keep it selectable so
                        // saving cannot silently clear it.
                        Text("(current parent #\(parentID), not in list — kept)")
                            .tag(Int64?.some(parentID))
                    }
                    ForEach(parentOptions) { location in
                        Text(state.locationPath(id: location.id))
                            .tag(Int64?.some(location.id))
                    }
                }
                Picker("Visibility", selection: $visibility) {
                    if visibility != "shared" && visibility != "private" {
                        Text("(unchanged: \(visibility))").tag(visibility)
                    }
                    Text("Shared with household").tag("shared")
                    Text("Private (only me / admin)").tag("private")
                }
                TextField("Notes", text: $notes, axis: .vertical)
                    .lineLimit(2...5)
            }
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button(existing == nil ? "Add" : "Save") {
                    Task { await save() }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(name.trimmingCharacters(in: .whitespaces).isEmpty || isSaving)
            }
        }
        .padding(20)
        .frame(width: 440)
        .onAppear {
            guard !didLoad else { return }
            didLoad = true
            if let existing {
                name = existing.name
                parentID = existing.parentID
                notes = existing.notes
                visibility = existing.visibility
            }
        }
    }

    private func save() async {
        guard !isSaving, let client = state.client else { return }
        if name.trimmingCharacters(in: .whitespaces).count > 200
            || notes.trimmingCharacters(in: .whitespaces).count > 2000 {
            errorMessage = "Name can be at most 200 characters and notes at most 2000."
            return
        }
        isSaving = true
        defer { isSaving = false }
        // Only send visibility when it changed (or on create): only
        // the owner/admin may change it.
        let visibilityChanged = existing == nil || visibility != existing?.visibility
        let input = LocationInput(
            name: name.trimmingCharacters(in: .whitespaces),
            parentID: parentID,
            notes: notes.trimmingCharacters(in: .whitespaces),
            visibility: visibilityChanged ? visibility : nil)
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            if let existing {
                _ = try await client.updateLocation(id: existing.id, input)
            } else {
                _ = try await client.createLocation(input, idempotencyKey: idempotencyKey)
            }
        }
        if ok {
            state.markDataChanged(from: session)
            dismiss()
        }
    }
}
