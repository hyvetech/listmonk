// Package reports computes the fork's reports: a sequence's per-step
// funnel, a subscriber's automation history, funnels across stages, and
// the brand's automation map. Everything is read in one brand.
package reports

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// Intervals a report's series can be grouped by.
var Intervals = []string{"hour", "day", "week", "month"}

// ValidInterval returns interval if it's one of Intervals, else "day".
func ValidInterval(interval string) string {
	if slices.Contains(Intervals, interval) {
		return interval
	}
	return "day"
}

// Link is a clicked link and its clicks.
type Link struct {
	URL    string `db:"url" json:"url"`
	Clicks int    `db:"clicks" json:"clicks"`
}

// StepStats are one step's numbers in a date range.
type StepStats struct {
	StepID     int    `db:"id" json:"step_id"`
	Position   int    `db:"position" json:"position"`
	Status     string `db:"status" json:"status"`
	CampaignID int    `db:"campaign_id" json:"campaign_id"`
	Subject    string `db:"subject" json:"subject"`

	Sent    int `json:"sent"`
	Skipped int `json:"skipped"`
	Failed  int `json:"failed"`

	// Opens and clicks are totals; the unique ones count subscribers (only
	// with individual tracking).
	Opens        int `json:"opens"`
	UniqueOpens  int `json:"unique_opens"`
	Clicks       int `json:"clicks"`
	UniqueClicks int `json:"unique_clicks"`

	// Unsubscribes and conversions after this step was the last sent.
	Unsubscribes int `json:"unsubscribes"`
	Conversions  int `json:"conversions"`

	TopLinks []Link `json:"top_links"`
}

// OpenRate is opens (unique if unique) per e-mail sent, as "12.5%".
func (s StepStats) OpenRate(unique bool) string {
	if unique {
		return rate(s.UniqueOpens, s.Sent)
	}
	return rate(s.Opens, s.Sent)
}

// ClickRate is clicks (unique if unique) per e-mail sent.
func (s StepStats) ClickRate(unique bool) string {
	if unique {
		return rate(s.UniqueClicks, s.Sent)
	}
	return rate(s.Clicks, s.Sent)
}

func rate(n, of int) string {
	if of <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(n)/float64(of))
}

// Point is a count in a time bucket.
type Point struct {
	Timestamp time.Time `db:"timestamp" json:"timestamp"`
	Count     int       `db:"count" json:"count"`
}

// Reason is an exit reason and its count.
type Reason struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

// SequenceReport is a sequence's report for a date range.
type SequenceReport struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Interval string    `json:"interval"`

	Entered   int `json:"entered"`
	Completed int `json:"completed"`
	Converted int `json:"converted"`
	Exited    int `json:"exited"`

	Steps []StepStats `json:"steps"`

	// Conversions and unsubscribes before the first step was sent (or
	// recorded before reports credited steps).
	ConversionsNoStep  int `json:"conversions_no_step"`
	UnsubscribesNoStep int `json:"unsubscribes_no_step"`

	Exits []Reason `json:"exits"`

	SentSeries       []Point `json:"sent_series"`
	ConversionSeries []Point `json:"conversion_series"`
}

