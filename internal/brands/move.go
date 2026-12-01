package brands

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"gopkg.in/volatiletech/null.v6"
)

// ErrMoveBlocked is returned when a list move has blocking campaigns.
var ErrMoveBlocked = errors.New("the list can't be moved: see the move plan")

// MoveCampaign is a campaign affected by a list move.
type MoveCampaign struct {
	ID     int    `db:"id" json:"id"`
	Name   string `db:"name" json:"name"`
	Status string `db:"status" json:"status"`

	// Reason why it blocks the move (empty if it doesn't).
	Reason string `db:"-" json:"reason,omitempty"`

	FromEmail         string   `db:"from_email" json:"-"`
	TemplateID        null.Int `db:"template_id" json:"-"`
	ArchiveTemplateID null.Int `db:"archive_template_id" json:"-"`
	HasOtherLists     bool     `db:"has_other_lists" json:"-"`
	TemplateBrand     int      `db:"template_brand" json:"-"`
	ArchiveTplBrand   int      `db:"archive_template_brand" json:"-"`
}

// MovePlan describes what moving a list to another brand does. It's shown
// (dry run) before the move, and the move re-checks it.
type MovePlan struct {
	ListID      int    `json:"list_id"`
	ListName    string `json:"list_name"`
	FromBrandID int    `json:"from_brand_id"`
	ToBrandID   int    `json:"to_brand_id"`

	// Subscriptions on the list, and how many of those subscribers would no
	// longer belong to the list's current brand.
	Subscriptions int `json:"subscriptions"`
	LeavingFrom   int `json:"leaving_from_brand"`

	// Campaigns that prevent the move.
	Blocking []MoveCampaign `json:"blocking"`

	// Sequences on the list, which prevent the move: their tags,
	// conditions and actions belong to the list's current brand.
	Sequences []MoveSequence `json:"sequences"`

	// Rules that refer to the list (trigger, conditions or actions), which
	// prevent the move: a rule belongs to one brand.
	Rules []MoveRule `json:"rules"`

	// Unsent campaigns (draft, scheduled, paused) that move with the list.
	Moving []MoveCampaign `json:"moving"`

	// Finished and cancelled campaigns that stay with the list's current
	// brand, so links in e-mails already sent keep working. They're detached
	// from the moved list (like a deleted list: the name is kept), so the
	// new brand doesn't see them; brand views find campaigns by their
	// lists, so they then show only in "All brands".
	Staying []MoveCampaign `json:"staying"`

	// WithHistory moves finished and cancelled campaigns with the list
	// instead (History), for splitting an install into brands: their stats
	// go with them, and the host their e-mails were sent with (the current
	// brand's) is recorded in legacy_campaign_hosts, where their links keep
	// working as the new brand's.
	WithHistory bool           `json:"with_history"`
	History     []MoveCampaign `json:"history"`

	// fromHost is the current brand's host.
	fromHost string

	OK bool `json:"ok"`
}

// MoveSequence is a sequence on a list being moved.
type MoveSequence struct {
	ID   int    `db:"id" json:"id"`
	Name string `db:"name" json:"name"`
}

// MoveRule is a rule that refers to a list being moved.
type MoveRule struct {
	ID   int    `db:"id" json:"id"`
	Name string `db:"name" json:"name"`
}

// Campaign reasons that block a move.
const (
	ReasonOtherLists  = "other_lists"
	ReasonRunning     = "running"
	ReasonFromAddress = "from_address"
	ReasonTemplate    = "template"
)

