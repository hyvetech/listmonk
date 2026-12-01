package conditions

import (
	"fmt"
	"math"
	"sort"
)

// Lookup finds the brands of objects a condition refers to. Missing IDs
// are left out of the maps.
type Lookup interface {
	TagBrands(ids []int) (map[int]int, error)
	ListBrands(ids []int) (map[int]int, error)
	CampaignBrands(ids []int) (map[int]int, error)
	SequenceBrands(ids []int) (map[int]int, error)
	LinksExist(ids []int) (map[int]bool, error)
}

// fieldsOf lists the fields each leaf type may set (beyond type). "id" is
// the type's object ID field.
var fieldsOf = map[string][]string{
	HasTag:              {"tag_id"},
	LacksTag:            {"tag_id"},
	OnList:              {"list_id"},
	NotOnList:           {"list_id"},
	Attribute:           {"key", "op", "value"},
	Clicked:             {"campaign_id", "link_id", "url", "within_days"},
	NotClicked:          {"campaign_id", "link_id", "url", "within_days"},
	Opened:              {"campaign_id", "within_days"},
	NotOpened:           {"campaign_id", "within_days"},
	InSequence:          {"sequence_id"},
	CompletedSequence:   {"sequence_id"},
	ConvertedInSequence: {"sequence_id"},
	SubscribedFor:       {"op", "days", "list_id"},
}

// refs are the objects a condition refers to.
type refs struct {
	tags, lists, campaigns, sequences, links map[int]bool
}

// Validate checks a condition's shape, sizes and operators, and that every
// object it refers to exists and belongs to the brand. Another brand's
// object is reported exactly like a missing one.
func Validate(n Node, brandID int, lk Lookup) error {
	r := refs{tags: map[int]bool{}, lists: map[int]bool{}, campaigns: map[int]bool{}, sequences: map[int]bool{}, links: map[int]bool{}}
	leaves := 0
	if err := check(n, 1, &leaves, &r); err != nil {
		return err
	}

	for _, c := range []struct {
		name string
		ids  map[int]bool
		get  func([]int) (map[int]int, error)
	}{
		{"tag", r.tags, lk.TagBrands},
		{"list", r.lists, lk.ListBrands},
		{"campaign", r.campaigns, lk.CampaignBrands},
		{"sequence", r.sequences, lk.SequenceBrands},
	} {
		if len(c.ids) == 0 {
			continue
		}
		ids := keys(c.ids)
		got, err := c.get(ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if b, ok := got[id]; !ok || b != brandID {
				return fmt.Errorf("%w: unknown %s %d", ErrInvalid, c.name, id)
			}
		}
	}

	if len(r.links) > 0 {
		ids := keys(r.links)
		got, err := lk.LinksExist(ids)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if !got[id] {
				return fmt.Errorf("%w: unknown link %d", ErrInvalid, id)
			}
		}
	}
	return nil
}

func check(n Node, depth int, leaves *int, r *refs) error {
	if depth > MaxDepth {
		return fmt.Errorf("%w: nested more than %d levels", ErrInvalid, MaxDepth)
	}

	switch k := n.kind(); k {
	case "":
		return fmt.Errorf("%w: empty condition", ErrInvalid)
	case "all", "any", "not":
		if n.Type != "" || !n.leafEmpty() || n.groupCount() != 1 {
			return fmt.Errorf("%w: a group (all, any, not) has nothing else", ErrInvalid)
		}
		children := n.All
		if k == "any" {
			children = n.Any
		}
		if k == "not" {
			children = []Node{*n.Not}
		}
		for _, c := range children {
			if err := check(c, depth+1, leaves, r); err != nil {
				return err
			}
		}
		return nil
	}

	*leaves++
	if *leaves > MaxLeaves {
		return fmt.Errorf("%w: more than %d conditions", ErrInvalid, MaxLeaves)
	}
	return checkLeaf(n, r)
}

func (n Node) groupCount() int {
	c := 0
	if n.group != "" || n.All != nil || n.Any != nil {
		c++
	}
	if n.Not != nil {
		c++
	}
	return c
}

// leafEmpty reports whether no leaf field is set.
func (n Node) leafEmpty() bool {
	return len(n.setFields()) == 0
}

