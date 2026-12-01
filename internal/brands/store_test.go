package brands_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/lib/pq"
	"gopkg.in/volatiletech/null.v6"
)

func newStore(t *testing.T) (*brands.Store, func(string, ...any)) {
	t.Helper()
	db := forktest.NewDB(t, true)
	s, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	return s, func(q string, args ...any) { forktest.MustExec(t, db, q, args...) }
}

func fieldOf(err error) string {
	var fe *brands.FieldError
	if errors.As(err, &fe) {
		return fe.Field
	}
	return ""
}

func TestStoreCRUD(t *testing.T) {
	s, _ := newStore(t)

	all, err := s.All()
	if err != nil || len(all) != 1 {
		t.Fatalf("want the default brand only, got %v, err %v", all, err)
	}
	def := all[0]

	b, err := s.Create(brands.Brand{
		Name:          "Beta Co",
		RootURL:       "https://mail.beta.test/",
		FromAddresses: pq.StringArray{"Beta <hi@beta.test>"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if b.ID == 0 || b.UUID == "" || b.Slug != "beta-co" || b.Host != "mail.beta.test" || b.RootURL != "https://mail.beta.test" {
		t.Errorf("created brand = %+v", b)
	}

	b.Name = "Beta Company"
	b.Footer = "1 Beta Way"
	b.Slug = "renamed" // Ignored: the slug is fixed after creation.
	up, err := s.Update(b.ID, b)
	if err != nil || up.Name != "Beta Company" || up.Footer != "1 Beta Way" || up.Slug != "beta-co" {
		t.Errorf("Update = %+v, err %v", up, err)
	}

	// Moving onto another brand's host is rejected on update too.
	b.RootURL = def.RootURL
	if _, err := s.Update(b.ID, b); fieldOf(err) != "root_url" {
		t.Errorf("Update to a used host: want root_url error, got %v", err)
	}

	if _, err := s.Update(99999, b); !errors.Is(err, brands.ErrNotFound) {
		t.Errorf("Update missing: want ErrNotFound, got %v", err)
	}
	if _, err := s.Get(99999); !errors.Is(err, brands.ErrNotFound) {
		t.Errorf("Get missing: want ErrNotFound, got %v", err)
	}

	if err := s.Delete(b.ID); err != nil {
		t.Errorf("Delete: %v", err)
	}
	if err := s.Delete(b.ID); !errors.Is(err, brands.ErrNotFound) {
		t.Errorf("Delete twice: want ErrNotFound, got %v", err)
	}
	if err := s.Delete(def.ID); !errors.Is(err, brands.ErrLastBrand) {
		t.Errorf("Delete last: want ErrLastBrand, got %v", err)
	}
}

func TestStoreUniqueness(t *testing.T) {
	s, _ := newStore(t)
	if _, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		b     brands.Brand
		field string
	}{
		{"same slug", brands.Brand{Name: "Beta", RootURL: "https://other.test"}, "slug"},
		{"same host, other port", brands.Brand{Name: "Gamma", RootURL: "https://MAIL.beta.test:8443"}, "root_url"},
	}
	for _, c := range cases {
		if _, err := s.Create(c.b); fieldOf(err) != c.field {
			t.Errorf("%s: want field error on %q, got %v", c.name, c.field, err)
		}
	}
}

func TestStoreDeleteWithLists(t *testing.T) {
	s, exec := newStore(t)
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO lists (uuid, name, type, brand_id) VALUES (GEN_RANDOM_UUID(), 'L', 'public', $1)`, b.ID)

	if err := s.Delete(b.ID); !errors.Is(err, brands.ErrInUse) {
		t.Errorf("want ErrInUse, got %v", err)
	}
}

func TestStoreDefaultTemplate(t *testing.T) {
	s, exec := newStore(t)
	exec(`INSERT INTO templates (id, name, type, subject, body) VALUES
		(101, 'camp', 'campaign', '', 'x'), (102, 'tx', 'tx', 's', 'x')`)

	b := brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test", DefaultTemplateID: null.IntFrom(101)}
	got, err := s.Create(b)
	if err != nil || got.DefaultTemplateID.Int != 101 {
		t.Fatalf("campaign template: got %+v, err %v", got, err)
	}

	for _, id := range []int{102, 999} {
		b.Name, b.RootURL = "Gamma", "https://gamma.test"
		b.DefaultTemplateID = null.IntFrom(id)
		if _, err := s.Create(b); fieldOf(err) != "default_template_id" {
			t.Errorf("template %d: want default_template_id error, got %v", id, err)
		}
	}
}

func TestResolveForCreate(t *testing.T) {
	s, _ := newStore(t)
	all, _ := s.All()
	def := all[0].ID

	if id, err := s.ResolveForCreate(0); err != nil || id != def {
		t.Errorf("single brand: got %d, err %v", id, err)
	}
	if _, err := s.ResolveForCreate(99999); !errors.Is(err, brands.ErrNotFound) {
		t.Errorf("missing brand: want ErrNotFound, got %v", err)
	}

	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveForCreate(0); !errors.Is(err, brands.ErrBrandRequired) {
		t.Errorf("two brands, no id: want ErrBrandRequired, got %v", err)
	}
	if id, err := s.ResolveForCreate(b.ID); err != nil || id != b.ID {
		t.Errorf("explicit id: got %d, err %v", id, err)
	}
}

func TestListsAndCampaignBrand(t *testing.T) {
	s, exec := newStore(t)
	all, _ := s.All()
	def := all[0].ID
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}

	exec(`INSERT INTO lists (id, uuid, name, type, brand_id) VALUES
		(101, GEN_RANDOM_UUID(), 'A1', 'public', $1), (102, GEN_RANDOM_UUID(), 'A2', 'public', $1),
		(201, GEN_RANDOM_UUID(), 'B1', 'public', $2)`, def, b.ID)

	if id, err := s.ListsBrand([]int{101, 102}); err != nil || id != def {
		t.Errorf("same brand: got %d, err %v", id, err)
	}
	if _, err := s.ListsBrand([]int{101, 201}); !errors.Is(err, brands.ErrMixedBrands) {
		t.Errorf("mixed: want ErrMixedBrands, got %v", err)
	}
	if id, err := s.ListsBrand([]int{999}); err != nil || id != 0 {
		t.Errorf("missing lists: got %d, err %v", id, err)
	}

	exec(`INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger)
		VALUES (301, GEN_RANDOM_UUID(), 'C', 's', 'a@b.test', 'x', 'email');
		INSERT INTO campaign_lists (campaign_id, list_id, list_name) VALUES (301, 201, 'B1');`)

	// Not pinned: from its lists.
	if id, err := s.CampaignBrand(301); err != nil || id != b.ID {
		t.Errorf("unpinned: got %d, err %v", id, err)
	}

	// Pinned: survives the deletion of its lists.
	if err := s.SetCampaignBrand(301, b.ID); err != nil {
		t.Fatal(err)
	}
	exec(`DELETE FROM lists WHERE id = 201`)
	if id, err := s.CampaignBrand(301); err != nil || id != b.ID {
		t.Errorf("pinned: got %d, err %v", id, err)
	}

	// The brand now has a campaign and can't be deleted.
	if err := s.Delete(b.ID); !errors.Is(err, brands.ErrInUse) {
		t.Errorf("delete with campaign: want ErrInUse, got %v", err)
	}

	if id, err := s.CampaignBrand(999); err != nil || id != 0 {
		t.Errorf("missing campaign: got %d, err %v", id, err)
	}
}

func TestTemplateBrandAndListIDs(t *testing.T) {
	s, exec := newStore(t)
	all, _ := s.All()
	def := all[0].ID
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}

	exec(`INSERT INTO templates (id, name, type, subject, body) VALUES
		(101, 'shared', 'campaign', '', 'x'), (102, 'beta', 'campaign', '', 'x')`)
	if err := s.SetTemplateBrand(102, b.ID); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int]int{101: 0, 102: b.ID, 999: -1} {
		if got, err := s.TemplateBrand(id); err != nil || got != want {
			t.Errorf("TemplateBrand(%d) = %d, %v; want %d", id, got, err, want)
		}
	}

	// A brand's default template must be shared or its own.
	b.DefaultTemplateID = null.IntFrom(102)
	if _, err := s.Update(b.ID, b); err != nil {
		t.Errorf("own template: %v", err)
	}
	d := all[0]
	d.DefaultTemplateID = null.IntFrom(102)
	if _, err := s.Update(def, d); fieldOf(err) != "default_template_id" {
		t.Errorf("another brand's template: want default_template_id error, got %v", err)
	}
	if _, err := s.Create(brands.Brand{Name: "Gamma", RootURL: "https://g.test", DefaultTemplateID: null.IntFrom(102)}); fieldOf(err) != "default_template_id" {
		t.Errorf("new brand with another brand's template: got %v", err)
	}

	// A brand with templates can't be deleted.
	b.DefaultTemplateID = null.Int{}
	if _, err := s.Update(b.ID, b); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(b.ID); !errors.Is(err, brands.ErrInUse) {
		t.Errorf("delete with template: want ErrInUse, got %v", err)
	}

	exec(`INSERT INTO lists (id, uuid, name, type, brand_id) VALUES
		(201, GEN_RANDOM_UUID(), 'B1', 'public', $1)`, b.ID)
	exec(`INSERT INTO lists (id, uuid, name, type, brand_id) VALUES
		(202, GEN_RANDOM_UUID(), 'B2', 'public', $1)`, b.ID)
	if ids, err := s.ListIDs(b.ID); err != nil || !reflect.DeepEqual(ids, []int{201, 202}) {
		t.Errorf("ListIDs = %v, %v", ids, err)
	}
	if ids, err := s.ListIDs(9999); err != nil || len(ids) != 0 {
		t.Errorf("ListIDs(missing) = %v, %v", ids, err)
	}
}

func TestUserBrands(t *testing.T) {
	s, exec := newStore(t)
	all, _ := s.All()
	a := all[0].ID
	b, err := s.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO roles (id, type, name, permissions) VALUES (1, 'user', 'Super Admin', '{}') ON CONFLICT DO NOTHING`)
	exec(`INSERT INTO users (id, username, name, email, password_login, type, status, user_role_id)
		VALUES (11, 'u11', 'U', 'u11@x.test', false, 'api', 'enabled', 1), (12, 'u12', 'U', 'u12@x.test', false, 'api', 'enabled', 1)`)

	if err := s.SetUserBrands(11, []int{b.ID, a}); err != nil {
		t.Fatal(err)
	}
	c, err := brands.NewCache(s)
	if err != nil {
		t.Fatal(err)
	}
	want := []int{a, b.ID}
	if a > b.ID {
		want = []int{b.ID, a}
	}
	if got := c.UserBrands(11); !reflect.DeepEqual(got, want) {
		t.Errorf("UserBrands(11) = %v, want %v", got, want)
	}
	if got := c.UserBrands(12); got != nil {
		t.Errorf("unrestricted user: %v, want nil", got)
	}

	// Replacing, then lifting the restriction.
	if err := s.SetUserBrands(11, []int{b.ID}); err != nil {
		t.Fatal(err)
	}
	_ = c.Reload()
	if got := c.UserBrands(11); !reflect.DeepEqual(got, []int{b.ID}) {
		t.Errorf("after replace: %v", got)
	}
	if err := s.SetUserBrands(11, nil); err != nil {
		t.Fatal(err)
	}
	_ = c.Reload()
	if got := c.UserBrands(11); got != nil {
		t.Errorf("after lift: %v", got)
	}

	if err := s.SetUserBrands(11, []int{99999}); !errors.Is(err, brands.ErrNotFound) {
		t.Errorf("unknown brand: %v", err)
	}
	if err := s.SetUserBrands(999, []int{a}); !errors.Is(err, brands.ErrUserNotFound) {
		t.Errorf("unknown user: %v", err)
	}

	// A brand users are restricted to can't be deleted (that would lift
	// their restriction); deleting the user drops theirs.
	if err := s.SetUserBrands(12, []int{b.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(b.ID); !errors.Is(err, brands.ErrInUse) {
		t.Errorf("delete brand with restricted users: want ErrInUse, got %v", err)
	}
	exec(`DELETE FROM users WHERE id = 12`)
	_ = c.Reload()
	if got := c.UserBrands(12); got != nil {
		t.Errorf("after user delete: %v", got)
	}
	if err := s.Delete(b.ID); err != nil {
		t.Errorf("delete brand after user delete: %v", err)
	}
}