// classifyMove sorts a list's campaigns for a move to brand `to`.
func classifyMove(p *MovePlan, camps []MoveCampaign, to Brand) {
	p.Blocking, p.Moving, p.Staying, p.History = []MoveCampaign{}, []MoveCampaign{}, []MoveCampaign{}, []MoveCampaign{}
	wrongTemplate := func(c MoveCampaign) bool {
		return (c.TemplateBrand > 0 && c.TemplateBrand != to.ID) || (c.ArchiveTplBrand > 0 && c.ArchiveTplBrand != to.ID)
	}

	for _, c := range camps {
		switch {
		case c.HasOtherLists:
			// Its other lists stay behind: it would span two brands.
			c.Reason = ReasonOtherLists
		case c.Status == "running":
			c.Reason = ReasonRunning
		case (c.Status == "finished" || c.Status == "cancelled") && !p.WithHistory:
			p.Staying = append(p.Staying, c)
			continue
		case c.Status == "finished" || c.Status == "cancelled":
			// Already sent, so its From address doesn't matter; its template
			// still renders its archive page in the new brand.
			if wrongTemplate(c) {
				c.Reason = ReasonTemplate
				break
			}
			p.History = append(p.History, c)
			continue
		case !to.AllowsFrom(c.FromEmail):
			c.Reason = ReasonFromAddress
		case wrongTemplate(c):
			c.Reason = ReasonTemplate
		default:
			p.Moving = append(p.Moving, c)
			continue
		}
		p.Blocking = append(p.Blocking, c)
	}

	p.OK = len(p.Blocking) == 0 && len(p.Sequences) == 0 && len(p.Rules) == 0 && p.FromBrandID != p.ToBrandID
}

// PlanMove returns the plan for moving a list to a brand, without moving.
// withHistory moves finished campaigns too (see MovePlan.WithHistory).
func (s *Store) PlanMove(listID, toBrandID int, withHistory bool) (MovePlan, error) {
	return s.planMove(s.db, listID, toBrandID, withHistory, false)
}

// MoveList moves a list to a brand if its plan has no blocking campaigns,
// re-checked under a lock, and moves its unsent campaigns with it. It
// returns the plan that was applied, or the blocking plan with
// ErrMoveBlocked.
func (s *Store) MoveList(listID, toBrandID int, withHistory bool) (MovePlan, error) {
	tx, err := s.db.Beginx()
	if err != nil {
		return MovePlan{}, err
	}
	defer tx.Rollback()

	p, err := s.planMove(tx, listID, toBrandID, withHistory, true)
	if err != nil {
		return p, err
	}
	if !p.OK {
		return p, ErrMoveBlocked
	}

	if _, err := tx.Exec(`UPDATE lists SET brand_id = $2, updated_at = NOW() WHERE id = $1`, listID, toBrandID); err != nil {
		return p, err
	}
	ids := make([]int, 0, len(p.Moving))
	for _, c := range p.Moving {
		ids = append(ids, c.ID)
	}
	history := make([]int, 0, len(p.History))
	for _, c := range p.History {
		ids = append(ids, c.ID)
		history = append(history, c.ID)
	}
	if _, err := tx.Exec(`INSERT INTO legacy_campaign_hosts (campaign_id, host) SELECT UNNEST($1::INT[]), $2
		ON CONFLICT DO NOTHING`, pq.Array(history), p.fromHost); err != nil {
		return p, err
	}
	// Their clicks and opens already collected as events go with them, so
	// the new brand's conditions, rules and reports see them, and the old
	// brand's don't.
	if _, err := tx.Exec(`UPDATE subscriber_events SET brand_id = $3
		WHERE brand_id = $2 AND ref ? 'campaign_id' AND (ref->>'campaign_id')::INT = ANY($1::INT[])`,
		pq.Array(history), p.FromBrandID, toBrandID); err != nil {
		return p, err
	}
	if _, err := tx.Exec(`INSERT INTO campaign_brands (campaign_id, brand_id) SELECT UNNEST($1::INT[]), $2
		ON CONFLICT (campaign_id) DO UPDATE SET brand_id = EXCLUDED.brand_id`, pq.Array(ids), toBrandID); err != nil {
		return p, err
	}

	staying := make([]int, 0, len(p.Staying))
	for _, c := range p.Staying {
		staying = append(staying, c.ID)
	}
	if _, err := tx.Exec(`UPDATE campaign_lists SET list_id = NULL WHERE list_id = $1 AND campaign_id = ANY($2::INT[])`,
		listID, pq.Array(staying)); err != nil {
		return p, err
	}

	return p, tx.Commit()
}

