package sequences

import (
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/goyesql/v2"
	goyesqlx "github.com/knadh/goyesql/v2/sqlx"
	"github.com/lib/pq"
)

//go:embed queries.sql
var queriesSQL []byte

type queries struct {
	GetSequences        *sqlx.Stmt `query:"get-sequences"`
	GetSteps            *sqlx.Stmt `query:"get-steps"`
	LockSequence        *sqlx.Stmt `query:"lock-sequence"`
	CreateSequence      *sqlx.Stmt `query:"create-sequence"`
	UpdateSequence      *sqlx.Stmt `query:"update-sequence"`
	HasEnrollments      *sqlx.Stmt `query:"has-enrollments"`
	MoveStepCampaigns   *sqlx.Stmt `query:"move-step-campaigns"`
	SetStatus           *sqlx.Stmt `query:"set-status"`
	StopEnrollments     *sqlx.Stmt `query:"stop-enrollments"`
	StepCampaignIDs     *sqlx.Stmt `query:"step-campaign-ids"`
	DeleteSequence      *sqlx.Stmt `query:"delete-sequence"`
	DeleteStepCampaigns *sqlx.Stmt `query:"delete-step-campaigns"`
	CreateStepCampaign  *sqlx.Stmt `query:"create-step-campaign"`
	InsertStep          *sqlx.Stmt `query:"insert-step"`
	UpdateStep          *sqlx.Stmt `query:"update-step"`
	ArchiveStep         *sqlx.Stmt `query:"archive-step"`
	DeleteStep          *sqlx.Stmt `query:"delete-step"`
	RenumberSteps       *sqlx.Stmt `query:"renumber-steps"`
	ListOptin           *sqlx.Stmt `query:"list-optin"`
	CampaignStep        *sqlx.Stmt `query:"campaign-step"`
	SequencesOnLists    *sqlx.Stmt `query:"sequences-on-lists"`
	SequencesWithTag    *sqlx.Stmt `query:"sequences-with-tag"`
}

// Store reads and writes sequences.
type Store struct {
	db *sqlx.DB
	q  queries
}

// NewStore prepares the sequence queries on db.
func NewStore(db *sqlx.DB) (*Store, error) {
	qMap, err := goyesql.ParseBytes(queriesSQL)
	if err != nil {
		return nil, fmt.Errorf("error parsing sequence queries: %w", err)
	}
	s := &Store{db: db}
	if err := goyesqlx.ScanToStruct(&s.q, qMap, db.Unsafe()); err != nil {
		return nil, fmt.Errorf("error preparing sequence queries: %w", err)
	}
	return s, nil
}

// Filter selects sequences.
type Filter struct {
	// BrandID is the brand (0: every brand).
	BrandID int
	// AllLists, or else only sequences on ListIDs.
	AllLists bool
	ListIDs  []int
	// Status ("" for any).
	Status string
}

// List returns the sequences matching f, by brand and name.
func (s *Store) List(f Filter) ([]Sequence, error) {
	out := []Sequence{}
	err := s.q.GetSequences.Select(&out, f.BrandID, f.AllLists, pq.Array(f.ListIDs), f.Status, 0)
	return out, err
}

// Get returns a sequence with its steps.
func (s *Store) Get(id int) (Sequence, error) {
	var out []Sequence
	if err := s.q.GetSequences.Select(&out, 0, true, pq.Array(nil), "", id); err != nil {
		return Sequence{}, err
	}
	if len(out) == 0 {
		return Sequence{}, ErrNotFound
	}
	seq := out[0]
	seq.Steps = []Step{}
	if err := s.q.GetSteps.Select(&seq.Steps, id); err != nil {
		return seq, err
	}
	return seq, nil
}

// CampaignStep says whether campaign id backs a sequence step, and if so
// the step's sequence and the sequence's list.
type CampaignStep struct {
	IsStep     bool `db:"is_step"`
	SequenceID int  `db:"sequence_id"`
	ListID     int  `db:"list_id"`
}

