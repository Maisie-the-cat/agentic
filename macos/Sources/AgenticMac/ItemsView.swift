import AgenticCore
import SwiftUI

struct ItemsView: View {
    @EnvironmentObject private var state: AppState

    @State private var items: [Item] = []
    @State private var total: Int64 = 0
    @State private var selection: Int64?
    @State private var searchText = ""
    @State private var categoryFilter: Int64?
    @State private var locationFilter: Int64?
    @State private var loanedFilter: Bool?
    @State private var sort = "title"
    @State private var isLoading = false
    @State private var errorMessage: String?
    @State private var showingEditor = false
    @State private var searchTask: Task<Void, Never>?
    @State private var loadGeneration = 0
    /// Next server offset to request. Tracked separately from
    /// `items.count`: de-duplication can make the visible count
    /// smaller than the number of rows the server has sent, and
    /// re-requesting the same offset would loop/stall.
    @State private var nextOffset = 0
    @State private var paginationStalled = false

    private let pageSize = 100

    var body: some View {
        HSplitView {
            listPane
                .frame(minWidth: 320, idealWidth: 400, maxWidth: 520)
            detailPane
                .frame(minWidth: 380, maxWidth: .infinity)
        }
        .navigationTitle("Items")
        .searchable(text: $searchText, prompt: "Search title, creator, notes, barcode…")
        .toolbar { toolbarContent }
        .sheet(isPresented: $showingEditor) {
            ItemEditorView(existing: nil) { created in
                selection = created.id
            }
            .environmentObject(state)
        }
        .onReceive(NotificationCenter.default.publisher(for: .newItemRequested)) { _ in
            if state.canWrite { showingEditor = true }
        }
        .task(id: state.dataVersion) {
            await reload()
        }
        .onChange(of: searchText) { _, _ in
            // Debounce full-text search so typing does not hammer the server.
            searchTask?.cancel()
            searchTask = Task {
                try? await Task.sleep(nanoseconds: 300_000_000)
                if !Task.isCancelled { await reload() }
            }
        }
        .onChange(of: categoryFilter) { _, _ in Task { await reload() } }
        .onChange(of: locationFilter) { _, _ in Task { await reload() } }
        .onChange(of: loanedFilter) { _, _ in Task { await reload() } }
        .onChange(of: sort) { _, _ in Task { await reload() } }
        .onDisappear { searchTask?.cancel() }
    }

    @ToolbarContentBuilder
    private var toolbarContent: some ToolbarContent {
        ToolbarItemGroup {
            Menu {
                Picker("Category", selection: $categoryFilter) {
                    Text("All categories").tag(Int64?.none)
                    ForEach(state.categories) { category in
                        Text(category.name).tag(Int64?.some(category.id))
                    }
                }
                Picker("Location", selection: $locationFilter) {
                    Text("All locations").tag(Int64?.none)
                    ForEach(state.locations) { location in
                        Text(state.locationPath(id: location.id))
                            .tag(Int64?.some(location.id))
                    }
                }
                Picker("Loan status", selection: $loanedFilter) {
                    Text("Any").tag(Bool?.none)
                    Text("On loan").tag(Bool?.some(true))
                    Text("Not on loan").tag(Bool?.some(false))
                }
                Divider()
                Picker("Sort", selection: $sort) {
                    Text("Title").tag("title")
                    Text("Recently added").tag("created")
                    Text("Recently updated").tag("updated")
                }
            } label: {
                Label("Filter", systemImage: hasFilters
                      ? "line.3.horizontal.decrease.circle.fill"
                      : "line.3.horizontal.decrease.circle")
            }
            Button {
                Task { await reload() }
            } label: {
                Label("Refresh", systemImage: "arrow.clockwise")
            }
            if state.canWrite {
                Button {
                    showingEditor = true
                } label: {
                    Label("Add Item", systemImage: "plus")
                }
                .keyboardShortcut("n", modifiers: .command)
            }
        }
    }

    private var hasFilters: Bool {
        categoryFilter != nil || locationFilter != nil || loanedFilter != nil
    }

