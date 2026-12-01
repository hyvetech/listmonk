// Package actions is the format of the actions sequence steps run after a
// send (on_send_actions) and rules run when they fire: an ordered JSON list
// such as [{"type": "add_tag", "tag_id": 3}]. This package parses and
// validates them against one brand; running them comes with the worker.
package actions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"

	"github.com/knadh/listmonk/internal/conditions"
)

// Action types.
const (
	AddTag           = "add_tag"
	RemoveTag        = "remove_tag"
	EnrollInSequence = "enroll_in_sequence"
	StopSequence     = "stop_sequence"
	AddToList        = "add_to_list"
	RemoveFromList   = "remove_from_list"
)

// MaxActions is the most actions one list holds.
const MaxActions = 20

// ErrInvalid wraps every validation error.
var ErrInvalid = errors.New("invalid actions")

// Action is one action. Each type uses one ID field.
type Action struct {
	Type       string `json:"type"`
	TagID      int    `json:"tag_id,omitempty"`
	ListID     int    `json:"list_id,omitempty"`
	SequenceID int    `json:"sequence_id,omitempty"`
}

// field is the ID field each type takes.
var field = map[string]string{
	AddTag:           "tag_id",
	RemoveTag:        "tag_id",
	EnrollInSequence: "sequence_id",
	StopSequence:     "sequence_id",
	AddToList:        "list_id",
	RemoveFromList:   "list_id",
}

// Parse decodes an action list strictly: unknown fields and trailing data
// are refused. Empty input or null is no actions.
func Parse(b []byte) ([]Action, error) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var out []Action
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("%w: unexpected data after the list", ErrInvalid)
	}
	return out, nil
}

// Validate checks the actions' types and fields, and that every tag, list
// and sequence they name is the brand's. Another brand's object is reported
// exactly like a missing one.
func Validate(acts []Action, brandID int, lk conditions.Lookup) error {
	if len(acts) > MaxActions {
		return fmt.Errorf("%w: more than %d actions", ErrInvalid, MaxActions)
	}

	tags, lists, seqs := map[int]bool{}, map[int]bool{}, map[int]bool{}
	for i, a := range acts {
		f, ok := field[a.Type]
		if !ok {
			return fmt.Errorf("%w: action %d: unknown type %q", ErrInvalid, i+1, a.Type)
		}
		set := map[string]int{"tag_id": a.TagID, "list_id": a.ListID, "sequence_id": a.SequenceID}
		for name, v := range set {
			if v < 0 || v > math.MaxInt32 {
				return fmt.Errorf("%w: action %d: %s out of range", ErrInvalid, i+1, name)
			}
			if name != f && v != 0 {
				return fmt.Errorf("%w: action %d: %s doesn't take %s", ErrInvalid, i+1, a.Type, name)
			}
		}
		if set[f] == 0 {
			return fmt.Errorf("%w: action %d: %s needs %s", ErrInvalid, i+1, a.Type, f)
		}
		switch f {
		case "tag_id":
			tags[a.TagID] = true
		case "list_id":
			lists[a.ListID] = true
		case "sequence_id":
			seqs[a.SequenceID] = true
		}
	}

	for _, c := range []struct {
		name string
		ids  map[int]bool
		get  func([]int) (map[int]int, error)
	}{
		{"tag", tags, lk.TagBrands},
		{"list", lists, lk.ListBrands},
		{"sequence", seqs, lk.SequenceBrands},
	} {
		if len(c.ids) == 0 {
			continue
		}
		ids := make([]int, 0, len(c.ids))
		for id := range c.ids {
			ids = append(ids, id)
		}
		sort.Ints(ids)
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
	return nil
}

// ListIDs returns the IDs of the lists actions add subscribers to or
// remove them from.
func ListIDs(acts []Action) []int {
	var out []int
	for _, a := range acts {
		if a.ListID != 0 {
			out = append(out, a.ListID)
		}
	}
	return out
}
