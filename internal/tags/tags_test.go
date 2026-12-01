package tags_test

import (
	"errors"
	"reflect"
	"strconv"
	"testing"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/tags"
	"github.com/lib/pq"
)

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"VIP customer":      "vip-customer",
		"  vip--Customer! ": "vip-customer",
		"Ünïcode Tag 2":     "ünïcode-tag-2",
		"!!!":               "",
		"a_b.c":             "a-b-c",
	} {
		if got := tags.Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseNames(t *testing.T) {
	got := tags.ParseNames(" VIP | vip|buyer||  ", "|")
	if want := []string{"VIP", "buyer"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ParseNames = %v, want %v", got, want)
	}
}

// fixture: brand A (default; list 101) and brand B (list 201). Subscriber 1
// is in A only, 2 in A and B, 3 in B only, 4 in no list.
func fixture(t *testing.T) (*tags.Store, *sqlx.DB, int, int) {
	t.Helper()
	db := forktest.NewDB(t, true)
	st, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := st.All()
	a := all[0].ID
	b, err := st.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (101, GEN_RANDOM_UUID(), 'A1', 'public', $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, brand_id) VALUES (201, GEN_RANDOM_UUID(), 'B1', 'public', $1)`, b.ID)
	forktest.MustExec(t, db, `
		INSERT INTO subscribers (id, uuid, email, name, status) VALUES
			(1, GEN_RANDOM_UUID(), 'one@x.test', 'One', 'enabled'), (2, GEN_RANDOM_UUID(), 'two@x.test', 'Two', 'enabled'),
			(3, GEN_RANDOM_UUID(), 'three@x.test', 'Three', 'enabled'), (4, GEN_RANDOM_UUID(), 'four@x.test', 'Four', 'enabled');
		INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES
			(1, 101, 'confirmed'), (2, 101, 'unsubscribed'), (2, 201, 'confirmed'), (3, 201, 'confirmed');`)

	s, err := tags.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	return s, db, a, b.ID
}

func mustCreate(t *testing.T, s *tags.Store, tg tags.Tag) tags.Tag {
	t.Helper()
	out, err := s.Create(tg)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// held returns "sub:tag,..." for the given tag IDs.
func held(t *testing.T, db *sqlx.DB, tagIDs ...int) []string {
	t.Helper()
	var out []string
	if err := db.Select(&out, `SELECT subscriber_id || ':' || tag_id FROM subscriber_tags WHERE tag_id = ANY($1::INT[])
		ORDER BY subscriber_id, tag_id`, pqInts(tagIDs)); err != nil {
		t.Fatal(err)
	}
	return out
}

// events returns "type:sub:tag:source" of every tag event, in order
// (subscriptions write events too).
func events(t *testing.T, db *sqlx.DB) []string {
	t.Helper()
	var out []string
	if err := db.Select(&out, `SELECT type || ':' || subscriber_id || ':' || (ref->>'tag_id') || ':' || (ref->>'source')
		FROM subscriber_events WHERE type IN ('tag_added', 'tag_removed') ORDER BY id`); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCreateUpdateValidate(t *testing.T) {
	s, _, a, b := fixture(t)

	vip := mustCreate(t, s, tags.Tag{BrandID: a, Name: " VIP customer ", Color: "#1F6FEB"})
	if vip.Name != "VIP customer" || vip.Slug != "vip-customer" || vip.Color != "#1f6feb" {
		t.Errorf("created %+v", vip)
	}

	// Same slug in the same brand is taken; in another brand it's fine.
	if _, err := s.Create(tags.Tag{BrandID: a, Name: "vip-customer"}); !errors.Is(err, tags.ErrExists) {
		t.Errorf("duplicate slug: %v", err)
	}
	mustCreate(t, s, tags.Tag{BrandID: b, Name: "VIP customer"})

	var fe *tags.FieldError
	for _, bad := range []tags.Tag{{BrandID: a, Name: "!!"}, {BrandID: a, Name: "x", Color: "blue"}, {BrandID: a, Name: "a|b"}} {
		if _, err := s.Create(bad); !errors.As(err, &fe) {
			t.Errorf("Create(%+v) = %v, want a field error", bad, err)
		}
	}

	other := mustCreate(t, s, tags.Tag{BrandID: a, Name: "Other"})
	if _, err := s.Update(other.ID, tags.Tag{Name: "VIP Customer"}); !errors.Is(err, tags.ErrExists) {
		t.Errorf("rename onto an existing slug: %v", err)
	}
	up, err := s.Update(other.ID, tags.Tag{Name: "Buyer", PublicAssignable: true})
	if err != nil || up.Slug != "buyer" || !up.PublicAssignable || up.BrandID != a {
		t.Errorf("Update = %+v, %v", up, err)
	}
	if _, err := s.Update(9999, tags.Tag{Name: "x"}); !errors.Is(err, tags.ErrNotFound) {
		t.Errorf("Update missing: %v", err)
	}

	list, err := s.List(a)
	if err != nil || len(list) != 2 {
		t.Errorf("List(A) = %v, %v", list, err)
	}
	all, _ := s.List(0)
	if len(all) != 3 {
		t.Errorf("List(0) = %d tags, want 3", len(all))
	}
}

func TestAddRemoveOnlyBrandMembers(t *testing.T) {
	s, db, a, b := fixture(t)
	vip := mustCreate(t, s, tags.Tag{BrandID: a, Name: "VIP"})
	bTag := mustCreate(t, s, tags.Tag{BrandID: b, Name: "Beta tag"})

	// 3 and 4 aren't in A (2 is, through an unsubscribed row); B's tag is
	// ignored by an A add.
	ch, err := s.Add(a, []int{1, 2, 3, 4, 1}, []int{vip.ID, bTag.ID}, tags.SourceManual, "")
	if err != nil {
		t.Fatal(err)
	}
	if ch != (tags.Change{Changed: 2, Skipped: 2}) {
		t.Errorf("Add = %+v", ch)
	}
	if got := held(t, db, vip.ID, bTag.ID); !reflect.DeepEqual(got, []string{"1:" + itoa(vip.ID), "2:" + itoa(vip.ID)}) {
		t.Errorf("held = %v", got)
	}

	// Adding again changes nothing and writes no event.
	if ch, _ := s.Add(a, []int{1}, []int{vip.ID}, tags.SourceAPI, ""); ch.Changed != 0 {
		t.Errorf("re-add changed %d", ch.Changed)
	}

	// Removing with another brand removes nothing.
	if ch, _ := s.Remove(b, []int{1, 2}, []int{vip.ID}, tags.SourceManual, ""); ch.Changed != 0 {
		t.Errorf("remove via B changed %d", ch.Changed)
	}
	if ch, _ := s.Remove(a, []int{2}, []int{vip.ID}, tags.SourceAPI, ""); ch.Changed != 1 {
		t.Errorf("remove changed %d", ch.Changed)
	}

	v := itoa(vip.ID)
	want := []string{"tag_added:1:" + v + ":manual", "tag_added:2:" + v + ":manual", "tag_removed:2:" + v + ":api"}
	if got := events(t, db); !reflect.DeepEqual(got, want) {
		t.Errorf("events = %v, want %v", got, want)
	}

	var brandOK bool
	if err := db.Get(&brandOK, `SELECT BOOL_AND(brand_id = $1) FROM subscriber_events WHERE type IN ('tag_added', 'tag_removed')`, a); err != nil || !brandOK {
		t.Errorf("events carry the tag's brand: %v, %v", brandOK, err)
	}
}

func TestSetAndSubscriberTags(t *testing.T) {
	s, db, a, b := fixture(t)
	x := mustCreate(t, s, tags.Tag{BrandID: a, Name: "X"})
	y := mustCreate(t, s, tags.Tag{BrandID: a, Name: "Y"})
	z := mustCreate(t, s, tags.Tag{BrandID: b, Name: "Z"})
	if _, err := s.Add(b, []int{2}, []int{z.ID}, tags.SourceManual, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(a, []int{2}, []int{x.ID}, tags.SourceManual, ""); err != nil {
		t.Fatal(err)
	}

	// Set in A replaces A's tags and leaves B's alone.
	if err := s.Set(a, 2, []int{y.ID}, tags.SourceAPI); err != nil {
		t.Fatal(err)
	}
	if got := held(t, db, x.ID, y.ID, z.ID); !reflect.DeepEqual(got, []string{"2:" + itoa(y.ID), "2:" + itoa(z.ID)}) {
		t.Errorf("held = %v", got)
	}

	inA, _ := s.SubscriberTags(a, 2)
	inAll, _ := s.SubscriberTags(0, 2)
	if len(inA) != 1 || inA[0].ID != y.ID || len(inAll) != 2 {
		t.Errorf("SubscriberTags A = %v, all = %v", inA, inAll)
	}
}

func TestMergeAndDelete(t *testing.T) {
	s, db, a, b := fixture(t)
	from := mustCreate(t, s, tags.Tag{BrandID: a, Name: "From"})
	into := mustCreate(t, s, tags.Tag{BrandID: a, Name: "Into"})
	other := mustCreate(t, s, tags.Tag{BrandID: b, Name: "Other"})
	if _, err := s.Add(a, []int{1, 2}, []int{from.ID}, tags.SourceManual, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(a, []int{2}, []int{into.ID}, tags.SourceManual, ""); err != nil {
		t.Fatal(err)
	}
	nEvents := len(events(t, db))

	if err := s.Merge(from.ID, other.ID); !errors.Is(err, tags.ErrMixedBrands) {
		t.Errorf("merge across brands: %v", err)
	}
	if err := s.Merge(from.ID, into.ID); err != nil {
		t.Fatal(err)
	}
	if got := held(t, db, from.ID, into.ID); !reflect.DeepEqual(got, []string{"1:" + itoa(into.ID), "2:" + itoa(into.ID)}) {
		t.Errorf("after merge = %v", got)
	}
	if _, err := s.Get(from.ID); !errors.Is(err, tags.ErrNotFound) {
		t.Errorf("merged tag still exists: %v", err)
	}

	if err := s.Delete(into.ID); err != nil {
		t.Fatal(err)
	}
	if got := held(t, db, into.ID); len(got) != 0 {
		t.Errorf("after delete = %v", got)
	}
	if n := len(events(t, db)); n != nEvents {
		t.Errorf("merge/delete wrote %d events", n-nEvents)
	}
}

func TestResolveAndImporter(t *testing.T) {
	s, db, a, b := fixture(t)
	pub := mustCreate(t, s, tags.Tag{BrandID: a, Name: "Newsletter", PublicAssignable: true})
	priv := mustCreate(t, s, tags.Tag{BrandID: a, Name: "VIP"})
	mustCreate(t, s, tags.Tag{BrandID: b, Name: "Elsewhere", PublicAssignable: true})

	// Public: only A's public tags; unknown and B's names are dropped and
	// nothing is created.
	ids, err := s.Resolve(a, []string{"newsletter", "VIP", "elsewhere", "new one"}, false, true)
	if err != nil || !reflect.DeepEqual(ids, []int{pub.ID}) {
		t.Errorf("public Resolve = %v, %v", ids, err)
	}
	ids, _ = s.Resolve(a, []string{"vip", "nope"}, false, false)
	if !reflect.DeepEqual(ids, []int{priv.ID}) {
		t.Errorf("Resolve = %v", ids)
	}
	if n, _ := s.List(a); len(n) != 2 {
		t.Errorf("Resolve without create created tags: %d", len(n))
	}

	// The importer creates missing tags in the brand and tags the
	// subscriber in the import's transaction.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Importer(a)(tx, 1, []string{"VIP", "Brand New"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got, _ := s.SubscriberTags(a, 1)
	var names []string
	for _, tg := range got {
		names = append(names, tg.Name)
	}
	if !reflect.DeepEqual(names, []string{"Brand New", "VIP"}) {
		t.Errorf("imported tags = %v", names)
	}
	if ev := events(t, db); len(ev) != 2 || ev[0][len(ev[0])-6:] != "import" {
		t.Errorf("import events = %v", ev)
	}

	// A rolled-back import leaves nothing behind.
	tx, _ = db.Begin()
	if err := s.Importer(a)(tx, 1, []string{"Rolled back"}); err != nil {
		t.Fatal(err)
	}
	_ = tx.Rollback()
	if ids, _ := s.Resolve(a, []string{"Rolled back"}, false, false); len(ids) != 0 {
		t.Errorf("rolled-back tag exists: %v", ids)
	}
}

func TestBrandChecks(t *testing.T) {
	s, _, a, b := fixture(t)
	x := mustCreate(t, s, tags.Tag{BrandID: a, Name: "X"})
	y := mustCreate(t, s, tags.Tag{BrandID: b, Name: "Y"})

	if ok, _ := s.InBrand(a, []int{x.ID, x.ID}); !ok {
		t.Error("InBrand(A, x) = false")
	}
	if ok, _ := s.InBrand(a, []int{x.ID, y.ID}); ok {
		t.Error("InBrand(A, x, y) = true")
	}
	if ok, _ := s.InBrand(a, []int{9999}); ok {
		t.Error("InBrand(A, missing) = true")
	}
	got, _ := s.Brands([]int{x.ID, y.ID, 9999})
	if !reflect.DeepEqual(got, map[int]int{x.ID: a, y.ID: b}) {
		t.Errorf("Brands = %v", got)
	}
}

func itoa(i int) string { return strconv.Itoa(i) }

func pqInts(ids []int) any { return pq.Array(ids) }

// Removing a subscriber from a brand drops their tags and events in that
// brand only.
func TestBrandRemoveClearsTags(t *testing.T) {
	s, db, a, b := fixture(t)
	x := mustCreate(t, s, tags.Tag{BrandID: a, Name: "X"})
	y := mustCreate(t, s, tags.Tag{BrandID: b, Name: "Y"})
	if _, err := s.Add(a, []int{2}, []int{x.ID}, tags.SourceManual, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(b, []int{2}, []int{y.ID}, tags.SourceManual, ""); err != nil {
		t.Fatal(err)
	}

	subs, err := brands.NewSubscribers(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := subs.Remove(a, []int{2}); err != nil {
		t.Fatal(err)
	}
	if got := held(t, db, x.ID, y.ID); !reflect.DeepEqual(got, []string{"2:" + itoa(y.ID)}) {
		t.Errorf("tags after removal from A = %v", got)
	}
	if got := events(t, db); !reflect.DeepEqual(got, []string{"tag_added:2:" + itoa(y.ID) + ":manual"}) {
		t.Errorf("events after removal from A = %v", got)
	}
}

func TestCleanNamesAndValidation(t *testing.T) {
	got := tags.CleanNames([]string{" A ", "a", "bad\x00", "caf\xff", "", "B"})
	if want := []string{"A", "B"}; !reflect.DeepEqual(got, want) {
		t.Errorf("CleanNames = %v, want %v", got, want)
	}

	many := make([]string, 0, tags.MaxNames+10)
	for i := 0; i < tags.MaxNames+10; i++ {
		many = append(many, "t"+itoa(i))
	}
	if n := len(tags.CleanNames(many)); n != tags.MaxNames {
		t.Errorf("CleanNames kept %d names, want %d", n, tags.MaxNames)
	}

	s, _, a, _ := fixture(t)
	var fe *tags.FieldError
	if _, err := s.Create(tags.Tag{BrandID: a, Name: "nul\x00"}); !errors.As(err, &fe) {
		t.Errorf("NUL in name: %v", err)
	}
}

func TestFilterSQL(t *testing.T) {
	if got := tags.FilterSQL("", []int{3}); got != "subscribers.id IN (SELECT subscriber_id FROM subscriber_tags WHERE tag_id = 3)" {
		t.Errorf("FilterSQL = %q", got)
	}
	got := tags.FilterSQL("subscribers.name = 'x' -- note", []int{1, 2})
	want := "(subscribers.name = 'x' -- note\n) AND subscribers.id IN (SELECT subscriber_id FROM subscriber_tags WHERE tag_id = 1)" +
		" AND subscribers.id IN (SELECT subscriber_id FROM subscriber_tags WHERE tag_id = 2)"
	if got != want {
		t.Errorf("FilterSQL = %q, want %q", got, want)
	}
}

// Form tags for double opt-in lists wait until that list is confirmed.
func TestPendingFormTags(t *testing.T) {
	s, db, a, b := fixture(t)
	pub := mustCreate(t, s, tags.Tag{BrandID: a, Name: "Interested", PublicAssignable: true})
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, optin, brand_id) VALUES (102, GEN_RANDOM_UUID(), 'A2', 'public', 'double', $1)`, a)
	forktest.MustExec(t, db, `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES (1, 102, 'unconfirmed')`)

	if err := s.AddPending(a, 1, []int{pub.ID}, []int{102}); err != nil {
		t.Fatal(err)
	}
	// Another brand's apply, or an unconfirmed list, adds nothing.
	for _, brand := range []int{b, a} {
		if n, err := s.ApplyPending(brand, 1); err != nil || n != 0 {
			t.Errorf("ApplyPending(%d) before confirming = %d, %v", brand, n, err)
		}
	}
	if got := held(t, db, pub.ID); len(got) != 0 {
		t.Errorf("tagged before confirming: %v", got)
	}

	forktest.MustExec(t, db, `UPDATE subscriber_lists SET status = 'confirmed' WHERE subscriber_id = 1 AND list_id = 102`)
	if n, err := s.ApplyPending(a, 1); err != nil || n != 1 {
		t.Errorf("ApplyPending after confirming = %d, %v", n, err)
	}
	if got := held(t, db, pub.ID); !reflect.DeepEqual(got, []string{"1:" + itoa(pub.ID)}) {
		t.Errorf("after confirming = %v", got)
	}
	if ev := events(t, db); !reflect.DeepEqual(ev, []string{"tag_added:1:" + itoa(pub.ID) + ":form"}) {
		t.Errorf("events = %v", ev)
	}
	var left int
	if err := db.Get(&left, `SELECT COUNT(*) FROM pending_form_tags`); err != nil || left != 0 {
		t.Errorf("pending left = %d, %v", left, err)
	}
}

