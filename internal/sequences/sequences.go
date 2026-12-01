// Package sequences stores sequences (autoresponders). A sequence belongs
// to one brand and one list (the consent anchor); its steps each send one
// backing campaign of type `sequence`, shared by every recipient, so opens
// and clicks aggregate per step in upstream's tracking tables. Enrolling
// and sending come with the automation worker.
package sequences

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // Send-window time zones work without the OS zoneinfo.
	"unicode/utf8"

	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/conditions"
	"gopkg.in/volatiletech/null.v6"
)

// Sequence statuses.
const (
	StatusDraft    = "draft"
	StatusActive   = "active"
	StatusPaused   = "paused"
	StatusArchived = "archived"
)

// Triggers.
const (
	TriggerOnSubscribe = "on_subscribe"
	TriggerOnConfirm   = "on_confirm"
	TriggerTagAdded    = "tag_added"
	TriggerManual      = "manual"
)

// Step statuses (StatusActive, StatusPaused and StatusArchived).

// Delay units.
const (
	UnitMinutes = "minutes"
	UnitHours   = "hours"
	UnitDays    = "days"
)

const (
	maxNameLen = 200
	maxDescLen = 2000

	// MaxSteps is the most steps a sequence has (archived ones included).
	MaxSteps = 100

	// maxDelayMinutes caps a step's delay at about ten years.
	maxDelayMinutes = 3650 * 24 * 60
)

var (
	// ErrNotFound is returned for a sequence or step that doesn't exist (or
	// isn't in the brand asked for).
	ErrNotFound = errors.New("not found")

	// ErrHasEnrollments is returned when deleting a sequence, or changing
	// its list, after it has had enrollments.
	ErrHasEnrollments = errors.New("the sequence has enrollments")

	// ErrStatus is returned for a status change that isn't allowed.
	ErrStatus = errors.New("status change not allowed")

	// ErrNotReady is returned when activating a sequence that fails the
	// activation checks (see Problems).
	ErrNotReady = errors.New("the sequence isn't ready to activate")

	// ErrChanged is returned when a sequence changed during a change to it;
	// trying again works.
	ErrChanged = errors.New("the sequence changed meanwhile")

	// ErrLastActiveStep is returned when pausing or removing the only
	// active step of an active sequence.
	ErrLastActiveStep = errors.New("an active sequence needs an active step")

	// ErrTooManySteps is returned when adding a step beyond MaxSteps.
	ErrTooManySteps = fmt.Errorf("a sequence has at most %d steps", MaxSteps)

	reTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)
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

// Sequence is a sequence and, when read with Get, its steps.
type Sequence struct {
	ID              int             `db:"id" json:"id"`
	UUID            string          `db:"uuid" json:"uuid"`
	BrandID         int             `db:"brand_id" json:"brand_id"`
	ListID          int             `db:"list_id" json:"list_id"`
	ListName        string          `db:"list_name" json:"list_name"`
	ListOptin       string          `db:"list_optin" json:"list_optin"`
	Name            string          `db:"name" json:"name"`
	Description     string          `db:"description" json:"description"`
	Status          string          `db:"status" json:"status"`
	Trigger         string          `db:"trigger" json:"trigger"`
	TriggerTagID    int             `db:"trigger_tag_id" json:"trigger_tag_id"`
	EntryConditions json.RawMessage `db:"entry_conditions" json:"entry_conditions"`
	ExitConditions  json.RawMessage `db:"exit_conditions" json:"exit_conditions"`
	Goal            json.RawMessage `db:"goal" json:"goal"`
	StopOnGoal      bool            `db:"stop_on_goal" json:"stop_on_goal"`
	AllowReentry    bool            `db:"allow_reentry" json:"allow_reentry"`
	OnResubscribe   string          `db:"on_resubscribe" json:"on_resubscribe"`
	SendWindowStart string          `db:"send_window_start" json:"send_window_start"`
	SendWindowEnd   string          `db:"send_window_end" json:"send_window_end"`
	Timezone        string          `db:"timezone" json:"timezone"`
	SkipWeekends    bool            `db:"skip_weekends" json:"skip_weekends"`
	ActivatedAt     *time.Time      `db:"activated_at" json:"activated_at"`
	PausedAt        *time.Time      `db:"paused_at" json:"paused_at"`
	CreatedAt       time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt       time.Time       `db:"updated_at" json:"updated_at"`

	Stats `json:"stats"`
	Steps []Step `db:"-" json:"steps,omitempty"`
}

