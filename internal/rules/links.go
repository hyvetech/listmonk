package rules

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"
)

// Link actions: rules made from the campaign editor, fired by a click on
// one tracked link of one campaign (or step). Clicks are matched by URL,
// as written in the e-mail: upstream only records a link the first time
// the e-mail is sent, so a step not sent yet has no link to point at.

var (
	// {{ TrackLink "url" }} and {{ TrackLink "url" . }}.
	reTrackTag = regexp.MustCompile(`{{\s*TrackLink\s+"([^"]+)"`)
	// The url@TrackLink shorthand, as upstream matches it (models/common.go).
	reTrackShort = regexp.MustCompile(`(https?://(?:[A-Za-z0-9_\-.~!#$&'()*+,/:;=?@\[\]%]|[^\x00-\x9F\p{Z}])*)@TrackLink`)
)

// TrackedURLs returns the distinct tracked URLs in e-mail bodies, in order
// of appearance. URLs with template tags differ per recipient, so no
// single URL matches their clicks; they're left out.
func TrackedURLs(bodies ...string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, b := range bodies {
		var found []string
		for _, m := range reTrackTag.FindAllStringSubmatchIndex(b, -1) {
			found = append(found, b[m[2]:m[3]])
		}
		for _, m := range reTrackShort.FindAllStringSubmatchIndex(b, -1) {
			found = append(found, b[m[2]:m[3]])
		}
		for _, u := range found {
			if seen[u] || strings.Contains(u, "{{") || len(u) > maxURLLen {
				continue
			}
			seen[u] = true
			out = append(out, u)
		}
	}
	return out
}

// CampaignLinks returns a campaign's brand and the tracked URLs in its
// body and plain-text body. ErrNotFound for a missing campaign.
func (s *Store) CampaignLinks(id int) (int, []string, error) {
	var c struct {
		BrandID int    `db:"brand_id"`
		Body    string `db:"body"`
		AltBody string `db:"altbody"`
	}
	if err := s.db.Get(&c, `SELECT COALESCE(cb.brand_id, 0) AS brand_id, c.body, COALESCE(c.altbody, '') AS altbody
		FROM campaigns c LEFT JOIN campaign_brands cb ON cb.campaign_id = c.id WHERE c.id = $1`, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil, ErrNotFound
		}
		return 0, nil, err
	}
	return c.BrandID, TrackedURLs(c.Body, c.AltBody), nil
}
