// Package merge copies another listmonk install into a brand of this one
// (--merge-instance), keeping the UUIDs that e-mails it already sent link
// to: subscribers, campaigns and tracked links. So unsubscribe, preference,
// view-in-browser, pixel and click URLs keep working once the brand's host
// points here.
//
// The source must be upgraded with the same build first (same fork
// migrations), so both databases have the same schema. Rows are copied as
// JSON (row_to_json → json_populate_record), so every column is copied
// whatever the version, and only IDs are remapped.
//
// Copied: templates, lists, subscribers, subscriptions, campaigns (with
// their lists, views, clicks, bounces and media records), links. Not
// copied: settings (SMTP servers, etc.), users, roles, sessions, and the
// media files themselves (copy the uploads directory separately).
package merge

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/automation"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/lib/pq"
)

// ErrProblems is returned when the source can't be merged (Report.Problems).
var ErrProblems = errors.New("the install can't be merged: see the report")

// batchSize is the number of rows inserted per statement for bulk tables.
const batchSize = 5000

// Report says what a merge copies (or, in a dry run, would copy).
type Report struct {
	BrandID   int
	BrandName string

	Templates, Lists, Subscribers, Subscriptions, Campaigns, CampaignLists int
	Views, Clicks, Bounces, Links, LinkAliases, Media                      int

	// Subscribers whose e-mail address already exists here. They get the
	// source's subscriptions, but keep their name, attributes and UUID, so
	// the links in e-mails the source sent them don't work.
	Existing []string

	// Archive slugs already used here, renamed (old → new).
	RenamedSlugs map[string]string

	// Media files to copy from the source's uploads.
	MediaFiles []string

	// LegacyHost is the source's root URL host, recorded for its sent
	// campaigns (legacy_campaign_hosts) when it isn't the brand's host.
	LegacyHost string

	// ScheduledCampaigns go out from here at their send time.
	ScheduledCampaigns []string

	// Problems prevent the merge.
	Problems []string
}

// Merge copies the src install into brand brandID of dst, in one
// transaction. With dryRun the transaction is rolled back, so the report is
// exactly what a merge would do. It returns ErrProblems (with the report)
// when the merge isn't possible.
func Merge(ctx context.Context, src, dst *sqlx.DB, brandID int, dryRun bool) (Report, error) {
	rep := Report{BrandID: brandID, RenamedSlugs: map[string]string{}, Existing: []string{}, MediaFiles: []string{}, ScheduledCampaigns: []string{}}

	// A consistent snapshot of the source.
	stx, err := src.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return rep, err
	}
	defer stx.Rollback()

	tx, err := dst.BeginTxx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer tx.Rollback()

	m := &merger{ctx: ctx, src: stx, dst: tx, rep: &rep, brandID: brandID, cols: map[string]tableCols{}}
	if err := m.check(); err != nil {
		return rep, err
	}
	if len(rep.Problems) > 0 {
		return rep, ErrProblems
	}
	if err := m.copy(); err != nil {
		return rep, err
	}
	if len(rep.Problems) > 0 {
		return rep, ErrProblems
	}

	if dryRun {
		return rep, nil
	}
	return rep, tx.Commit()
}

type merger struct {
	ctx     context.Context
	src     *sqlx.Tx
	dst     *sqlx.Tx
	rep     *Report
	brandID int

	brandHost string

	// cols caches the destination's columns per table, without id.
	cols map[string]tableCols

	// Source ID → destination ID.
	templates, lists, subs, links, camps, media map[int]int
}

func (m *merger) problem(format string, args ...any) {
	m.rep.Problems = append(m.rep.Problems, fmt.Sprintf(format, args...))
}

