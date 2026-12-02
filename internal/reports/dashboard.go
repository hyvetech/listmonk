package reports

import (
	"context"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	null "gopkg.in/volatiletech/null.v6"
)

// overdueAfter is how late a due sequence e-mail must be to count as
// overdue (the sender runs every interval, 30s by default).
const overdueAfter = 10 * time.Minute

// Kinds of dashboard counts: e-mails sent (broadcast, sequence; f0015),
// opens, unique opens and clicks (f0016), bounces and complaints
// (bounces), new subscribers and unsubscribes (subscriber_events).
var DashKinds = []string{"broadcast", "sequence", "opens", "unique_opens", "clicks", "bounces", "complaints", "subscribed", "unsubscribed"}

// Totals are a range's counts.
type Totals struct {
	Broadcast    int `json:"broadcast"`
	Sequence     int `json:"sequence"`
	Opens        int `json:"opens"`
	UniqueOpens  int `json:"unique_opens"`
	Clicks       int `json:"clicks"`
	Bounces      int `json:"bounces"`
	Complaints   int `json:"complaints"`
	Subscribed   int `json:"subscribed"`
	Unsubscribed int `json:"unsubscribed"`
}

func (t *Totals) add(kind string, n int) {
	switch kind {
	case "broadcast":
		t.Broadcast += n
	case "sequence":
		t.Sequence += n
	case "opens":
		t.Opens += n
	case "unique_opens":
		t.UniqueOpens += n
	case "clicks":
		t.Clicks += n
	case "bounces":
		t.Bounces += n
	case "complaints":
		t.Complaints += n
	case "subscribed":
		t.Subscribed += n
	case "unsubscribed":
		t.Unsubscribed += n
	}
}

// Sent is every e-mail sent.
func (t Totals) Sent() int { return t.Broadcast + t.Sequence }

// Delivered is sent less bounces (an estimate: SES delivery notifications
// aren't collected).
func (t Totals) Delivered() int { return max(t.Sent()-t.Bounces, 0) }

// NetGrowth is new subscribers less unsubscribes.
func (t Totals) NetGrowth() int { return t.Subscribed - t.Unsubscribed }

// Rate is n per e-mail sent, in percent (0 when nothing was sent), capped
// at 100.
func (t Totals) Rate(n int) float64 { return pct(n, t.Sent()) }

// DeliveredRate, BounceRate, ComplaintRate and ClickRate are per e-mail
// sent, in percent.
func (t Totals) DeliveredRate() float64 { return t.Rate(t.Delivered()) }
func (t Totals) BounceRate() float64    { return t.Rate(t.Bounces) }
func (t Totals) ComplaintRate() float64 { return t.Rate(t.Complaints) }
func (t Totals) ClickRate() float64     { return t.Rate(t.Clicks) }

// OpenRate is unique opens per e-mail sent, in percent: each subscriber's
// first open of an e-mail, plus opens recorded without a subscriber
// (individual tracking off), which can't be told apart.
func (t Totals) OpenRate() float64 { return t.Rate(t.UniqueOpens) }

// Chart is a range's counts per bucket: Buckets are the local starts
// ("2006-01-02 15:04"), Values[kind][i] the count in Buckets[i].
type Chart struct {
	Bucket  string           `json:"bucket"`
	Buckets []string         `json:"buckets"`
	Values  map[string][]int `json:"values"`
}

// Health is the sending health now (not range-bound).
type Health struct {
	LastSentAt null.Time `db:"last_sent_at"`
	// Overdue: active enrollments in active sequences whose next e-mail is
	// more than overdueAfter late.
	Overdue int `db:"overdue"`
	// Failed24h and Retrying are sequence e-mails that gave up in the last
	// 24 hours, and that failed and wait for a retry.
	Failed24h int `db:"failed_24h"`
	Retrying  int `db:"retrying"`
	// Running and Paused broadcasts (listmonk pauses a campaign when too
	// many of its e-mails fail).
	Running int `db:"running"`
	Paused  int `db:"paused"`
}

