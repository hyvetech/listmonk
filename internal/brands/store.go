package brands

import (
	"database/sql"
	_ "embed"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/goyesql/v2"
	goyesqlx "github.com/knadh/goyesql/v2/sqlx"
	"github.com/knadh/listmonk/models"
	"github.com/lib/pq"
)

//go:embed queries.sql
var queriesSQL []byte

var (
	// ErrNotFound is returned when a brand does not exist.
	ErrNotFound = errors.New("brand not found")

	// ErrLastBrand is returned when deleting the only remaining brand.
	ErrLastBrand = errors.New("the last brand cannot be deleted")

	// ErrInUse is returned when deleting a brand that still has lists or
	// campaigns.
	ErrInUse = errors.New("the brand still has lists")

	// ErrBrandRequired is returned when a brand must be chosen explicitly
	// because more than one exists.
	ErrBrandRequired = errors.New("a brand is required")

	// ErrListNotFound is returned when moving a list that doesn't exist.
	ErrListNotFound = errors.New("list not found")

	// ErrUserNotFound is returned when restricting a user that doesn't exist.
	ErrUserNotFound = errors.New("user not found")

	// ErrMixedBrands is returned when lists that must share a brand don't.
	ErrMixedBrands = errors.New("the lists belong to different brands")
)

// unique constraint name → JSON field name.
var uniqueFields = map[string]string{
	"brands_slug_key":     "slug",
	"brands_root_url_key": "root_url",
	"brands_host_key":     "root_url",
}

type queries struct {
	GetBrands        *sqlx.Stmt `query:"get-brands"`
	CreateBrand      *sqlx.Stmt `query:"create-brand"`
	UpdateBrand      *sqlx.Stmt `query:"update-brand"`
	DeleteBrand      *sqlx.Stmt `query:"delete-brand"`
	CountBrands      *sqlx.Stmt `query:"count-brands"`
	GetSingleBrandID *sqlx.Stmt `query:"get-single-brand-id"`
	BrandExists      *sqlx.Stmt `query:"brand-exists"`
	GetTemplateType  *sqlx.Stmt `query:"get-template-type"`
	GetListsBrands   *sqlx.Stmt `query:"get-lists-brands"`
	GetCampaignBrand *sqlx.Stmt `query:"get-campaign-brand"`
	SetCampaignBrand *sqlx.Stmt `query:"set-campaign-brand"`
	GetBrandListIDs  *sqlx.Stmt `query:"get-brand-list-ids"`
	GetTemplateBrand *sqlx.Stmt `query:"get-template-brand"`
	SetTemplateBrand *sqlx.Stmt `query:"set-template-brand"`
	GetAllUserBrands *sqlx.Stmt `query:"get-all-user-brands"`
	DeleteUserBrands *sqlx.Stmt `query:"delete-user-brands"`
	InsertUserBrands *sqlx.Stmt `query:"insert-user-brands"`
	UserExists       *sqlx.Stmt `query:"user-exists"`

	GetLegacyCampaigns *sqlx.Stmt `query:"get-legacy-campaigns"`
}

// Store reads and writes brands.
type Store struct {
	db *sqlx.DB
	q  queries
}

// NewStore prepares the brand queries on db.
func NewStore(db *sqlx.DB) (*Store, error) {
	qMap, err := goyesql.ParseBytes(queriesSQL)
	if err != nil {
		return nil, fmt.Errorf("error parsing brand queries: %w", err)
	}

	s := &Store{db: db}
	if err := goyesqlx.ScanToStruct(&s.q, qMap, db.Unsafe()); err != nil {
		return nil, fmt.Errorf("error preparing brand queries: %w", err)
	}

	return s, nil
}

// All returns every brand ordered by name.
func (s *Store) All() ([]Brand, error) {
	out := []Brand{}
	if err := s.q.GetBrands.Select(&out, 0); err != nil {
		return nil, err
	}
	return out, nil
}

