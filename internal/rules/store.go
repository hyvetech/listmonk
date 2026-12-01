package rules

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/actions"
	"github.com/lib/pq"
)

// Store reads and writes rules.
type Store struct {
	db *sqlx.DB
}

// NewStore returns a store on db.
func NewStore(db *sqlx.DB) *Store {
	return &Store{db: db}
}

// selectRules reads rules with their run counts; callers add WHERE.
const selectRules = `
SELECT r.id, r.brand_id, r.name, r.enabled, r.enabled_at, r.origin::TEXT AS origin,
    r.trigger_type::TEXT AS trigger_type, COALESCE(r.trigger_list_id, 0) AS trigger_list_id,
    COALESCE(r.trigger_tag_id, 0) AS trigger_tag_id, COALESCE(r.trigger_sequence_id, 0) AS trigger_sequence_id,
    COALESCE(r.trigger_step_id, 0) AS trigger_step_id, COALESCE(r.trigger_campaign_id, 0) AS trigger_campaign_id,
    COALESCE(r.trigger_url, '') AS trigger_url, COALESCE(r.conditions, 'null') AS conditions, r.actions, r.max_runs_per_subscriber,
    r.list_ids, r.created_at, r.updated_at,
    COALESCE(st.runs, 0) AS runs, st.last_run
FROM rules r
LEFT JOIN LATERAL (
    SELECT COUNT(*) AS runs, MAX(created_at) AS last_run FROM rule_runs
    WHERE rule_id = r.id AND status != 'capped'
) st ON TRUE
`

// List returns a brand's rules (every brand's for 0), by brand and name.
func (s *Store) List(brandID int) ([]Rule, error) {
	out := []Rule{}
	err := s.db.Select(&out, selectRules+`WHERE ($1 = 0 OR r.brand_id = $1) ORDER BY r.brand_id, LOWER(r.name), r.id`, brandID)
	return out, err
}

// LoadEnabled returns every enabled rule, in ID order, read in q (the
// rule engine's transaction).
func LoadEnabled(ctx context.Context, q sqlx.QueryerContext) ([]Rule, error) {
	var out []Rule
	err := sqlx.SelectContext(ctx, q, &out, `SELECT id, brand_id, name, enabled, enabled_at, origin::TEXT AS origin,
		trigger_type::TEXT AS trigger_type, COALESCE(trigger_list_id, 0) AS trigger_list_id,
		COALESCE(trigger_tag_id, 0) AS trigger_tag_id, COALESCE(trigger_sequence_id, 0) AS trigger_sequence_id,
		COALESCE(trigger_step_id, 0) AS trigger_step_id, COALESCE(trigger_campaign_id, 0) AS trigger_campaign_id,
		COALESCE(trigger_url, '') AS trigger_url, COALESCE(conditions, 'null') AS conditions, actions, max_runs_per_subscriber, list_ids,
		created_at, updated_at
		FROM rules WHERE enabled ORDER BY id`)
	return out, err
}

// LinkRules returns the link rules of a campaign (link actions).
func (s *Store) LinkRules(campaignID int) ([]Rule, error) {
	out := []Rule{}
	err := s.db.Select(&out, selectRules+`WHERE r.origin = 'link' AND r.trigger_campaign_id = $1 ORDER BY r.id`, campaignID)
	return out, err
}

// Get returns a rule.
func (s *Store) Get(id int) (Rule, error) {
	var out Rule
	if err := s.db.Get(&out, selectRules+`WHERE r.id = $1`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, ErrNotFound
		}
		return out, err
	}
	return out, nil
}

// lockLists share-locks lists for the rest of tx, in ID order (a brand
// move takes a list for update, then reads the rules on it). Missing
// lists are left to validation.
func lockLists(tx *sqlx.Tx, ids []int) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(`SELECT 1 FROM lists WHERE id = ANY($1::INT[]) ORDER BY id FOR SHARE`, pq.Array(ids))
	return err
}

func jsonArg(b json.RawMessage) any {
	if b == nil {
		return nil
	}
	return string(b)
}

// ruleArgs are the saved fields, $2 to $15 of insertRule and updateRule.
func ruleArgs(r Rule, lists []int) []any {
	zero := func(v int) any {
		if v == 0 {
			return nil
		}
		return v
	}
	url := any(nil)
	if r.TriggerURL != "" {
		url = r.TriggerURL
	}
	acts := r.Actions
	if acts == nil {
		acts = json.RawMessage("[]")
	}
	return []any{r.Name, r.Enabled, r.TriggerType, zero(r.TriggerListID), zero(r.TriggerTagID),
		zero(r.TriggerSequenceID), zero(r.TriggerStepID), zero(r.TriggerCampaignID), url,
		jsonArg(r.Conditions), string(acts), r.MaxRuns, pq.Array(lists), r.Origin}
}