// check finds what prevents the merge before anything is copied.
func (m *merger) check() error {
	// Same build: the same last upstream migration and the same fork
	// migrations, so the same schema. (Upstream's list is the install's
	// upgrade history, so only its last entry is compared.)
	const migQ = `SELECT COALESCE((SELECT value->>-1 FROM settings WHERE key = 'migrations'), '') || ' ' ||
		COALESCE((SELECT value::TEXT FROM settings WHERE key = 'fork.migrations'), '')`
	var srcMig, dstMig string
	if err := m.src.GetContext(m.ctx, &srcMig, migQ); err != nil {
		return fmt.Errorf("error reading the source's migrations: %w", err)
	}
	if err := m.dst.GetContext(m.ctx, &dstMig, migQ); err != nil {
		return err
	}
	if srcMig != dstMig || !strings.Contains(srcMig, "f0001") {
		m.problem("the source isn't upgraded with this build (migrations %q here, %q there): run --upgrade on it with this binary first", dstMig, srcMig)
		return nil
	}

	var b brands.Brand
	if err := m.dst.GetContext(m.ctx, &b, `SELECT name, host, from_addresses FROM brands WHERE id = $1`, m.brandID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			m.problem("brand %d doesn't exist here", m.brandID)
			return nil
		}
		return err
	}
	m.rep.BrandName, m.brandHost = b.Name, b.Host

	// Scheduled campaigns are sent from here: not at once, and from the
	// brand's addresses.
	var sched []struct {
		Name    string `db:"name"`
		From    string `db:"from_email"`
		Overdue bool   `db:"overdue"`
	}
	if err := m.src.SelectContext(m.ctx, &sched, `SELECT name, from_email, COALESCE(send_at <= NOW(), true) AS overdue
		FROM campaigns WHERE status = 'scheduled' ORDER BY id`); err != nil {
		return err
	}
	for _, c := range sched {
		if c.Overdue {
			m.problem("scheduled campaign %q is overdue and would be sent as soon as it's merged: reschedule it or set it to draft on the source", c.Name)
		}
		if !b.AllowsFrom(c.From) {
			m.problem("scheduled campaign %q is from %q, which isn't one of the brand's From addresses: add it to the brand or change the campaign", c.Name, c.From)
		}
	}

	// The source's own address, which its e-mails link to.
	var root string
	if err := m.src.GetContext(m.ctx, &root, `SELECT COALESCE((SELECT value #>> '{}' FROM settings WHERE key = 'app.root_url'), '')`); err != nil {
		return err
	}
	if u, err := url.Parse(root); err == nil && u.Host != "" {
		if h := brands.RequestHost(u.Host); h != "" && h != m.brandHost {
			m.rep.LegacyHost = h
		}
	}

	// Campaigns mid-send can't continue here: their progress is by
	// subscriber ID, which changes.
	var busy []string
	if err := m.src.SelectContext(m.ctx, &busy, `SELECT FORMAT('%s %L (%s)', id, name, status) FROM campaigns WHERE status IN ('running', 'paused') ORDER BY id`); err != nil {
		return err
	}
	for _, c := range busy {
		m.problem("campaign %s: finish or cancel it on the source first", c)
	}

	// A source split into brands, or merged into before, would be
	// flattened into one brand and lose its legacy hosts and link aliases.
	var nBrands int
	if err := m.src.GetContext(m.ctx, &nBrands, `SELECT COUNT(*) FROM brands`); err != nil {
		return err
	}
	if nBrands > 1 {
		m.problem("the source has %d brands; only an install with one can be merged", nBrands)
	}

	// Automations data: a freshly upgraded install has none, and copying it
	// isn't supported.
	for _, t := range []string{"tags", "sequences", "rules", "user_brands", "legacy_campaign_hosts", "link_aliases"} {
		var n int
		if err := m.src.GetContext(m.ctx, &n, `SELECT COUNT(*) FROM `+t); err != nil {
			return err
		}
		if n > 0 {
			m.problem("the source has %d rows in %s, which can't be merged", n, t)
		}
	}

	// UUIDs must be free here (they're random, so a clash means the same
	// install is being merged twice).
	for _, t := range []string{"lists", "campaigns", "media"} {
		var n int
		if err := m.countClash(&n, `SELECT uuid::TEXT FROM `+t, `SELECT COUNT(*) FROM `+t+` WHERE uuid::TEXT = ANY($1)`); err != nil {
			return err
		}
		if n > 0 {
			m.problem("%d %s UUIDs already exist here: was this install merged already?", n, t)
		}
	}
	var n int
	if err := m.countClash(&n, `SELECT uuid::TEXT || ' ' || LOWER(email) FROM subscribers`,
		`SELECT COUNT(*) FROM subscribers s, UNNEST($1::TEXT[]) x WHERE s.uuid::TEXT = SPLIT_PART(x, ' ', 1) AND LOWER(s.email) != SPLIT_PART(x, ' ', 2)`); err != nil {
		return err
	}
	if n > 0 {
		m.problem("%d subscriber UUIDs already exist here with another e-mail", n)
	}

	// Media files go into the same uploads directory: names must be free.
	if err := m.src.SelectContext(m.ctx, &m.rep.MediaFiles, `SELECT filename FROM media ORDER BY filename`); err != nil {
		return err
	}
	var taken []string
	if err := m.dst.SelectContext(m.ctx, &taken, `SELECT filename FROM media WHERE filename = ANY($1) ORDER BY filename`, pq.Array(m.rep.MediaFiles)); err != nil {
		return err
	}
	for _, f := range taken {
		m.problem("media file %q already exists here: rename it on the source first", f)
	}

	return nil
}

