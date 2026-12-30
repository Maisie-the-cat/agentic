import AgenticCore
import Charts
import SwiftUI

struct DashboardView: View {
    @EnvironmentObject private var state: AppState
    @State private var stats: Stats?
    @State private var errorMessage: String?
    @State private var isLoading = false
    @State private var loadGeneration = 0

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 20) {
                if let errorMessage {
                    ErrorBanner(message: errorMessage)
                }
                if let stats {
                    cards(stats)
                    if let backup = state.backupStatus,
                       backup.exportReminderDue || backup.backupDue || backup.lastBackupError != nil {
                        backupBanner(backup)
                    }
                    charts(stats)
                    breakdowns(stats)
                } else if isLoading {
                    ProgressView("Loading statistics…")
                        .frame(maxWidth: .infinity)
                        .padding(.top, 60)
                } else {
                    EmptyStateView(title: "No statistics yet", systemImage: "chart.bar",
                                   message: "Add some items and the dashboard will fill in.")
                }
            }
            .padding(20)
        }
        .navigationTitle("Dashboard")
        .toolbar {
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
    }

    private func load() async {
        loadGeneration += 1
        let generation = loadGeneration
        isLoading = true
        defer { if generation == loadGeneration { isLoading = false } }
        _ = await perform($errorMessage) {
            let fetched = try await state.stats()
            // A slower earlier load must not overwrite a newer one.
            if generation == loadGeneration { stats = fetched }
        }
        if generation == loadGeneration {
            await state.refreshBackupStatus()
        }
    }

    private func cards(_ stats: Stats) -> some View {
        LazyVGrid(columns: [GridItem(.adaptive(minimum: 190), spacing: 12)], spacing: 12) {
            StatCard(title: "Items", value: "\(stats.totalItems)",
                     detail: "\(stats.added.last30Days) added in the last 30 days",
                     systemImage: "books.vertical", tint: .blue)
            StatCard(title: "Total value", value: Money.format(cents: stats.totalValueCents),
                     detail: "\(stats.value.pricedItems) priced · \(stats.value.unpricedItems) unpriced",
                     systemImage: "sterlingsign.circle", tint: .green)
            StatCard(title: "On loan", value: "\(stats.activeLoans)",
                     detail: stats.loans.overdue > 0
                        ? "\(stats.loans.overdue) overdue · \(stats.loans.dueNext7Days) due in 7 days"
                        : "\(stats.loans.dueNext7Days) due in the next 7 days",
                     systemImage: "arrow.left.arrow.right",
                     tint: stats.loans.overdue > 0 ? .red : .orange)
            StatCard(title: "Average rating",
                     value: stats.ratings.average.map { String(format: "%.1f ★", $0) } ?? "—",
                     detail: "\(stats.ratings.rated) rated · \(stats.ratings.unrated) unrated",
                     systemImage: "star", tint: .yellow)
            StatCard(title: "Photos", value: "\(stats.completeness.photos)",
                     detail: "\(stats.completeness.withoutPhoto) items without a photo",
                     systemImage: "photo", tint: .purple)
            StatCard(title: "Shared / private",
                     value: "\(stats.visibility.shared) / \(stats.visibility.privateCount)",
                     detail: "Visibility across the household",
                     systemImage: "person.2", tint: .teal)
        }
    }

    private func backupBanner(_ backup: BackupStatus) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            if let error = backup.lastBackupError {
                Label("Last automatic backup failed: \(error)", systemImage: "exclamationmark.triangle.fill")
                    .foregroundStyle(.red)
            }
            if backup.backupDue {
                Label("An automatic backup is due (last: \(AgenticDate.display(backup.lastBackupAt))).",
                      systemImage: "clock.badge.exclamationmark")
            }
            if backup.exportReminderDue {
                Label("No export recorded in \(backup.exportReminderDays) days — consider exporting a copy (Import section, admin only).",
                      systemImage: "square.and.arrow.up")
            }
        }
        .font(.callout)
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.orange.opacity(0.1), in: RoundedRectangle(cornerRadius: 10))
    }

    @ViewBuilder
    private func charts(_ stats: Stats) -> some View {
        HStack(alignment: .top, spacing: 16) {
            if !stats.byCategory.isEmpty {
                chartCard(title: "Items by category") {
                    // Capped: a server with thousands of categories
                    // must not produce a kilometre-tall chart, and
                    // identity is by position (names can repeat in
                    // malformed data). Counts are plotted as Int
                    // (clamping): Int64 is not a Charts Plottable.
                    Chart(Array(stats.byCategory.prefix(30).enumerated()),
                          id: \.offset) { _, bucket in
                        BarMark(
                            x: .value("Items", Int(clamping: bucket.count)),
                            y: .value("Category", bucket.name)
                        )
                        .foregroundStyle(.blue.gradient)
                        .annotation(position: .trailing) {
                            Text("\(bucket.count)").font(.caption).foregroundStyle(.secondary)
                        }
                    }
                    .chartXAxis(.hidden)
                    .frame(height: max(90, CGFloat(min(stats.byCategory.count, 30)) * 30))
                    if stats.byCategory.count > 30 {
                        Text("Showing the first 30 of \(stats.byCategory.count) categories.")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                }
            }
            if !stats.addedByMonth.isEmpty {
                chartCard(title: "Added by month") {
                    Chart(Array(stats.addedByMonth.suffix(12).enumerated()),
                          id: \.offset) { _, bucket in
                        BarMark(
                            x: .value("Month", bucket.name),
                            y: .value("Added", Int(clamping: bucket.count))
                        )
                        .foregroundStyle(.teal.gradient)
                    }
                    .frame(height: 180)
                }
            }
        }
    }

    private func chartCard<Content: View>(title: String, @ViewBuilder content: () -> Content) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(title).font(.headline)
            content()
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.secondary.opacity(0.06), in: RoundedRectangle(cornerRadius: 12))
    }

    @ViewBuilder
    private func breakdowns(_ stats: Stats) -> some View {
        LazyVGrid(columns: [GridItem(.adaptive(minimum: 280), spacing: 16, alignment: .top)], spacing: 16) {
            bucketList(title: "By location", buckets: stats.byLocation, showValue: true)
            bucketList(title: "Top creators", buckets: Array(stats.topCreators.prefix(10)), showValue: false)
            bucketList(title: "By tag", buckets: Array(stats.byTag.prefix(12)), showValue: false)
            bucketList(title: "By format", buckets: stats.byFormat, showValue: false)
            bucketList(title: "By platform", buckets: stats.byPlatform, showValue: false)
            bucketList(title: "By condition", buckets: stats.byCondition, showValue: false)
            bucketList(title: "By purchase year", buckets: stats.byPurchaseYear, showValue: false)
            completenessCard(stats)
            ratingsCard(stats)
        }
    }

    @ViewBuilder
    private func bucketList(title: String, buckets: [StatsBucket], showValue: Bool) -> some View {
        if !buckets.isEmpty {
            VStack(alignment: .leading, spacing: 8) {
                Text(title).font(.headline)
                ForEach(Array(buckets.prefix(50).enumerated()), id: \.offset) { _, bucket in
                    HStack {
                        Text(bucket.name.isEmpty ? "—" : bucket.name)
                            .lineLimit(1)
                        Spacer()
                        if showValue, bucket.valueCents > 0 {
                            Text(Money.format(cents: bucket.valueCents))
                                .foregroundStyle(.secondary)
                                .font(.callout)
                        }
                        Text("\(bucket.count)")
                            .font(.callout.weight(.medium))
                            .monospacedDigit()
                    }
                    .font(.callout)
                }
                if buckets.count > 50 {
                    Text("…and \(buckets.count - 50) more")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color.secondary.opacity(0.06), in: RoundedRectangle(cornerRadius: 12))
        }
    }

    private func completenessCard(_ stats: Stats) -> some View {
        let c = stats.completeness
        return VStack(alignment: .leading, spacing: 8) {
            Text("Completeness").font(.headline)
            completenessRow("Without photo", c.withoutPhoto)
            completenessRow("Without location", c.withoutLocation)
            completenessRow("Without category", c.withoutCategory)
            completenessRow("Without barcode/ISBN", c.withoutBarcodeOrISBN)
            if c.duplicateBarcodeGroups > 0 {
                completenessRow("Duplicate barcode groups", c.duplicateBarcodeGroups)
            }
            if let average = stats.value.averageCents {
                Divider()
                HStack {
                    Text("Average price")
                    Spacer()
                    Text(Money.format(cents: average)).fontWeight(.medium)
                }
                .font(.callout)
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.secondary.opacity(0.06), in: RoundedRectangle(cornerRadius: 12))
    }

    private func completenessRow(_ label: String, _ count: Int64) -> some View {
        HStack {
            Text(label)
            Spacer()
            Text("\(count)")
                .fontWeight(.medium)
                .monospacedDigit()
                .foregroundStyle(count > 0 ? Color.orange : Color.secondary)
        }
        .font(.callout)
    }

    @ViewBuilder
    private func ratingsCard(_ stats: Stats) -> some View {
        if !stats.ratings.distribution.isEmpty {
            VStack(alignment: .leading, spacing: 8) {
                Text("Ratings").font(.headline)
                Chart(stats.ratings.distribution) { entry in
                    BarMark(
                        x: .value("Rating", entry.rating),
                        y: .value("Items", Int(clamping: entry.count))
                    )
                    .foregroundStyle(.yellow.gradient)
                }
                .chartXScale(domain: 0...6)
                .frame(height: 110)
                if let days = stats.loans.averageLoanDays {
                    Text("Average loan: \(String(format: "%.1f", days)) days · \(stats.loans.returned) returned")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
            .padding(16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color.secondary.opacity(0.06), in: RoundedRectangle(cornerRadius: 12))
        }
    }
}
