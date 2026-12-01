// Package rules stores rules (Funnels): a rule belongs to one brand and
// fires on that brand's subscriber events of one type (a subscription, a
// tag added, a link clicked, a sequence completed, ...), optionally
// narrowed to one list, tag, sequence, step, campaign or URL. If the
// subscriber matches its conditions, its actions run (internal/actions).
// The automation worker runs them; this package validates and stores
// them, finds the cycles they could form with sequences, and explains
// whether a rule would fire for a subscriber.
package rules

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/conditions"
	"github.com/lib/pq"
	"gopkg.in/volatiletech/null.v6"
)

// Event types a rule can fire on (subscriber_events.type).
const (
	EvSubscribed        = "subscribed"
	EvConfirmed         = "confirmed"
	EvUnsubscribed      = "unsubscribed"
	EvTagAdded          = "tag_added"
	EvTagRemoved        = "tag_removed"
	EvLinkClicked       = "link_clicked"
	EvEmailOpened       = "email_opened"
	EvStepSent          = "step_sent"
	EvSequenceEntered   = "sequence_entered"
	EvSequenceCompleted = "sequence_completed"
	EvSequenceConverted = "sequence_converted"
	EvSequenceExited    = "sequence_exited"
)

// Origins: made in the rule form, or by a link action in the campaign
// editor.
const (
	OriginManual = "manual"
	OriginLink   = "link"
)

// Filter fields.
const (
	fList     = "trigger_list_id"
	fTag      = "trigger_tag_id"
	fSequence = "trigger_sequence_id"
	fStep     = "trigger_step_id"
	fCampaign = "trigger_campaign_id"
	fURL      = "trigger_url"
)

// filtersOf lists the filter fields each event type takes.
var filtersOf = map[string][]string{
	EvSubscribed:        {fList},
	EvConfirmed:         {fList},
	EvUnsubscribed:      {fList},
	EvTagAdded:          {fTag},
	EvTagRemoved:        {fTag},
	EvLinkClicked:       {fCampaign, fURL},
	EvEmailOpened:       {fCampaign},
	EvStepSent:          {fSequence, fStep},
	EvSequenceEntered:   {fSequence},
	EvSequenceCompleted: {fSequence},
	EvSequenceConverted: {fSequence},
	EvSequenceExited:    {fSequence},
}

// Types are the event types a rule can fire on, in display order.
var Types = []string{EvSubscribed, EvConfirmed, EvUnsubscribed, EvTagAdded, EvTagRemoved,
	EvLinkClicked, EvEmailOpened, EvStepSent, EvSequenceEntered, EvSequenceCompleted,
	EvSequenceConverted, EvSequenceExited}

const (
	maxNameLen = 200
	maxURLLen  = 2000

	// MaxRuns is the highest max_runs_per_subscriber (0 is no limit).
	MaxRuns = 1000
)

var (
	// ErrNotFound is returned for a rule that doesn't exist (or isn't in
	// the brand asked for).
	ErrNotFound = errors.New("not found")

	// ErrChanged is returned when a rule changed during a change to it;
	// trying again works.
	ErrChanged = errors.New("the rule changed meanwhile")
)

// FieldError is a validation error on one field.
type FieldError struct {
	Field  string
	Reason string
}

func (e *FieldError) Error() string {
	return fmt.Sprintf("invalid %s: %s", e.Field, e.Reason)
}

func fieldErr(field, format string, a ...any) error {
	return &FieldError{Field: field, Reason: fmt.Sprintf(format, a...)}
}

// Rule is a rule and its run counts.
type Rule struct {
	ID        int        `db:"id" json:"id"`
	BrandID   int        `db:"brand_id" json:"brand_id"`
	Name      string     `db:"name" json:"name"`
	Enabled   bool       `db:"enabled" json:"enabled"`
	EnabledAt *time.Time `db:"enabled_at" json:"enabled_at"`
	Origin    string     `db:"origin" json:"origin"`

	// The trigger: an event type and optional filters (0 or "": any).
	TriggerType       string `db:"trigger_type" json:"trigger_type"`
	TriggerListID     int    `db:"trigger_list_id" json:"trigger_list_id"`
	TriggerTagID      int    `db:"trigger_tag_id" json:"trigger_tag_id"`
	TriggerSequenceID int    `db:"trigger_sequence_id" json:"trigger_sequence_id"`
	TriggerStepID     int    `db:"trigger_step_id" json:"trigger_step_id"`
	TriggerCampaignID int    `db:"trigger_campaign_id" json:"trigger_campaign_id"`
	TriggerURL        string `db:"trigger_url" json:"trigger_url"`

	Conditions json.RawMessage `db:"conditions" json:"conditions"`
	Actions    json.RawMessage `db:"actions" json:"actions"`
	MaxRuns    int             `db:"max_runs_per_subscriber" json:"max_runs_per_subscriber"`
	ListIDs    pq.Int64Array   `db:"list_ids" json:"-"`
	CreatedAt  time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt  time.Time       `db:"updated_at" json:"updated_at"`

	// Runs that ran its actions (done or failed), and the last one.
	Runs    int       `db:"runs" json:"runs"`
	LastRun null.Time `db:"last_run" json:"last_run"`
}