// countClash runs srcQ (one text column) on the source and dstQ ($1: those
// values as an array) on the destination.
func (m *merger) countClash(n *int, srcQ, dstQ string) error {
	var vals []string
	if err := m.src.SelectContext(m.ctx, &vals, srcQ); err != nil {
		return err
	}
	return m.dst.GetContext(m.ctx, n, dstQ, pq.Array(vals))
}

func (m *merger) copy() error {
	steps := []struct {
		name string
		fn   func() error
	}{
		{"templates", m.copyTemplates},
		{"lists", m.copyLists},
		{"subscribers", m.copySubscribers},
		{"subscriptions", m.copySubscriptions},
		{"links", m.copyLinks},
		{"media", m.copyMedia},
		{"campaigns", m.copyCampaigns},
		{"tracking", m.copyTracking},
	}
	for _, s := range steps {
		if err := s.fn(); err != nil {
			return fmt.Errorf("error copying %s: %w", s.name, err)
		}
	}

	// The subscription triggers logged the copied subscriptions as new
	// subscribe events; they aren't (automations would act on them).
	if _, err := m.dst.ExecContext(m.ctx, `DELETE FROM subscriber_events WHERE xid = pg_current_xact_id()`); err != nil {
		return fmt.Errorf("error clearing subscription events: %w", err)
	}
	return nil
}

func (m *merger) copyTemplates() error {
	rows, err := m.read(`SELECT row_to_json(t) FROM templates t ORDER BY id`)
	if err != nil {
		return err
	}
	m.templates = map[int]int{}
	defaultID := 0
	for _, r := range rows {
		srcID := r.int("id")
		if r["is_default"] == true {
			defaultID = srcID
		}
		r["is_default"] = false
		r["brand_id"] = m.brandID
		id, err := m.insert("templates", r)
		if err != nil {
			return err
		}
		m.templates[srcID] = id
	}
	m.rep.Templates = len(rows)

	// The source's default template becomes the brand's, unless it has one.
	if defaultID != 0 {
		if _, err := m.dst.ExecContext(m.ctx, `UPDATE brands SET default_template_id = $2 WHERE id = $1 AND default_template_id IS NULL`,
			m.brandID, m.templates[defaultID]); err != nil {
			return err
		}
	}
	return nil
}

func (m *merger) copyLists() error {
	rows, err := m.read(`SELECT row_to_json(t) FROM lists t ORDER BY id`)
	if err != nil {
		return err
	}
	m.lists = map[int]int{}
	for _, r := range rows {
		srcID := r.int("id")
		r["brand_id"] = m.brandID
		id, err := m.insert("lists", r)
		if err != nil {
			return err
		}
		m.lists[srcID] = id
	}
	m.rep.Lists = len(rows)
	return nil
}

func (m *merger) copySubscribers() error {
	rows, err := m.read(`SELECT row_to_json(t) FROM subscribers t ORDER BY id`)
	if err != nil {
		return err
	}
	m.subs = map[int]int{}
	for _, r := range rows {
		srcID := r.int("id")
		email, _ := r["email"].(string)

		// An existing address keeps its record (name, attributes, UUID).
		var id int
		err := m.dst.GetContext(m.ctx, &id, `SELECT id FROM subscribers WHERE LOWER(email) = LOWER($1)`, email)
		switch {
		case err == nil:
			m.rep.Existing = append(m.rep.Existing, email)
		case errors.Is(err, sql.ErrNoRows):
			if id, err = m.insert("subscribers", r); err != nil {
				return err
			}
			m.rep.Subscribers++
		default:
			return err
		}
		m.subs[srcID] = id
	}
	return nil
}

func (m *merger) copySubscriptions() error {
	rows, err := m.read(`SELECT row_to_json(t) FROM subscriber_lists t WHERE list_id IS NOT NULL ORDER BY subscriber_id, list_id`)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if err := m.remap(r, "subscriber_id", m.subs, false); err != nil {
			return err
		}
		if err := m.remap(r, "list_id", m.lists, false); err != nil {
			return err
		}
	}
	m.rep.Subscriptions = len(rows)
	return m.insertMany("subscriber_lists", rows)
}

