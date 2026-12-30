import AgenticCore
import SwiftUI

/// Add / edit item. PUT is a full replacement server-side, so every
/// field is sent; visibility is only sent when it changed (or on
/// create), because only the owner/admin may change it and sending
/// it unchanged as another member would 403 an otherwise fine edit.
/// `expected_updated_at` guards against overwriting a concurrent edit.
struct ItemEditorView: View {
    @EnvironmentObject private var state: AppState
    @Environment(\.dismiss) private var dismiss

    let existing: Item?
    var onSaved: (Item) -> Void

    @State private var title = ""
    @State private var creator = ""
    @State private var categoryID: Int64?
    @State private var format = ""
    @State private var platform = ""
    @State private var condition = ""
    @State private var locationID: Int64?
    @State private var barcode = ""
    @State private var isbn = ""
    @State private var priceText = ""
    @State private var purchaseDate = ""
    @State private var purchaseSource = ""
    @State private var notes = ""
    @State private var rating = 0 // 0 = unrated in the editor
    @State private var tagsText = ""
    @State private var visibility = "shared"
    @State private var errorMessage: String?
    @State private var isSaving = false
    @State private var didLoad = false
    /// One key per editor session: retrying Save after a lost
    /// response must not create a duplicate item.
    @State private var idempotencyKey = UUID().uuidString

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                Text(existing == nil ? "Add Item" : "Edit Item")
                    .font(.headline)
                Spacer()
            }
            .padding([.top, .horizontal], 20)
            .padding(.bottom, 8)

            if let errorMessage {
                ErrorBanner(message: errorMessage)
                    .padding(.horizontal, 20)
            }

            Form {
                Section("Item") {
                    TextField("Title (required)", text: $title)
                    TextField("Creator", text: $creator)
                    Picker("Category", selection: $categoryID) {
                        Text("None").tag(Int64?.none)
                        if let categoryID,
                           !state.categories.contains(where: { $0.id == categoryID }) {
                            Text("(current category #\(categoryID), not in list — kept)")
                                .tag(Int64?.some(categoryID))
                        }
                        ForEach(categoryOptions) { category in
                            Text(category.name).tag(Int64?.some(category.id))
                        }
                    }
                    TextField("Format", text: $format, prompt: Text("Paperback, Blu-ray, …"))
                    TextField("Platform", text: $platform, prompt: Text("PS5, Switch, …"))
                    TextField("Condition", text: $condition, prompt: Text("Good, Mint, …"))
                    Picker("Location", selection: $locationID) {
                        Text("None").tag(Int64?.none)
                        if let locationID,
                           !state.locations.contains(where: { $0.id == locationID }) {
                            Text("(current location #\(locationID), not in list — kept)")
                                .tag(Int64?.some(locationID))
                        }
                        ForEach(locationOptions) { location in
                            Text(state.locationPath(id: location.id)
                                 + (location.isPrivate ? " (private)" : ""))
                                .tag(Int64?.some(location.id))
                        }
                    }
                    Picker("Rating", selection: $rating) {
                        Text("Unrated").tag(0)
                        ForEach(1...5, id: \.self) { value in
                            Text(String(repeating: "★", count: value)).tag(value)
                        }
                    }
                    Picker("Visibility", selection: $visibility) {
                        if visibility != "shared" && visibility != "private" {
                            // Unknown stored value: an explicit
                            // unchanged option, never a silent
                            // default to shared (publishing it).
                            Text("(unchanged: \(visibility))").tag(visibility)
                        }
                        Text("Shared with household").tag("shared")
                        Text("Private (only me / admin)").tag("private")
                    }
                }
                Section("Identifiers & purchase") {
                    TextField("Barcode", text: $barcode)
                    TextField("ISBN", text: $isbn)
                    TextField("Purchase price", text: $priceText, prompt: Text("12.99"))
                    TextField("Purchase date", text: $purchaseDate, prompt: Text("YYYY-MM-DD"))
                    TextField("Purchase source", text: $purchaseSource)
                }
                Section("Tags & notes") {
                    TextField("Tags (comma-separated)", text: $tagsText,
                              prompt: Text("sci-fi, classic"))
                    TextField("Notes", text: $notes, axis: .vertical)
                        .lineLimit(3...8)
                }
            }
            .formStyle(.grouped)

            HStack {
                Spacer()
                Button("Cancel") { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button(existing == nil ? "Add" : "Save") {
                    Task { await save() }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(title.trimmingCharacters(in: .whitespaces).isEmpty || isSaving)
            }
            .padding(20)
        }
        .frame(width: 560, height: 640)
        .onAppear { loadOnce() }
    }

    /// First 1000 options, plus the current selection if it sits
    /// beyond them: a picker whose selection has no matching tag
    /// can silently reset to None, clearing the field on save.
    private var categoryOptions: [ItemCategory] {
        var options = Array(state.categories.prefix(1000))
        if let categoryID,
           !options.contains(where: { $0.id == categoryID }),
           let selected = state.categories.first(where: { $0.id == categoryID }) {
            options.append(selected)
        }
        return options
    }

    private var locationOptions: [Location] {
        var options = Array(state.locations.prefix(1000))
        if let locationID,
           !options.contains(where: { $0.id == locationID }),
           let selected = state.locations.first(where: { $0.id == locationID }) {
            options.append(selected)
        }
        return options
    }

    private func loadOnce() {
        guard !didLoad else { return }
        didLoad = true
        guard let existing else { return }
        title = existing.title
        creator = existing.creator
        categoryID = existing.categoryID
        format = existing.format
        platform = existing.platform
        condition = existing.condition
        locationID = existing.locationID
        barcode = existing.barcode
        isbn = existing.isbn
        priceText = Money.editableText(cents: existing.purchasePriceCents)
        // Server may return RFC 3339; the editor works in plain dates.
        purchaseDate = String(existing.purchaseDate.prefix(10))
        purchaseSource = existing.purchaseSource
        notes = existing.notes
        // Malformed ratings are already nil after decoding; clamp
        // again so the picker always has a matching tag.
        rating = min(max(existing.rating ?? 0, 0), 5)
        tagsText = existing.tags.joined(separator: ", ")
        visibility = existing.visibility
    }

    private func save() async {
        guard !isSaving else { return }
        guard let client = state.client else {
            errorMessage = APIError.notConnected.userMessage
            return
        }
        let price: Int64?
        switch Money.parseCents(priceText) {
        case .success(let cents):
            price = cents
        case .failure(let error):
            errorMessage = error.message
            return
        }
        let trimmedDate = purchaseDate.trimmingCharacters(in: .whitespaces)
        if !trimmedDate.isEmpty && !AgenticDate.isPlainDate(trimmedDate) {
            errorMessage = "Purchase date must be a real date as YYYY-MM-DD, or empty."
            return
        }
        // Server field caps, checked here so the sheet stays open
        // with input intact instead of failing after dismissal.
        let caps: [(String, Int)] = [
            (title, 500), (creator, 500), (purchaseSource, 500),
            (format, 200), (platform, 200), (condition, 200),
            (barcode, 100), (isbn, 100), (notes, 10_000)]
        if caps.contains(where: {
            $0.0.trimmingCharacters(in: .whitespaces).count > $0.1
        }) {
            errorMessage = "A field is longer than the server allows "
                + "(title/creator/source 500, format/platform/condition "
                + "200, barcode/ISBN 100, notes 10000 characters)."
            return
        }
        let tags = parseTags(tagsText)
        if tags.count > 50 || tags.contains(where: { $0.count > 100 }) {
            errorMessage = "At most 50 tags, each at most 100 characters."
            return
        }

        let visibilityChanged = existing == nil || visibility != existing?.visibility
        let input = ItemInput(
            title: title.trimmingCharacters(in: .whitespaces),
            creator: creator.trimmingCharacters(in: .whitespaces),
            categoryID: categoryID,
            format: format.trimmingCharacters(in: .whitespaces),
            platform: platform.trimmingCharacters(in: .whitespaces),
            condition: condition.trimmingCharacters(in: .whitespaces),
            locationID: locationID,
            barcode: barcode.trimmingCharacters(in: .whitespaces),
            isbn: isbn.trimmingCharacters(in: .whitespaces),
            purchasePriceCents: price,
            // An unchanged timestamp purchase_date keeps its time:
            // the editor only shows the plain-date prefix, and
            // saving that would silently truncate the value.
            purchaseDate: (existing != nil
                           && trimmedDate == String(existing!.purchaseDate.prefix(10))
                           && existing!.purchaseDate.count > 10)
                ? existing!.purchaseDate : trimmedDate,
            purchaseSource: purchaseSource.trimmingCharacters(in: .whitespaces),
            notes: notes,
            rating: rating == 0 ? nil : rating,
            tags: tags,
            expectedUpdatedAt: existing.flatMap { $0.updatedAt.isEmpty ? nil : $0.updatedAt },
            visibility: visibilityChanged ? visibility : nil,
            ownerID: nil
        )

        isSaving = true
        defer { isSaving = false }
        var saved: Item?
        let session = state.currentSession
        let ok = await perform($errorMessage) {
            if let existing {
                saved = try await client.updateItem(id: existing.id, input)
            } else {
                saved = try await client.createItem(input, idempotencyKey: idempotencyKey)
            }
        }
        if ok, let saved {
            state.markDataChanged(from: session)
            onSaved(saved)
            dismiss()
        }
    }
}