// StepOfCampaign returns what CampaignStep says about campaign id (all
// zero for a campaign that doesn't exist).
func (s *Store) StepOfCampaign(id int) (CampaignStep, error) {
	var out CampaignStep
	if err := s.q.CampaignStep.Get(&out, id); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	return out, nil
}

// OnLists returns the names of the sequences on the given lists.
func (s *Store) OnLists(ids []int) ([]string, error) {
	out := []string{}
	err := s.q.SequencesOnLists.Select(&out, pq.Array(ids))
	return out, err
}

// TriggeredBy returns the names of the sequences tag id triggers.
func (s *Store) TriggeredBy(tagID int) ([]string, error) {
	out := []string{}
	err := s.q.SequencesWithTag.Select(&out, tagID)
	return out, err
}

// ListOptin returns a list's opt-in type (part of Lookup).
func (s *Store) ListOptin(id int) (string, error) {
	var o string
	if err := s.q.ListOptin.Get(&o, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return o, nil
}

// jsonArg is a JSON column value: NULL for none.
func jsonArg(b json.RawMessage) any {
	if b == nil {
		return nil
	}
	return string(b)
}

func seqArgs(q Sequence) []any {
	return []any{q.ListID, q.Name, q.Description, q.Trigger, q.TriggerTagID,
		jsonArg(q.EntryConditions), jsonArg(q.ExitConditions), jsonArg(q.Goal),
		q.StopOnGoal, q.AllowReentry, q.OnResubscribe, q.SendWindowStart, q.SendWindowEnd,
		q.Timezone, q.SkipWeekends}
}

// Create adds a draft sequence to q.BrandID.
func (s *Store) Create(q Sequence, lk Lookup) (Sequence, error) {
	q = normalize(q)
	tx, err := s.db.Beginx()
	if err != nil {
		return q, err
	}
	defer tx.Rollback()

	// Hold the list until commit, so it can't move to another brand
	// between the check and the insert.
	if err := lockList(tx, q.ListID); err != nil {
		return q, err
	}
	if err := validate(q, lk); err != nil {
		return q, err
	}
	var id int
	if err := tx.Stmtx(s.q.CreateSequence).Get(&id, append([]any{q.BrandID}, seqArgs(q)...)...); err != nil {
		return q, err
	}
	if err := tx.Commit(); err != nil {
		return q, err
	}
	return s.Get(id)
}

// lockWithList locks a sequence's list (shared) and then the sequence, the
// order a list's brand move takes them in. If the sequence's list changed
// in between (a concurrent Update), it returns ErrChanged rather than lock
// the new list after the sequence.
func (s *Store) lockWithList(tx *sqlx.Tx, id int) (locked, error) {
	var listID int
	if err := tx.Get(&listID, `SELECT list_id FROM sequences WHERE id = $1`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return locked{}, ErrNotFound
		}
		return locked{}, err
	}
	if err := lockList(tx, listID); err != nil {
		return locked{}, err
	}
	cur, err := s.lock(tx, id)
	if err != nil {
		return cur, err
	}
	if cur.ListID != listID {
		return cur, ErrChanged
	}
	return cur, nil
}

// sortedUnique returns the distinct IDs in ascending order (a consistent
// lock order).
func sortedUnique(ids ...int) []int {
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// lockList share-locks a list for the rest of tx (a brand move takes it
// for update). A missing list is left to validation.
func lockList(tx *sqlx.Tx, id int) error {
	_, err := tx.Exec(`SELECT 1 FROM lists WHERE id = $1 FOR SHARE`, id)
	return err
}

// locked is a sequence row locked for a change.
type locked struct {
	ID          int        `db:"id"`
	BrandID     int        `db:"brand_id"`
	ListID      int        `db:"list_id"`
	Status      string     `db:"status"`
	ActivatedAt *time.Time `db:"activated_at"`
}

// lock locks sequence id for the rest of tx: every change to a sequence or
// its steps (and, later, the sender) takes this lock first.
func (s *Store) lock(tx *sqlx.Tx, id int) (locked, error) {
	var l locked
	if err := tx.Stmtx(s.q.LockSequence).Get(&l, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return l, ErrNotFound
		}
		return l, err
	}
	return l, nil
}

