// Package tags stores brand-scoped subscriber tags. A tag belongs to one
// brand, and a subscriber can only hold a brand's tags while they belong
// to that brand (a subscription to one of its lists). Every add and remove
// writes a subscriber_events row; merging and deleting tags don't.
package tags

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Sources of a tag on a subscriber (the tag_source enum).
const (
	SourceManual   = "manual"
	SourceImport   = "import"
	SourceAPI      = "api"
	SourceForm     = "form"
	SourceRule     = "rule"
	SourceLink     = "link"
	SourceSequence = "sequence"
)

const (
	maxNameLen = 100
	maxDescLen = 2000

	// MaxNames is the most tag names one subscriber change (an API call, an
	// import row) takes; the rest are dropped.
	MaxNames = 50
)

var (
	// ErrNotFound is returned for a tag that doesn't exist (or isn't in
	// the brand asked for).
	ErrNotFound = errors.New("tag not found")

	// ErrExists is returned when a brand already has a tag with the slug.
	ErrExists = errors.New("the brand already has a tag with this name")

	// ErrMixedBrands is returned when merging tags of different brands.
	ErrMixedBrands = errors.New("the tags belong to different brands")

	reColor = regexp.MustCompile(`^#[0-9a-f]{6}$`)
)

// Tag is a brand's subscriber tag.
type Tag struct {
	ID               int       `db:"id" json:"id"`
	BrandID          int       `db:"brand_id" json:"brand_id"`
	BrandName        string    `db:"brand_name" json:"brand_name,omitempty"`
	Name             string    `db:"name" json:"name"`
	Slug             string    `db:"slug" json:"slug"`
	Color            string    `db:"color" json:"color"`
	Description      string    `db:"description" json:"description"`
	PublicAssignable bool      `db:"public_assignable" json:"public_assignable"`
	SubscriberCount  int       `db:"subscriber_count" json:"subscriber_count"`
	CreatedAt        time.Time `db:"created_at" json:"created_at"`
	UpdatedAt        time.Time `db:"updated_at" json:"updated_at"`
}

// FieldError is a validation error on one field.
type FieldError struct {
	Field  string
	Reason string
}

func (e *FieldError) Error() string {
	return fmt.Sprintf("invalid %s: %s", e.Field, e.Reason)
}

// Slug turns a tag name into its slug: lower case letters and digits, with
// runs of anything else turned into one "-". Names are matched by slug, so
// "VIP customer" and "vip-customer" are the same tag.
func Slug(name string) string {
	var (
		b    strings.Builder
		dash bool
	)
	for _, r := range strings.ToLower(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
			continue
		}
		dash = true
	}
	return b.String()
}

// validate normalises a tag for saving and sets its slug.
func validate(t Tag) (Tag, error) {
	t.Name = strings.TrimSpace(t.Name)
	t.Color = strings.ToLower(strings.TrimSpace(t.Color))
	t.Description = strings.TrimSpace(t.Description)
	t.Slug = Slug(t.Name)

	switch {
	case !utf8.ValidString(t.Name) || strings.ContainsRune(t.Name, 0) || !utf8.ValidString(t.Description) || strings.ContainsRune(t.Description, 0):
		return t, &FieldError{"name", "must be valid text"}
	case t.Name == "" || t.Slug == "":
		return t, &FieldError{"name", "must have letters or digits"}
	case strings.ContainsRune(t.Name, '|'):
		// "|" separates tags in imports and exports.
		return t, &FieldError{"name", "can't contain |"}
	case utf8.RuneCountInString(t.Name) > maxNameLen:
		return t, &FieldError{"name", fmt.Sprintf("must be at most %d characters", maxNameLen)}
	case t.Color != "" && !reColor.MatchString(t.Color):
		return t, &FieldError{"color", "must be a colour like #1f6feb"}
	case utf8.RuneCountInString(t.Description) > maxDescLen:
		return t, &FieldError{"description", fmt.Sprintf("must be at most %d characters", maxDescLen)}
	}
	return t, nil
}

// ParseNames splits a tag list ("a|b|c", as in the importer's tags column)
// into names (see CleanNames).
func ParseNames(s string, sep string) []string {
	return CleanNames(strings.Split(s, sep))
}

// CleanNames trims tag names and drops blank, invalid and duplicate ones
// (by slug), keeping at most MaxNames.
func CleanNames(names []string) []string {
	var (
		out  []string
		seen = map[string]bool{}
	)
	for _, n := range names {
		t, err := validate(Tag{Name: n})
		if err != nil || seen[t.Slug] {
			continue
		}
		seen[t.Slug] = true
		out = append(out, t.Name)
		if len(out) == MaxNames {
			break
		}
	}
	return out
}

// FilterSQL adds a subscriber search condition for subscribers holding
// every given tag to an SQL expression (which may be empty). It's built
// from integer IDs only.
func FilterSQL(query string, tagIDs []int) string {
	conds := make([]string, 0, len(tagIDs)+1)
	if query != "" {
		conds = append(conds, "("+query+"\n)") // A trailing -- comment mustn't swallow the ")".
	}
	for _, id := range tagIDs {
		conds = append(conds, fmt.Sprintf("subscribers.id IN (SELECT subscriber_id FROM subscriber_tags WHERE tag_id = %d)", id))
	}
	return strings.Join(conds, " AND ")
}
