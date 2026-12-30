import AgenticCore
import SwiftUI

struct LoansView: View {
    @EnvironmentObject private var state: AppState

    @State private var loans: [Loan] = []
    @State private var filter: LoanFilter = .active
    @State private var isLoading = false
    @State private var errorMessage: String?
    @State private var loadGeneration = 0
    /// Next server offset; the loans endpoint has no total, so a
    /// full page means there may be more (shown explicitly, never
    /// silently truncated at the first page).
    @State private var nextOffset = 0
    @State private var hasMore = false
    private let pageSize = 500

    private enum LoanFilter: String, CaseIterable, Identifiable {
        case active, returned, all
        var id: String { rawValue }
        var label: String {
            switch self {
            case .active: return "On loan"
            case .returned: return "Returned"
            case .all: return "All"
            }
        }
        var activeValue: Bool? {
            switch self {
            case .active: return true
            case .returned: return false
            case .all: return nil
            }
        }
    }

    var body: some View {
        VStack(spacing: 0) {
            if let errorMessage {
                ErrorBanner(message: errorMessage).padding(12)
            }
            if loans.isEmpty, !isLoading {
                EmptyStateView(
                    title: filter == .active ? "Nothing on loan" : "No loans here",
                    systemImage: "arrow.left.arrow.right",
                    message: filter == .active
                        ? "Lend an item from its detail page and it will show up here."
                        : "Loan history will appear here.")
            } else {
                List {
                    ForEach(loans) { loan in
                        loanRow(loan)
                            .onAppear {
                                if loan.id == loans.last?.id, hasMore {
                                    Task { await loadMore() }
                                }
                            }
                    }
                    if hasMore {
                        HStack {
                            Text("Showing \(loans.count) loans — there may be more.")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                            Spacer()
                            Button("Load More") {
                                Task { await loadMore() }
                            }
                            .disabled(isLoading)
                        }
                    }
                }
            }
        }
        .navigationTitle("Loans")
        .toolbar {
            ToolbarItem {
                Picker("Show", selection: $filter) {
                    ForEach(LoanFilter.allCases) { option in
                        Text(option.label).tag(option)
                    }
                }
                .pickerStyle(.segmented)
                .frame(width: 240)
            }
            ToolbarItem {
                Button {
                    Task { await load() }
                } label: {
                    Label("Refresh", systemImage: "arrow.clockwise")
                }
            }
        }
        .task(id: state.dataVersion) {
            await load()
        }
        .onChange(of: filter) { _, _ in
            Task { await load() }
        }
    }

    private func loanRow(_ loan: Loan) -> some View {
        HStack(spacing: 12) {
            Image(systemName: loan.isActive
                  ? (loan.isOverdue ? "exclamationmark.circle.fill" : "arrow.left.arrow.right.circle.fill")
                  : "checkmark.circle.fill")
                .foregroundStyle(loan.isActive
                                 ? (loan.isOverdue ? Color.red : Color.orange)
                                 : Color.green)
                .font(.title3)
            VStack(alignment: .leading, spacing: 2) {
                Text(loan.itemTitle.isEmpty ? "Item \(loan.itemID)" : loan.itemTitle)
                    .font(.body.weight(.medium))
                Text("Borrower: \(loan.borrower)")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                Text(detailLine(loan))
                    .font(.caption)
                    .foregroundStyle(loan.isOverdue ? Color.red : Color.secondary)
                if !loan.notes.isEmpty {
                    Text(loan.notes)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
            Spacer()
            if loan.isActive, state.canWrite {
                Button("Mark Returned") {
                    Task { await returnLoan(loan) }
                }
            }
        }
        .padding(.vertical, 4)
    }

    private func detailLine(_ loan: Loan) -> String {
        var parts = ["Loaned \(AgenticDate.display(loan.loanedAt))"]
        if let due = loan.dueAt {
            parts.append("due \(AgenticDate.display(due))" + (loan.isOverdue ? " (overdue)" : ""))
        }
        if let returned = loan.returnedAt {
            parts.append("returned \(AgenticDate.display(returned))")
        }
        return parts.joined(separator: " · ")
    }

    private func load() async {
        guard let client = state.client else { return }
        loadGeneration += 1
        let generation = loadGeneration
        let active = filter.activeValue
        isLoading = true
        defer { if generation == loadGeneration { isLoading = false } }
        _ = await perform($errorMessage) {
            let page = try await client.loans(active: active, limit: pageSize)
            guard generation == loadGeneration else { return }
            loans = page.loans
            nextOffset = page.receivedCount
            hasMore = page.receivedCount == pageSize
        }
    }

    private func loadMore() async {
        guard let client = state.client, !isLoading, hasMore else { return }
        let generation = loadGeneration
        let active = filter.activeValue
        let offset = nextOffset
        isLoading = true
        defer { if generation == loadGeneration { isLoading = false } }
        _ = await perform($errorMessage) {
            let page = try await client.loans(active: active, limit: pageSize,
                                              offset: offset)
            guard generation == loadGeneration else { return }
            let known = Set(loans.map(\.id))
            let fresh = page.loans.filter { !known.contains($0.id) }
            loans.append(contentsOf: fresh)
            nextOffset = offset + page.receivedCount
            // Stop on a duplicate-only page, at the server offset
            // clamp, and at a bounded in-memory row count.
            hasMore = page.receivedCount == pageSize && !fresh.isEmpty
                && nextOffset < 1_000_000 && loans.count < 5000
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
}
