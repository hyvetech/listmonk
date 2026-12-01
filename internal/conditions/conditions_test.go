package conditions_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/knadh/listmonk/internal/conditions"
)

// fakeLookup: brand 1 owns tags 1-9, lists 1-9, campaigns 1-9; brand 2 owns
// the 20s. Links 1-9 exist.
type fakeLookup struct{}

func owner(ids []int) map[int]int {
	out := map[int]int{}
	for _, id := range ids {
		switch {
		case id >= 1 && id <= 9:
			out[id] = 1
		case id >= 20 && id <= 29:
			out[id] = 2
		}
	}
	return out
}

func (fakeLookup) TagBrands(ids []int) (map[int]int, error)      { return owner(ids), nil }
func (fakeLookup) ListBrands(ids []int) (map[int]int, error)     { return owner(ids), nil }
func (fakeLookup) CampaignBrands(ids []int) (map[int]int, error) { return owner(ids), nil }
func (fakeLookup) SequenceBrands(ids []int) (map[int]int, error) { return owner(ids), nil }
func (fakeLookup) LinksExist(ids []int) (map[int]bool, error) {
	out := map[int]bool{}
	for _, id := range ids {
		out[id] = id >= 1 && id <= 9
	}
	return out, nil
}

func parseValid(t *testing.T, s string) conditions.Node {
	t.Helper()
	n, err := conditions.Parse([]byte(s))
	if err != nil {
		t.Fatalf("Parse(%s): %v", s, err)
	}
	if err := conditions.Validate(n, 1, fakeLookup{}); err != nil {
		t.Fatalf("Validate(%s): %v", s, err)
	}
	return n
}

func TestValidateAccepts(t *testing.T) {
	for _, s := range []string{
		`{"all": []}`,
		`{"any": []}`,
		`{"type": "has_tag", "tag_id": 1}`,
		`{"type": "lacks_tag", "tag_id": 2}`,
		`{"type": "on_list", "list_id": 3}`,
		`{"type": "not_on_list", "list_id": 3}`,
		`{"type": "attribute", "key": "plan.tier", "op": "eq", "value": "gold"}`,
		`{"type": "attribute", "key": "age", "op": "gte", "value": 18}`,
		`{"type": "attribute", "key": "score", "op": "eq", "value": -1.5}`,
		`{"type": "attribute", "key": "vip", "op": "neq", "value": true}`,
		`{"type": "attribute", "key": "city", "op": "contains", "value": "lon"}`,
		`{"type": "attribute", "key": "city", "op": "starts_with", "value": "Lo"}`,
		`{"type": "attribute", "key": "a-b_c.d", "op": "exists"}`,
		`{"type": "clicked"}`,
		`{"type": "clicked", "campaign_id": 1, "link_id": 2, "within_days": 7}`,
		`{"type": "not_clicked", "url": "https://x.test/a"}`,
		`{"type": "opened", "campaign_id": 1}`,
		`{"type": "not_opened", "within_days": 30}`,
		`{"type": "subscribed_for", "op": "more", "days": 30}`,
		`{"type": "subscribed_for", "op": "less", "days": 7, "list_id": 1}`,
		`{"type": "in_sequence", "sequence_id": 1}`,
		`{"type": "completed_sequence", "sequence_id": 2}`,
		`{"type": "converted_in_sequence", "sequence_id": 3}`,
		`{"all": [{"type": "has_tag", "tag_id": 1}, {"any": [{"not": {"type": "opened"}}, {"type": "clicked"}]}]}`,
	} {
		parseValid(t, s)
	}
}