func (m *merger) copyLinks() error {
	rows, err := m.read(`SELECT row_to_json(t) FROM links t ORDER BY id`)
	if err != nil {
		return err
	}
	m.links = map[int]int{}
	for _, r := range rows {
		srcID := r.int("id")
		uuid, _ := r["uuid"].(string)
		u, _ := r["url"].(string)

		// links.url is unique: a URL already tracked here keeps its link,
		// and the source's UUID becomes an alias for it.
		var ex struct {
			ID   int    `db:"id"`
			UUID string `db:"uuid"`
		}
		err := m.dst.GetContext(m.ctx, &ex, `SELECT id, uuid::TEXT AS uuid FROM links WHERE url = $1`, u)
		switch {
		case err == nil:
			if ex.UUID != uuid {
				if _, err := m.dst.ExecContext(m.ctx, `INSERT INTO link_aliases (uuid, link_id) VALUES ($1, $2)`, uuid, ex.ID); err != nil {
					return err
				}
				m.rep.LinkAliases++
			}
			m.links[srcID] = ex.ID
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}

		var clash bool
		if err := m.dst.GetContext(m.ctx, &clash, `SELECT EXISTS (SELECT 1 FROM links WHERE uuid = $1::UUID)`, uuid); err != nil {
			return err
		}
		if clash {
			m.problem("link UUID %s already exists here with another URL", uuid)
			continue
		}
		id, err := m.insert("links", r)
		if err != nil {
			return err
		}
		m.links[srcID] = id
		m.rep.Links++
	}
	return nil
}

func (m *merger) copyMedia() error {
	rows, err := m.read(`SELECT row_to_json(t) FROM media t ORDER BY id`)
	if err != nil {
		return err
	}
	m.media = map[int]int{}
	for _, r := range rows {
		srcID := r.int("id")
		id, err := m.insert("media", r)
		if err != nil {
			return err
		}
		m.media[srcID] = id
	}
	m.rep.Media = len(rows)
	return nil
}

func (m *merger) copyCampaigns() error {
	rows, err := m.read(`SELECT row_to_json(t) FROM campaigns t ORDER BY id`)
	if err != nil {
		return err
	}
	m.camps = map[int]int{}
	var sent []int
	for _, r := range rows {
		srcID := r.int("id")
		if err := m.remap(r, "template_id", m.templates, true); err != nil {
			return err
		}
		if err := m.remap(r, "archive_template_id", m.templates, true); err != nil {
			return err
		}
		if slug, ok := r["archive_slug"].(string); ok && slug != "" {
			free, err := m.freeSlug(slug)
			if err != nil {
				return err
			}
			if free != slug {
				m.rep.RenamedSlugs[slug] = free
				r["archive_slug"] = free
			}
		}
		status, _ := r["status"].(string)
		if status == "scheduled" {
			m.rep.ScheduledCampaigns = append(m.rep.ScheduledCampaigns, fmt.Sprintf("%v (%v)", r["name"], r["send_at"]))
		}

		id, err := m.insert("campaigns", r)
		if err != nil {
			return err
		}
		m.camps[srcID] = id
		if status == "finished" || status == "cancelled" {
			sent = append(sent, id)
		}
	}
	m.rep.Campaigns = len(rows)

	ids := make([]int, 0, len(m.camps))
	for _, id := range m.camps {
		ids = append(ids, id)
	}
	if _, err := m.dst.ExecContext(m.ctx, `INSERT INTO campaign_brands (campaign_id, brand_id) SELECT UNNEST($1::INT[]), $2
		ON CONFLICT (campaign_id) DO UPDATE SET brand_id = EXCLUDED.brand_id`, pq.Array(ids), m.brandID); err != nil {
		return err
	}
	if m.rep.LegacyHost != "" {
		if _, err := m.dst.ExecContext(m.ctx, `INSERT INTO legacy_campaign_hosts (campaign_id, host) SELECT UNNEST($1::INT[]), $2
			ON CONFLICT DO NOTHING`, pq.Array(sent), m.rep.LegacyHost); err != nil {
			return err
		}
	}

	// The campaigns' lists (a deleted list stays NULL, with its name).
	cl, err := m.read(`SELECT row_to_json(t) FROM campaign_lists t ORDER BY id`)
	if err != nil {
		return err
	}
	for _, r := range cl {
		if err := m.remap(r, "campaign_id", m.camps, false); err != nil {
			return err
		}
		if err := m.remap(r, "list_id", m.lists, true); err != nil {
			return err
		}
	}
	m.rep.CampaignLists = len(cl)
	if err := m.insertMany("campaign_lists", cl); err != nil {
		return err
	}

	cm, err := m.read(`SELECT row_to_json(t) FROM campaign_media t`)
	if err != nil {
		return err
	}
	for _, r := range cm {
		if err := m.remap(r, "campaign_id", m.camps, false); err != nil {
			return err
		}
		if err := m.remap(r, "media_id", m.media, true); err != nil {
			return err
		}
	}
	return m.insertMany("campaign_media", cm)
}