// Lookup is what validation reads: the brands of the objects a rule
// refers to, and the sequences of steps.
type Lookup interface {
	conditions.Lookup
	StepSequences(ids []int) (map[int]int, error)
}

// normalize trims and defaults a rule's fields.
func normalize(r Rule) Rule {
	r.Name = strings.TrimSpace(r.Name)
	r.TriggerURL = strings.TrimSpace(r.TriggerURL)
	if r.Origin == "" {
		r.Origin = OriginManual
	}
	r.Conditions = normJSON(r.Conditions)
	r.Actions = normJSON(r.Actions)
	return r
}

// normJSON returns nil for a missing or null JSON value.
func normJSON(b json.RawMessage) json.RawMessage {
	t := strings.TrimSpace(string(b))
	if t == "" || t == "null" {
		return nil
	}
	return json.RawMessage(t)
}

// filterValues are a rule's filter fields and whether each is set.
func (r Rule) filterValues() map[string]bool {
	return map[string]bool{
		fList:     r.TriggerListID != 0,
		fTag:      r.TriggerTagID != 0,
		fSequence: r.TriggerSequenceID != 0,
		fStep:     r.TriggerStepID != 0,
		fCampaign: r.TriggerCampaignID != 0,
		fURL:      r.TriggerURL != "",
	}
}

// validate checks a rule's fields against its brand (BrandID). Another
// brand's object is reported exactly like a missing one.
func validate(r Rule, lk Lookup) error {
	if r.Name == "" || utf8.RuneCountInString(r.Name) > maxNameLen {
		return fieldErr("name", "1 to %d characters", maxNameLen)
	}
	if r.Origin != OriginManual && r.Origin != OriginLink {
		return fieldErr("origin", "manual or link")
	}
	if r.MaxRuns < 0 || r.MaxRuns > MaxRuns {
		return fieldErr("max_runs_per_subscriber", "0 (no limit) to %d", MaxRuns)
	}

	allowed, ok := filtersOf[r.TriggerType]
	if !ok {
		return fieldErr("trigger_type", "unknown event type %q", r.TriggerType)
	}
	for f, set := range r.filterValues() {
		if set && !slices.Contains(allowed, f) {
			return fieldErr(f, "%s doesn't take it", r.TriggerType)
		}
	}
	for _, id := range []int{r.TriggerListID, r.TriggerTagID, r.TriggerSequenceID, r.TriggerStepID, r.TriggerCampaignID} {
		if id < 0 || id > 1<<31-1 {
			return fieldErr("trigger_type", "an ID out of range")
		}
	}
	if r.TriggerURL != "" {
		if r.TriggerCampaignID == 0 {
			return fieldErr(fURL, "a URL needs a campaign or step")
		}
		if len(r.TriggerURL) > maxURLLen || strings.ContainsRune(r.TriggerURL, 0) || !utf8.ValidString(r.TriggerURL) {
			return fieldErr(fURL, "at most %d bytes", maxURLLen)
		}
	}
	if r.TriggerStepID != 0 && r.TriggerSequenceID == 0 {
		return fieldErr(fStep, "a step needs its sequence")
	}
	if err := checkRefs(r, lk); err != nil {
		return err
	}

	if r.Conditions != nil {
		n, err := conditions.Parse(r.Conditions)
		if err == nil {
			err = conditions.Validate(n, r.BrandID, lk)
		}
		if err != nil {
			if errors.Is(err, conditions.ErrInvalid) {
				return fieldErr("conditions", "%v", err)
			}
			return err
		}
	}

	acts, err := actions.Parse(r.Actions)
	if err == nil {
		err = actions.Validate(acts, r.BrandID, lk)
	}
	if err != nil {
		if errors.Is(err, actions.ErrInvalid) {
			return fieldErr("actions", "%v", err)
		}
		return err
	}
	if len(acts) == 0 {
		return fieldErr("actions", "a rule needs an action")
	}
	return nil
}