// Get returns a brand by ID.
func (s *Store) Get(id int) (Brand, error) {
	var out []Brand
	if err := s.q.GetBrands.Select(&out, id); err != nil {
		return Brand{}, err
	}
	if len(out) == 0 {
		return Brand{}, ErrNotFound
	}
	return out[0], nil
}

// Create validates and inserts a brand.
func (s *Store) Create(b Brand) (Brand, error) {
	b, err := s.validate(0, b)
	if err != nil {
		return Brand{}, err
	}

	var id int
	if err := s.q.CreateBrand.Get(&id, b.Name, b.Slug, b.RootURL, b.Host, b.LogoURL, b.FaviconURL,
		b.SiteURL, b.FromAddresses, b.DefaultTemplateID, b.Footer); err != nil {
		return Brand{}, mapErr(err)
	}

	return s.Get(id)
}

// Update validates and saves a brand. The slug can't change after creation
// (brand-specific subscriber attributes are keyed by it), so it is ignored.
func (s *Store) Update(id int, b Brand) (Brand, error) {
	cur, err := s.Get(id)
	if err != nil {
		return Brand{}, err
	}
	b.Slug = cur.Slug

	b, err = s.validate(id, b)
	if err != nil {
		return Brand{}, err
	}

	res, err := s.q.UpdateBrand.Exec(id, b.Name, b.RootURL, b.Host, b.LogoURL, b.FaviconURL,
		b.SiteURL, b.FromAddresses, b.DefaultTemplateID, b.Footer)
	if err != nil {
		return Brand{}, mapErr(err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Brand{}, ErrNotFound
	}

	return s.Get(id)
}

// Delete removes a brand. It fails for the last brand and for brands
// that still have lists.
func (s *Store) Delete(id int) error {
	var exists bool
	if err := s.q.BrandExists.Get(&exists, id); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}

	var n int
	if err := s.q.DeleteBrand.Get(&n, id); err != nil {
		return mapErr(err)
	}
	if n == 0 {
		return ErrLastBrand
	}

	return nil
}

// ResolveForCreate returns the brand a new object belongs to. A positive id
// must exist. Zero is accepted only when exactly one brand exists, which is
// then used; otherwise ErrBrandRequired.
func (s *Store) ResolveForCreate(id int) (int, error) {
	if id > 0 {
		var exists bool
		if err := s.q.BrandExists.Get(&exists, id); err != nil {
			return 0, err
		}
		if !exists {
			return 0, ErrNotFound
		}
		return id, nil
	}

	var single int
	if err := s.q.GetSingleBrandID.Get(&single); err != nil {
		return 0, err
	}
	if single == 0 {
		return 0, ErrBrandRequired
	}

	return single, nil
}

// ListsBrand returns the one brand that all the given lists belong to,
// ErrMixedBrands if they span brands, or 0 if none of the lists exist.
func (s *Store) ListsBrand(listIDs []int) (int, error) {
	var ids []int
	if err := s.q.GetListsBrands.Select(&ids, pq.Array(listIDs)); err != nil {
		return 0, err
	}
	switch len(ids) {
	case 0:
		return 0, nil
	case 1:
		return ids[0], nil
	}
	return 0, ErrMixedBrands
}

// ListIDs returns the IDs of a brand's lists.
func (s *Store) ListIDs(brandID int) ([]int, error) {
	out := []int{}
	if err := s.q.GetBrandListIDs.Select(&out, brandID); err != nil {
		return nil, err
	}
	return out, nil
}

// TemplateBrand returns a template's brand: 0 if it's shared, -1 if it
// doesn't exist.
func (s *Store) TemplateBrand(tplID int) (int, error) {
	var id int
	if err := s.q.GetTemplateBrand.Get(&id, tplID); err != nil {
		return 0, err
	}
	return id, nil
}