// freeSlug returns slug, or slug-2, slug-3… if it's taken here.
func (m *merger) freeSlug(slug string) (string, error) {
	for i := 1; ; i++ {
		s := slug
		if i > 1 {
			s = fmt.Sprintf("%s-%d", slug, i)
		}
		var taken bool
		if err := m.dst.GetContext(m.ctx, &taken, `SELECT EXISTS (SELECT 1 FROM campaigns WHERE archive_slug = $1)`, s); err != nil {
			return "", err
		}
		if !taken {
			return s, nil
		}
	}
}

func (m *merger) copyTracking() error {
	// table, then its references: column → map, nullable.
	type ref struct {
		col      string
		ids      map[int]int
		nullable bool
	}
	tables := []struct {
		name  string
		count *int
		refs  []ref
	}{
		{"campaign_views", &m.rep.Views, []ref{{"campaign_id", m.camps, false}, {"subscriber_id", m.subs, true}}},
		{"link_clicks", &m.rep.Clicks, []ref{{"campaign_id", m.camps, true}, {"link_id", m.links, false}, {"subscriber_id", m.subs, true}}},
		{"bounces", &m.rep.Bounces, []ref{{"subscriber_id", m.subs, false}, {"campaign_id", m.camps, true}}},
	}
	for _, t := range tables {
		rows, err := m.read(`SELECT row_to_json(t) FROM ` + t.name + ` t ORDER BY id`)
		if err != nil {
			return err
		}
		for _, r := range rows {
			for _, rf := range t.refs {
				if err := m.remap(r, rf.col, rf.ids, rf.nullable); err != nil {
					return fmt.Errorf("%s: %w", t.name, err)
				}
			}
		}
		*t.count = len(rows)
		if err := m.insertMany(t.name, rows); err != nil {
			return err
		}
	}

	// The event collector reads clicks and views from its cursors on: move
	// them past the copied rows, or it would turn the source's history into
	// new events and rules would fire on it. (listmonk must be stopped
	// during the merge: a live click between the cursor and these rows
	// would be skipped too.)
	for _, c := range []struct{ cursor, table string }{
		{automation.CursorClicks, "link_clicks"}, {automation.CursorViews, "campaign_views"},
	} {
		if _, err := m.dst.ExecContext(m.ctx, `UPDATE fork_cursors SET last_id = GREATEST(last_id, (SELECT COALESCE(MAX(id), 0) FROM `+c.table+`))
			WHERE name = $1`, c.cursor); err != nil {
			return err
		}
	}
	return nil
}

// row is a table row as JSON (numbers kept exact).
type row map[string]any

func (r row) int(col string) int {
	n, _ := r[col].(json.Number)
	i, _ := n.Int64()
	return int(i)
}

// remap replaces a source ID in col with its destination ID. A NULL stays
// NULL if nullable.
func (m *merger) remap(r row, col string, ids map[int]int, nullable bool) error {
	if r[col] == nil {
		if nullable {
			return nil
		}
		return fmt.Errorf("%s is NULL", col)
	}
	id, ok := ids[r.int(col)]
	if !ok {
		return fmt.Errorf("%s %v wasn't copied", col, r[col])
	}
	r[col] = id
	return nil
}

