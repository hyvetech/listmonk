package brands

import (
	"errors"
	"strings"
)

// bounceAnchor is the start of the WHERE clause of upstream's query-bounces
// (queries/bounces.sql).
const bounceAnchor = "WHERE ($1 = 0 OR bounces.id = $1)"

// ScopeBounceQuery limits upstream's query-bounces to one brand's
// campaigns, given as an extra argument $10. It fails if upstream's query no
// longer has the expected WHERE clause, rather than return an unscoped
// query.
func ScopeBounceQuery(q string) (string, error) {
	if strings.Count(q, bounceAnchor) != 1 {
		return "", errors.New("query-bounces changed upstream: brand scoping can't be applied")
	}
	return strings.Replace(q, bounceAnchor,
		"WHERE bounces.campaign_id IN (SELECT campaign_id FROM campaign_brands WHERE brand_id = $10) AND ($1 = 0 OR bounces.id = $1)", 1), nil
}