// Subscriber deletes cascade to events through an index on subscriber_id.
func TestEventsSubscriberIndex(t *testing.T) {
	_, db, _, _ := fixture(t)
	var n int
	if err := db.Get(&n, `SELECT COUNT(*) FROM pg_indexes WHERE tablename = 'subscriber_events' AND indexdef LIKE '%(subscriber_id)'`); err != nil || n != 1 {
		t.Errorf("subscriber_id index: %d, %v", n, err)
	}
}

// Someone already confirmed on a list gets no hold for it, so confirming
// another list later doesn't apply tags a third party submitted.
func TestPendingFormTagsSkipConfirmedLists(t *testing.T) {
	s, db, a, _ := fixture(t)
	pub := mustCreate(t, s, tags.Tag{BrandID: a, Name: "Interested", PublicAssignable: true})
	// Subscriber 1 is confirmed on list 101.
	if err := s.AddPending(a, 1, []int{pub.ID}, []int{101}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Get(&n, `SELECT COUNT(*) FROM pending_form_tags`); err != nil || n != 0 {
		t.Errorf("held for a confirmed list: %d, %v", n, err)
	}
}

func TestExportTags(t *testing.T) {
	s, db, a, b := fixture(t)
	x := mustCreate(t, s, tags.Tag{BrandID: a, Name: "x tag"})
	y := mustCreate(t, s, tags.Tag{BrandID: a, Name: "Y"})
	z := mustCreate(t, s, tags.Tag{BrandID: b, Name: "Z"})
	for _, add := range []struct{ brand, sub, tag int }{{a, 1, x.ID}, {a, 2, y.ID}, {a, 2, x.ID}, {b, 2, z.ID}, {b, 3, z.ID}} {
		if _, err := s.Add(add.brand, []int{add.sub}, []int{add.tag}, tags.SourceImport, ""); err != nil {
			t.Fatal(err)
		}
	}
	var slugB, uuid2 string
	if err := db.Get(&slugB, `SELECT slug FROM brands WHERE id = $1`, b); err != nil {
		t.Fatal(err)
	}
	if err := db.Get(&uuid2, `SELECT uuid FROM subscribers WHERE id = 2`); err != nil {
		t.Fatal(err)
	}

	csv := func(brandID int, ids []int, uuid string) map[int]string {
		t.Helper()
		byID, err := s.ExportTags(brandID, ids, uuid)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int]string{}
		for id, tg := range byID {
			out[id] = tags.CSVTags(tg)
		}
		return out
	}

	// In brand A: only A's tags, by name, names only; subscriber 4 has none.
	if got := csv(a, []int{1, 2, 3, 4}, ""); !reflect.DeepEqual(got, map[int]string{1: "x tag", 2: "x tag|Y"}) {
		t.Errorf("brand A = %v", got)
	}
	// All brands: every brand's tags as "brand-slug:name", by brand slug.
	var slugA string
	if err := db.Get(&slugA, `SELECT slug FROM brands WHERE id = $1`, a); err != nil {
		t.Fatal(err)
	}
	want := []string{slugA + ":x tag|" + slugA + ":Y", slugB + ":Z"}
	if slugB < slugA {
		want[0], want[1] = want[1], want[0]
	}
	if got := csv(0, []int{2}, ""); got[2] != want[0]+"|"+want[1] {
		t.Errorf("all brands = %q, want %q", got[2], want[0]+"|"+want[1])
	}
	// By UUID, in brand B: Z, with its source and no brand slug.
	byUUID, err := s.ExportTags(b, nil, uuid2)
	if err != nil {
		t.Fatal(err)
	}
	if tg := byUUID[2]; len(tg) != 1 || tg[0].Name != "Z" || tg[0].Source != tags.SourceImport || tg[0].Brand != "" || tg[0].CreatedAt.IsZero() {
		t.Errorf("by UUID = %+v", byUUID)
	}
}

func TestCSVTags(t *testing.T) {
	cases := []struct {
		in   []tags.ExportTag
		want string
	}{
		{nil, ""},
		{[]tags.ExportTag{{Name: "VIP"}, {Name: "Buyer"}}, "VIP|Buyer"},
		{[]tags.ExportTag{{Name: "VIP", Brand: "acme"}}, "acme:VIP"},
		// A spreadsheet would run these as formulas.
		{[]tags.ExportTag{{Name: "=1+1"}, {Name: "x"}}, "'=1+1|x"},
		{[]tags.ExportTag{{Name: "@home"}}, "'@home"},
		{[]tags.ExportTag{{Name: "-5 off"}}, "'-5 off"},
	}
	for _, c := range cases {
		if got := tags.CSVTags(c.in); got != c.want {
			t.Errorf("CSVTags(%+v) = %q, want %q", c.in, got, c.want)
		}
	}
	// The quote doesn't change the tag an import finds.
	if tags.Slug("'=1+1") != tags.Slug("=1+1") {
		t.Error("quoted name has another slug")
	}
}