// Sequence computes sequence seqID's report for [from, to), its series
// grouped by interval. The sequence must be the caller's to see.
func Sequence(ctx context.Context, db *sqlx.DB, seqID int, from, to time.Time, interval string) (SequenceReport, error) {
	interval = ValidInterval(interval)
	out := SequenceReport{From: from, To: to, Interval: interval, Steps: []StepStats{}, Exits: []Reason{}}

	if err := db.SelectContext(ctx, &out.Steps, `SELECT st.id, st.position, st.status::TEXT AS status, st.campaign_id, c.subject
		FROM sequence_steps st JOIN campaigns c ON c.id = st.campaign_id
		WHERE st.sequence_id = $1 ORDER BY st.position`, seqID); err != nil {
		return out, err
	}
	byStep := map[int]*StepStats{}
	byCamp := map[int]*StepStats{}
	stepIDs := make([]int, len(out.Steps))
	campIDs := make([]int, len(out.Steps))
	for i := range out.Steps {
		s := &out.Steps[i]
		s.TopLinks = []Link{}
		byStep[s.StepID], byCamp[s.CampaignID] = s, s
		stepIDs[i], campIDs[i] = s.StepID, s.CampaignID
	}

	// Sends: sent in the range; skipped and failed (for good) recorded in it.
	var sends []struct {
		StepID  int `db:"step_id"`
		Sent    int `db:"sent"`
		Skipped int `db:"skipped"`
		Failed  int `db:"failed"`
	}
	if err := db.SelectContext(ctx, &sends, `SELECT step_id,
		COUNT(*) FILTER (WHERE status = 'sent' AND sent_at >= $2 AND sent_at < $3) AS sent,
		COUNT(*) FILTER (WHERE status = 'skipped' AND created_at >= $2 AND created_at < $3) AS skipped,
		COUNT(*) FILTER (WHERE status = 'failed' AND next_attempt_at IS NULL AND created_at >= $2 AND created_at < $3) AS failed
		FROM sequence_sends WHERE step_id = ANY($1::INT[])
			AND ((sent_at >= $2 AND sent_at < $3) OR (created_at >= $2 AND created_at < $3))
		GROUP BY step_id`, pq.Array(stepIDs), from, to); err != nil {
		return out, err
	}
	for _, r := range sends {
		if s := byStep[r.StepID]; s != nil {
			s.Sent, s.Skipped, s.Failed = r.Sent, r.Skipped, r.Failed
		}
	}

	// Opens and clicks of the step campaigns.
	for _, t := range []struct {
		table          string
		total, uniqueN func(s *StepStats) *int
	}{
		{"campaign_views", func(s *StepStats) *int { return &s.Opens }, func(s *StepStats) *int { return &s.UniqueOpens }},
		{"link_clicks", func(s *StepStats) *int { return &s.Clicks }, func(s *StepStats) *int { return &s.UniqueClicks }},
	} {
		var rows []struct {
			CampaignID int `db:"campaign_id"`
			Total      int `db:"total"`
			Unique     int `db:"uniq"`
		}
		if err := db.SelectContext(ctx, &rows, `SELECT campaign_id, COUNT(*) AS total, COUNT(DISTINCT subscriber_id) AS uniq
			FROM `+t.table+` WHERE campaign_id = ANY($1::INT[]) AND created_at >= $2 AND created_at < $3 GROUP BY campaign_id`,
			pq.Array(campIDs), from, to); err != nil {
			return out, err
		}
		for _, r := range rows {
			if s := byCamp[r.CampaignID]; s != nil {
				*t.total(s), *t.uniqueN(s) = r.Total, r.Unique
			}
		}
	}

	// Top five links per step.
	var links []struct {
		CampaignID int    `db:"campaign_id"`
		URL        string `db:"url"`
		Clicks     int    `db:"clicks"`
	}
	if err := db.SelectContext(ctx, &links, `SELECT campaign_id, url, clicks FROM (
		SELECT lc.campaign_id, l.url, COUNT(*) AS clicks,
			ROW_NUMBER() OVER (PARTITION BY lc.campaign_id ORDER BY COUNT(*) DESC, l.url) AS rn
		FROM link_clicks lc JOIN links l ON l.id = lc.link_id
		WHERE lc.campaign_id = ANY($1::INT[]) AND lc.created_at >= $2 AND lc.created_at < $3
		GROUP BY lc.campaign_id, l.url
	) x WHERE rn <= 5 ORDER BY campaign_id, clicks DESC, url`, pq.Array(campIDs), from, to); err != nil {
		return out, err
	}
	for _, l := range links {
		if s := byCamp[l.CampaignID]; s != nil {
			s.TopLinks = append(s.TopLinks, Link{URL: l.URL, Clicks: l.Clicks})
		}
	}

	// Sequence events in the range.
	var evs []struct {
		Type   string `db:"type"`
		StepID int    `db:"step_id"`
		Reason string `db:"reason"`
		Count  int    `db:"count"`
	}
	if err := db.SelectContext(ctx, &evs, `SELECT type::TEXT AS type, COALESCE((ref->>'step_id')::INT, 0) AS step_id,
		COALESCE(ref->>'reason', '') AS reason, COUNT(*) AS count
		FROM subscriber_events
		WHERE ref->>'sequence_id' = $1::TEXT AND type IN ('sequence_entered', 'sequence_completed', 'sequence_converted', 'sequence_exited')
			AND created_at >= $2 AND created_at < $3
		GROUP BY 1, 2, 3`, seqID, from, to); err != nil {
		return out, err
	}
	exits := map[string]int{}
	for _, e := range evs {
		switch e.Type {
		case "sequence_entered":
			out.Entered += e.Count
		case "sequence_completed":
			out.Completed += e.Count
		case "sequence_converted":
			out.Converted += e.Count
			if s := byStep[e.StepID]; s != nil {
				s.Conversions += e.Count
			} else {
				out.ConversionsNoStep += e.Count
			}
		case "sequence_exited":
			out.Exited += e.Count
			exits[e.Reason] += e.Count
			if e.Reason == "unsubscribed" {
				if s := byStep[e.StepID]; s != nil {
					s.Unsubscribes += e.Count
				} else {
					out.UnsubscribesNoStep += e.Count
				}
			}
		}
	}
	for r, n := range exits {
		out.Exits = append(out.Exits, Reason{Reason: r, Count: n})
	}
	slices.SortFunc(out.Exits, func(a, b Reason) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		if a.Reason < b.Reason {
			return -1
		}
		return 1
	})

	// Series: e-mails sent and conversions per interval.
	if err := db.SelectContext(ctx, &out.SentSeries, `SELECT DATE_TRUNC($4, sent_at) AS timestamp, COUNT(*) AS count
		FROM sequence_sends WHERE step_id = ANY($1::INT[]) AND status = 'sent' AND sent_at >= $2 AND sent_at < $3
		GROUP BY 1 ORDER BY 1`, pq.Array(stepIDs), from, to, interval); err != nil {
		return out, err
	}
	if err := db.SelectContext(ctx, &out.ConversionSeries, `SELECT DATE_TRUNC($4, created_at) AS timestamp, COUNT(*) AS count
		FROM subscriber_events
		WHERE ref->>'sequence_id' = $1::TEXT AND type = 'sequence_converted' AND created_at >= $2 AND created_at < $3
		GROUP BY 1 ORDER BY 1`, seqID, from, to, interval); err != nil {
		return out, err
	}
	if out.SentSeries == nil {
		out.SentSeries = []Point{}
	}
	if out.ConversionSeries == nil {
		out.ConversionSeries = []Point{}
	}
	return out, nil
}
