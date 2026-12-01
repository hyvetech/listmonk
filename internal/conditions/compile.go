package conditions

import (
	"fmt"
	"strings"

	"github.com/lib/pq"
)

// Compiled is a condition compiled to SQL: a boolean expression over the
// subscriber row (`subscribers`, unaliased, as upstream's search queries use it) with placeholders $From.. for Args.
type Compiled struct {
	SQL  string
	Args []any
}

// Compile compiles a validated condition for a brand. Placeholders start
// at $from (so the caller's own parameters come first). Every value is a
// parameter; the SQL text only holds fixed fragments. Every part reads
// only the brand's tags, lists and campaigns.
func Compile(n Node, brandID, from int) (Compiled, error) {
	c := &compiler{from: from}
	c.brand = c.arg(brandID)
	sql, err := c.node(n)
	if err != nil {
		return Compiled{}, err
	}
	return Compiled{SQL: sql, Args: c.args}, nil
}

type compiler struct {
	from  int
	args  []any
	brand string
}

// arg adds a parameter and returns its placeholder.
func (c *compiler) arg(v any) string {
	c.args = append(c.args, v)
	return fmt.Sprintf("$%d", c.from+len(c.args)-1)
}

func (c *compiler) node(n Node) (string, error) {
	switch k := n.kind(); k {
	case "all", "any":
		children, op, empty := n.All, " AND ", "TRUE"
		if k == "any" {
			children, op, empty = n.Any, " OR ", "FALSE"
		}
		if len(children) == 0 {
			return empty, nil
		}
		parts := make([]string, 0, len(children))
		for _, ch := range children {
			s, err := c.node(ch)
			if err != nil {
				return "", err
			}
			parts = append(parts, s)
		}
		return "(" + strings.Join(parts, op) + ")", nil

	case "not":
		s, err := c.node(*n.Not)
		if err != nil {
			return "", err
		}
		return "(NOT " + s + ")", nil
	}
	return c.leaf(n)
}

func (c *compiler) leaf(n Node) (string, error) {
	switch n.Type {
	case HasTag, LacksTag:
		s := fmt.Sprintf(`EXISTS (SELECT 1 FROM subscriber_tags st JOIN tags t ON t.id = st.tag_id
    WHERE st.subscriber_id = subscribers.id AND st.tag_id = %s AND t.brand_id = %s)`, c.arg(n.TagID), c.brand)
		return negateIf(n.Type == LacksTag, s), nil

	case OnList, NotOnList:
		s := fmt.Sprintf(`EXISTS (SELECT 1 FROM subscriber_lists sl JOIN lists l ON l.id = sl.list_id
    WHERE sl.subscriber_id = subscribers.id AND sl.list_id = %s AND l.brand_id = %s AND `+receives+`)`, c.arg(n.ListID), c.brand)
		return negateIf(n.Type == NotOnList, s), nil

	case Attribute:
		return c.attribute(n)

	case Clicked, NotClicked:
		var b strings.Builder
		fmt.Fprintf(&b, `EXISTS (SELECT 1 FROM link_clicks lc JOIN campaign_brands cb ON cb.campaign_id = lc.campaign_id AND cb.brand_id = %s`, c.brand)
		if n.URL != "" {
			fmt.Fprintf(&b, ` JOIN links lk ON lk.id = lc.link_id AND lk.url = %s`, c.arg(n.URL))
		}
		b.WriteString(` WHERE lc.subscriber_id = subscribers.id`)
		if n.CampaignID != 0 {
			fmt.Fprintf(&b, ` AND lc.campaign_id = %s`, c.arg(n.CampaignID))
		}
		if n.LinkID != 0 {
			fmt.Fprintf(&b, ` AND lc.link_id = %s`, c.arg(n.LinkID))
		}
		if n.WithinDays != 0 {
			fmt.Fprintf(&b, ` AND lc.created_at >= NOW() - MAKE_INTERVAL(days => %s)`, c.arg(n.WithinDays))
		}
		b.WriteString(`)`)
		return negateIf(n.Type == NotClicked, b.String()), nil

	case Opened, NotOpened:
		var b strings.Builder
		fmt.Fprintf(&b, `EXISTS (SELECT 1 FROM campaign_views cv JOIN campaign_brands cb ON cb.campaign_id = cv.campaign_id AND cb.brand_id = %s WHERE cv.subscriber_id = subscribers.id`, c.brand)
		if n.CampaignID != 0 {
			fmt.Fprintf(&b, ` AND cv.campaign_id = %s`, c.arg(n.CampaignID))
		}
		if n.WithinDays != 0 {
			fmt.Fprintf(&b, ` AND cv.created_at >= NOW() - MAKE_INTERVAL(days => %s)`, c.arg(n.WithinDays))
		}
		b.WriteString(`)`)
		return negateIf(n.Type == NotOpened, b.String()), nil

	case InSequence, CompletedSequence, ConvertedInSequence:
		// Any enrollment of the subscriber in the brand's sequence: a
		// current one (active or paused), or one that ever completed or
		// converted (a later re-entry doesn't undo that).
		cond := map[string]string{
			InSequence:          "e.status IN ('active', 'paused')",
			CompletedSequence:   "e.completed_at IS NOT NULL",
			ConvertedInSequence: "e.converted_at IS NOT NULL",
		}[n.Type]
		return fmt.Sprintf(`EXISTS (SELECT 1 FROM sequence_enrollments e JOIN sequences sq ON sq.id = e.sequence_id
    WHERE e.subscriber_id = subscribers.id AND e.sequence_id = %s AND sq.brand_id = %s AND %s)`,
			c.arg(n.SequenceID), c.brand, cond), nil

	case SubscribedFor:
		// The earliest creation time of the subscriber's subscriptions that
		// campaigns reach, to the brand's lists (or to one list). A
		// subscription row that was unsubscribed and resubscribed keeps
		// its first creation time.
		list := ""
		if n.ListID != 0 {
			list = " AND sl.list_id = " + c.arg(n.ListID)
		}
		cmp := "<="
		if n.Op == OpLess {
			cmp = ">"
		}
		return fmt.Sprintf(`COALESCE((SELECT MIN(sl.created_at) FROM subscriber_lists sl JOIN lists l ON l.id = sl.list_id
    WHERE sl.subscriber_id = subscribers.id AND l.brand_id = %s AND `+receives+`%s) %s NOW() - MAKE_INTERVAL(days => %s), FALSE)`,
			c.brand, list, cmp, c.arg(n.Days)), nil
	}
	return "", fmt.Errorf("%w: can't compile %q", ErrInvalid, n.Type)
}