// SetTemplateBrand sets a template's brand; 0 makes it shared.
func (s *Store) SetTemplateBrand(tplID, brandID int) error {
	_, err := s.q.SetTemplateBrand.Exec(tplID, brandID)
	return err
}

// CampaignBrand returns the brand a campaign belongs to: the pinned brand,
// else the brand of its lists, else 0.
func (s *Store) CampaignBrand(campID int) (int, error) {
	var id int
	if err := s.q.GetCampaignBrand.Get(&id, campID); err != nil {
		return 0, err
	}
	return id, nil
}

// SetCampaignBrand pins a campaign to a brand.
func (s *Store) SetCampaignBrand(campID, brandID int) error {
	_, err := s.q.SetCampaignBrand.Exec(campID, brandID)
	return err
}

// validate normalizes the brand (id 0 for a new one) and checks that its
// default template, if set, is a campaign template that is shared or the
// brand's own.
func (s *Store) validate(id int, b Brand) (Brand, error) {
	b, err := Normalize(b)
	if err != nil {
		return b, err
	}

	if b.DefaultTemplateID.Valid {
		var typ string
		if err := s.q.GetTemplateType.Get(&typ, b.DefaultTemplateID.Int); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return b, fieldErr("default_template_id", "template not found")
			}
			return b, err
		}
		if typ != models.TemplateTypeCampaign && typ != models.TemplateTypeCampaignVisual {
			return b, fieldErr("default_template_id", "must be a campaign template")
		}
		tb, err := s.TemplateBrand(b.DefaultTemplateID.Int)
		if err != nil {
			return b, err
		}
		if tb > 0 && tb != id {
			return b, fieldErr("default_template_id", "belongs to another brand")
		}
	}

	return b, nil
}

// mapErr converts constraint violations into brand errors.
func mapErr(err error) error {
	var pqErr *pq.Error
	if !errors.As(err, &pqErr) {
		return err
	}

	switch pqErr.Code {
	case "23505": // unique_violation
		if f, ok := uniqueFields[pqErr.Constraint]; ok {
			return fieldErr(f, "is already used by another brand")
		}
	case "23503", "23001": // foreign_key_violation; restrict_violation (a RESTRICT key, PostgreSQL 18+)
		if pqErr.Constraint == "lists_brand_id_fkey" || pqErr.Constraint == "campaign_brands_brand_id_fkey" ||
			pqErr.Constraint == "templates_brand_id_fkey" || pqErr.Constraint == "user_brands_brand_id_fkey" ||
			pqErr.Constraint == "sequences_brand_id_fkey" {
			return ErrInUse
		}
	}

	return err
}

// AllUserBrands returns every user's brand restriction: user ID → brand
// IDs. Users without an entry may work in every brand.
func (s *Store) AllUserBrands() (map[int][]int, error) {
	var rows []struct {
		UserID  int `db:"user_id"`
		BrandID int `db:"brand_id"`
	}
	if err := s.q.GetAllUserBrands.Select(&rows); err != nil {
		return nil, err
	}
	out := map[int][]int{}
	for _, r := range rows {
		out[r.UserID] = append(out[r.UserID], r.BrandID)
	}
	return out, nil
}

// SetUserBrands restricts a user to brands; none lifts the restriction.
func (s *Store) SetUserBrands(userID int, brandIDs []int) error {
	var exists bool
	if err := s.q.UserExists.Get(&exists, userID); err != nil {
		return err
	}
	if !exists {
		return ErrUserNotFound
	}

	tx, err := s.db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Stmtx(s.q.DeleteUserBrands).Exec(userID); err != nil {
		return err
	}
	if len(brandIDs) > 0 {
		if _, err := tx.Stmtx(s.q.InsertUserBrands).Exec(userID, pq.Array(brandIDs)); err != nil {
			if pqErr, ok := err.(*pq.Error); ok && pqErr.Code == "23503" {
				return ErrNotFound
			}
			return err
		}
	}
	return tx.Commit()
}
