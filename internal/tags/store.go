package tags

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/goyesql/v2"
	goyesqlx "github.com/knadh/goyesql/v2/sqlx"
	"github.com/lib/pq"
)

//go:embed queries.sql
var queriesSQL []byte

type queries struct {
	GetTags              *sqlx.Stmt `query:"get-tags"`
	GetTag               *sqlx.Stmt `query:"get-tag"`
	CreateTag            *sqlx.Stmt `query:"create-tag"`
	UpdateTag            *sqlx.Stmt `query:"update-tag"`
	DeleteTag            *sqlx.Stmt `query:"delete-tag"`
	MergeTags            *sqlx.Stmt `query:"merge-tags"`
	ResolveTags          *sqlx.Stmt `query:"resolve-tags"`
	BrandTagIDs          *sqlx.Stmt `query:"brand-tag-ids"`
	TagsBrands           *sqlx.Stmt `query:"tags-brands"`
	AddSubscriberTags    *sqlx.Stmt `query:"add-subscriber-tags"`
	RemoveSubscriberTags *sqlx.Stmt `query:"remove-subscriber-tags"`
	GetSubscriberTags    *sqlx.Stmt `query:"get-subscriber-tags"`
	LockSubscriber       *sqlx.Stmt `query:"lock-subscriber"`
	AddPending           *sqlx.Stmt `query:"add-pending-form-tags"`
	ApplyPending         *sqlx.Stmt `query:"apply-pending-form-tags"`
	ExportTags           *sqlx.Stmt `query:"export-subscriber-tags"`
}

// Store reads and writes tags.
type Store struct {
	db *sqlx.DB
	q  queries
}

// NewStore prepares the tag queries on db.
func NewStore(db *sqlx.DB) (*Store, error) {
	qMap, err := goyesql.ParseBytes(queriesSQL)
	if err != nil {
		return nil, fmt.Errorf("error parsing tag queries: %w", err)
	}

	s := &Store{db: db}
	if err := goyesqlx.ScanToStruct(&s.q, qMap, db.Unsafe()); err != nil {
		return nil, fmt.Errorf("error preparing tag queries: %w", err)
	}
	return s, nil
}

// List returns a brand's tags (every brand's for brandID 0), by name.
func (s *Store) List(brandID int) ([]Tag, error) {
	out := []Tag{}
	err := s.q.GetTags.Select(&out, brandID)
	return out, err
}

// Get returns a tag.
func (s *Store) Get(id int) (Tag, error) {
	var t Tag
	if err := s.q.GetTag.Get(&t, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return t, ErrNotFound
		}
		return t, err
	}
	return t, nil
}

// Create adds a tag to t.BrandID.
func (s *Store) Create(t Tag) (Tag, error) {
	t, err := validate(t)
	if err != nil {
		return t, err
	}

	var id int
	if err := s.q.CreateTag.Get(&id, t.BrandID, t.Name, t.Slug, t.Color, t.Description, t.PublicAssignable); err != nil {
		return t, mapErr(err)
	}
	return s.Get(id)
}

// Update changes a tag's name, colour, description and public flag. Its
// brand never changes.
func (s *Store) Update(id int, t Tag) (Tag, error) {
	t, err := validate(t)
	if err != nil {
		return t, err
	}

	res, err := s.q.UpdateTag.Exec(id, t.Name, t.Slug, t.Color, t.Description, t.PublicAssignable)
	if err != nil {
		return t, mapErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return t, ErrNotFound
	}
	return s.Get(id)
}