func (c *compiler) attribute(n Node) (string, error) {
	path, err := keyPath(n.Key)
	if err != nil {
		return "", err
	}
	p := c.arg(pq.StringArray(path)) + "::TEXT[]"
	text := "(subscribers.attribs #>> " + p + ")"
	isNum := "JSONB_TYPEOF(subscribers.attribs #> " + p + ") = 'number'"

	switch n.Op {
	case OpExists:
		return "(subscribers.attribs #> " + p + " IS NOT NULL)", nil
	case OpNotExists:
		return "(subscribers.attribs #> " + p + " IS NULL)", nil
	}

	v, num, err := attrValue(n.Value)
	if err != nil {
		return "", err
	}

	// numCmp compares a numeric attribute; anything that isn't a JSON
	// number never matches (and is never cast).
	numCmp := func(op string) string {
		return fmt.Sprintf("(CASE WHEN %s THEN %s::NUMERIC %s %s::NUMERIC ELSE FALSE END)", isNum, text, op, c.arg(v))
	}

	switch n.Op {
	case OpEq, OpNeq:
		eq := ""
		if num {
			eq = numCmp("=")
		} else {
			eq = fmt.Sprintf("COALESCE(%s = %s, FALSE)", text, c.arg(v))
		}
		return negateIf(n.Op == OpNeq, eq), nil
	case OpContains, OpNotContain:
		s := fmt.Sprintf("COALESCE(%s ILIKE %s, FALSE)", text, c.arg("%"+escapeLike(v)+"%"))
		return negateIf(n.Op == OpNotContain, s), nil
	case OpStartsWith:
		return fmt.Sprintf("COALESCE(%s ILIKE %s, FALSE)", text, c.arg(escapeLike(v)+"%")), nil
	case OpGt:
		return numCmp(">"), nil
	case OpGte:
		return numCmp(">="), nil
	case OpLt:
		return numCmp("<"), nil
	case OpLte:
		return numCmp("<="), nil
	}
	return "", fmt.Errorf("%w: unknown attribute operator %q", ErrInvalid, n.Op)
}

// receives is the condition on a subscription (sl, list l) under which
// campaigns reach the subscriber, as upstream sends them: confirmed, or
// unconfirmed on a single opt-in list.
const receives = "(sl.status = 'confirmed' OR (sl.status = 'unconfirmed' AND l.optin = 'single'))"

func negateIf(neg bool, s string) string {
	if neg {
		return "(NOT " + s + ")"
	}
	return s
}

// escapeLike escapes LIKE wildcards (the default escape character is \).
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