// Update changes a sequence's settings (not its status or brand). Its list
// can only change while it has never had enrollments; its step campaigns
// move with it.
func (s *Store) Update(id int, q Sequence, lk Lookup) (Sequence, error) {
	tx, err := s.db.Beginx()
	if err != nil {
		return q, err
	}
	defer tx.Rollback()

	// Lock order: lists, then the sequence, as a list's brand move does
	// (internal/brands/move.go). The current list is read unlocked only to
	// know which lists to lock; the new one is held until commit, so it
	// can't move to another brand between the check and the update.
	var curList int
	if err := tx.Get(&curList, `SELECT list_id FROM sequences WHERE id = $1`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return q, ErrNotFound
		}
		return q, err
	}
	for _, l := range sortedUnique(curList, q.ListID) {
		if err := lockList(tx, l); err != nil {
			return q, err
		}
	}

	cur, err := s.lock(tx, id)
	if err != nil {
		return q, err
	}
	if cur.Status == StatusArchived {
		return q, ErrStatus
	}
	q.BrandID = cur.BrandID
	q = normalize(q)
	if err := validate(q, lk); err != nil {
		return q, err
	}

	if q.ListID != cur.ListID {
		var has bool
		if err := tx.Stmtx(s.q.HasEnrollments).Get(&has, id); err != nil {
			return q, err
		}
		if has {
			return q, ErrHasEnrollments
		}
		if _, err := tx.Stmtx(s.q.MoveStepCampaigns).Exec(id, q.ListID); err != nil {
			return q, err
		}
	}

	if _, err := tx.Stmtx(s.q.UpdateSequence).Exec(append([]any{id}, seqArgs(q)...)...); err != nil {
		return q, err
	}
	if err := tx.Commit(); err != nil {
		return q, err
	}
	return s.Get(id)
}

// Delete deletes a sequence that has never had enrollments, with its
// steps and their campaigns. Others are archived instead (ErrHasEnrollments).
func (s *Store) Delete(id int) error {
	tx, err := s.db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := s.lock(tx, id); err != nil {
		return err
	}
	var has bool
	if err := tx.Stmtx(s.q.HasEnrollments).Get(&has, id); err != nil {
		return err
	}
	if has {
		return ErrHasEnrollments
	}

	var camps []int
	if err := tx.Stmtx(s.q.StepCampaignIDs).Select(&camps, id); err != nil {
		return err
	}
	if _, err := tx.Stmtx(s.q.DeleteSequence).Exec(id); err != nil {
		return err
	}
	if _, err := tx.Stmtx(s.q.DeleteStepCampaigns).Exec(pq.Array(camps)); err != nil {
		return err
	}
	return tx.Commit()
}

// transitions are the allowed status changes.
var transitions = map[string][]string{
	StatusDraft:    {StatusActive, StatusArchived},
	StatusActive:   {StatusPaused, StatusArchived},
	StatusPaused:   {StatusActive, StatusArchived},
	StatusArchived: {StatusDraft, StatusPaused},
}

// FromCheck reports whether a From address is one of a brand's.
type FromCheck func(brandID int, from string) bool

// SetStatus changes a sequence's status. Activating (from draft or paused)
// runs the activation checks and returns ErrNotReady with the problems if
// any fail. Archiving stops current enrollments. An archived sequence is
// restored as paused (or draft if it was never active).
func (s *Store) SetStatus(id int, status string, lk Lookup, from FromCheck) ([]Problem, error) {
	return s.SetStatusWith(id, status, StatusOpts{}, lk, from)
}

// StatusOpts are options of a status change.
type StatusOpts struct {
	// Shift, on resuming a paused sequence, moves every waiting send (and
	// pending retry) later by how long the sequence was paused. Otherwise
	// overdue e-mails go out at once, at the usual rate limits.
	Shift bool
}

