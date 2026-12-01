package brands

import (
	"encoding/json"
	"reflect"
	"strings"

	"github.com/knadh/listmonk/models"
)

// sharedFields are a subscriber's fields shared by every brand. They're
// decoded with encoding/json like upstream's c.Bind (keys match
// case-insensitively), so a request can't slip a change past the check
// with "Name" or "STATUS".
type sharedFields struct {
	Name    *string         `json:"name"`
	Email   *string         `json:"email"`
	Status  *string         `json:"status"`
	Attribs *map[string]any `json:"attribs"`
}

// SharedEdit reports what a subscriber update body changes among the shared
// fields: whether any of name, e-mail, attributes or status change, and
// whether it sets the global blocklisted status. An empty name or status
// is no change (upstream keeps the current value). A body that doesn't
// decode returns ok=false; upstream rejects it.
func SharedEdit(body []byte, cur models.Subscriber) (changed, blocklists, ok bool) {
	var in sharedFields
	if err := json.Unmarshal(body, &in); err != nil {
		return false, false, false
	}

	if in.Name != nil && strings.TrimSpace(*in.Name) != "" && strings.TrimSpace(*in.Name) != cur.Name {
		changed = true
	}
	if in.Email != nil && !strings.EqualFold(strings.TrimSpace(*in.Email), cur.Email) {
		changed = true
	}
	if in.Status != nil && *in.Status != "" && *in.Status != cur.Status {
		changed = true
		blocklists = *in.Status == models.SubscriberStatusBlockListed
	}
	if in.Attribs != nil {
		var have map[string]any
		b, _ := json.Marshal(cur.Attribs)
		_ = json.Unmarshal(b, &have)
		got := *in.Attribs
		if !(len(got) == 0 && len(have) == 0) && !reflect.DeepEqual(got, have) {
			changed = true
		}
	}
	return changed, blocklists, true
}
