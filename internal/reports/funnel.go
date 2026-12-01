package reports

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// Funnel reports: a path of stages (subscribed to a list, entered,
// completed or converted in a sequence, tag added, clicked a campaign or
// step), and how many of a brand's subscribers reached each, in order:
// the first stage in the date range, each later one at or after the one
// before (up to now). The list stage uses the subscription's own date (so
// it includes history from before the event log); the others use the
// event log.

// Stage types.
const (
	StageList      = "list"
	StageEntered   = "sequence_entered"
	StageCompleted = "sequence_completed"
	StageConverted = "sequence_converted"
	StageTag       = "tag"
	StageClicked   = "clicked"
)

// StageTypes are the stage types, in display order.
var StageTypes = []string{StageList, StageEntered, StageCompleted, StageConverted, StageTag, StageClicked}

// Stage limits.
const (
	MinStages = 2
	MaxStages = 6
)

// ErrStages is returned for a path that can't be read.
var ErrStages = errors.New("invalid funnel stages")

// Stage is one stage of a funnel: a type and its object's ID.
type Stage struct {
	Type string `json:"type"`
	ID   int    `json:"id"`
}

// ParseStages reads a path written "type:id,type:id,...".
func ParseStages(s string) ([]Stage, error) {
	parts := strings.Split(strings.TrimSpace(s), ",")
	if len(parts) < MinStages || len(parts) > MaxStages {
		return nil, fmt.Errorf("%w: %d to %d stages", ErrStages, MinStages, MaxStages)
	}
	out := make([]Stage, 0, len(parts))
	for _, p := range parts {
		typ, idStr, ok := strings.Cut(strings.TrimSpace(p), ":")
		id, err := strconv.Atoi(idStr)
		if !ok || err != nil || id < 1 || id > math.MaxInt32 || !validStage(typ) {
			return nil, fmt.Errorf("%w: %q", ErrStages, p)
		}
		out = append(out, Stage{Type: typ, ID: id})
	}
	return out, nil
}

// FormatStages writes a path as ParseStages reads it.
func FormatStages(st []Stage) string {
	parts := make([]string, len(st))
	for i, s := range st {
		parts[i] = s.Type + ":" + strconv.Itoa(s.ID)
	}
	return strings.Join(parts, ",")
}

func validStage(t string) bool {
	for _, x := range StageTypes {
		if x == t {
			return true
		}
	}
	return false
}

// stageSource is SQL for (subscriber_id, t) rows of a stage in brand $1,
// its object being parameter p.
func stageSource(s Stage, p string) string {
	switch s.Type {
	case StageList:
		return `SELECT sl.subscriber_id, sl.created_at AS t FROM subscriber_lists sl
			JOIN lists l ON l.id = sl.list_id AND l.brand_id = $1 WHERE sl.list_id = ` + p
	case StageTag:
		return `SELECT subscriber_id, created_at AS t FROM subscriber_events
			WHERE brand_id = $1 AND type = 'tag_added' AND ref->>'tag_id' = ` + p + `::TEXT`
	case StageClicked:
		return `SELECT subscriber_id, created_at AS t FROM subscriber_events
			WHERE brand_id = $1 AND type = 'link_clicked' AND ref->>'campaign_id' = ` + p + `::TEXT`
	default: // sequence_entered, sequence_completed, sequence_converted
		return `SELECT subscriber_id, created_at AS t FROM subscriber_events
			WHERE brand_id = $1 AND type = '` + s.Type + `' AND ref->>'sequence_id' = ` + p + `::TEXT`
	}
}

// StageResult is a stage's numbers.
type StageResult struct {
	Stage
	Count int `json:"count"`

	// Of the previous stage and of the first (0 to 1; the first is 1).
	FromPrevious float64 `json:"from_previous"`
	FromFirst    float64 `json:"from_first"`

	// The median time from the previous stage (0 for the first).
	MedianSeconds float64 `json:"median_seconds"`
}

