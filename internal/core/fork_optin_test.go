package core

import (
	"reflect"
	"testing"
	"time"

	"github.com/knadh/listmonk/internal/throttle"
	"github.com/knadh/listmonk/models"
)

// Fork: a public subscription with list IDs (brand hosts) sends the opt-in
// for those lists only, not every pending list the subscriber has.
func TestSendOptinConfirmationPublicLists(t *testing.T) {
	var got []int
	c := &Core{
		h: &Hooks{SendOptinConfirmation: func(_ models.Subscriber, ids []int) (int, error) {
			got = ids
			return len(ids), nil
		}},
		optinThrottle: throttle.New(time.Minute, 100),
	}
	sub := models.Subscriber{Email: "a@b.test", Lists: []byte(`[
		{"id": 1, "optin": "double", "subscription_status": "unconfirmed"},
		{"id": 2, "optin": "double", "subscription_status": "unconfirmed"},
		{"id": 3, "optin": "double", "subscription_status": "confirmed"},
		{"id": 4, "optin": "single", "subscription_status": "unconfirmed"}]`)}

	cases := []struct {
		name string
		ids  []int
		want []int
	}{
		{"given lists only", []int{2, 3, 4}, []int{2}},
		{"no ids: every pending list (upstream)", nil, []int{1, 2}},
		{"no pending among given", []int{3, 4}, nil},
	}
	for _, tc := range cases {
		got = nil
		c.optinThrottle = throttle.New(time.Minute, 100)
		if _, err := c.sendOptinConfirmation(sub, tc.ids, true); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: sent for %v, want %v", tc.name, got, tc.want)
		}
	}
}
