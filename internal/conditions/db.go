package conditions

import (
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// DB evaluates conditions against the database and looks up the brands of
// referenced objects. Evaluation only considers subscribers who belong to
// the brand.
type DB struct {
	db *sqlx.DB
}

// NewDB returns a DB on db.
func NewDB(db *sqlx.DB) *DB {
	return &DB{db: db}
}

// inBrand restricts a compiled condition to the brand's subscribers; the
// brand is the compiled condition's first parameter.
func inBrand(c Compiled, brandPos int) string {
	return fmt.Sprintf("EXISTS (SELECT 1 FROM brand_subscriptions bs WHERE bs.subscriber_id = subscribers.id AND bs.brand_id = $%d) AND %s", brandPos, c.SQL)
}

// Matches reports whether a subscriber belongs to the brand and matches
// the condition. The condition must be validated.
func (d *DB) Matches(brandID, subID int, n Node) (bool, error) {
	c, err := Compile(n, brandID, 2)
	if err != nil {
		return false, err
	}
	var ok bool
	q := "SELECT EXISTS (SELECT 1 FROM subscribers WHERE subscribers.id = $1 AND " + inBrand(c, 2) + ")"
	err = d.db.Get(&ok, q, append([]any{subID}, c.Args...)...)
	return ok, err
}

// Match is a matching subscriber in a preview.
type Match struct {
	ID    int    `db:"id" json:"id"`
	Email string `db:"email" json:"email"`
	Name  string `db:"name" json:"name"`
}

// Preview returns how many of the brand's subscribers match the condition
// and the first few of them (by ID). With listIDs (not nil), only
// subscribers on one of those lists count: a user limited to some lists
// sees only their subscribers. The condition must be validated. It runs
// read-only, with a time limit.
func (d *DB) Preview(brandID int, n Node, limit int, listIDs []int) (int, []Match, error) {
	count, err := Compile(n, brandID, 1)
	if err != nil {
		return 0, nil, err
	}
	sample, err := Compile(n, brandID, 2)
	if err != nil {
		return 0, nil, err
	}
	countWhere, sampleWhere := inBrand(count, 1), inBrand(sample, 2)
	if listIDs != nil {
		lists := pq.Array(listIDs)
		count.Args = append(count.Args, lists)
		sample.Args = append(sample.Args, lists)
		onLists := "EXISTS (SELECT 1 FROM subscriber_lists pl WHERE pl.subscriber_id = subscribers.id AND pl.list_id = ANY($%d::INT[]))"
		countWhere += " AND " + fmt.Sprintf(onLists, len(count.Args))
		sampleWhere += " AND " + fmt.Sprintf(onLists, len(sample.Args)+1)
	}

	tx, err := d.db.Beginx()
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`SET TRANSACTION READ ONLY`); err != nil {
		return 0, nil, err
	}
	if _, err := tx.Exec(`SET LOCAL statement_timeout = '15s'`); err != nil {
		return 0, nil, err
	}

	var total int
	if err := tx.Get(&total, "SELECT COUNT(*) FROM subscribers WHERE "+countWhere, count.Args...); err != nil {
		return 0, nil, err
	}
	out := []Match{}
	if err := tx.Select(&out, "SELECT subscribers.id, subscribers.email, subscribers.name FROM subscribers WHERE "+sampleWhere+" ORDER BY subscribers.id LIMIT $1",
		append([]any{limit}, sample.Args...)...); err != nil {
		return 0, nil, err
	}
	return total, out, nil
}

// brands runs "SELECT id, brand_id ... WHERE id = ANY($1)".
func (d *DB) brands(q string, ids []int) (map[int]int, error) {
	var rows []struct {
		ID      int `db:"id"`
		BrandID int `db:"brand_id"`
	}
	if err := d.db.Select(&rows, q, pq.Array(ids)); err != nil {
		return nil, err
	}
	out := make(map[int]int, len(rows))
	for _, r := range rows {
		out[r.ID] = r.BrandID
	}
	return out, nil
}

// TagBrands implements Lookup.
func (d *DB) TagBrands(ids []int) (map[int]int, error) {
	return d.brands(`SELECT id, brand_id FROM tags WHERE id = ANY($1::INT[])`, ids)
}

// ListBrands implements Lookup.
func (d *DB) ListBrands(ids []int) (map[int]int, error) {
	return d.brands(`SELECT id, brand_id FROM lists WHERE id = ANY($1::INT[])`, ids)
}

// CampaignBrands implements Lookup (a campaign's pinned brand).
func (d *DB) CampaignBrands(ids []int) (map[int]int, error) {
	return d.brands(`SELECT campaign_id AS id, brand_id FROM campaign_brands WHERE campaign_id = ANY($1::INT[])`, ids)
}

// SequenceBrands implements Lookup.
func (d *DB) SequenceBrands(ids []int) (map[int]int, error) {
	return d.brands(`SELECT id, brand_id FROM sequences WHERE id = ANY($1::INT[])`, ids)
}

// LinksExist implements Lookup.
func (d *DB) LinksExist(ids []int) (map[int]bool, error) {
	var got []int
	if err := d.db.Select(&got, `SELECT id FROM links WHERE id = ANY($1::INT[])`, pq.Array(ids)); err != nil {
		return nil, err
	}
	out := make(map[int]bool, len(got))
	for _, id := range got {
		out[id] = true
	}
	return out, nil
}