// setFields lists the leaf fields that are set.
func (n Node) setFields() []string {
	var out []string
	add := func(set bool, name string) {
		if set {
			out = append(out, name)
		}
	}
	add(n.TagID != 0, "tag_id")
	add(n.ListID != 0, "list_id")
	add(n.CampaignID != 0, "campaign_id")
	add(n.LinkID != 0, "link_id")
	add(n.SequenceID != 0, "sequence_id")
	add(n.URL != "", "url")
	add(n.Key != "", "key")
	add(n.Op != "", "op")
	add(len(n.Value) > 0, "value")
	add(n.Days != 0, "days")
	add(n.WithinDays != 0, "within_days")
	return out
}

func checkLeaf(n Node, r *refs) error {
	allowed, ok := fieldsOf[n.Type]
	if !ok {
		return fmt.Errorf("%w: unknown condition type %q", ErrInvalid, n.Type)
	}
	for _, f := range n.setFields() {
		if !contains(allowed, f) {
			return fmt.Errorf("%w: %s doesn't take %s", ErrInvalid, n.Type, f)
		}
	}
	for _, v := range []int{n.TagID, n.ListID, n.CampaignID, n.LinkID, n.SequenceID, n.Days, n.WithinDays} {
		if v < 0 || v > math.MaxInt32 {
			return fmt.Errorf("%w: number out of range", ErrInvalid)
		}
	}

	switch n.Type {
	case HasTag, LacksTag:
		if n.TagID == 0 {
			return fmt.Errorf("%w: %s needs tag_id", ErrInvalid, n.Type)
		}
		r.tags[n.TagID] = true

	case OnList, NotOnList:
		if n.ListID == 0 {
			return fmt.Errorf("%w: %s needs list_id", ErrInvalid, n.Type)
		}
		r.lists[n.ListID] = true

	case Attribute:
		if _, err := keyPath(n.Key); err != nil {
			return err
		}
		switch n.Op {
		case OpExists, OpNotExists:
			if len(n.Value) > 0 {
				return fmt.Errorf("%w: %s takes no value", ErrInvalid, n.Op)
			}
		case OpEq, OpNeq:
			if _, _, err := attrValue(n.Value); err != nil {
				return err
			}
		case OpContains, OpNotContain, OpStartsWith:
			text, num, err := attrValue(n.Value)
			if err != nil {
				return err
			}
			if num || text == "" {
				return fmt.Errorf("%w: %s needs a text value", ErrInvalid, n.Op)
			}
		case OpGt, OpGte, OpLt, OpLte:
			if _, num, err := attrValue(n.Value); err != nil || !num {
				return fmt.Errorf("%w: %s needs a number", ErrInvalid, n.Op)
			}
		default:
			return fmt.Errorf("%w: unknown attribute operator %q", ErrInvalid, n.Op)
		}

	case Clicked, NotClicked, Opened, NotOpened:
		if n.WithinDays > MaxDays {
			return fmt.Errorf("%w: within_days is at most %d", ErrInvalid, MaxDays)
		}
		if n.CampaignID != 0 {
			r.campaigns[n.CampaignID] = true
		}
		if n.LinkID != 0 {
			r.links[n.LinkID] = true
		}
		if len(n.URL) > maxURLLen || containsNUL(n.URL) {
			return fmt.Errorf("%w: url is too long", ErrInvalid)
		}
		if n.LinkID != 0 && n.URL != "" {
			return fmt.Errorf("%w: give link_id or url, not both", ErrInvalid)
		}

	case InSequence, CompletedSequence, ConvertedInSequence:
		if n.SequenceID == 0 {
			return fmt.Errorf("%w: %s needs sequence_id", ErrInvalid, n.Type)
		}
		r.sequences[n.SequenceID] = true

	case SubscribedFor:
		if n.Op != OpMore && n.Op != OpLess {
			return fmt.Errorf("%w: subscribed_for needs op more or less", ErrInvalid)
		}
		if n.Days < 1 || n.Days > MaxDays {
			return fmt.Errorf("%w: days is 1 to %d", ErrInvalid, MaxDays)
		}
		if n.ListID != 0 {
			r.lists[n.ListID] = true
		}
	}
	return nil
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func containsNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return true
		}
	}
	return false
}

func keys(m map[int]bool) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}