// refListsSQL returns the brand's ($1) lists among $2, those of its
// sequences among $3 and of its campaigns among $4.
const refListsSQL = `
SELECT id FROM lists WHERE id = ANY($2::INT[]) AND brand_id = $1
UNION SELECT list_id FROM sequences WHERE id = ANY($3::INT[]) AND brand_id = $1
UNION SELECT cl.list_id FROM campaign_lists cl
    JOIN campaign_brands cb ON cb.campaign_id = cl.campaign_id AND cb.brand_id = $1
    JOIN lists l ON l.id = cl.list_id AND l.brand_id = $1
    WHERE cl.campaign_id = ANY($4::INT[])
ORDER BY 1`

// RefLists returns the brand's lists a rule depends on: read, the lists
// its trigger and conditions test and the lists of the sequences and
// campaigns they test; act, the lists its actions change and the lists of
// the sequences they enroll in or stop. Other brands' objects are left
// out (validation refuses them). A user needs to see the read lists and
// manage the act lists.
func (s *Store) RefLists(r Rule) (read, act []int, err error) {
	rl, al := listIDs(r)
	rf := ruleRefs(r)
	read, act = []int{}, []int{}
	if err := s.db.Select(&read, refListsSQL, r.BrandID, pq.Array(rl), pq.Array(rf.readSeqs), pq.Array(rf.readCamps)); err != nil {
		return nil, nil, err
	}
	if err := s.db.Select(&act, refListsSQL, r.BrandID, pq.Array(al), pq.Array(rf.actSeqs), pq.Array([]int{})); err != nil {
		return nil, nil, err
	}
	return read, act, nil
}

// lists returns every list a rule depends on (list_ids).
func (s *Store) lists(r Rule) ([]int, error) {
	read, act, err := s.RefLists(r)
	if err != nil {
		return nil, err
	}
	return sortedUnique(read, act), nil
}

const insertRule = `
INSERT INTO rules (brand_id, name, enabled, enabled_at, trigger_type, trigger_list_id, trigger_tag_id,
    trigger_sequence_id, trigger_step_id, trigger_campaign_id, trigger_url, conditions, actions,
    max_runs_per_subscriber, list_ids, origin)
VALUES ($1, $2, $3, CASE WHEN $3 THEN NOW() END, $4::subscriber_event_type, $5, $6, $7, $8, $9, $10,
    $11::JSONB, $12::JSONB, $13, $14::INT[], $15::rule_origin)
RETURNING id`

// An enabled rule fires on events since it was (last) enabled.
const updateRule = `
UPDATE rules SET name = $2, enabled = $3,
    enabled_at = CASE WHEN NOT $3 THEN NULL WHEN enabled THEN enabled_at ELSE NOW() END,
    trigger_type = $4::subscriber_event_type, trigger_list_id = $5, trigger_tag_id = $6,
    trigger_sequence_id = $7, trigger_step_id = $8, trigger_campaign_id = $9, trigger_url = $10,
    conditions = $11::JSONB, actions = $12::JSONB, max_runs_per_subscriber = $13, list_ids = $14::INT[],
    updated_at = NOW()
WHERE id = $1`

// Create adds a rule to r.BrandID.
func (s *Store) Create(r Rule, lk Lookup) (Rule, error) {
	r = normalize(r)
	tx, err := s.db.Beginx()
	if err != nil {
		return r, err
	}
	defer tx.Rollback()

	// Hold the lists until commit, so none moves to another brand between
	// the check and the insert.
	lists, err := s.lists(r)
	if err != nil {
		return r, err
	}
	if err := lockLists(tx, lists); err != nil {
		return r, err
	}
	if err := validate(r, lk); err != nil {
		return r, err
	}
	args := ruleArgs(r, lists)
	var id int
	if err := tx.Get(&id, insertRule, append([]any{r.BrandID}, args...)...); err != nil {
		return r, err
	}
	if err := tx.Commit(); err != nil {
		return r, err
	}
	return s.Get(id)
}

// Update changes a rule (not its brand or origin).
func (s *Store) Update(id int, r Rule, lk Lookup) (Rule, error) {
	cur, err := s.Get(id)
	if err != nil {
		return r, err
	}
	r.BrandID, r.Origin = cur.BrandID, cur.Origin
	r = normalize(r)

	tx, err := s.db.Beginx()
	if err != nil {
		return r, err
	}
	defer tx.Rollback()

	// Lock order: lists, then the rule (not FOR UPDATE: the rule engine
	// key-share-locks rules it records runs of).
	lists, err := s.lists(r)
	if err != nil {
		return r, err
	}
	if err := lockLists(tx, lists); err != nil {
		return r, err
	}
	var brandID int
	if err := tx.Get(&brandID, `SELECT brand_id FROM rules WHERE id = $1 FOR NO KEY UPDATE`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return r, ErrNotFound
		}
		return r, err
	}
	if brandID != r.BrandID {
		return r, ErrChanged
	}
	if err := validate(r, lk); err != nil {
		return r, err
	}
	args := ruleArgs(r, lists)
	if _, err := tx.Exec(updateRule, append([]any{id}, args[:len(args)-1]...)...); err != nil {
		return r, err
	}
	if err := tx.Commit(); err != nil {
		return r, err
	}
	return s.Get(id)
}