// SequenceRow is a sequence's numbers in a range.
type SequenceRow struct {
	ID        int       `db:"id"`
	Name      string    `db:"name"`
	BrandName string    `db:"brand_name"`
	Status    string    `db:"status"`
	Active    int       `db:"active"`
	Entered   int       `db:"entered"`
	Sent      int       `db:"sent"`
	Opens     int       `db:"opens"`
	Converted int       `db:"converted"`
	LastSent  null.Time `db:"last_sent"`
}

// OpenRate is opens in the range per e-mail sent in it, in percent, capped
// at 100.
func (s SequenceRow) OpenRate() float64 { return pct(s.Opens, s.Sent) }

// BroadcastRow is a broadcast started in a range, with its numbers so far.
type BroadcastRow struct {
	ID        int       `db:"id"`
	Name      string    `db:"name"`
	Status    string    `db:"status"`
	StartedAt null.Time `db:"started_at"`
	Sent      int       `db:"sent"`
	Opens     int       `db:"opens"`
	Bounces   int       `db:"bounces"`
}

// OpenRate and BounceRate are per e-mail sent, in percent.
func (b BroadcastRow) OpenRate() float64   { return pct(b.Opens, b.Sent) }
func (b BroadcastRow) BounceRate() float64 { return pct(b.Bounces, b.Sent) }

// pct is n per of, in percent (0 when of is 0), capped at 100 (opens of
// e-mails sent before a range can outnumber the e-mails sent in it).
func pct(n, of int) float64 {
	if of == 0 {
		return 0
	}
	return min(float64(n)*100/float64(of), 100)
}

// Dashboard is the dashboard's data for one range in one brand, or all
// brands (brand 0).
type Dashboard struct {
	Range      DashRange
	Totals     Totals
	Prev       Totals
	Chart      Chart
	Health     Health
	Sequences  []SequenceRow
	Broadcasts []BroadcastRow
}

// FirstSent returns the earliest hour anything was sent in brandID (0: all
// brands), or zero.
func FirstSent(ctx context.Context, db *sqlx.DB, brandID int) (time.Time, error) {
	var t null.Time
	err := db.GetContext(ctx, &t, `SELECT MIN(hour) FROM fork_send_counts WHERE $1 = 0 OR brand_id = $1`, brandID)
	return t.Time, err
}

// DashScope is what the dashboard's tables may show: sequences on the
// user's lists (AllLists, or ListIDs) and broadcasts on them (AllCampaigns,
// or CampaignListIDs), as the Sequences and Campaigns pages.
type DashScope struct {
	AllLists        bool
	ListIDs         []int
	AllCampaigns    bool
	CampaignListIDs []int
}

