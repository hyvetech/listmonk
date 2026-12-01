// Package conditions is the one condition format and evaluator shared by
// sequence entry, exit and send conditions, goals, rule conditions and
// subscriber search filters.
//
// A condition is a boolean tree: a group ({"all": [...]}, {"any": [...]},
// {"not": {...}}) or a leaf ({"type": "has_tag", "tag_id": 3}). It's parsed
// strictly, validated against one brand (every referenced tag, list,
// campaign and link must exist and belong to it), and compiled to a
// parameterised SQL condition over `subscribers` that only ever reads
// the brand's tags, lists and campaign activity.
package conditions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Leaf types.
const (
	HasTag              = "has_tag"
	LacksTag            = "lacks_tag"
	OnList              = "on_list"
	NotOnList           = "not_on_list"
	Attribute           = "attribute"
	Clicked             = "clicked"
	NotClicked          = "not_clicked"
	Opened              = "opened"
	NotOpened           = "not_opened"
	InSequence          = "in_sequence"
	CompletedSequence   = "completed_sequence"
	ConvertedInSequence = "converted_in_sequence"
	SubscribedFor       = "subscribed_for"
)

// Attribute operators.
const (
	OpEq         = "eq"
	OpNeq        = "neq"
	OpContains   = "contains"
	OpNotContain = "not_contains"
	OpStartsWith = "starts_with"
	OpGt         = "gt"
	OpGte        = "gte"
	OpLt         = "lt"
	OpLte        = "lte"
	OpExists     = "exists"
	OpNotExists  = "not_exists"
)

// subscribed_for operators.
const (
	OpMore = "more"
	OpLess = "less"
)

// Limits on a condition's size.
const (
	MaxDepth    = 8
	MaxLeaves   = 50
	MaxDays     = 3650
	maxKeyParts = 5
	maxValueLen = 1000
	maxURLLen   = 2000
)

// ErrInvalid wraps every validation error.
var ErrInvalid = errors.New("invalid condition")

var (
	reKeyPart = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	reNumber  = regexp.MustCompile(`^-?[0-9]{1,18}(\.[0-9]{1,18})?$`)
)

// Node is a condition: exactly one of All, Any, Not or Type is set.
type Node struct {
	All []Node `json:"all,omitempty"`
	Any []Node `json:"any,omitempty"`
	Not *Node  `json:"not,omitempty"`

	Type string `json:"type,omitempty"`

	TagID      int `json:"tag_id,omitempty"`
	ListID     int `json:"list_id,omitempty"`
	CampaignID int `json:"campaign_id,omitempty"`
	LinkID     int `json:"link_id,omitempty"`
	SequenceID int `json:"sequence_id,omitempty"`

	URL string `json:"url,omitempty"`

	// attribute: Key is a dot path into the subscriber's attributes
	// ("plan.tier"), Value a JSON string, number or boolean. A number
	// compares numerically and only matches JSON numbers; a string or
	// boolean compares as text (so "30" matches 30 and "30").
	Key   string          `json:"key,omitempty"`
	Op    string          `json:"op,omitempty"`
	Value json.RawMessage `json:"value,omitempty"`

	// subscribed_for: Days with Op more/less. clicked/opened: optionally
	// within the last WithinDays.
	Days       int `json:"days,omitempty"`
	WithinDays int `json:"within_days,omitempty"`

	// group marks a node that had an "all" or "any" key, even if empty.
	group string
}

// nodeFields are the JSON field names of Node.
var nodeFields = map[string]bool{
	"all": true, "any": true, "not": true, "type": true, "tag_id": true, "list_id": true,
	"campaign_id": true, "link_id": true, "sequence_id": true, "url": true, "key": true,
	"op": true, "value": true, "days": true, "within_days": true,
}

// UnmarshalJSON records whether a group key was present, so {"all": []}
// (always true) and {"any": []} (never true) aren't mistaken for an empty
// node.
func (n *Node) UnmarshalJSON(b []byte) error {
	type plain Node
	var p plain
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return err
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(b, &keys); err != nil {
		return err
	}
	// encoding/json matches field names case-insensitively; only the exact
	// names are accepted, so {"all": ..., "ANY": ...} can't hide a group.
	for k, v := range keys {
		if !nodeFields[k] {
			return fmt.Errorf("%w: unknown field %q", ErrInvalid, k)
		}
		if (k == "all" || k == "any" || k == "not") && string(bytes.TrimSpace(v)) == "null" {
			return fmt.Errorf("%w: %s is null", ErrInvalid, k)
		}
	}
	*n = Node(p)
	_, hasAll := keys["all"]
	_, hasAny := keys["any"]
	switch {
	case hasAll && hasAny:
		return fmt.Errorf("%w: a node has both all and any", ErrInvalid)
	case hasAll:
		n.group = "all"
	case hasAny:
		n.group = "any"
	}
	return nil
}