    private var listPane: some View {
        VStack(spacing: 0) {
            if let errorMessage {
                ErrorBanner(message: errorMessage).padding(10)
            }
            if items.isEmpty, !isLoading {
                EmptyStateView(
                    title: searchText.isEmpty && !hasFilters ? "No items yet" : "No matches",
                    systemImage: "books.vertical",
                    message: searchText.isEmpty && !hasFilters
                        ? (state.canWrite ? "Use + to add your first item." : "Nothing here yet.")
                        : "Try a different search or clear the filters.")
            } else {
                List(items, selection: $selection) { item in
                    ItemRow(item: item)
                        .tag(item.id)
                        .onAppear {
                            if item.id == items.last?.id, hasMore {
                                Task { await loadMore() }
                            }
                        }
                }
                .listStyle(.inset)
            }
            Divider()
            HStack {
                Text(total == 1 ? "1 item" : "\(total) items")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                if items.count < total {
                    Text("· showing \(items.count)")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                if items.count >= 5000 && Int64(items.count) < total {
                    Text("Stopped at 5000 loaded items — narrow the search")
                        .font(.caption)
                        .foregroundStyle(.orange)
                } else if paginationStalled {
                    Text("Server returned no more items")
                        .font(.caption)
                        .foregroundStyle(.orange)
                } else if hasMore {
                    Button("Load More") {
                        Task { await loadMore() }
                    }
                    .controlSize(.small)
                    .disabled(isLoading)
                }
                if isLoading { ProgressView().controlSize(.small) }
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 6)
        }
    }

    @ViewBuilder
    private var detailPane: some View {
        if let selection {
            ItemDetailView(itemID: selection) {
                // Deleted: clear selection; list reloads via dataVersion.
                self.selection = nil
            }
            .id(selection)
        } else {
            EmptyStateView(title: "Select an item", systemImage: "sidebar.right",
                           message: "Choose an item from the list to see its details and photos.")
        }
    }

    private func makeQuery(offset: Int) -> APIClient.ItemQuery {
        var query = APIClient.ItemQuery()
        query.search = searchText
        query.categoryID = categoryFilter
        query.locationID = locationFilter
        query.loaned = loanedFilter
        query.sort = sort
        query.limit = pageSize
        query.offset = offset
        return query
    }

    private var hasMore: Bool {
        // Bounded memory + the server's offset clamp: past either,
        // Load More could only re-request the same page forever.
        !paginationStalled && nextOffset < total
            && nextOffset < 1_000_000 && items.count < 5000
    }

    private func reload() async {
        guard let client = state.client else { return }
        loadGeneration += 1
        let generation = loadGeneration
        // Snapshot the query: filter/search state may change while
        // the request is in flight, and this response belongs to
        // the snapshot, not to whatever the UI shows by then.
        let query = makeQuery(offset: 0)
        isLoading = true
        defer { if generation == loadGeneration { isLoading = false } }
        _ = await perform($errorMessage) {
            let page = try await client.items(query: query)
            guard generation == loadGeneration else { return }
            items = page.items
            total = max(page.total, Int64(page.items.count))
            nextOffset = page.receivedCount
            paginationStalled = page.receivedCount == 0 && total > 0
            // Selection is kept even if filtered out of this page:
            // the detail pane reloads by ID and shows its own
            // unavailable state if the item is gone.
        }
    }

    private func loadMore() async {
        guard let client = state.client, !isLoading, hasMore else { return }
        let generation = loadGeneration
        let offset = nextOffset
        let query = makeQuery(offset: offset)
        isLoading = true
        defer { if generation == loadGeneration { isLoading = false } }
        _ = await perform($errorMessage) {
            let page = try await client.items(query: query)
            guard generation == loadGeneration else { return }
            let known = Set(items.map(\.id))
            let fresh = page.items.filter { !known.contains($0.id) }
            items.append(contentsOf: fresh)
            total = max(page.total, Int64(items.count))
            // Advance by rows received, not rows kept, so a page of
            // duplicates cannot be re-requested forever.
            nextOffset = offset + page.receivedCount
            if page.receivedCount > 0 && fresh.isEmpty {
                // Whole page was duplicates: the server is repeating
                // itself; stop instead of paging to the offset clamp.
                paginationStalled = true
            }
            if page.receivedCount == 0 {
                // Server claims more exist but sent none: say so
                // instead of silently stopping (or looping).
                paginationStalled = Int64(nextOffset) < total
            }
        }
    }
}

struct ItemRow: View {
    let item: Item

    var body: some View {
        HStack(spacing: 10) {
            Group {
                if let photoID = item.photoIDs.first {
                    PhotoImage(photoID: photoID)
                } else {
                    ZStack {
                        Rectangle().fill(Color.secondary.opacity(0.1))
                        Image(systemName: "book.closed")
                            .foregroundStyle(.secondary)
                    }
                }
            }
            .frame(width: 44, height: 56)
            .clipShape(RoundedRectangle(cornerRadius: 6))

            VStack(alignment: .leading, spacing: 2) {
                Text(item.title)
                    .font(.body.weight(.medium))
                    .lineLimit(2)
                if !item.creator.isEmpty {
                    Text(item.creator)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                }
                HStack(spacing: 6) {
                    if !item.categoryName.isEmpty {
                        Text(item.categoryName)
                    }
                    if !item.locationName.isEmpty {
                        Text("· \(item.locationName)")
                    }
                    if item.isPrivate {
                        Label("Private", systemImage: "lock.fill")
                    }
                }
                .font(.caption)
                .foregroundStyle(.secondary)
                .lineLimit(1)
            }
            Spacer()
            VStack(alignment: .trailing, spacing: 4) {
                RatingStars(rating: item.rating)
                if let loan = item.activeLoan {
                    Label(loan.isOverdue ? "Overdue" : "On loan",
                          systemImage: "arrow.left.arrow.right")
                        .font(.caption2.weight(.medium))
                        .foregroundStyle(loan.isOverdue ? Color.red : Color.orange)
                }
            }
        }
        .padding(.vertical, 3)
    }
}
