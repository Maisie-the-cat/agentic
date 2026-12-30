import AgenticCore
import SwiftUI
import UniformTypeIdentifiers

struct ItemDetailView: View {
    @EnvironmentObject private var state: AppState
    let itemID: Int64
    var onDeleted: () -> Void

    @State private var item: Item?
    @State private var errorMessage: String?
    @State private var isLoading = false
    @State private var showingEditor = false
    @State private var showingDeleteConfirm = false
    @State private var showingLoanSheet = false
    @State private var showingPhotoImporter = false
    @State private var selectedPhotoID: Int64?
    @State private var photoToDelete: Int64?
    @State private var loadGeneration = 0
    /// Stable per-file upload keys so retrying a failed batch does
    /// not duplicate photos the server already accepted.
    @State private var photoUploadKeys: [String: String] = [:]

    var body: some View {
        Group {
            if let item {
                content(item)
            } else if isLoading {
                ProgressView("Loading item…")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                VStack(spacing: 12) {
                    if let errorMessage { ErrorBanner(message: errorMessage) }
                    EmptyStateView(title: "Item unavailable", systemImage: "questionmark.folder",
                                   message: "It may have been deleted, or made private by its owner.")
                }
                .padding()
            }
        }
        .task(id: "\(itemID)-\(state.dataVersion)") {
            await load()
        }
        .sheet(isPresented: $showingEditor) {
            if let item {
                ItemEditorView(existing: item) { _ in }
                    .environmentObject(state)
            }
        }
        .sheet(isPresented: $showingLoanSheet) {
            if let item {
                LoanSheet(item: item)
                    .environmentObject(state)
            }
        }
        .fileImporter(isPresented: $showingPhotoImporter,
                      allowedContentTypes: [.jpeg, .png, .gif, UTType(filenameExtension: "webp") ?? .data],
                      allowsMultipleSelection: true) { result in
            Task { await importPhotos(result) }
        }
        .confirmationDialog("Delete this item?",
                            isPresented: $showingDeleteConfirm, titleVisibility: .visible) {
            Button("Delete Item", role: .destructive) {
                Task { await deleteItem() }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Its photos and loan history are deleted too. This cannot be undone.")
        }
        .confirmationDialog("Delete this photo?",
                            isPresented: Binding(get: { photoToDelete != nil },
                                                 set: { if !$0 { photoToDelete = nil } }),
                            titleVisibility: .visible) {
            Button("Delete Photo", role: .destructive) {
                if let photoToDelete {
                    Task { await deletePhoto(id: photoToDelete) }
                }
                photoToDelete = nil
            }
            Button("Cancel", role: .cancel) { photoToDelete = nil }
        }
    }

    private func content(_ item: Item) -> some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 18) {
                if let errorMessage { ErrorBanner(message: errorMessage) }

                header(item)
                if !item.photoIDs.isEmpty {
                    photoGallery(item)
                }
                if let loan = item.activeLoan {
                    loanBanner(loan)
                }
                detailsGrid(item)
                if !item.notes.isEmpty {
                    VStack(alignment: .leading, spacing: 6) {
                        Text("Notes").font(.headline)
                        Text(item.notes)
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }
                if !item.tags.isEmpty {
                    VStack(alignment: .leading, spacing: 6) {
                        Text("Tags").font(.headline)
                        FlowTags(tags: item.tags)
                    }
                }
                Text("Added \(AgenticDate.display(item.createdAt)) · Updated \(AgenticDate.display(item.updatedAt))")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            .padding(20)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .toolbar {
            ToolbarItemGroup {
                if state.canWrite {
                    if item.activeLoan == nil {
                        Button {
                            showingLoanSheet = true
                        } label: {
                            Label("Lend", systemImage: "arrow.left.arrow.right")
                        }
                    } else if let loan = item.activeLoan {
                        Button {
                            Task { await returnLoan(loan) }
                        } label: {
                            Label("Mark Returned", systemImage: "checkmark.circle")
                        }
                    }
                    Button {
                        showingPhotoImporter = true
                    } label: {
                        Label("Add Photo", systemImage: "photo.badge.plus")
                    }
                    Button {
                        showingEditor = true
                    } label: {
                        Label("Edit", systemImage: "pencil")
                    }
                    Button(role: .destructive) {
                        showingDeleteConfirm = true
                    } label: {
                        Label("Delete", systemImage: "trash")
                    }
                }
            }
        }
    }

    private func header(_ item: Item) -> some View {
        HStack(alignment: .top, spacing: 16) {
            Group {
                if let photoID = selectedPhotoID ?? item.photoIDs.first {
                    PhotoImage(photoID: photoID, contentMode: .fit)
                } else {
                    ZStack {
                        RoundedRectangle(cornerRadius: 10).fill(Color.secondary.opacity(0.1))
                        Image(systemName: "book.closed")
                            .font(.largeTitle)
                            .foregroundStyle(.secondary)
                    }
                }
            }
            .frame(width: 150, height: 190)
            .clipShape(RoundedRectangle(cornerRadius: 10))

            VStack(alignment: .leading, spacing: 6) {
                Text(item.title)
                    .font(.title2.weight(.semibold))
                    .textSelection(.enabled)
                if !item.creator.isEmpty {
                    Text(item.creator)
                        .font(.title3)
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                }
                RatingStars(rating: item.rating)
                HStack(spacing: 8) {
                    if !item.categoryName.isEmpty {
                        chip(item.categoryName, systemImage: "tag")
                    }
                    if item.isPrivate {
                        chip("Private", systemImage: "lock.fill")
                    }
                    if item.isOnLoan {
                        chip("On loan", systemImage: "arrow.left.arrow.right")
                    }
                }
                if let cents = item.purchasePriceCents {
                    Text(Money.format(cents: cents))
                        .font(.headline)
                }
            }
            Spacer()
        }
    }

    private func chip(_ text: String, systemImage: String) -> some View {
        Label(text, systemImage: systemImage)
            .font(.caption.weight(.medium))
            .padding(.horizontal, 8)
            .padding(.vertical, 4)
            .background(Color.secondary.opacity(0.12), in: Capsule())
    }

    private func photoGallery(_ item: Item) -> some View {
        ScrollView(.horizontal, showsIndicators: false) {
            // Lazy: only visible thumbnails fetch, instead of all
            // (up to 100) photos at once.
            LazyHStack(spacing: 10) {
                ForEach(item.photoIDs, id: \.self) { photoID in
                    PhotoImage(photoID: photoID)
                        .frame(width: 84, height: 84)
                        .clipShape(RoundedRectangle(cornerRadius: 8))
                        .overlay {
                            RoundedRectangle(cornerRadius: 8)
                                .strokeBorder(photoID == (selectedPhotoID ?? item.photoIDs.first)
                                              ? Color.accentColor : Color.clear, lineWidth: 2)
                        }
                        .onTapGesture { selectedPhotoID = photoID }
                        .contextMenu {
                            if state.canWrite {
                                Button("Delete Photo", role: .destructive) {
                                    photoToDelete = photoID
                                }
                            }
                        }
                }
            }
        }
    }

    private func loanBanner(_ loan: Loan) -> some View {
        HStack(spacing: 10) {
            Image(systemName: loan.isOverdue ? "exclamationmark.circle.fill" : "arrow.left.arrow.right.circle.fill")
                .foregroundStyle(loan.isOverdue ? Color.red : Color.orange)
                .font(.title3)
            VStack(alignment: .leading, spacing: 2) {
                Text("On loan to \(loan.borrower)")
                    .font(.callout.weight(.medium))
                Text("Since \(AgenticDate.display(loan.loanedAt))"
                     + (loan.dueAt.map { " · due \(AgenticDate.display($0))" } ?? "")
                     + (loan.isOverdue ? " · overdue" : ""))
                    .font(.caption)
                    .foregroundStyle(.secondary)
                if !loan.notes.isEmpty {
                    Text(loan.notes).font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer()
            if state.canWrite {
                Button("Mark Returned") {
                    Task { await returnLoan(loan) }
                }
            }
        }
        .padding(12)
        .background((loan.isOverdue ? Color.red : Color.orange).opacity(0.1),
                    in: RoundedRectangle(cornerRadius: 10))
    }

    private func detailsGrid(_ item: Item) -> some View {
        let location = state.locationPath(id: item.locationID)
        let rows: [(String, String)] = [
            ("Format", item.format),
            ("Platform", item.platform),
            ("Condition", item.condition),
            ("Location", location.isEmpty ? item.locationName : location),
            ("Barcode", item.barcode),
            ("ISBN", item.isbn),
            ("Purchase date", item.purchaseDate.isEmpty ? "" : AgenticDate.display(item.purchaseDate)),
            ("Purchase source", item.purchaseSource),
        ].filter { !$0.1.isEmpty }

        return Group {
            if !rows.isEmpty {
                Grid(alignment: .leading, horizontalSpacing: 16, verticalSpacing: 8) {
                    ForEach(rows, id: \.0) { row in
                        GridRow {
                            Text(row.0)
                                .foregroundStyle(.secondary)
                                .gridColumnAlignment(.trailing)
                            Text(row.1)
                                .textSelection(.enabled)
                        }
                    }
                }
                .font(.callout)
            }
        }
    }

    // MARK: - Actions

    private func load() async {
        guard let client = state.client else { return }
        loadGeneration += 1
        let generation = loadGeneration
        isLoading = true
        defer { if generation == loadGeneration { isLoading = false } }
        _ = await perform($errorMessage) {
            let fetched = try await client.item(id: itemID)
            guard generation == loadGeneration else { return }
            item = fetched
            if selectedPhotoID == nil
                || !fetched.photoIDs.contains(selectedPhotoID ?? -1) {
                selectedPhotoID = fetched.photoIDs.first
            }
        }
    }

    private func deleteItem() async {
        guard let client = state.client else { return }
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            try await client.deleteItem(id: itemID)
        }
        if ok {
            state.markDataChanged(from: session)
            onDeleted()
        }
    }

    private func returnLoan(_ loan: Loan) async {
        guard let client = state.client else { return }
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            _ = try await client.returnLoan(id: loan.id)
        }
        if ok { state.markDataChanged(from: session) }
    }

    private func deletePhoto(id: Int64) async {
        guard let client = state.client else { return }
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            try await client.deletePhoto(id: id)
        }
        if ok {
            state.evictPhoto(id: id)
            if selectedPhotoID == id { selectedPhotoID = nil }
            state.markDataChanged(from: session)
        }
    }