// DashboardData returns the dashboard for range r in brandID (0: all
// brands); its tables are limited by sc. A campaign's brand is its
// campaign_brands row; a sequence's, its own. Opens in the tables are
// unique as in Totals.OpenRate.
func DashboardData(ctx context.Context, db *sqlx.DB, brandID int, r DashRange, sc DashScope) (Dashboard, error) {
	out := Dashboard{Range: r}

	// Counts per bucket, and the totals.
	counts, err := dashCounts(ctx, db, brandID, r.From, r.To, r)
	if err != nil {
		return out, err
	}
	buckets := r.BucketKeys()
	idx := make(map[string]int, len(buckets))
	out.Chart = Chart{Bucket: r.Bucket, Buckets: buckets, Values: map[string][]int{}}
	for i, k := range buckets {
		idx[k] = i
	}
	for _, k := range DashKinds {
		out.Chart.Values[k] = make([]int, len(buckets))
	}
	for _, c := range counts {
		out.Totals.add(c.Kind, c.N)
		if i, ok := idx[c.Bucket]; ok {
			if v, ok := out.Chart.Values[c.Kind]; ok {
				v[i] += c.N
			}
		}
	}

	if r.HasPrev() {
		prev, err := dashCounts(ctx, db, brandID, r.PrevFrom, r.From, r)
		if err != nil {
			return out, err
		}
		for _, c := range prev {
			out.Prev.add(c.Kind, c.N)
		}
	}

	if err := db.GetContext(ctx, &out.Health, `
SELECT
    (SELECT MAX(last_sent_at) FROM fork_send_counts WHERE $1 = 0 OR brand_id = $1) AS last_sent_at,
    (SELECT COUNT(*) FROM sequence_enrollments e JOIN sequences q ON q.id = e.sequence_id
        WHERE e.status = 'active' AND q.status = 'active' AND e.next_send_at < NOW() - MAKE_INTERVAL(secs => $2)
        AND ($1 = 0 OR q.brand_id = $1)) AS overdue,
    (SELECT COUNT(*) FROM sequence_sends ss JOIN sequence_steps st ON st.id = ss.step_id JOIN sequences q ON q.id = st.sequence_id
        WHERE ss.status = 'failed' AND ss.next_attempt_at IS NULL AND ss.queued_at > NOW() - INTERVAL '24 hours'
        AND ($1 = 0 OR q.brand_id = $1)) AS failed_24h,
    (SELECT COUNT(*) FROM sequence_sends ss JOIN sequence_steps st ON st.id = ss.step_id JOIN sequences q ON q.id = st.sequence_id
        WHERE ss.status = 'failed' AND ss.next_attempt_at IS NOT NULL AND ($1 = 0 OR q.brand_id = $1)) AS retrying,
    (SELECT COUNT(*) FROM campaigns c WHERE c.type != 'sequence' AND c.status = 'running'
        AND ($1 = 0 OR EXISTS (SELECT 1 FROM campaign_brands cb WHERE cb.campaign_id = c.id AND cb.brand_id = $1))) AS running,
    (SELECT COUNT(*) FROM campaigns c WHERE c.type != 'sequence' AND c.status = 'paused'
        AND ($1 = 0 OR EXISTS (SELECT 1 FROM campaign_brands cb WHERE cb.campaign_id = c.id AND cb.brand_id = $1))) AS paused`,
		brandID, overdueAfter.Seconds()); err != nil {
		return out, err
	}

	// Sequences: opens of the steps' e-mails in the range (unique per
	// subscriber and step; anonymous ones each count).
	out.Sequences = []SequenceRow{}
	if err := db.SelectContext(ctx, &out.Sequences, `
SELECT q.id, q.name, b.name AS brand_name, q.status::TEXT AS status,
    (SELECT COUNT(*) FROM sequence_enrollments e WHERE e.sequence_id = q.id AND e.status = 'active') AS active,
    (SELECT COUNT(*) FROM subscriber_events ev WHERE ev.ref->>'sequence_id' = q.id::TEXT AND ev.type = 'sequence_entered'
        AND ev.created_at >= $2 AND ev.created_at < $3) AS entered,
    (SELECT COUNT(*) FROM sequence_sends ss JOIN sequence_steps st ON st.id = ss.step_id
        WHERE st.sequence_id = q.id AND ss.status = 'sent' AND ss.sent_at >= $2 AND ss.sent_at < $3) AS sent,
    (SELECT COUNT(DISTINCT (v.campaign_id, v.subscriber_id)) FILTER (WHERE v.subscriber_id IS NOT NULL)
            + COUNT(*) FILTER (WHERE v.subscriber_id IS NULL)
        FROM campaign_views v JOIN sequence_steps st ON st.campaign_id = v.campaign_id
        WHERE st.sequence_id = q.id AND v.created_at >= $2 AND v.created_at < $3) AS opens,
    (SELECT COUNT(*) FROM subscriber_events ev WHERE ev.ref->>'sequence_id' = q.id::TEXT AND ev.type = 'sequence_converted'
        AND ev.created_at >= $2 AND ev.created_at < $3) AS converted,
    (SELECT MAX(ss.sent_at) FROM sequence_sends ss JOIN sequence_steps st ON st.id = ss.step_id
        WHERE st.sequence_id = q.id AND ss.status = 'sent') AS last_sent
FROM sequences q JOIN brands b ON b.id = q.brand_id
WHERE q.status != 'archived' AND ($1 = 0 OR q.brand_id = $1) AND ($4 OR q.list_id = ANY($5::INT[]))
ORDER BY sent DESC, active DESC, q.name
LIMIT 20`, brandID, r.From, r.To, sc.AllLists, pq.Array(sc.ListIDs)); err != nil {
		return out, err
	}

	// Broadcasts started in the range, newest first; hidden ones left out.
	out.Broadcasts = []BroadcastRow{}
	if err := db.SelectContext(ctx, &out.Broadcasts, `
SELECT c.id, c.name, c.status::TEXT AS status, c.started_at, c.sent,
    (SELECT COUNT(DISTINCT v.subscriber_id) + COUNT(*) FILTER (WHERE v.subscriber_id IS NULL) FROM campaign_views v WHERE v.campaign_id = c.id) AS opens,
    (SELECT COUNT(*) FROM bounces bo WHERE bo.campaign_id = c.id AND bo.type != 'complaint') AS bounces
FROM campaigns c
WHERE c.type != 'sequence' AND c.started_at >= $2 AND c.started_at < $3
    AND NOT ('hidden' = ANY(COALESCE(c.tags, '{}')))
    AND ($1 = 0 OR EXISTS (SELECT 1 FROM campaign_brands cb WHERE cb.campaign_id = c.id AND cb.brand_id = $1))
    AND ($4 OR EXISTS (SELECT 1 FROM campaign_lists cl WHERE cl.campaign_id = c.id AND cl.list_id = ANY($5::INT[])))
ORDER BY c.started_at DESC
LIMIT 10`, brandID, r.From, r.To, sc.AllCampaigns, pq.Array(sc.CampaignListIDs)); err != nil {
		return out, err
	}

	return out, nil
}