// MarshalJSON writes empty groups too ({"all": []}).
func (n Node) MarshalJSON() ([]byte, error) {
	type plain Node
	switch n.kind() {
	case "all":
		return json.Marshal(struct {
			All []Node `json:"all"`
		}{orEmpty(n.All)})
	case "any":
		return json.Marshal(struct {
			Any []Node `json:"any"`
		}{orEmpty(n.Any)})
	}
	return json.Marshal(plain(n))
}

func orEmpty(n []Node) []Node {
	if n == nil {
		return []Node{}
	}
	return n
}

// kind is "all", "any", "not" or the leaf type ("" for an empty node).
func (n Node) kind() string {
	switch {
	case n.group != "":
		return n.group
	case n.All != nil:
		return "all"
	case n.Any != nil:
		return "any"
	case n.Not != nil:
		return "not"
	}
	return n.Type
}

// Parse parses a condition strictly (unknown fields are errors). Nesting is
// checked on the raw tokens first: decoding re-reads each level, so a
// deeply nested document would otherwise cost far more than its size.
func Parse(b []byte) (Node, error) {
	if err := checkDepth(b); err != nil {
		return Node{}, err
	}
	var n Node
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&n); err != nil {
		return n, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return n, fmt.Errorf("%w: trailing data", ErrInvalid)
	}
	return n, nil
}

// checkDepth rejects JSON nested deeper than a condition can be: each level
// is at most an object and an array ({"all": [...]}).
func checkDepth(b []byte) error {
	depth, maxDepth := 0, 2*MaxDepth+2
	inStr, esc := false, false
	for _, c := range b {
		switch {
		case inStr:
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
		case c == '"':
			inStr = true
		case c == '{' || c == '[':
			depth++
			if depth > maxDepth {
				return fmt.Errorf("%w: nested more than %d levels", ErrInvalid, MaxDepth)
			}
		case c == '}' || c == ']':
			depth--
		}
	}
	return nil
}

// keyPath splits an attribute key ("plan.tier") into its path.
func keyPath(key string) ([]string, error) {
	parts := strings.Split(key, ".")
	if len(parts) > maxKeyParts {
		return nil, fmt.Errorf("%w: attribute key %q is too deep", ErrInvalid, key)
	}
	for _, p := range parts {
		if !reKeyPart.MatchString(p) {
			return nil, fmt.Errorf("%w: attribute key %q: use letters, digits, _ and - separated by dots", ErrInvalid, key)
		}
	}
	return parts, nil
}

// attrValue is an attribute condition's value: its text form and whether
// it's a JSON number.
func attrValue(raw json.RawMessage) (text string, number bool, err error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return "", false, fmt.Errorf("%w: attribute value: %v", ErrInvalid, err)
	}
	switch x := v.(type) {
	case string:
		if len(x) > maxValueLen || strings.ContainsRune(x, 0) {
			return "", false, fmt.Errorf("%w: attribute value is too long", ErrInvalid)
		}
		return x, false, nil
	case json.Number:
		if !reNumber.MatchString(x.String()) {
			return "", false, fmt.Errorf("%w: attribute value %s: use a plain decimal number", ErrInvalid, x)
		}
		return x.String(), true, nil
	case bool:
		if x {
			return "true", false, nil
		}
		return "false", false, nil
	}
	return "", false, fmt.Errorf("%w: attribute value must be a string, number or boolean", ErrInvalid)
}

// ListIDs returns the IDs of the lists a condition refers to.
func ListIDs(n Node) []int {
	var out []int
	var walk func(Node)
	walk = func(n Node) {
		if n.ListID != 0 {
			out = append(out, n.ListID)
		}
		for _, c := range n.All {
			walk(c)
		}
		for _, c := range n.Any {
			walk(c)
		}
		if n.Not != nil {
			walk(*n.Not)
		}
	}
	walk(n)
	return out
}