// Delete deletes a tag, and with it every subscriber's copy. No events are
// written.
func (s *Store) Delete(id int) error {
	res, err := s.q.DeleteTag.Exec(id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Merge gives every holder of tag `from` tag `into`, then deletes `from`.
// Both must belong to the same brand. No events are written.
func (s *Store) Merge(from, into int) error {
	if from == into {
		return &FieldError{"into_id", "must be another tag"}
	}

	brands, err := s.Brands([]int{from, into})
	if err != nil {
		return err
	}
	bf, okf := brands[from]
	bi, oki := brands[into]
	switch {
	case !okf || !oki:
		return ErrNotFound
	case bf != bi:
		return ErrMixedBrands
	}

	_, err = s.q.MergeTags.Exec(from, into)
	return err
}

// Brands returns each existing tag's brand.
func (s *Store) Brands(ids []int) (map[int]int, error) {
	var rows []struct {
		ID      int `db:"id"`
		BrandID int `db:"brand_id"`
	}
	if err := s.q.TagsBrands.Select(&rows, pq.Array(ids)); err != nil {
		return nil, err
	}
	out := make(map[int]int, len(rows))
	for _, r := range rows {
		out[r.ID] = r.BrandID
	}
	return out, nil
}

// InBrand reports whether every given tag belongs to the brand.
func (s *Store) InBrand(brandID int, ids []int) (bool, error) {
	ids = unique(ids)
	var got []int
	if err := s.q.BrandTagIDs.Select(&got, brandID, pq.Array(ids)); err != nil {
		return false, err
	}
	return len(got) == len(ids), nil
}

// Resolve returns the IDs of the brand's tags with the given names
// (matched by slug). With create, missing tags are created; with
// publicOnly, only publicly assignable tags are returned (and none are
// created). Names that don't resolve are left out.
func (s *Store) Resolve(brandID int, names []string, create, publicOnly bool) ([]int, error) {
	return s.resolve(s.q.ResolveTags, brandID, names, create, publicOnly)
}

func (s *Store) resolve(stmt *sqlx.Stmt, brandID int, names []string, create, publicOnly bool) ([]int, error) {
	slugs, valid := slugsOf(names)
	if len(slugs) == 0 {
		return []int{}, nil
	}

	out := []int{}
	err := stmt.Select(&out, brandID, pq.Array(slugs), create && !publicOnly, pq.Array(valid), publicOnly)
	return out, err
}

// slugsOf returns the distinct slugs of the valid names, sorted (so
// concurrent creations lock rows in the same order and can't deadlock), and
// those names in the same order.
func slugsOf(names []string) ([]string, []string) {
	byS := map[string]string{}
	for _, n := range names {
		t, err := validate(Tag{Name: n})
		if err != nil {
			continue
		}
		if _, ok := byS[t.Slug]; !ok {
			byS[t.Slug] = t.Name
		}
	}
	slugs := make([]string, 0, len(byS))
	for sl := range byS {
		slugs = append(slugs, sl)
	}
	sort.Strings(slugs)
	valid := make([]string, len(slugs))
	for i, sl := range slugs {
		valid[i] = byS[sl]
	}
	return slugs, valid
}

// Change is the result of adding or removing tags.
type Change struct {
	// Tags added or removed (one per subscriber and tag).
	Changed int `json:"changed"`

	// Subscribers skipped because they don't belong to the brand (adds
	// only).
	Skipped int `json:"skipped"`
}

// Add adds the brand's tags to the subscribers who belong to the brand,
// writing a tag_added event for each new one. Tags of other brands are
// ignored; callers check them with InBrand first.
func (s *Store) Add(brandID int, subIDs, tagIDs []int, source, ref string) (Change, error) {
	return add(s.q.AddSubscriberTags, brandID, subIDs, tagIDs, source, ref)
}

func add(stmt *sqlx.Stmt, brandID int, subIDs, tagIDs []int, source, ref string) (Change, error) {
	subIDs = unique(subIDs)
	var out struct {
		Added   int `db:"added"`
		Members int `db:"members"`
	}
	if err := stmt.Get(&out, brandID, pq.Array(subIDs), pq.Array(tagIDs), source, ref); err != nil {
		return Change{}, err
	}
	return Change{Changed: out.Added, Skipped: len(subIDs) - out.Members}, nil
}

// AddTx is Add in transaction tx.
func (s *Store) AddTx(tx *sqlx.Tx, brandID int, subIDs, tagIDs []int, source, ref string) (Change, error) {
	return add(tx.Stmtx(s.q.AddSubscriberTags), brandID, subIDs, tagIDs, source, ref)
}

// Remove removes the brand's tags from the subscribers, writing a
// tag_removed event for each one removed.
func (s *Store) Remove(brandID int, subIDs, tagIDs []int, source, ref string) (Change, error) {
	var n int
	if err := s.q.RemoveSubscriberTags.Get(&n, brandID, pq.Array(unique(subIDs)), pq.Array(tagIDs), source, ref); err != nil {
		return Change{}, err
	}
	return Change{Changed: n}, nil
}

// RemoveTx is Remove in transaction tx.
func (s *Store) RemoveTx(tx *sqlx.Tx, brandID int, subIDs, tagIDs []int, source, ref string) (Change, error) {
	var n int
	if err := tx.Stmtx(s.q.RemoveSubscriberTags).Get(&n, brandID, pq.Array(unique(subIDs)), pq.Array(tagIDs), source, ref); err != nil {
		return Change{}, err
	}
	return Change{Changed: n}, nil
}

// Set makes the subscriber's tags in the brand exactly tagIDs: missing ones
// are added and others removed, with events. The subscriber row is locked
// so concurrent Sets don't interleave.
func (s *Store) Set(brandID, subID int, tagIDs []int, source string) error {
	tx, err := s.db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var locked int
	if err := tx.Stmtx(s.q.LockSubscriber).Get(&locked, subID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	cur := []Tag{}
	if err := tx.Stmtx(s.q.GetSubscriberTags).Select(&cur, subID, brandID); err != nil {
		return err
	}

	want := map[int]bool{}
	for _, id := range tagIDs {
		want[id] = true
	}
	var drop []int
	for _, t := range cur {
		if !want[t.ID] {
			drop = append(drop, t.ID)
		}
	}

	if len(drop) > 0 {
		var n int
		if err := tx.Stmtx(s.q.RemoveSubscriberTags).Get(&n, brandID, pq.Array([]int{subID}), pq.Array(drop), source, ""); err != nil {
			return err
		}
	}
	if len(tagIDs) > 0 {
		if _, err := add(tx.Stmtx(s.q.AddSubscriberTags), brandID, []int{subID}, tagIDs, source, ""); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SubscriberTags returns a subscriber's tags in a brand (every brand's for
// brandID 0).
func (s *Store) SubscriberTags(brandID, subID int) ([]Tag, error) {
	out := []Tag{}
	err := s.q.GetSubscriberTags.Select(&out, subID, brandID)
	return out, err
}

// Importer returns a function that tags an imported subscriber inside the
// import's transaction: names are resolved in the brand, missing tags are
// created, and the tags are added (source "import"). The statements are
// bound to each transaction once, not per row. The function is used by
// one import at a time.
func (s *Store) Importer(brandID int) func(tx *sql.Tx, subID int, names []string) error {
	var (
		curTx            *sql.Tx
		resolveSt, addSt *sqlx.Stmt
	)
	return func(tx *sql.Tx, subID int, names []string) error {
		if tx != curTx {
			curTx = tx
			resolveSt = &sqlx.Stmt{Stmt: tx.Stmt(s.q.ResolveTags.Stmt), Mapper: s.q.ResolveTags.Mapper}
			addSt = &sqlx.Stmt{Stmt: tx.Stmt(s.q.AddSubscriberTags.Stmt), Mapper: s.q.AddSubscriberTags.Mapper}
		}

		ids, err := s.resolve(resolveSt, brandID, CleanNames(names), true, false)
		if err != nil || len(ids) == 0 {
			return err
		}
		_, err = add(addSt, brandID, []int{subID}, ids, SourceImport, "")
		return err
	}
}

// AddPending holds the brand's tags for a subscriber until they confirm one
// of the given lists (the brand's double opt-in lists they just subscribed
// to through a public form).
func (s *Store) AddPending(brandID, subID int, tagIDs, listIDs []int) error {
	_, err := s.q.AddPending.Exec(brandID, subID, pq.Array(tagIDs), pq.Array(listIDs))
	return err
}

// ApplyPending adds the subscriber's held form tags in the brand whose list
// they have confirmed (source "form", with events). It returns how many
// were added.
func (s *Store) ApplyPending(brandID, subID int) (int, error) {
	var n int
	err := s.q.ApplyPending.Get(&n, brandID, subID)
	return n, err
}

// mapErr turns a duplicate slug into ErrExists.
func mapErr(err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Constraint == "tags_brand_id_slug_key" {
		return ErrExists
	}
	return err
}

func unique(ids []int) []int {
	seen := make(map[int]bool, len(ids))
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// ExportTag is a subscriber's tag in an export. Brand is the brand's slug,
// set only for an export across brands (brandID 0).
type ExportTag struct {
	SubscriberID int       `db:"subscriber_id" json:"-"`
	Name         string    `db:"name" json:"name"`
	Brand        string    `db:"brand_slug" json:"brand,omitempty"`
	Source       string    `db:"source" json:"source"`
	CreatedAt    time.Time `db:"created_at" json:"created_at"`
}

// ExportTags returns the tags of subscribers (by IDs, or one by UUID) in a
// brand, or in every brand (brandID 0), by subscriber ID.
func (s *Store) ExportTags(brandID int, subIDs []int, subUUID string) (map[int][]ExportTag, error) {
	var rows []ExportTag
	if err := s.q.ExportTags.Select(&rows, pq.Array(subIDs), brandID, subUUID); err != nil {
		return nil, err
	}
	out := make(map[int][]ExportTag, len(rows))
	for _, r := range rows {
		if brandID != 0 {
			r.Brand = ""
		}
		out[r.SubscriberID] = append(out[r.SubscriberID], r)
	}
	return out, nil
}

// CSVTags is a subscriber's tags for a CSV export: names separated by "|"
// (the import format) in a brand; "brand-slug:name" across brands.
func CSVTags(tags []ExportTag) string {
	names := make([]string, len(tags))
	for i, t := range tags {
		names[i] = t.Name
		if t.Brand != "" {
			names[i] = t.Brand + ":" + t.Name
		}
	}
	out := strings.Join(names, "|")
	// A cell starting with one of these runs as a formula in a spreadsheet.
	// Tags match by slug, which ignores the quote, so it still imports.
	if out != "" && strings.ContainsRune("=+-@", rune(out[0])) {
		out = "'" + out
	}
	return out
}
