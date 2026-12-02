package main

import (
	"encoding/json"
	"testing"

	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
)

func TestForkOIDCRedirectURL(t *testing.T) {
	cases := []struct {
		name, root, admin, set, want string
	}{
		{"no admin URL, unset", "https://mail.a.test", "", "", "https://mail.a.test/auth/oidc"},
		{"admin URL, unset", "https://mail.a.test", "https://admin.test", "", "https://admin.test/auth/oidc"},
		{"admin URL, upstream's root default", "https://mail.a.test", "https://admin.test", "https://mail.a.test/auth/oidc", "https://admin.test/auth/oidc"},
		{"admin URL, set by hand", "https://mail.a.test", "https://admin.test", "https://sso.test/cb", "https://sso.test/cb"},
		{"no admin URL, root default", "https://mail.a.test/", "", "https://mail.a.test/auth/oidc", "https://mail.a.test/auth/oidc"},
	}
	for _, c := range cases {
		ko := koanf.New(".")
		if err := ko.Load(confmap.Provider(map[string]any{
			"app.root_url":               c.root,
			"app.admin_url":              c.admin,
			"security.oidc.redirect_url": c.set,
		}, "."), nil); err != nil {
			t.Fatal(err)
		}
		if got := forkOIDCRedirectURL(ko); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestForkSettingValue(t *testing.T) {
	for _, c := range []struct {
		key, in, want string
		err           bool
	}{
		{key: "automation.enabled", in: `false`, want: `false`},
		{key: "automation.enabled", in: `"yes"`, err: true},
		{key: "automation.interval", in: `"45s"`, want: `"45s"`},
		{key: "automation.interval", in: `"500ms"`, err: true},
		{key: "automation.interval", in: `"soon"`, err: true},
		{key: "automation.interval", in: `30`, err: true},
		{key: "automation.batch_size", in: `500`, want: `500`},
		{key: "automation.batch_size", in: `0`, err: true},
		{key: "automation.max_rule_actions_per_hour", in: `1.5`, err: true},
		{key: "automation.max_rule_actions_per_hour", in: `5`, want: `5`},
		{key: "app.root_url", in: `"x"`},
	} {
		got, err := forkSettingValue(c.key, json.RawMessage(c.in))
		if (err != nil) != c.err || string(got) != c.want {
			t.Errorf("%s = %s: got %s, %v", c.key, c.in, got, err)
		}
	}
}