func TestValidateRejects(t *testing.T) {
	deep := `{"type": "clicked"}`
	for i := 0; i < conditions.MaxDepth; i++ {
		deep = `{"not": ` + deep + `}`
	}
	many := make([]string, conditions.MaxLeaves+1)
	for i := range many {
		many[i] = `{"type": "clicked"}`
	}

	for s, why := range map[string]string{
		`{}`:                                                               "empty",
		`{"type": "nope"}`:                                                 "unknown type",
		`{"type": "has_tag"}`:                                              "no tag",
		`{"type": "has_tag", "tag_id": 21}`:                                "other brand's tag",
		`{"type": "has_tag", "tag_id": 99}`:                                "missing tag",
		`{"type": "on_list", "list_id": 22}`:                               "other brand's list",
		`{"type": "opened", "campaign_id": 23}`:                            "other brand's campaign",
		`{"type": "clicked", "link_id": 50}`:                               "missing link",
		`{"type": "clicked", "link_id": 1, "url": "https://x"}`:            "link and url",
		`{"type": "has_tag", "tag_id": 1, "list_id": 1}`:                   "field of another type",
		`{"type": "opened", "url": "https://x"}`:                           "url on opened",
		`{"type": "has_tag", "tag_id": -1}`:                                "negative",
		`{"type": "has_tag", "tag_id": 1, "extra": 1}`:                     "unknown field",
		`{"all": [], "type": "has_tag", "tag_id": 1}`:                      "group with a leaf",
		`{"all": [], "any": []}`:                                           "two groups",
		`{"not": {"type": "clicked"}, "all": []}`:                          "not with all",
		`{"type": "attribute", "key": "a;drop", "op": "eq", "value": "x"}`: "bad key",
		`{"type": "attribute", "key": "a.b.c.d.e.f", "op": "exists"}`:      "deep key",
		`{"type": "attribute", "key": "a", "op": "like", "value": "x"}`:    "bad op",
		`{"type": "attribute", "key": "a", "op": "gt", "value": "10"}`:     "gt with text",
		`{"type": "attribute", "key": "a", "op": "eq", "value": 1e400}`:    "odd number",
		`{"type": "attribute", "key": "a", "op": "eq", "value": [1]}`:      "array value",
		`{"type": "attribute", "key": "a", "op": "contains", "value": ""}`: "empty contains",
		`{"type": "attribute", "key": "a", "op": "exists", "value": 1}`:    "exists with value",
		`{"type": "subscribed_for", "op": "more"}`:                         "no days",
		`{"type": "subscribed_for", "op": "around", "days": 3}`:            "bad op",
		`{"type": "subscribed_for", "op": "more", "days": 99999}`:          "too many days",
		`{"type": "clicked", "within_days": 99999}`:                        "too many within days",
		`{"type": "in_sequence"}`:                                          "no sequence",
		`{"type": "completed_sequence", "sequence_id": 1, "tag_id": 1}`:    "sequence with tag",
		deep: "too deep",
		`{"any": [` + strings.Join(many, ",") + `]}`: "too many leaves",
		`{"all": []} {"all": []}`:                    "trailing data",
		`{"all": []} }`:                              "trailing brace",
		`{"all": [], "ANY": [{"type": "clicked"}]}`:  "case-variant key",
		`{"ALL": []}`:                                "upper-case key",
		`{"all": null}`:                              "null group",
		`{"not": null}`:                              "null not",
		`{"type": "has_tag", "tag_id": 3000000000}`:  "id out of range",
	} {
		n, err := conditions.Parse([]byte(s))
		if err == nil {
			err = conditions.Validate(n, 1, fakeLookup{})
		}
		if !errors.Is(err, conditions.ErrInvalid) {
			t.Errorf("%s (%s): err = %v, want ErrInvalid", s, why, err)
		}
	}
}

func TestOtherBrandLooksMissing(t *testing.T) {
	for _, tpl := range []string{`{"type": "has_tag", "tag_id": %d}`, `{"type": "in_sequence", "sequence_id": %d}`} {
		var msgs []string
		for _, id := range []int{21, 99} {
			n, _ := conditions.Parse([]byte(fmt.Sprintf(tpl, id)))
			err := conditions.Validate(n, 1, fakeLookup{})
			msgs = append(msgs, strings.ReplaceAll(strings.ReplaceAll(err.Error(), "21", "N"), "99", "N"))
		}
		if msgs[0] != msgs[1] {
			t.Errorf("%s: another brand's %q differs from a missing one %q", tpl, msgs[0], msgs[1])
		}
	}
}

func TestMarshalRoundTrip(t *testing.T) {
	for _, s := range []string{`{"all":[]}`, `{"any":[]}`, `{"not":{"type":"has_tag","tag_id":1}}`,
		`{"any":[{"type":"attribute","key":"a","op":"eq","value":"x"},{"all":[]}]}`} {
		n := parseValid(t, s)
		b, err := json.Marshal(n)
		if err != nil || string(b) != s {
			t.Errorf("Marshal(%s) = %s, %v", s, b, err)
		}
	}
}

