package brands

import (
	"reflect"
	"testing"
)

func TestRouteSMTP(t *testing.T) {
	servers := []SMTPServer{
		{Name: "email-acme", Host: "smtp.acme.test", Enabled: true, FromAddresses: []string{"News@Acme.test"}},
		{Host: "smtp.beta.test", Enabled: true, FromAddresses: []string{"beta.test"}},
		{Host: "smtp.default.test", Enabled: true},
		{Host: "smtp.off.test", Enabled: false, FromAddresses: []string{"off.test"}},
		{Name: "email-excl", Host: "smtp.excl.test", Enabled: true, ExcludeFromDefault: true, FromAddresses: []string{"excl.test"}},
	}
	defaultPool := []string{"email-acme (smtp.acme.test)", "smtp.beta.test", "smtp.default.test"}

	cases := []struct {
		from    string
		matched bool
		servers []string
	}{
		{"Acme <news@acme.test>", true, []string{"email-acme (smtp.acme.test)"}},
		{"other@acme.test", false, defaultPool},
		{"Beta <hi@BETA.test>", true, []string{"smtp.beta.test"}},
		{"x@off.test", false, defaultPool},
		{"x@excl.test", false, defaultPool},
		{"not an address", false, defaultPool},
	}

	for _, c := range cases {
		got := RouteSMTP(servers, c.from)
		if got.Matched != c.matched || !reflect.DeepEqual(got.Servers, c.servers) {
			t.Errorf("RouteSMTP(%q) = %+v, want matched=%v servers=%v", c.from, got, c.matched, c.servers)
		}
	}
}

func TestRouteSMTPNoFromAddresses(t *testing.T) {
	servers := []SMTPServer{{Host: "a.test", Enabled: true}, {Host: "b.test", Enabled: true}}
	got := RouteSMTP(servers, "x@a.test")
	if got.Matched || !reflect.DeepEqual(got.Servers, []string{"a.test", "b.test"}) {
		t.Errorf("got %+v", got)
	}

	if got := RouteSMTP(nil, "x@a.test"); got.Matched || len(got.Servers) != 0 {
		t.Errorf("no servers: got %+v", got)
	}
}