type dashCount struct {
	Bucket string `db:"bucket"`
	Kind   string `db:"kind"`
	N      int    `db:"n"`
}

// dashCounts returns the counts in [from, to) per bucket of r (local
// starts, "2006-01-02 15:04") and kind. Hourly counts (sends, opens,
// clicks) are placed by their hour's middle, so in a half-hour time zone
// each UTC hour lands wholly in one local day; a range ending now takes the
// current hour whole. Bounces and complaints are by their campaign's brand
// (unmatched ones only in all brands); new subscribers and unsubscribes
// count each subscriber once per bucket.
func dashCounts(ctx context.Context, db *sqlx.DB, brandID int, from, to time.Time, r DashRange) ([]dashCount, error) {
	hourTo := to
	if !to.Before(time.Now().Add(-time.Minute)) {
		hourTo = to.Add(time.Hour)
	}
	var out []dashCount
	err := db.SelectContext(ctx, &out, `
SELECT TO_CHAR(bucket, 'YYYY-MM-DD HH24:MI') AS bucket, kind, SUM(n)::BIGINT AS n FROM (
    SELECT DATE_TRUNC($4, raw.ts AT TIME ZONE $5) AS bucket, raw.kind, raw.n FROM (
        SELECT hour + INTERVAL '30 minutes' AS ts, kind, sent AS n FROM fork_send_counts
            WHERE hour + INTERVAL '30 minutes' >= $2 AND hour + INTERVAL '30 minutes' < $6 AND ($1 = 0 OR brand_id = $1)
        UNION ALL
        SELECT hour + INTERVAL '30 minutes', kind, n FROM fork_event_counts
            WHERE hour + INTERVAL '30 minutes' >= $2 AND hour + INTERVAL '30 minutes' < $6 AND ($1 = 0 OR brand_id = $1)
        UNION ALL
        SELECT b.created_at, CASE WHEN b.type = 'complaint' THEN 'complaints' ELSE 'bounces' END, 1 FROM bounces b
            WHERE b.created_at >= $2 AND b.created_at < $3
            AND ($1 = 0 OR EXISTS (SELECT 1 FROM campaign_brands cb WHERE cb.campaign_id = b.campaign_id AND cb.brand_id = $1))
    ) raw
    UNION ALL
    SELECT DATE_TRUNC($4, e.created_at AT TIME ZONE $5), e.type::TEXT, COUNT(DISTINCT e.subscriber_id)
        FROM subscriber_events e
        WHERE e.type IN ('subscribed', 'unsubscribed') AND e.created_at >= $2 AND e.created_at < $3
        AND ($1 = 0 OR e.brand_id = $1)
        GROUP BY 1, 2
) x
GROUP BY 1, 2`, brandID, from, to, r.Bucket, r.Loc.String(), hourTo)
	return out, err
}