    private func importPhotos(_ result: Result<[URL], Error>) async {
        guard let client = state.client else { return }
        switch result {
        case .failure(let error):
            if !APIError.isCancellation(error) {
                errorMessage = error.localizedDescription
            }
        case .success(let urls):
            // Server cap is 100 photos per item; refuse an oversized
            // batch up front instead of uploading some and then
            // failing part-way without saying which.
            let existingCount = item?.photoIDs.count ?? 0
            let remaining = max(0, 100 - existingCount)
            guard urls.count <= remaining else {
                errorMessage = "This item already has \(existingCount) photos and can "
                    + "hold at most 100, so only \(remaining) more can be added. "
                    + "Nothing was uploaded."
                return
            }
            let session = state.currentSession
            var uploaded = 0
            var failure: String?
            for url in urls {
                if Task.isCancelled { break }
                let accessed = url.startAccessingSecurityScopedResource()
                // Stop accessing at the end of this iteration, not
                // at function exit (a `defer` here would hold every
                // file open until the whole batch finished).
                do {
                    // Check size before reading the file into memory;
                    // uploadPhoto re-checks the actual byte count.
                    let size = (try? url.resourceValues(forKeys: [.fileSizeKey]))?
                        .fileSize ?? 0
                    guard size > 0, size <= APILimits.photoBytes else {
                        failure = size == 0
                            ? "\(url.lastPathComponent) is empty or unreadable."
                            : "\(url.lastPathComponent) is larger than the "
                                + "10 MiB photo limit."
                        if accessed { url.stopAccessingSecurityScopedResource() }
                        break
                    }
                    // Bounded read, not Data(contentsOf:): the size
                    // check above is metadata, and a file that grew
                    // (or lies about its size) must not be loaded
                    // whole into memory before the cap is re-checked.
                    let handle = try FileHandle(forReadingFrom: url)
                    let data = try handle.read(upToCount: APILimits.photoBytes + 1) ?? Data()
                    try? handle.close()
                    guard !data.isEmpty, data.count <= APILimits.photoBytes else {
                        failure = "\(url.lastPathComponent) is larger than the "
                            + "10 MiB photo limit."
                        if accessed { url.stopAccessingSecurityScopedResource() }
                        break
                    }
                    let mime = UTType(filenameExtension: url.pathExtension)?.preferredMIMEType
                        ?? "application/octet-stream"
                    let key = photoUploadKeys[url.path]
                        ?? UUID().uuidString
                    photoUploadKeys[url.path] = key
                    _ = try await client.uploadPhoto(
                        itemID: itemID, data: data,
                        filename: url.lastPathComponent, mimeType: mime,
                        idempotencyKey: key)
                    uploaded += 1
                } catch {
                    if !APIError.isCancellation(error) {
                        failure = (error as? APIError)?.userMessage
                            ?? error.localizedDescription
                    }
                    if accessed { url.stopAccessingSecurityScopedResource() }
                    break
                }
                if accessed { url.stopAccessingSecurityScopedResource() }
            }
            if let failure {
                errorMessage = uploaded > 0
                    ? "Imported \(uploaded) of \(urls.count) photos, then stopped: \(failure)"
                    : failure
            } else if uploaded > 0 {
                errorMessage = nil
            }
            if failure == nil { photoUploadKeys.removeAll() }
            if uploaded > 0 {
                state.markDataChanged(from: session)
            }
        }
    }
}

