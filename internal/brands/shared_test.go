package brands

import (
	"testing"

	"github.com/knadh/listmonk/models"
)

func TestSharedEdit(t *testing.T) {
	cur := models.Subscriber{Name: "Ann", Email: "ann@x.test", Status: "enabled", Attribs: models.JSON{"city": "Oslo"}}

	cases := []struct {
		body              string
		changed, blocklst bool
	}{
		{`{"lists": [1, 2]}`, false, false},
		{`{"name": "Ann", "email": "ANN@x.test", "status": "enabled", "attribs": {"city": "Oslo"}}`, false, false},
		{`{"name": "", "status": ""}`, false, false},
		{`{"name": "Bob"}`, true, false},
		{`{"Name": "Bob"}`, true, false},
		{`{"NAME": "Bob"}`, true, false},
		{`{"Email": "bob@x.test"}`, true, false},
		{`{"ATTRIBS": {"city": "Bergen"}}`, true, false},
		{`{"attribs": {}}`, true, false},
		{`{"Status": "blocklisted"}`, true, true},
		{`{"status": "disabled"}`, true, false},
	}
	for _, c := range cases {
		changed, bl, ok := SharedEdit([]byte(c.body), cur)
		if !ok || changed != c.changed || bl != c.blocklst {
			t.Errorf("SharedEdit(%s) = %v %v %v, want %v %v", c.body, changed, bl, ok, c.changed, c.blocklst)
		}
	}
	if _, _, ok := SharedEdit([]byte(`not json`), cur); ok {
		t.Error("bad body: want ok=false")
	}
}