// SetEnabled enables or disables a rule. Enabling fires on events from
// now on, never on earlier ones.
func (s *Store) SetEnabled(id int, on bool) (Rule, error) {
	res, err := s.db.Exec(`UPDATE rules SET enabled = $2,
		enabled_at = CASE WHEN NOT $2 THEN NULL WHEN enabled THEN enabled_at ELSE NOW() END, updated_at = NOW()
		WHERE id = $1`, id, on)
	if err != nil {
		return Rule{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Rule{}, ErrNotFound
	}
	return s.Get(id)
}

// Delete deletes a rule and its runs.
func (s *Store) Delete(id int) error {
	res, err := s.db.Exec(`DELETE FROM rules WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Run is one run of a rule.
type Run struct {
	ID           int64     `db:"id" json:"id"`
	EventID      int64     `db:"event_id" json:"event_id"`
	SubscriberID int       `db:"subscriber_id" json:"subscriber_id"`
	Email        string    `db:"email" json:"email"`
	Status       string    `db:"status" json:"status"`
	Actions      int       `db:"actions" json:"actions"`
	Error        *string   `db:"error" json:"error"`
	CreatedAt    time.Time `db:"created_at" json:"created_at"`
}

// Runs returns a rule's runs, newest first, and the total. With subLists
// (not nil), only runs of subscribers on those lists: a user limited to
// some lists sees only their subscribers.
func (s *Store) Runs(ruleID, offset, limit int, subLists []int) ([]Run, int, error) {
	const where = `WHERE r.rule_id = $1 AND ($2::INT[] IS NULL OR EXISTS (
		SELECT 1 FROM subscriber_lists sl WHERE sl.subscriber_id = r.subscriber_id AND sl.list_id = ANY($2::INT[])))`
	lists := pq.Array(subLists)
	out := []Run{}
	if err := s.db.Select(&out, `SELECT r.id, r.event_id, r.subscriber_id, s.email, r.status::TEXT AS status,
		r.actions, r.error, r.created_at
		FROM rule_runs r JOIN subscribers s ON s.id = r.subscriber_id `+where+`
		ORDER BY r.id DESC OFFSET $3 LIMIT $4`, ruleID, lists, offset, limit); err != nil {
		return nil, 0, err
	}
	var total int
	if err := s.db.Get(&total, `SELECT COUNT(*) FROM rule_runs r `+where, ruleID, lists); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// Names of the rules whose trigger uses a tag, lists or a sequence (which
// can't be deleted while they do).

// TriggeredByTag returns the names of the rules tag id triggers.
func (s *Store) TriggeredByTag(id int) ([]string, error) {
	out := []string{}
	err := s.db.Select(&out, `SELECT name FROM rules WHERE trigger_tag_id = $1 ORDER BY name`, id)
	return out, err
}

// TriggeredByLists returns the names of the rules the lists trigger.
func (s *Store) TriggeredByLists(ids []int) ([]string, error) {
	out := []string{}
	err := s.db.Select(&out, `SELECT name FROM rules WHERE trigger_list_id = ANY($1::INT[]) ORDER BY name`, pq.Array(ids))
	return out, err
}

// TriggeredBySequence returns the names of the rules sequence id triggers.
func (s *Store) TriggeredBySequence(id int) ([]string, error) {
	out := []string{}
	err := s.db.Select(&out, `SELECT name FROM rules WHERE trigger_sequence_id = $1 ORDER BY name`, id)
	return out, err
}

// StepSequences returns the sequences of steps (part of Lookup).
func (s *Store) StepSequences(ids []int) (map[int]int, error) {
	var rows []struct {
		ID  int `db:"id"`
		Seq int `db:"sequence_id"`
	}
	if err := s.db.Select(&rows, `SELECT id, sequence_id FROM sequence_steps WHERE id = ANY($1::INT[])`, pq.Array(ids)); err != nil {
		return nil, err
	}
	out := make(map[int]int, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Seq
	}
	return out, nil
}

// Actors returns a brand's automation graph: its enabled rules and its
// sequences that aren't archived.
func (s *Store) Actors(brandID int) ([]Actor, error) {
	var rules []Rule
	if err := s.db.Select(&rules, `SELECT id, name, trigger_type::TEXT AS trigger_type,
		COALESCE(trigger_list_id, 0) AS trigger_list_id, COALESCE(trigger_tag_id, 0) AS trigger_tag_id,
		COALESCE(trigger_sequence_id, 0) AS trigger_sequence_id, COALESCE(trigger_step_id, 0) AS trigger_step_id,
		COALESCE(trigger_campaign_id, 0) AS trigger_campaign_id, actions, list_ids
		FROM rules WHERE brand_id = $1 AND enabled ORDER BY id`, brandID); err != nil {
		return nil, err
	}
	var seqs []struct {
		ID           int    `db:"id"`
		Name         string `db:"name"`
		ListID       int    `db:"list_id"`
		Trigger      string `db:"trigger"`
		TriggerTagID int    `db:"trigger_tag_id"`
	}
	if err := s.db.Select(&seqs, `SELECT id, name, list_id, trigger::TEXT AS trigger, COALESCE(trigger_tag_id, 0) AS trigger_tag_id
		FROM sequences WHERE brand_id = $1 AND status != 'archived' ORDER BY id`, brandID); err != nil {
		return nil, err
	}
	var steps []struct {
		ID         int             `db:"id"`
		SequenceID int             `db:"sequence_id"`
		Actions    json.RawMessage `db:"on_send_actions"`
	}
	if err := s.db.Select(&steps, `SELECT st.id, st.sequence_id, COALESCE(st.on_send_actions, 'null') AS on_send_actions
		FROM sequence_steps st JOIN sequences q ON q.id = st.sequence_id
		WHERE q.brand_id = $1 AND q.status != 'archived' AND st.status != 'archived' ORDER BY st.sequence_id, st.position`, brandID); err != nil {
		return nil, err
	}
	bySeq := map[int][]GraphStep{}
	for _, st := range steps {
		acts, _ := actions.Parse(st.Actions)
		bySeq[st.SequenceID] = append(bySeq[st.SequenceID], GraphStep{ID: st.ID, Actions: acts})
	}

	out := make([]Actor, 0, len(rules)+len(seqs))
	for _, r := range rules {
		out = append(out, RuleActor(r))
	}
	for _, q := range seqs {
		out = append(out, SequenceActor(GraphSequence{ID: q.ID, Name: q.Name, ListID: q.ListID,
			Trigger: q.Trigger, TriggerTagID: q.TriggerTagID, Steps: bySeq[q.ID]}))
	}
	return out, nil
}

// CycleThrough returns the shortest cycle rule r (as it would be saved)
// forms with the brand's enabled rules and sequences, or nil.
func (s *Store) CycleThrough(r Rule) ([]Actor, error) {
	all, err := s.Actors(r.BrandID)
	if err != nil {
		return nil, err
	}
	actors := []Actor{RuleActor(normalize(r))}
	for _, a := range all {
		if a.Kind == KindRule && r.ID != 0 && a.ID == r.ID {
			continue
		}
		actors = append(actors, a)
	}
	return Cycle(actors, 0), nil
}

// Check normalises and validates a rule without saving it.
func (s *Store) Check(r Rule, lk Lookup) error {
	return validate(normalize(r), lk)
}

// Names are the names of the objects rules refer to, by ID, for
// describing rules.
type Names struct {
	Lists     map[int]string
	Tags      map[int]string
	Sequences map[int]string
	Steps     map[int]string
	Campaigns map[int]string
}

// Names returns the names of a brand's lists, tags, sequences, steps (by
// their subject) and the campaigns rules use (every brand's for 0).
func (s *Store) Names(brandID int) (Names, error) {
	out := Names{}
	for _, q := range []struct {
		dst *map[int]string
		sql string
	}{
		{&out.Lists, `SELECT id, name FROM lists WHERE $1 = 0 OR brand_id = $1`},
		{&out.Tags, `SELECT id, name FROM tags WHERE $1 = 0 OR brand_id = $1`},
		{&out.Sequences, `SELECT id, name FROM sequences WHERE $1 = 0 OR brand_id = $1`},
		{&out.Steps, `SELECT st.id, c.subject AS name FROM sequence_steps st JOIN sequences q ON q.id = st.sequence_id
			JOIN campaigns c ON c.id = st.campaign_id WHERE $1 = 0 OR q.brand_id = $1`},
		{&out.Campaigns, `SELECT c.id, c.name FROM campaigns c JOIN campaign_brands cb ON cb.campaign_id = c.id
			WHERE ($1 = 0 OR cb.brand_id = $1) AND c.id IN (SELECT trigger_campaign_id FROM rules)`},
	} {
		var rows []struct {
			ID   int    `db:"id"`
			Name string `db:"name"`
		}
		if err := s.db.Select(&rows, q.sql, brandID); err != nil {
			return out, err
		}
		m := make(map[int]string, len(rows))
		for _, r := range rows {
			m[r.ID] = r.Name
		}
		*q.dst = m
	}
	return out, nil
}
