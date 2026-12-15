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
}

type Loan struct {
	ID         int64   `json:"id"`
	ItemID     int64   `json:"item_id"`
	ItemTitle  string  `json:"item_title,omitempty"`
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
	CategoryName       string   `json:"category_name,omitempty"`
	Format             string   `json:"format"`
	Platform           string   `json:"platform"`
	Condition          string   `json:"condition"`
	LocationID         *int64   `json:"location_id"`
	LocationName       string   `json:"location_name,omitempty"`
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
}

type Tag struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Count int64  `json:"count"`
}