func (s *Store) planMove(q sqlx.Queryer, listID, toBrandID int, withHistory, lock bool) (MovePlan, error) {
	p := MovePlan{ListID: listID, ToBrandID: toBrandID, WithHistory: withHistory}

	// When moving, lock the list and its campaigns so that no campaign is
	// started or given other lists between the check and the move.
	lockSQL, lockCampaigns := "", ""
	if lock {
		lockSQL, lockCampaigns = " FOR UPDATE", " FOR UPDATE OF c"
	}
	if err := q.QueryRowx(`SELECT name, brand_id FROM lists WHERE id = $1`+lockSQL, listID).Scan(&p.ListName, &p.FromBrandID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return p, ErrListNotFound
		}
		return p, err
	}

	var to Brand
	all, err := s.All()
	if err != nil {
		return p, err
	}
	found := false
	for _, b := range all {
		if b.ID == toBrandID {
			to, found = b, true
		}
		if b.ID == p.FromBrandID {
			p.fromHost = b.Host
		}
	}
	if !found {
		return p, ErrNotFound
	}

	if err := sqlx.Get(q, &p.Subscriptions, `SELECT COUNT(*) FROM subscriber_lists WHERE list_id = $1`, listID); err != nil {
		return p, err
	}
	if err := sqlx.Get(q, &p.LeavingFrom, `SELECT COUNT(*) FROM subscriber_lists sl WHERE sl.list_id = $1
		AND NOT EXISTS (SELECT 1 FROM brand_subscriptions bs
			WHERE bs.subscriber_id = sl.subscriber_id AND bs.brand_id = $2 AND bs.list_id != $1)`, listID, p.FromBrandID); err != nil {
		return p, err
	}

	// Sequences before campaigns: the sequence sender share-locks a
	// sequence and then (sending) its step campaign.
	p.Sequences = []MoveSequence{}
	if err := sqlx.Select(q, &p.Sequences, `SELECT id, name FROM sequences WHERE list_id = $1 ORDER BY id`+lockSQL, listID); err != nil {
		return p, err
	}

	// Saving a rule share-locks its lists first, so with the list locked
	// no rule can start referring to it before the move commits.
	p.Rules = []MoveRule{}
	if err := sqlx.Select(q, &p.Rules, `SELECT id, name FROM rules WHERE $1 = ANY(list_ids) ORDER BY id`, listID); err != nil {
		return p, err
	}

	var camps []MoveCampaign
	if err := sqlx.Select(q, &camps, `
SELECT c.id, c.name, c.status, c.from_email, c.template_id, c.archive_template_id,
    EXISTS (SELECT 1 FROM campaign_lists cl2 WHERE cl2.campaign_id = c.id AND cl2.list_id IS NOT NULL AND cl2.list_id != $1) AS has_other_lists,
    COALESCE((SELECT brand_id FROM templates WHERE id = c.template_id), 0) AS template_brand,
    COALESCE((SELECT brand_id FROM templates WHERE id = c.archive_template_id), 0) AS archive_template_brand
FROM campaigns c
WHERE c.id IN (SELECT campaign_id FROM campaign_lists WHERE list_id = $1)
ORDER BY c.id`+lockCampaigns, listID); err != nil {
		return p, err
	}

	classifyMove(&p, camps, to)
	return p, nil
}

// String summarises a plan for the CLI.
func (p MovePlan) String() string {
	out := fmt.Sprintf("list %d (%q): brand %d → %d\n", p.ListID, p.ListName, p.FromBrandID, p.ToBrandID)
	out += fmt.Sprintf("  subscriptions: %d, subscribers leaving brand %d: %d\n", p.Subscriptions, p.FromBrandID, p.LeavingFrom)
	for _, q := range p.Sequences {
		out += fmt.Sprintf("  BLOCKS: sequence %d %q is on the list\n", q.ID, q.Name)
	}
	for _, r := range p.Rules {
		out += fmt.Sprintf("  BLOCKS: rule %d %q refers to the list\n", r.ID, r.Name)
	}
	for _, c := range p.Moving {
		out += fmt.Sprintf("  moves with the list: campaign %d %q (%s)\n", c.ID, c.Name, c.Status)
	}
	for _, c := range p.Staying {
		out += fmt.Sprintf("  stays with brand %d: campaign %d %q (%s)\n", p.FromBrandID, c.ID, c.Name, c.Status)
	}
	for _, c := range p.History {
		out += fmt.Sprintf("  moves with its history (links keep working on %s): campaign %d %q (%s)\n", p.fromHost, c.ID, c.Name, c.Status)
	}
	for _, c := range p.Blocking {
		out += fmt.Sprintf("  BLOCKS the move: campaign %d %q (%s): %s\n", c.ID, c.Name, c.Status, c.Reason)
	}
	if p.FromBrandID == p.ToBrandID {
		out += "  the list is already in that brand\n"
	}
	return out
}