// checkRefs checks that the trigger's objects are the brand's.
func checkRefs(r Rule, lk Lookup) error {
	for _, c := range []struct {
		field string
		id    int
		get   func([]int) (map[int]int, error)
	}{
		{fList, r.TriggerListID, lk.ListBrands},
		{fTag, r.TriggerTagID, lk.TagBrands},
		{fSequence, r.TriggerSequenceID, lk.SequenceBrands},
		{fCampaign, r.TriggerCampaignID, lk.CampaignBrands},
	} {
		if c.id == 0 {
			continue
		}
		got, err := c.get([]int{c.id})
		if err != nil {
			return err
		}
		if b, ok := got[c.id]; !ok || b != r.BrandID {
			return fieldErr(c.field, "unknown %d", c.id)
		}
	}
	if r.TriggerStepID != 0 {
		got, err := lk.StepSequences([]int{r.TriggerStepID})
		if err != nil {
			return err
		}
		if got[r.TriggerStepID] != r.TriggerSequenceID {
			return fieldErr(fStep, "unknown step %d", r.TriggerStepID)
		}
	}
	return nil
}

// listIDs returns the lists a rule names itself: those its trigger and
// conditions test (read), and those its actions change. Malformed JSON is
// left to validation.
func listIDs(r Rule) (read, act []int) {
	read, act = []int{}, []int{}
	if r.TriggerListID != 0 {
		read = append(read, r.TriggerListID)
	}
	if normJSON(r.Conditions) != nil {
		if n, err := conditions.Parse(r.Conditions); err == nil {
			read = append(read, conditions.ListIDs(n)...)
		}
	}
	if acts, err := actions.Parse(r.Actions); err == nil {
		act = append(act, actions.ListIDs(acts)...)
	}
	return read, act
}

// sortedUnique returns ids sorted and distinct, never nil.
func sortedUnique(ids ...[]int) []int {
	out := []int{}
	for _, l := range ids {
		out = append(out, l...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// refs are the objects a rule names beyond lists: the sequences and
// campaigns its trigger and conditions test (read), and the sequences its
// actions change.
type refs struct {
	readSeqs, readCamps, actSeqs []int
}

func ruleRefs(r Rule) refs {
	var out refs
	if r.TriggerSequenceID != 0 {
		out.readSeqs = append(out.readSeqs, r.TriggerSequenceID)
	}
	if r.TriggerCampaignID != 0 {
		out.readCamps = append(out.readCamps, r.TriggerCampaignID)
	}
	if n, err := r.ParsedConditions(); err == nil && n != nil {
		condRefs(*n, &out)
	}
	for _, a := range r.ParsedActions() {
		if a.SequenceID != 0 {
			out.actSeqs = append(out.actSeqs, a.SequenceID)
		}
	}
	return out
}

// condRefs adds the sequences and campaigns a condition tests.
func condRefs(n conditions.Node, out *refs) {
	if n.SequenceID != 0 {
		out.readSeqs = append(out.readSeqs, n.SequenceID)
	}
	if n.CampaignID != 0 {
		out.readCamps = append(out.readCamps, n.CampaignID)
	}
	for _, k := range append(append([]conditions.Node{}, n.All...), n.Any...) {
		condRefs(k, out)
	}
	if n.Not != nil {
		condRefs(*n.Not, out)
	}
}

// Event is what a rule's trigger is matched against.
type Event struct {
	Type       string
	BrandID    int
	CreatedAt  time.Time
	ListID     int
	TagID      int
	SequenceID int
	StepID     int
	CampaignID int
	URL        string
}

// Fires reports whether the rule's trigger matches an event: the rule is
// enabled, the event is of its brand and type, happened since the rule was
// enabled, and matches every filter set.
func (r Rule) Fires(e Event) bool {
	if !r.Enabled || r.EnabledAt == nil || e.CreatedAt.Before(*r.EnabledAt) {
		return false
	}
	return r.Matches(e)
}

// Matches reports whether an event is of the rule's brand and type and
// matches every filter set (ignoring whether the rule is enabled).
func (r Rule) Matches(e Event) bool {
	if e.BrandID != r.BrandID || e.Type != r.TriggerType {
		return false
	}
	for _, f := range []struct{ want, got int }{
		{r.TriggerListID, e.ListID},
		{r.TriggerTagID, e.TagID},
		{r.TriggerSequenceID, e.SequenceID},
		{r.TriggerStepID, e.StepID},
		{r.TriggerCampaignID, e.CampaignID},
	} {
		if f.want != 0 && f.want != f.got {
			return false
		}
	}
	return r.TriggerURL == "" || r.TriggerURL == e.URL
}

// ParsedActions returns the rule's actions (nil if malformed).
func (r Rule) ParsedActions() []actions.Action {
	acts, _ := actions.Parse(r.Actions)
	return acts
}

// ParsedConditions returns the rule's conditions (nil for none).
func (r Rule) ParsedConditions() (*conditions.Node, error) {
	if normJSON(r.Conditions) == nil {
		return nil, nil
	}
	n, err := conditions.Parse(r.Conditions)
	if err != nil {
		return nil, err
	}
	return &n, nil
}
