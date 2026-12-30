// Extended statistics. All figures are computed over the items
// visible to the requesting principal only: a household member's
// stats never include (or leak counts of) another member's private
// items. The original fields (total_items, by_category, by_location,
// total_value_cents, active_loans) keep their exact shapes; new
// fields are additive.
package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) stats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := principalFrom(ctx)
	var result map[string]any
	err := s.readSnapshot(ctx, func(q querier) error {
		var err error
		result, err = computeStats(ctx, q, p)
		return err
	})
	if err != nil {
		s.fail(w, err)
		return
	}
	body, err := json.Marshal(result)
	if err != nil {
		s.fail(w, err)
		return
	}
	sum := sha256.Sum256(append([]byte(strconv.FormatInt(p.ID, 10)+":"), body...))
	etag := `"stats-` + strconv.FormatInt(p.ID, 10) + `-` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", etag)
	if match := strings.TrimSpace(r.Header.Get("If-None-Match")); match == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	_, _ = w.Write(append(body, '\n'))
}

func computeStats(ctx context.Context, q querier, p principal) (map[string]any, error) {
	frag, args := p.visibleItemSQL()
	// visible is a CTE-free repeated fragment; every query below
	// joins/filters items through it with the same bound args.
	var total, activeLoans int
	var totalValue sql.NullInt64
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(items.purchase_price_cents),0) FROM items WHERE `+frag, args...).
		Scan(&total, &totalValue); err != nil {
		return nil, err
	}
	if err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM loans JOIN items ON items.id=loans.item_id
		 WHERE loans.returned_at IS NULL AND `+frag, args...).Scan(&activeLoans); err != nil {
		return nil, err
	}

	const maxStatsGroups = 1000
	truncated := map[string]bool{}
	byIDName := func(query string) ([]map[string]any, error) {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var id sql.NullInt64
			var name string
			var count int
			var value sql.NullInt64
			if err := rows.Scan(&id, &name, &count, &value); err != nil {
				return nil, err
			}
			entry := map[string]any{"name": name, "count": count, "value_cents": value.Int64}
			if id.Valid {
				entry["id"] = id.Int64
			} else {
				entry["id"] = nil
			}
			out = append(out, entry)
		}
		return out, rows.Err()
	}
	byCategory, err := byIDName(`SELECT c.id, COALESCE(c.name,'Uncategorised'), COUNT(items.id),
		COALESCE(SUM(items.purchase_price_cents),0)
		FROM items LEFT JOIN categories c ON c.id=items.category_id
		WHERE ` + frag + `
		GROUP BY c.id ORDER BY COUNT(items.id) DESC, COALESCE(c.name_fold,'') LIMIT 1001`)
	if err != nil {
		return nil, err
	}
	byLocation, err := byIDName(`SELECT l.id, COALESCE(l.name,'No location'), COUNT(items.id),
		COALESCE(SUM(items.purchase_price_cents),0)
		FROM items LEFT JOIN locations l ON l.id=items.location_id
		WHERE ` + frag + `
		GROUP BY l.id ORDER BY COUNT(items.id) DESC, COALESCE(l.name,'No location') COLLATE NOCASE LIMIT 1001`)
	if err != nil {
		return nil, err
	}
	// A private location of another member must not appear by name
	// just because a shared item sits in it: fold those into
	// "No location" for this principal. (Admin sees them normally;
	// the owner sees their own.)
	if !p.Admin {
		hidden := map[int64]bool{}
		rows, err := q.QueryContext(ctx, `SELECT location_id,visibility,owner_id FROM location_visibility`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var locID int64
			var vis string
			var owner sql.NullInt64
			if err := rows.Scan(&locID, &vis, &owner); err != nil {
				rows.Close()
				return nil, err
			}
			var ownerPtr *int64
			if owner.Valid {
				ownerPtr = &owner.Int64
			}
			if !canSee(p, vis, ownerPtr) {
				hidden[locID] = true
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(hidden) > 0 {
			merged := []map[string]any{}
			var noLoc map[string]any
			for _, e := range byLocation {
				if id, ok := e["id"].(int64); ok && hidden[id] {
					e = map[string]any{"id": nil, "name": "No location",
						"count": e["count"], "value_cents": e["value_cents"]}
				}
				if e["id"] == nil {
					if noLoc == nil {
						noLoc = e
						merged = append(merged, e)
					} else {
						noLoc["count"] = noLoc["count"].(int) + e["count"].(int)
						noLoc["value_cents"] = noLoc["value_cents"].(int64) + e["value_cents"].(int64)
					}
					continue
				}
				merged = append(merged, e)
			}
			byLocation = merged
		}
	}

	if len(byCategory) > maxStatsGroups {
		byCategory = byCategory[:maxStatsGroups]
		truncated["by_category"] = true
	}
	if len(byLocation) > maxStatsGroups {
		byLocation = byLocation[:maxStatsGroups]
		truncated["by_location"] = true
	}
	byName := func(name string, limit int, query string, extra ...any) ([]map[string]any, error) {
		rows, err := q.QueryContext(ctx, query, append(append([]any{}, args...), extra...)...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []map[string]any{}
		for rows.Next() {
			var name string
			var count int
			if err := rows.Scan(&name, &count); err != nil {
				return nil, err
			}
			out = append(out, map[string]any{"name": name, "count": count})
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(out) > limit {
			out = out[:limit]
			truncated[name] = true
		}
		return out, nil
	}
	byTag, err := byName("by_tag", 100, `SELECT t.name, COUNT(items.id) FROM tags t
		JOIN item_tags it ON it.tag_id=t.id JOIN items ON items.id=it.item_id
		WHERE `+frag+` GROUP BY t.id ORDER BY COUNT(items.id) DESC, t.name_fold LIMIT 101`)
	if err != nil {
		return nil, err
	}
	byFormat, err := byName("by_format", 100, `SELECT CASE WHEN items.format='' THEN 'Unknown' ELSE items.format END, COUNT(*)
		FROM items WHERE `+frag+` GROUP BY 1 ORDER BY COUNT(*) DESC, 1 COLLATE NOCASE LIMIT 101`)
	if err != nil {
		return nil, err
	}
	byPlatform, err := byName("by_platform", 100, `SELECT CASE WHEN items.platform='' THEN 'Unknown' ELSE items.platform END, COUNT(*)
		FROM items WHERE `+frag+` GROUP BY 1 ORDER BY COUNT(*) DESC, 1 COLLATE NOCASE LIMIT 101`)
	if err != nil {
		return nil, err
	}
	byCondition, err := byName("by_condition", 100, `SELECT CASE WHEN items.condition='' THEN 'Unknown' ELSE items.condition END, COUNT(*)
		FROM items WHERE `+frag+` GROUP BY 1 ORDER BY COUNT(*) DESC, 1 COLLATE NOCASE LIMIT 101`)
	if err != nil {
		return nil, err
	}
	topCreators, err := byName("top_creators", 20, `SELECT items.creator, COUNT(*) FROM items
		WHERE items.creator<>'' AND `+frag+`
		GROUP BY items.creator ORDER BY COUNT(*) DESC, items.creator COLLATE NOCASE LIMIT 21`)
	if err != nil {
		return nil, err
	}
	byPurchaseYear, err := byName("by_purchase_year", maxStatsGroups, `SELECT substr(items.purchase_date,1,4), COUNT(*) FROM items
		WHERE length(items.purchase_date)>=4 AND `+frag+`
		GROUP BY 1 ORDER BY 1 LIMIT 1001`)
	if err != nil {
		return nil, err
	}

	// Ratings.
	ratingDist := []map[string]any{}
	var ratedCount int
	var ratingAvg sql.NullFloat64
	if err := q.QueryRowContext(ctx, `SELECT COUNT(items.rating), AVG(items.rating)
		FROM items WHERE `+frag, args...).Scan(&ratedCount, &ratingAvg); err != nil {
		return nil, err
	}
	{
		rows, err := q.QueryContext(ctx, `SELECT items.rating, COUNT(*) FROM items
			WHERE items.rating IS NOT NULL AND `+frag+` GROUP BY items.rating ORDER BY items.rating`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rating, count int
			if err := rows.Scan(&rating, &count); err != nil {
				rows.Close()
				return nil, err
			}
			ratingDist = append(ratingDist, map[string]any{"rating": rating, "count": count})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// Value aggregates.
	var priced, unpriced int
	var minPrice, maxPrice sql.NullInt64
	var avgPrice sql.NullFloat64
	if err := q.QueryRowContext(ctx, `SELECT COUNT(items.purchase_price_cents),
		COUNT(*)-COUNT(items.purchase_price_cents),
		MIN(items.purchase_price_cents), MAX(items.purchase_price_cents),
		AVG(items.purchase_price_cents) FROM items WHERE `+frag, args...).
		Scan(&priced, &unpriced, &minPrice, &maxPrice, &avgPrice); err != nil {
		return nil, err
	}

	// Completeness / housekeeping.
	var noPhoto, noLocation, noCategory, noBarcode, photoCount int
	if err := q.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM items WHERE `+frag+` AND NOT EXISTS (SELECT 1 FROM photos WHERE photos.item_id=items.id)),
		(SELECT COUNT(*) FROM items WHERE `+frag+` AND items.location_id IS NULL),
		(SELECT COUNT(*) FROM items WHERE `+frag+` AND items.category_id IS NULL),
		(SELECT COUNT(*) FROM items WHERE `+frag+` AND items.barcode='' AND items.isbn=''),
		(SELECT COUNT(*) FROM photos JOIN items ON items.id=photos.item_id WHERE `+frag+`)`,
		repeatArgs(args, 5)...).Scan(&noPhoto, &noLocation, &noCategory, &noBarcode, &photoCount); err != nil {
		return nil, err
	}
	var dupBarcodeGroups, dupBarcodeItems int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(n),0) FROM (
		SELECT COUNT(*) AS n FROM items WHERE items.barcode<>'' AND `+frag+`
		GROUP BY items.barcode HAVING COUNT(*)>1)`, args...).
		Scan(&dupBarcodeGroups, &dupBarcodeItems); err != nil {
		return nil, err
	}

	// Visibility split (visible items only).
	var sharedCount, privateCount int
	if err := q.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN COALESCE(iv.visibility,'shared')='shared' THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN iv.visibility='private' THEN 1 ELSE 0 END),0)
		FROM items LEFT JOIN item_visibility iv ON iv.item_id=items.id WHERE `+frag, args...).
		Scan(&sharedCount, &privateCount); err != nil {
		return nil, err
	}

	// Growth.
	nowT := time.Now().UTC()
	added := map[string]any{}
	for label, days := range map[string]int{"last_30_days": 30, "last_90_days": 90, "last_365_days": 365} {
		var n int
		cutoff := nowT.AddDate(0, 0, -days).Format(time.RFC3339)
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM items
			WHERE items.created_at>=? AND `+frag, append([]any{cutoff}, args...)...).Scan(&n); err != nil {
			return nil, err
		}
		added[label] = n
	}
	addedByMonth := []map[string]any{}
	{
		rows, err := q.QueryContext(ctx, `SELECT substr(items.created_at,1,7), COUNT(*) FROM items
			WHERE items.created_at>=? AND `+frag+` GROUP BY 1 ORDER BY 1`,
			append([]any{nowT.AddDate(-1, 0, 0).Format(time.RFC3339)}, args...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var name string
			var count int
			if err := rows.Scan(&name, &count); err != nil {
				rows.Close()
				return nil, err
			}
			addedByMonth = append(addedByMonth, map[string]any{"name": name, "count": count})
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	// Loans detail.
	today := nowT.Format("2006-01-02")
	var overdue, dueNext7, returned int
	var avgLoanDays sql.NullFloat64
	if err := q.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM loans JOIN items ON items.id=loans.item_id
		 WHERE loans.returned_at IS NULL AND loans.due_at IS NOT NULL
		 AND substr(loans.due_at,1,10) < ? AND `+frag+`),
		(SELECT COUNT(*) FROM loans JOIN items ON items.id=loans.item_id
		 WHERE loans.returned_at IS NULL AND loans.due_at IS NOT NULL
		 AND substr(loans.due_at,1,10) >= ? AND substr(loans.due_at,1,10) <= ? AND `+frag+`),
		(SELECT COUNT(*) FROM loans JOIN items ON items.id=loans.item_id
		 WHERE loans.returned_at IS NOT NULL AND `+frag+`),
		(SELECT AVG(julianday(loans.returned_at)-julianday(loans.loaned_at))
		 FROM loans JOIN items ON items.id=loans.item_id
		 WHERE loans.returned_at IS NOT NULL AND `+frag+`)`,
		loanStatsArgs(args, today, nowT.AddDate(0, 0, 7).Format("2006-01-02"))...).
		Scan(&overdue, &dueNext7, &returned, &avgLoanDays); err != nil {
		return nil, err
	}

	result := map[string]any{
		"total_items":       total,
		"by_category":       byCategory,
		"by_location":       byLocation,
		"total_value_cents": totalValue.Int64,
		"truncated":         truncated,
		"active_loans":      activeLoans,
		// Extensions (additive).
		"by_tag":           byTag,
		"by_format":        byFormat,
		"by_platform":      byPlatform,
		"by_condition":     byCondition,
		"by_purchase_year": byPurchaseYear,
		"top_creators":     topCreators,
		"ratings": map[string]any{
			"rated": ratedCount, "unrated": total - ratedCount,
			"average": nullFloat(ratingAvg), "distribution": ratingDist,
		},
		"value": map[string]any{
			"priced_items": priced, "unpriced_items": unpriced,
			"min_cents": nullInt(minPrice), "max_cents": nullInt(maxPrice),
			"average_cents": nullFloat(avgPrice),
		},
		"completeness": map[string]any{
			"without_photo": noPhoto, "without_location": noLocation,
			"without_category": noCategory, "without_barcode_or_isbn": noBarcode,
			"photos":                   photoCount,
			"duplicate_barcode_groups": dupBarcodeGroups,
			"duplicate_barcode_items":  dupBarcodeItems,
		},
		"visibility":     map[string]any{"shared": sharedCount, "private": privateCount},
		"added":          added,
		"added_by_month": addedByMonth,
		"loans": map[string]any{
			"active": activeLoans, "overdue": overdue,
			"due_next_7_days": dueNext7, "returned": returned,
			"average_loan_days": nullFloat(avgLoanDays),
		},
	}
	return result, nil
}

func repeatArgs(args []any, n int) []any {
	var out []any
	for i := 0; i < n; i++ {
		out = append(out, args...)
	}
	return out
}

// loanStatsArgs interleaves the date parameters with the visibility
// fragment args in the order the placeholders appear.
func loanStatsArgs(fragArgs []any, today, next7 string) []any {
	out := []any{today}
	out = append(out, fragArgs...)
	out = append(out, today, next7)
	out = append(out, fragArgs...)
	out = append(out, fragArgs...)
	out = append(out, fragArgs...)
	return out
}

func nullInt(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

func nullFloat(v sql.NullFloat64) any {
	if !v.Valid {
		return nil
	}
	return v.Float64
}