// SetStatusWith is SetStatus with options.
func (s *Store) SetStatusWith(id int, status string, opt StatusOpts, lk Lookup, from FromCheck) ([]Problem, error) {
	tx, err := s.db.Beginx()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	cur, err := s.lock(tx, id)
	if err != nil {
		return nil, err
	}
	if !contains(transitions[cur.Status], status) {
		return nil, ErrStatus
	}
	if cur.Status == StatusArchived {
		if cur.ActivatedAt == nil {
			status = StatusDraft
		} else {
			status = StatusPaused
		}
	}

	if status == StatusActive {
		seq, err := s.get(tx, id)
		if err != nil {
			return nil, err
		}
		if p, err := problems(seq, lk, from); err != nil || len(p) > 0 {
			if err == nil {
				err = ErrNotReady
			}
			return p, err
		}
	}

	if opt.Shift && cur.Status == StatusPaused && status == StatusActive {
		if _, err := tx.Exec(`UPDATE sequence_enrollments e SET next_send_at = e.next_send_at + (NOW() - s.paused_at), updated_at = NOW()
			FROM sequences s WHERE s.id = e.sequence_id AND s.id = $1 AND s.paused_at IS NOT NULL
				AND e.status IN ('active', 'paused') AND e.next_send_at IS NOT NULL`, id); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(`UPDATE sequence_sends ss SET next_attempt_at = ss.next_attempt_at + (NOW() - s.paused_at)
			FROM sequence_enrollments e JOIN sequences s ON s.id = e.sequence_id
			WHERE e.id = ss.enrollment_id AND s.id = $1 AND s.paused_at IS NOT NULL
				AND ss.status = 'failed' AND ss.next_attempt_at IS NOT NULL`, id); err != nil {
			return nil, err
		}
	}

	if _, err := tx.Stmtx(s.q.SetStatus).Exec(id, status); err != nil {
		return nil, err
	}
	if status == StatusArchived {
		if _, err := tx.Stmtx(s.q.StopEnrollments).Exec(id, "sequence_archived"); err != nil {
			return nil, err
		}
	}
	return nil, tx.Commit()
}

// get reads a sequence with its steps inside tx.
func (s *Store) get(tx *sqlx.Tx, id int) (Sequence, error) {
	var out []Sequence
	if err := tx.Stmtx(s.q.GetSequences).Select(&out, 0, true, pq.Array(nil), "", id); err != nil {
		return Sequence{}, err
	}
	if len(out) == 0 {
		return Sequence{}, ErrNotFound
	}
	seq := out[0]
	seq.Steps = []Step{}
	err := tx.Stmtx(s.q.GetSteps).Select(&seq.Steps, id)
	return seq, err
}

// Problems returns the reasons sequence id can't be activated now.
func (s *Store) Problems(id int, lk Lookup, from FromCheck) ([]Problem, error) {
	seq, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	return problems(seq, lk, from)
}

// problems runs the activation checks: the sequence's settings and every
// step's are valid for its brand now (objects may have been deleted since
// they were saved), it has an active step, and every step that can still
// send has a subject, a body and one of the brand's From addresses.
func problems(seq Sequence, lk Lookup, from FromCheck) ([]Problem, error) {
	var out []Problem
	add := func(stepID int, err error) error {
		var fe *FieldError
		if errors.As(err, &fe) {
			out = append(out, Problem{StepID: stepID, Field: fe.Field, Reason: fe.Reason})
			return nil
		}
		return err
	}

	if err := validate(normalize(seq), lk); err != nil {
		if err := add(0, err); err != nil {
			return nil, err
		}
	}

	active := 0
	for _, st := range seq.Steps {
		if st.Status == StatusArchived {
			continue
		}
		if st.Status == StatusActive {
			active++
		}
		if err := validateStep(normalizeStep(st), seq.BrandID, lk); err != nil {
			if err := add(st.ID, err); err != nil {
				return nil, err
			}
		}
		if strings.TrimSpace(st.Subject) == "" {
			out = append(out, Problem{StepID: st.ID, Field: "subject", Reason: "the e-mail has no subject"})
		}
		if !st.HasBody {
			out = append(out, Problem{StepID: st.ID, Field: "body", Reason: "the e-mail has no content"})
		}
		if !from(seq.BrandID, st.FromEmail) {
			out = append(out, Problem{StepID: st.ID, Field: "from_email", Reason: "the From address isn't one of the brand's"})
		}
	}
	if active == 0 {
		out = append(out, Problem{Field: "steps", Reason: "add at least one active step"})
	}
	return out, nil
}

