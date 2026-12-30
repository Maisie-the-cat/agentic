// Package models defines the JSON-facing domain types.
package models

type Category struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Icon      string `json:"icon"`
	Color     string `json:"color"`
	CreatedAt string `json:"created_at"`
}

type Location struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	ParentID *int64 `json:"parent_id"`
	Notes    string `json:"notes"`
	// Visibility is "shared" (every household member) or "private"
	// (only OwnerID and the admin token). Legacy rows are shared.
	Visibility string `json:"visibility"`
	OwnerID    *int64 `json:"owner_id"`
}

type Loan struct {
	ID         int64   `json:"id"`
	ItemID     int64   `json:"item_id"`
	ItemTitle  string  `json:"item_title"`
	Borrower   string  `json:"borrower"`
	LoanedAt   string  `json:"loaned_at"`
	DueAt      *string `json:"due_at"`
	ReturnedAt *string `json:"returned_at"`
	Notes      string  `json:"notes"`
}

type Photo struct {
	ID        int64  `json:"id"`
	ItemID    int64  `json:"item_id"`
	Filename  string `json:"filename"`
	Mime      string `json:"mime"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"created_at"`
}

type Item struct {
	ID                 int64    `json:"id"`
	Title              string   `json:"title"`
	Creator            string   `json:"creator"`
	CategoryID         *int64   `json:"category_id"`
	CategoryName       string   `json:"category_name"`
	Format             string   `json:"format"`
	Platform           string   `json:"platform"`
	Condition          string   `json:"condition"`
	LocationID         *int64   `json:"location_id"`
	LocationName       string   `json:"location_name"`
	Barcode            string   `json:"barcode"`
	ISBN               string   `json:"isbn"`
	PurchasePriceCents *int64   `json:"purchase_price_cents"`
	PurchaseDate       string   `json:"purchase_date"`
	PurchaseSource     string   `json:"purchase_source"`
	Notes              string   `json:"notes"`
	Rating             *int     `json:"rating"`
	Tags               []string `json:"tags"`
	PhotoIDs           []int64  `json:"photo_ids"`
	ActiveLoan         *Loan    `json:"active_loan"`
	Visibility         string   `json:"visibility"`
	OwnerID            *int64   `json:"owner_id"`
	CreatedAt          string   `json:"created_at"`
	UpdatedAt          string   `json:"updated_at"`
}

// ItemInput is the create/update payload. PUT is a full replacement.
type ItemInput struct {
	Title              string   `json:"title"`
	Creator            string   `json:"creator"`
	CategoryID         *int64   `json:"category_id"`
	Format             string   `json:"format"`
	Platform           string   `json:"platform"`
	Condition          string   `json:"condition"`
	LocationID         *int64   `json:"location_id"`
	Barcode            string   `json:"barcode"`
	ISBN               string   `json:"isbn"`
	PurchasePriceCents *int64   `json:"purchase_price_cents"`
	PurchaseDate       string   `json:"purchase_date"`
	PurchaseSource     string   `json:"purchase_source"`
	Notes              string   `json:"notes"`
	Rating             *int     `json:"rating"`
	Tags               []string `json:"tags"`
	// ExpectedUpdatedAt is optional optimistic concurrency for PUT:
	// when present (or sent as an If-Match header) the update only
	// applies if the item is still at that updated_at, else 409.
	// Absent means unconditional, so older clients keep working.
	ExpectedUpdatedAt *string `json:"expected_updated_at,omitempty"`
	// Visibility/OwnerID are optional household fields. Absent on
	// create means shared, owned by the creator; absent on PUT means
	// unchanged. Only the owner or admin may change them.
	Visibility *string `json:"visibility,omitempty"`
	OwnerID    *int64  `json:"owner_id,omitempty"`
}

type Tag struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

// CrashReport is one opt-in crash report uploaded by a client to
// the user's own server. It carries no inventory data and no
// credential: text fields are scrubbed on the client and again on
// the server before storage (see internal/api/crash_reports.go).
type CrashReport struct {
	ID             int64  `json:"id"`
	ClientReportID string `json:"client_report_id"`
	OccurredAt     string `json:"occurred_at"`
	CreatedAt      string `json:"created_at"`
	AppVersion     string `json:"app_version"`
	AndroidVersion string `json:"android_version"`
	DeviceModel    string `json:"device_model"`
	ExceptionType  string `json:"exception_type"`
	StackTrace     string `json:"stack_trace"`
}

// CrashReportSummary is a CrashReport without the stack trace, for
// list responses.
type CrashReportSummary struct {
	ID             int64  `json:"id"`
	ClientReportID string `json:"client_report_id"`
	OccurredAt     string `json:"occurred_at"`
	CreatedAt      string `json:"created_at"`
	AppVersion     string `json:"app_version"`
	AndroidVersion string `json:"android_version"`
	DeviceModel    string `json:"device_model"`
	ExceptionType  string `json:"exception_type"`
}

// CrashReportInput is the POST /crash-reports payload.
// ClientReportID is a random per-report id generated by the client
// so a retried upload does not duplicate; it identifies the
// report, not the user or device.
type CrashReportInput struct {
	ClientReportID string `json:"client_report_id"`
	OccurredAt     string `json:"occurred_at"`
	AppVersion     string `json:"app_version"`
	AndroidVersion string `json:"android_version"`
	DeviceModel    string `json:"device_model"`
	ExceptionType  string `json:"exception_type"`
	StackTrace     string `json:"stack_trace"`
}
