package actions_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/knadh/listmonk/internal/actions"
)

// lookup: brand 1 owns IDs 1-9, brand 2 owns 20-29.
type lookup struct{}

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

func (lookup) TagBrands(ids []int) (map[int]int, error)      { return owner(ids), nil }
func (lookup) ListBrands(ids []int) (map[int]int, error)     { return owner(ids), nil }
func (lookup) CampaignBrands(ids []int) (map[int]int, error) { return owner(ids), nil }
func (lookup) SequenceBrands(ids []int) (map[int]int, error) { return owner(ids), nil }
func (lookup) LinksExist(ids []int) (map[int]bool, error)    { return nil, nil }

func check(s string) error {
	acts, err := actions.Parse([]byte(s))
	if err != nil {
		return err
	}
	return actions.Validate(acts, 1, lookup{})
}

func TestAccepts(t *testing.T) {
	for _, s := range []string{
		``, `null`, `[]`,
		`[{"type": "add_tag", "tag_id": 1}, {"type": "remove_tag", "tag_id": 2}]`,
		`[{"type": "enroll_in_sequence", "sequence_id": 3}, {"type": "stop_sequence", "sequence_id": 3}]`,
		`[{"type": "add_to_list", "list_id": 4}, {"type": "remove_from_list", "list_id": 5}]`,
	} {
		if err := check(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

func TestRejects(t *testing.T) {
	many := "[" + strings.Repeat(`{"type": "add_tag", "tag_id": 1},`, actions.MaxActions) + `{"type": "add_tag", "tag_id": 1}]`
	for s, why := range map[string]string{
		`{"type": "add_tag", "tag_id": 1}`:                 "not a list",
		`[{"type": "add_tag"}]`:                            "no tag",
		`[{"type": "add_tag", "tag_id": 1, "list_id": 1}]`: "extra field",
		`[{"type": "add_tag", "tag_id": 1, "bogus": 1}]`:   "unknown field",
		`[{"type": "send_email", "tag_id": 1}]`:            "unknown type",
		`[{"type": "add_tag", "tag_id": -1}]`:              "negative",
		`[{"type": "add_tag", "tag_id": 99999999999}]`:     "out of range",
		`[{"type": "add_tag", "tag_id": 21}]`:              "other brand's tag",
		`[{"type": "add_to_list", "list_id": 99}]`:         "missing list",
		`[{"type": "stop_sequence", "sequence_id": 22}]`:   "other brand's sequence",
		`[] []`: "trailing data",
		many:    "too many",
	} {
		err := check(s)
		if !errors.Is(err, actions.ErrInvalid) {
			t.Errorf("%s (%s): err = %v, want ErrInvalid", s, why, err)
		}
	}

	// Another brand's tag reads like a missing one.
	a, b := check(`[{"type": "add_tag", "tag_id": 21}]`), check(`[{"type": "add_tag", "tag_id": 99}]`)
	if strings.ReplaceAll(a.Error(), "21", "N") != strings.ReplaceAll(b.Error(), "99", "N") {
		t.Errorf("%q differs from %q", a, b)
	}
}