// Funnel counts brand brandID's subscribers through the stages, the first
// stage in [from, to). With subLists (not nil), only subscribers on those
// lists count (a user limited to some lists). Stage objects must be the
// brand's (the caller validates them).
func Funnel(ctx context.Context, db *sqlx.DB, brandID int, stages []Stage, from, to time.Time, subLists []int) ([]StageResult, error) {
	if len(stages) < MinStages || len(stages) > MaxStages {
		return nil, ErrStages
	}
	for _, s := range stages {
		// The type is written into the SQL: only known ones.
		if !validStage(s.Type) {
			return nil, fmt.Errorf("%w: %q", ErrStages, s.Type)
		}
	}
	// Each stage is a CTE of its subscribers and when they reached it: the
	// first time in the range for the first stage, else the first time at
	// or after the previous stage.
	args := []any{brandID, from, to, pq.Array(subLists)}
	var ctes, sel []string
	for i, s := range stages {
		args = append(args, s.ID)
		src := stageSource(s, fmt.Sprintf("$%d::INT", len(args)))
		if i == 0 {
			ctes = append(ctes, fmt.Sprintf(`s0 AS (SELECT subscriber_id, MIN(t) AS t FROM (%s) x
				WHERE t >= $2 AND t < $3 AND ($4::INT[] IS NULL OR EXISTS (
					SELECT 1 FROM subscriber_lists sl WHERE sl.subscriber_id = x.subscriber_id AND sl.list_id = ANY($4::INT[])))
				GROUP BY subscriber_id)`, src))
			sel = append(sel, `(SELECT COUNT(*) FROM s0) AS c0, 0::FLOAT8 AS m0`)
			continue
		}
		ctes = append(ctes, fmt.Sprintf(`s%d AS (SELECT p.subscriber_id, MIN(x.t) AS t, MIN(p.t) AS prev
			FROM s%d p JOIN (%s) x ON x.subscriber_id = p.subscriber_id AND x.t >= p.t
			GROUP BY p.subscriber_id)`, i, i-1, src))
		sel = append(sel, fmt.Sprintf(`(SELECT COUNT(*) FROM s%d) AS c%d,
			COALESCE((SELECT PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM t - prev)) FROM s%d), 0)::FLOAT8 AS m%d`, i, i, i, i))
	}
	q := "WITH " + strings.Join(ctes, ",\n") + "\nSELECT " + strings.Join(sel, ", ")

	row := db.QueryRowxContext(ctx, q, args...)
	vals := make([]any, 0, 2*len(stages))
	counts := make([]int, len(stages))
	medians := make([]float64, len(stages))
	for i := range stages {
		vals = append(vals, &counts[i], &medians[i])
	}
	if err := row.Scan(vals...); err != nil {
		return nil, err
	}

	out := make([]StageResult, len(stages))
	for i, s := range stages {
		r := StageResult{Stage: s, Count: counts[i], MedianSeconds: medians[i], FromPrevious: 1, FromFirst: 1}
		if i > 0 {
			r.FromPrevious = ratio(counts[i], counts[i-1])
			r.FromFirst = ratio(counts[i], counts[0])
		}
		out[i] = r
	}
	return out, nil
}

func ratio(n, of int) float64 {
	if of == 0 {
		return 0
	}
	return float64(n) / float64(of)
}

// StageLists returns the brand's lists a path depends on (the list
// stages', and the lists of its sequences and campaigns), for the user's
// list permissions.
func StageLists(ctx context.Context, db *sqlx.DB, brandID int, stages []Stage) ([]int, error) {
	var lists, seqs, camps []int
	for _, s := range stages {
		switch s.Type {
		case StageList:
			lists = append(lists, s.ID)
		case StageClicked:
			camps = append(camps, s.ID)
		case StageEntered, StageCompleted, StageConverted:
			seqs = append(seqs, s.ID)
		}
	}
	out := []int{}
	err := db.SelectContext(ctx, &out, `
SELECT id FROM lists WHERE id = ANY($2::INT[]) AND brand_id = $1
UNION SELECT list_id FROM sequences WHERE id = ANY($3::INT[]) AND brand_id = $1
UNION SELECT cl.list_id FROM campaign_lists cl
    JOIN campaign_brands cb ON cb.campaign_id = cl.campaign_id AND cb.brand_id = $1
    JOIN lists l ON l.id = cl.list_id AND l.brand_id = $1
    WHERE cl.campaign_id = ANY($4::INT[])
ORDER BY 1`, brandID, pq.Array(lists), pq.Array(seqs), pq.Array(camps))
	return out, err
}