// NewStep is a step to add: its settings, where to insert it (Position;
// 0 or past the end appends) and its e-mail's subject and From address.
type NewStep struct {
	Step
	Subject   string `json:"subject"`
	FromEmail string `json:"from_email"`
}

// AddStep adds a step to a sequence with its backing campaign, and returns
// the step.
func (s *Store) AddStep(seqID int, ns NewStep, lk Lookup) (Step, error) {
	st := normalizeStep(ns.Step)
	ns.Subject = strings.TrimSpace(ns.Subject)
	if ns.Subject == "" || utf8.RuneCountInString(ns.Subject) > 1000 {
		return st, fieldErr("subject", "1 to 1000 characters")
	}

	tx, err := s.db.Beginx()
	if err != nil {
		return st, err
	}
	defer tx.Rollback()

	// The step's campaign goes on the sequence's list (a foreign key lock
	// on it), so lock the list before the sequence, as a brand move does.
	cur, err := s.lockWithList(tx, seqID)
	if err != nil {
		return st, err
	}
	if cur.Status == StatusArchived {
		return st, ErrStatus
	}
	if err := validateStep(st, cur.BrandID, lk); err != nil {
		return st, err
	}

	seq, err := s.get(tx, seqID)
	if err != nil {
		return st, err
	}
	if len(seq.Steps) >= MaxSteps {
		return st, ErrTooManySteps
	}

	var campID int
	if err := tx.Stmtx(s.q.CreateStepCampaign).Get(&campID, seq.Name+": "+ns.Subject, ns.Subject, ns.FromEmail,
		seq.ListID, seq.BrandID); err != nil {
		return st, err
	}

	// Insert at a free position past the end, then move it into place.
	var id int
	if err := tx.Stmtx(s.q.InsertStep).Get(&id, seqID, MaxSteps+len(seq.Steps)+1, st.DelayValue, st.DelayUnit,
		st.Status, jsonArg(st.SendConditions), jsonArg(st.OnSendActions), campID); err != nil {
		return st, err
	}

	order := make([]int, 0, len(seq.Steps)+1)
	for _, x := range seq.Steps {
		order = append(order, x.ID)
	}
	at := ns.Position
	if at < 1 || at > len(order) {
		at = len(order) + 1
	}
	order = append(order[:at-1], append([]int{id}, order[at-1:]...)...)
	if err := s.renumber(tx, seqID, order); err != nil {
		return st, err
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	return s.step(seqID, id)
}

// step returns one step of a sequence.
func (s *Store) step(seqID, id int) (Step, error) {
	seq, err := s.Get(seqID)
	if err != nil {
		return Step{}, err
	}
	for _, st := range seq.Steps {
		if st.ID == id {
			return st, nil
		}
	}
	return Step{}, ErrNotFound
}

// UpdateStep changes a step's delay, status (active or paused),
// conditions and actions. Archived steps can't change.
func (s *Store) UpdateStep(seqID, id int, st Step, lk Lookup) (Step, error) {
	st = normalizeStep(st)
	tx, err := s.db.Beginx()
	if err != nil {
		return st, err
	}
	defer tx.Rollback()

	cur, err := s.lock(tx, seqID)
	if err != nil {
		return st, err
	}
	if cur.Status == StatusArchived {
		return st, ErrStatus
	}
	old, err := s.stepIn(tx, seqID, id)
	if err != nil {
		return st, err
	}
	if old.Status == StatusArchived {
		return st, ErrStatus
	}
	if err := validateStep(st, cur.BrandID, lk); err != nil {
		return st, err
	}
	if st.Status != StatusActive {
		if err := s.keepsActiveStep(tx, cur, id); err != nil {
			return st, err
		}
	}
	if _, err := tx.Stmtx(s.q.UpdateStep).Exec(seqID, id, st.DelayValue, st.DelayUnit, st.Status,
		jsonArg(st.SendConditions), jsonArg(st.OnSendActions)); err != nil {
		return st, err
	}
	if err := tx.Commit(); err != nil {
		return st, err
	}
	return s.step(seqID, id)
}

// stepIn returns a step of a sequence inside tx.
func (s *Store) stepIn(tx *sqlx.Tx, seqID, id int) (Step, error) {
	seq, err := s.get(tx, seqID)
	if err != nil {
		return Step{}, err
	}
	for _, st := range seq.Steps {
		if st.ID == id {
			return st, nil
		}
	}
	return Step{}, ErrNotFound
}

// DeleteStep deletes a step and its campaign, or archives it (keeping its
// stats) if it has sends. It reports whether the step was archived.
func (s *Store) DeleteStep(seqID, id int) (bool, error) {
	tx, err := s.db.Beginx()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	cur, err := s.lock(tx, seqID)
	if err != nil {
		return false, err
	}
	if cur.Status == StatusArchived {
		return false, ErrStatus
	}
	if err := s.keepsActiveStep(tx, cur, id); err != nil {
		return false, err
	}
	seq, err := s.get(tx, seqID)
	if err != nil {
		return false, err
	}

	var target *Step
	order := make([]int, 0, len(seq.Steps))
	for i, st := range seq.Steps {
		if st.ID == id {
			target = &seq.Steps[i]
			continue
		}
		order = append(order, st.ID)
	}
	if target == nil {
		return false, ErrNotFound
	}

	if target.Sends > 0 {
		if _, err := tx.Stmtx(s.q.ArchiveStep).Exec(seqID, id); err != nil {
			return false, err
		}
		return true, tx.Commit()
	}

	var campID int
	if err := tx.Stmtx(s.q.DeleteStep).Get(&campID, seqID, id); err != nil {
		return false, err
	}
	if _, err := tx.Stmtx(s.q.DeleteStepCampaigns).Exec(pq.Array([]int{campID})); err != nil {
		return false, err
	}
	if err := s.renumber(tx, seqID, order); err != nil {
		return false, err
	}
	return false, tx.Commit()
}

// keepsActiveStep returns ErrLastActiveStep if step id is the only active
// step of an active sequence (pausing or removing it would leave the
// sequence with nothing to send).
func (s *Store) keepsActiveStep(tx *sqlx.Tx, cur locked, id int) error {
	if cur.Status != StatusActive {
		return nil
	}
	seq, err := s.get(tx, cur.ID)
	if err != nil {
		return err
	}
	for _, st := range seq.Steps {
		if st.ID != id && st.Status == StatusActive {
			return nil
		}
	}
	return ErrLastActiveStep
}

// Reorder puts a sequence's steps in the order given, which must list
// every step once.
func (s *Store) Reorder(seqID int, ids []int) error {
	tx, err := s.db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	cur, err := s.lock(tx, seqID)
	if err != nil {
		return err
	}
	if cur.Status == StatusArchived {
		return ErrStatus
	}
	seq, err := s.get(tx, seqID)
	if err != nil {
		return err
	}
	have := map[int]bool{}
	for _, st := range seq.Steps {
		have[st.ID] = true
	}
	seen := map[int]bool{}
	for _, id := range ids {
		if !have[id] || seen[id] {
			return fieldErr("steps", "list every step once")
		}
		seen[id] = true
	}
	if len(ids) != len(have) {
		return fieldErr("steps", "list every step once")
	}
	if err := s.renumber(tx, seqID, ids); err != nil {
		return err
	}
	return tx.Commit()
}

// renumber gives the steps ids positions 1..n in that order, keeping
// current enrollments on the step they last received.
func (s *Store) renumber(tx *sqlx.Tx, seqID int, ids []int) error {
	pos := make([]int, len(ids))
	for i := range ids {
		pos[i] = i + 1
	}
	_, err := tx.Stmtx(s.q.RenumberSteps).Exec(seqID, pq.Array(ids), pq.Array(pos))
	return err
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