// read runs a query returning one JSON column on the source.
func (m *merger) read(q string) ([]row, error) {
	var raw []string
	if err := m.src.SelectContext(m.ctx, &raw, q); err != nil {
		return nil, err
	}
	out := make([]row, 0, len(raw))
	for _, s := range raw {
		d := json.NewDecoder(bytes.NewReader([]byte(s)))
		d.UseNumber()
		var r row
		if err := d.Decode(&r); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// tableCols is a table's column list for INSERT and the matching SELECT
// list over JSON_POPULATE_RECORD(SET).
type tableCols struct{ names, values string }

// columns returns a destination table's columns, without id. A NOT NULL
// JSONB column with a default takes the default when the source holds a JSON
// null ('null', which upstream's API lets in): JSON_POPULATE_RECORD makes it
// SQL NULL, which would fail the insert. Other columns are copied as they
// are, so a real gap still fails loudly.
func (m *merger) columns(table string) (tableCols, error) {
	if c, ok := m.cols[table]; ok {
		return c, nil
	}
	var cols []struct {
		Name  string `db:"name"`
		Value string `db:"value"`
	}
	if err := m.dst.SelectContext(m.ctx, &cols, `SELECT QUOTE_IDENT(column_name) AS name,
		CASE WHEN data_type = 'jsonb' AND is_nullable = 'NO' AND column_default IS NOT NULL
			THEN 'COALESCE(' || QUOTE_IDENT(column_name) || ', ' || column_default || ')'
			ELSE QUOTE_IDENT(column_name) END AS value
		FROM information_schema.columns
		WHERE table_schema = CURRENT_SCHEMA() AND table_name = $1 AND column_name != 'id' ORDER BY ordinal_position`, table); err != nil {
		return tableCols{}, err
	}
	if len(cols) == 0 {
		return tableCols{}, fmt.Errorf("no table %s", table)
	}
	names, values := make([]string, len(cols)), make([]string, len(cols))
	for i, c := range cols {
		names[i], values[i] = c.Name, c.Value
	}
	c := tableCols{names: strings.Join(names, ", "), values: strings.Join(values, ", ")}
	m.cols[table] = c
	return c, nil
}

// insert inserts one row (without its id) and returns the new id.
func (m *merger) insert(table string, r row) (int, error) {
	c, err := m.columns(table)
	if err != nil {
		return 0, err
	}
	b, err := json.Marshal(r)
	if err != nil {
		return 0, err
	}
	var id int
	err = m.dst.GetContext(m.ctx, &id, `INSERT INTO `+table+` (`+c.names+`) SELECT `+c.values+` FROM JSON_POPULATE_RECORD(NULL::`+table+`, $1) RETURNING id`, string(b))
	return id, err
}

// insertMany inserts rows (without their ids) in batches.
func (m *merger) insertMany(table string, rows []row) error {
	c, err := m.columns(table)
	if err != nil {
		return err
	}
	for i := 0; i < len(rows); i += batchSize {
		b, err := json.Marshal(rows[i:min(i+batchSize, len(rows))])
		if err != nil {
			return err
		}
		if _, err := m.dst.ExecContext(m.ctx, `INSERT INTO `+table+` (`+c.names+`) SELECT `+c.values+` FROM JSON_POPULATE_RECORDSET(NULL::`+table+`, $1)`, string(b)); err != nil {
			return err
		}
	}
	return nil
}

// String summarises the report for the CLI.
func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "into brand %d (%s):\n", r.BrandID, r.BrandName)
	fmt.Fprintf(&b, "  lists %d, templates %d, subscribers %d new, subscriptions %d\n", r.Lists, r.Templates, r.Subscribers, r.Subscriptions)
	fmt.Fprintf(&b, "  campaigns %d (list links %d), views %d, clicks %d, bounces %d\n", r.Campaigns, r.CampaignLists, r.Views, r.Clicks, r.Bounces)
	fmt.Fprintf(&b, "  links %d new, %d as aliases of links already here; media records %d\n", r.Links, r.LinkAliases, r.Media)
	if len(r.Existing) > 0 {
		fmt.Fprintf(&b, "  %d subscribers already exist here: their subscriptions are added; name, attributes and UUID are kept (the source's links to them won't work):\n", len(r.Existing))
		for _, e := range r.Existing {
			fmt.Fprintf(&b, "    %s\n", e)
		}
	}
	for o, n := range r.RenamedSlugs {
		fmt.Fprintf(&b, "  archive slug %q is taken here: renamed to %q\n", o, n)
	}
	if len(r.MediaFiles) > 0 {
		fmt.Fprintf(&b, "  copy these files from the source's uploads: %s\n", strings.Join(r.MediaFiles, ", "))
	}
	for _, c := range r.ScheduledCampaigns {
		fmt.Fprintf(&b, "  scheduled campaign %s will be sent from here\n", c)
	}
	if r.LegacyHost != "" {
		fmt.Fprintf(&b, "  sent campaigns keep their links working on %s\n", r.LegacyHost)
	}
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "  PROBLEM: %s\n", p)
	}
	return b.String()
}