// Problem is one reason a sequence can't be activated.
type Problem struct {
	StepID int    `json:"step_id,omitempty"`
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// Stats are a sequence's enrollment and send counts.
type Stats struct {
	Active    int       `db:"active" json:"active"`
	Completed int       `db:"completed" json:"completed"`
	Converted int       `db:"converted" json:"converted"`
	Enrolled  int       `db:"enrolled" json:"enrolled"`
	Sent      int       `db:"sent" json:"sent"`
	Views     int       `db:"views" json:"views"`
	Clicks    int       `db:"clicks" json:"clicks"`
	LastSend  null.Time `db:"last_send" json:"last_send"`
}

// OpenRate is opens per e-mail sent, as "12.5%" ("—" before any send).
// Opens are total views (unique per subscriber only with individual
// tracking), as on upstream's campaign list.
func (s Stats) OpenRate() string { return rate(s.Views, s.Sent) }

// ClickRate is clicks per e-mail sent.
func (s Stats) ClickRate() string { return rate(s.Clicks, s.Sent) }

// ConversionRate is converted enrollments per enrollment.
func (s Stats) ConversionRate() string { return rate(s.Converted, s.Enrolled) }

func rate(n, of int) string {
	if of <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(of))
}

// Step is one step of a sequence, with what it sends (its campaign's
// subject and From address).
type Step struct {
	ID             int             `db:"id" json:"id"`
	UUID           string          `db:"uuid" json:"uuid"`
	SequenceID     int             `db:"sequence_id" json:"sequence_id"`
	Position       int             `db:"position" json:"position"`
	DelayValue     int             `db:"delay_value" json:"delay_value"`
	DelayUnit      string          `db:"delay_unit" json:"delay_unit"`
	Status         string          `db:"status" json:"status"`
	SendConditions json.RawMessage `db:"send_conditions" json:"send_conditions"`
	OnSendActions  json.RawMessage `db:"on_send_actions" json:"on_send_actions"`
	CampaignID     int             `db:"campaign_id" json:"campaign_id"`
	CreatedAt      time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt      time.Time       `db:"updated_at" json:"updated_at"`

	Subject   string `db:"subject" json:"subject"`
	FromEmail string `db:"from_email" json:"from_email"`
	HasBody   bool   `db:"has_body" json:"has_body"`
	Sent      int    `db:"sent" json:"sent"`
	Sends     int    `db:"sends" json:"sends"`
}

// Delay returns the step's delay.
func (s Step) Delay() time.Duration {
	u := map[string]time.Duration{UnitMinutes: time.Minute, UnitHours: time.Hour, UnitDays: 24 * time.Hour}[s.DelayUnit]
	return time.Duration(s.DelayValue) * u
}

// Lookup is what validation reads: the brands of the objects a sequence
// refers to, and a list's opt-in type.
type Lookup interface {
	conditions.Lookup
	ListOptin(id int) (string, error)
}

// normalize trims and defaults a sequence's fields.
func normalize(s Sequence) Sequence {
	s.Name = strings.TrimSpace(s.Name)
	s.Description = strings.TrimSpace(s.Description)
	if s.Trigger == "" {
		s.Trigger = TriggerOnSubscribe
	}
	if s.OnResubscribe == "" {
		s.OnResubscribe = "ignore"
	}
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	if s.Trigger != TriggerTagAdded {
		s.TriggerTagID = 0
	}
	s.EntryConditions = normJSON(s.EntryConditions)
	s.ExitConditions = normJSON(s.ExitConditions)
	s.Goal = normJSON(s.Goal)
	return s
}

// normJSON returns nil for a missing or null JSON value.
func normJSON(b json.RawMessage) json.RawMessage {
	t := strings.TrimSpace(string(b))
	if t == "" || t == "null" {
		return nil
	}
	return json.RawMessage(t)
}