struct FlowTags: View {
    let tags: [String]
    var body: some View {
        // Simple wrapping via LazyVGrid with adaptive columns; tags
        // are short, so this reads as a chip cloud.
        LazyVGrid(columns: [GridItem(.adaptive(minimum: 90), alignment: .leading)],
                  alignment: .leading, spacing: 6) {
            ForEach(Array(tags.enumerated()), id: \.offset) { _, tag in
                Text(tag)
                    .font(.caption.weight(.medium))
                    .lineLimit(1)
                    .padding(.horizontal, 8)
                    .padding(.vertical, 4)
                    .background(Color.accentColor.opacity(0.12), in: Capsule())
            }
        }
    }
}

struct LoanSheet: View {
    @EnvironmentObject private var state: AppState
    @Environment(\.dismiss) private var dismiss
    let item: Item

    @State private var borrower = ""
    @State private var hasDueDate = false
    // Calendar days, not 14*24h: across a DST change the latter
    // lands at 23:00/01:00 and can shift the displayed day.
    @State private var dueDate = Calendar.current.date(
        byAdding: .day, value: 14, to: Date()) ?? Date()
    @State private var notes = ""
    @State private var errorMessage: String?
    @State private var isSaving = false
    @State private var idempotencyKey = UUID().uuidString

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Lend “\(item.title)”")
                .font(.headline)
            if let errorMessage { ErrorBanner(message: errorMessage) }
            Form {
                TextField("Borrower", text: $borrower)
                Toggle("Due date", isOn: $hasDueDate)
                if hasDueDate {
                    DatePicker("Due", selection: $dueDate, displayedComponents: .date)
                }
                TextField("Notes", text: $notes, axis: .vertical)
                    .lineLimit(2...4)
            }
            HStack {
                Spacer()
                Button("Cancel") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button("Lend") {
                    Task { await save() }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(borrower.trimmingCharacters(in: .whitespaces).isEmpty || isSaving)
            }
        }
        .padding(20)
        .frame(width: 420)
    }

    private func save() async {
        guard !isSaving, let client = state.client else { return }
        isSaving = true
        defer { isSaving = false }
        let input = LoanInput(
            borrower: borrower.trimmingCharacters(in: .whitespaces),
            dueAt: hasDueDate ? AgenticDate.dayString(dueDate) : nil,
            notes: notes.trimmingCharacters(in: .whitespaces))
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            _ = try await client.loanItem(itemID: item.id, input,
                                              idempotencyKey: idempotencyKey)
        }
        if ok {
            state.markDataChanged(from: session)
            dismiss()
        }
    }
}
