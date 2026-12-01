package rules

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/knadh/listmonk/internal/conditions"
	"github.com/lib/pq"
)

// Explanation says whether a rule would fire for a subscriber on a new
// matching event now, and why: each check, and each part of its
// conditions.
type Explanation struct {
	// Found is false if no subscriber with the e-mail belongs to the
	// rule's brand (the same answer as for an unknown address).
	Found        bool `json:"found"`
	SubscriberID int  `json:"subscriber_id,omitempty"`

	Enabled bool `json:"enabled"`

	// The subscriber's latest event that matches the trigger (any time),
	// and whether the rule ran on it.
	LastEvent *ExplainEvent `json:"last_event"`

	// Runs so far that did their work (failed ones don't count) and the
	// rule's limit (0: none).
	Runs    int `json:"runs"`
	MaxRuns int `json:"max_runs"`

	// The subscriber's rule actions in the brand in the last hour, the
	// rule's action count, and the hourly cap.
	HourActions int `json:"hour_actions"`
	Actions     int `json:"actions"`
	HourCap     int `json:"hour_cap"`

	// Conditions: nil when the rule has none.
	Conditions *ExplainNode `json:"conditions"`

	// Fires is whether all of the above allow a run.
	Fires bool `json:"fires"`
}

// ExplainEvent is an event that matches a rule's trigger.
type ExplainEvent struct {
	ID        int64     `db:"id" json:"id"`
	CreatedAt time.Time `db:"created_at" json:"created_at"`
	Ran       bool      `db:"ran" json:"ran"`
	Status    string    `db:"status" json:"status"`

	// BeforeEnabled: the event happened before the rule was (last)
	// enabled, so the rule never fires on it.
	BeforeEnabled bool `db:"-" json:"before_enabled"`
}

// ExplainNode is one part of a condition and whether the subscriber
// matches it.
type ExplainNode struct {
	Node     json.RawMessage `json:"node"`
	Group    string          `json:"group,omitempty"` // all, any, not; "" for a leaf
	Matches  bool            `json:"matches"`
	Children []*ExplainNode  `json:"children,omitempty"`
}

// Matcher evaluates a condition for one subscriber of a brand.
type Matcher interface {
	Matches(brandID, subID int, n conditions.Node) (bool, error)
}

// Explain explains rule r for the subscriber with the e-mail, with the
// hourly cap capPerHour. With subLists (not nil), only subscribers on
// those lists are found: a user limited to some lists sees only their
// subscribers. It changes nothing.
func (s *Store) Explain(r Rule, email string, capPerHour int, subLists []int, m Matcher) (Explanation, error) {
	out := Explanation{Enabled: r.Enabled, MaxRuns: r.MaxRuns, HourCap: capPerHour, Actions: len(r.ParsedActions())}

	if err := s.db.Get(&out.SubscriberID, `SELECT s.id FROM subscribers s
		WHERE LOWER(s.email) = LOWER($1)
		AND EXISTS (SELECT 1 FROM brand_subscriptions bs WHERE bs.subscriber_id = s.id AND bs.brand_id = $2
			AND ($3::INT[] IS NULL OR bs.list_id = ANY($3::INT[])))`,
		email, r.BrandID, pq.Array(subLists)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, nil
		}
		return out, err
	}
	out.Found = true
	sub := out.SubscriberID

	var ev ExplainEvent
	err := s.db.Get(&ev, `SELECT e.id, e.created_at,
		EXISTS (SELECT 1 FROM rule_runs WHERE rule_id = $10 AND event_id = e.id) AS ran,
		COALESCE((SELECT status::TEXT FROM rule_runs WHERE rule_id = $10 AND event_id = e.id), '') AS status
		FROM subscriber_events e
		WHERE e.brand_id = $1 AND e.subscriber_id = $2 AND e.type = $3::subscriber_event_type
		AND ($4 = 0 OR e.ref->>'list_id' = $4::TEXT) AND ($5 = 0 OR e.ref->>'tag_id' = $5::TEXT)
		AND ($6 = 0 OR e.ref->>'sequence_id' = $6::TEXT) AND ($7 = 0 OR e.ref->>'step_id' = $7::TEXT)
		AND ($8 = 0 OR e.ref->>'campaign_id' = $8::TEXT) AND ($9 = '' OR e.ref->>'url' = $9)
		ORDER BY e.id DESC LIMIT 1`,
		r.BrandID, sub, r.TriggerType, r.TriggerListID, r.TriggerTagID, r.TriggerSequenceID,
		r.TriggerStepID, r.TriggerCampaignID, r.TriggerURL, r.ID)
	if err == nil {
		ev.BeforeEnabled = r.EnabledAt == nil || ev.CreatedAt.Before(*r.EnabledAt)
		out.LastEvent = &ev
	} else if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}

	if err := s.db.Get(&out.Runs, `SELECT COUNT(*) FROM rule_runs WHERE rule_id = $1 AND subscriber_id = $2
		AND status = 'done'`, r.ID, sub); err != nil {
		return out, err
	}
	if err := s.db.Get(&out.HourActions, `SELECT COALESCE(SUM(actions), 0) FROM rule_runs
		WHERE subscriber_id = $1 AND brand_id = $2 AND created_at > NOW() - INTERVAL '1 hour' AND status != 'capped'`,
		sub, r.BrandID); err != nil {
		return out, err
	}

	condOK := true
	if n, err := r.ParsedConditions(); err != nil {
		return out, err
	} else if n != nil {
		out.Conditions, err = explainNode(*n, r.BrandID, sub, m)
		if err != nil {
			return out, err
		}
		condOK = out.Conditions.Matches
	}

	out.Fires = out.Enabled && (out.MaxRuns == 0 || out.Runs < out.MaxRuns) &&
		out.HourActions+out.Actions <= out.HourCap && condOK
	return out, nil
}

// explainNode evaluates a condition and each of its parts.
func explainNode(n conditions.Node, brandID, subID int, m Matcher) (*ExplainNode, error) {
	raw, err := json.Marshal(n)
	if err != nil {
		return nil, err
	}
	out := &ExplainNode{Node: raw}
	var kids []conditions.Node
	switch {
	case n.Not != nil:
		out.Group, kids = "not", []conditions.Node{*n.Not}
	case len(n.All) > 0:
		out.Group, kids = "all", n.All
	case len(n.Any) > 0:
		out.Group, kids = "any", n.Any
	}
	for _, k := range kids {
		c, err := explainNode(k, brandID, subID, m)
		if err != nil {
			return nil, err
		}
		out.Children = append(out.Children, c)
	}
	// The whole node is evaluated as the engine does (not combined from
	// the parts), so the answer is the engine's.
	out.Matches, err = m.Matches(brandID, subID, n)
	return out, err
}