func TestCompile(t *testing.T) {
	for _, c := range []struct {
		cond     string
		contains []string
		args     []any
	}{
		{`{"all": []}`, []string{"TRUE"}, []any{1}},
		{`{"any": []}`, []string{"FALSE"}, []any{1}},
		{`{"type": "has_tag", "tag_id": 3}`, []string{"EXISTS (SELECT 1 FROM subscriber_tags", "st.tag_id = $2", "t.brand_id = $1"}, []any{1, 3}},
		{`{"type": "lacks_tag", "tag_id": 3}`, []string{"(NOT EXISTS (SELECT 1 FROM subscriber_tags"}, []any{1, 3}},
		{`{"type": "on_list", "list_id": 4}`, []string{"sl.list_id = $2", "l.brand_id = $1", "sl.status = 'confirmed' OR (sl.status = 'unconfirmed' AND l.optin = 'single')"}, []any{1, 4}},
		{`{"type": "clicked", "campaign_id": 5, "url": "https://x"}`, []string{"link_clicks lc JOIN campaign_brands cb", "cb.brand_id = $1", "lk.url = $2", "lc.campaign_id = $3"}, []any{1, "https://x", 5}},
		{`{"type": "not_opened", "within_days": 7}`, []string{"(NOT EXISTS (SELECT 1 FROM campaign_views", "MAKE_INTERVAL(days => $2)"}, []any{1, 7}},
		{`{"type": "subscribed_for", "op": "less", "days": 7}`, []string{"MIN(sl.created_at)", "> NOW() - MAKE_INTERVAL(days => $2)"}, []any{1, 7}},
		{`{"type": "attribute", "key": "city", "op": "contains", "value": "50%_\\"}`, []string{"ILIKE $3"}, nil},
		{`{"type": "attribute", "key": "age", "op": "gt", "value": 18}`, []string{"JSONB_TYPEOF(subscribers.attribs #> $2::TEXT[]) = 'number'", "::NUMERIC > $3::NUMERIC"}, nil},
		{`{"type": "in_sequence", "sequence_id": 6}`, []string{"sequence_enrollments e JOIN sequences sq", "e.sequence_id = $2", "sq.brand_id = $1", "e.status IN ('active', 'paused')"}, []any{1, 6}},
		{`{"type": "completed_sequence", "sequence_id": 6}`, []string{"e.completed_at IS NOT NULL"}, []any{1, 6}},
		{`{"type": "converted_in_sequence", "sequence_id": 6}`, []string{"e.converted_at IS NOT NULL"}, []any{1, 6}},
		{`{"not": {"any": [{"type": "clicked"}, {"type": "opened"}]}}`, []string{"(NOT (EXISTS", " OR EXISTS"}, []any{1}},
	} {
		n := parseValid(t, c.cond)
		out, err := conditions.Compile(n, 1, 1)
		if err != nil {
			t.Fatalf("Compile(%s): %v", c.cond, err)
		}
		for _, sub := range c.contains {
			if !strings.Contains(out.SQL, sub) {
				t.Errorf("Compile(%s) = %s\nwant it to contain %q", c.cond, out.SQL, sub)
			}
		}
		if c.args != nil && len(out.Args) != len(c.args) {
			t.Errorf("Compile(%s) args = %v, want %v", c.cond, out.Args, c.args)
		}
		for i, a := range c.args {
			if i < len(out.Args) && out.Args[i] != a {
				t.Errorf("Compile(%s) arg %d = %v, want %v", c.cond, i, out.Args[i], a)
			}
		}
	}

	// LIKE wildcards in the value are escaped.
	n := parseValid(t, `{"type": "attribute", "key": "city", "op": "contains", "value": "50%_\\"}`)
	out, _ := conditions.Compile(n, 1, 1)
	if got := out.Args[2]; got != `%50\%\_\\%` {
		t.Errorf("contains pattern = %q", got)
	}

	// Placeholders start where asked.
	out, _ = conditions.Compile(parseValid(t, `{"type": "has_tag", "tag_id": 3}`), 1, 5)
	if !strings.Contains(out.SQL, "$5") || !strings.Contains(out.SQL, "$6") || strings.Contains(out.SQL, "$1") {
		t.Errorf("Compile from 5 = %s", out.SQL)
	}
}

func TestInline(t *testing.T) {
	n := parseValid(t, `{"all": [{"type": "has_tag", "tag_id": 3},
		{"type": "attribute", "key": "a.b", "op": "eq", "value": "it's $1 \\ x"}]}`)
	c, err := conditions.Compile(n, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Inline()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"st.tag_id = 3", "t.brand_id = 1", "ARRAY[E'a', E'b']::TEXT[]", `E'it''s $1 \\ x'`} {
		if !strings.Contains(got, want) {
			t.Errorf("Inline = %s\nwant it to contain %s", got, want)
		}
	}
	// The $1 inside the quoted value stays as it is (no re-substitution).
	if strings.Count(got, "$1") != 1 {
		t.Errorf("Inline substituted inside a literal: %s", got)
	}
}

// Deep nesting is refused before decoding (which would re-read each level).
func TestParseDepthFirst(t *testing.T) {
	deep := strings.Repeat(`{"not":`, 5000) + `{"type":"clicked"}` + strings.Repeat(`}`, 5000)
	if _, err := conditions.Parse([]byte(deep)); !errors.Is(err, conditions.ErrInvalid) || !strings.Contains(err.Error(), "nested") {
		t.Errorf("deep parse: %v", err)
	}
	// Brackets inside strings don't count.
	if _, err := conditions.Parse([]byte(`{"type": "clicked", "url": "` + strings.Repeat("[{", 100) + `"}`)); err != nil {
		t.Errorf("brackets in a string: %v", err)
	}
}

func TestInlineHostileStrings(t *testing.T) {
	for _, v := range []string{`'; DROP TABLE x;--`, `\'`, `\`, `$1 $2 $$`, `%order% %query%`, "\u00fcn\u00ef", `\x25`} {
		js, _ := json.Marshal(v)
		n := parseValid(t, `{"type": "attribute", "key": "a", "op": "eq", "value": `+string(js)+`}`)
		c, _ := conditions.Compile(n, 1, 1)
		got, err := c.Inline()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got, "%") {
			t.Errorf("Inline(%q) leaves a %%: %s", v, got)
		}
		if strings.Count(got, "$") != strings.Count(v, "$") {
			t.Errorf("Inline(%q) = %s", v, got)
		}
	}
}