// validate checks a sequence's own fields against its brand (BrandID).
func validate(s Sequence, lk Lookup) error {
	if s.Name == "" || utf8.RuneCountInString(s.Name) > maxNameLen {
		return fieldErr("name", "1 to %d characters", maxNameLen)
	}
	if utf8.RuneCountInString(s.Description) > maxDescLen {
		return fieldErr("description", "at most %d characters", maxDescLen)
	}

	lb, err := lk.ListBrands([]int{s.ListID})
	if err != nil {
		return err
	}
	if b, ok := lb[s.ListID]; !ok || b != s.BrandID {
		return fieldErr("list_id", "unknown list %d", s.ListID)
	}

	switch s.Trigger {
	case TriggerOnSubscribe, TriggerManual:
	case TriggerOnConfirm:
		optin, err := lk.ListOptin(s.ListID)
		if err != nil {
			return err
		}
		if optin != "double" {
			return fieldErr("trigger", "on_confirm needs a double opt-in list")
		}
	case TriggerTagAdded:
		if s.TriggerTagID < 1 {
			return fieldErr("trigger_tag_id", "tag_added needs a tag")
		}
		tb, err := lk.TagBrands([]int{s.TriggerTagID})
		if err != nil {
			return err
		}
		if b, ok := tb[s.TriggerTagID]; !ok || b != s.BrandID {
			return fieldErr("trigger_tag_id", "unknown tag %d", s.TriggerTagID)
		}
	default:
		return fieldErr("trigger", "unknown trigger %q", s.Trigger)
	}

	if s.OnResubscribe != "ignore" && s.OnResubscribe != "restart" {
		return fieldErr("on_resubscribe", "ignore or restart")
	}

	for _, c := range []struct {
		field    string
		raw      json.RawMessage
		nonEmpty bool
	}{
		{"entry_conditions", s.EntryConditions, false},
		// An empty group is always true (all) or false (any): as an exit
		// condition or a goal it would end every enrollment, or none.
		{"exit_conditions", s.ExitConditions, true},
		{"goal", s.Goal, true},
	} {
		if err := checkCondition(c.field, c.raw, s.BrandID, lk, c.nonEmpty); err != nil {
			return err
		}
	}

	if _, err := time.LoadLocation(s.Timezone); err != nil || len(s.Timezone) > 64 {
		return fieldErr("timezone", "unknown time zone %q", s.Timezone)
	}
	if (s.SendWindowStart == "") != (s.SendWindowEnd == "") {
		return fieldErr("send_window_start", "give both the start and the end, or neither")
	}
	if s.SendWindowStart != "" {
		if !reTime.MatchString(s.SendWindowStart) || !reTime.MatchString(s.SendWindowEnd) {
			return fieldErr("send_window_start", "times are HH:MM")
		}
		if s.SendWindowStart == s.SendWindowEnd {
			return fieldErr("send_window_end", "the window can't be empty")
		}
	}
	return nil
}

// checkCondition validates an optional condition for the brand.
func checkCondition(field string, raw json.RawMessage, brandID int, lk conditions.Lookup, nonEmpty bool) error {
	if raw == nil {
		return nil
	}
	n, err := conditions.Parse(raw)
	if err == nil {
		err = conditions.Validate(n, brandID, lk)
	}
	if err == nil && nonEmpty && hasEmptyGroup(n) {
		err = fmt.Errorf("%w: a group with no conditions", conditions.ErrInvalid)
	}
	if err != nil {
		if errors.Is(err, conditions.ErrInvalid) {
			return fieldErr(field, "%v", err)
		}
		return err
	}
	return nil
}

// hasEmptyGroup reports whether a condition has an all or any group with
// no conditions.
func hasEmptyGroup(n conditions.Node) bool {
	if n.Not != nil {
		return hasEmptyGroup(*n.Not)
	}
	kids := append(append([]conditions.Node{}, n.All...), n.Any...)
	if n.Type == "" && len(kids) == 0 {
		return true
	}
	for _, k := range kids {
		if hasEmptyGroup(k) {
			return true
		}
	}
	return false
}

// validateStep checks a step's own fields for a sequence's brand.
func validateStep(st Step, brandID int, lk conditions.Lookup) error {
	switch st.DelayUnit {
	case UnitMinutes, UnitHours, UnitDays:
	default:
		return fieldErr("delay_unit", "minutes, hours or days")
	}
	if st.DelayValue < 0 || st.Delay() > maxDelayMinutes*time.Minute || st.DelayValue > maxDelayMinutes {
		return fieldErr("delay_value", "0 to about ten years")
	}
	if st.Status != StatusActive && st.Status != StatusPaused {
		return fieldErr("status", "active or paused")
	}
	if err := checkCondition("send_conditions", st.SendConditions, brandID, lk, false); err != nil {
		return err
	}
	acts, err := actions.Parse(st.OnSendActions)
	if err == nil {
		err = actions.Validate(acts, brandID, lk)
	}
	if err != nil {
		if errors.Is(err, actions.ErrInvalid) {
			return fieldErr("on_send_actions", "%v", err)
		}
		return err
	}
	return nil
}

// normalizeStep defaults a step's fields.
func normalizeStep(st Step) Step {
	if st.DelayUnit == "" {
		st.DelayUnit = UnitDays
	}
	if st.Status == "" {
		st.Status = StatusActive
	}
	st.SendConditions = normJSON(st.SendConditions)
	st.OnSendActions = normJSON(st.OnSendActions)
	return st
}
