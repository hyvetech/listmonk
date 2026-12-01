package brands

import "testing"

func TestAllowsFrom(t *testing.T) {
	b := Brand{FromAddresses: []string{"Beta <hi@beta.test>", "news@beta.test"}}
	cases := map[string]bool{
		"Beta <hi@beta.test>":           true,
		"Someone Else <HI@Beta.test>":   true,
		"news@beta.test":                true,
		"  news@beta.test ":             true,
		"other@beta.test":               false,
		"Beta <hi@alpha.test>":          false,
		"{{ .Subscriber.Email }}":       false,
		"":                              false,
		"hi@beta.test, evil@alpha.test": false,
	}
	for from, want := range cases {
		if got := b.AllowsFrom(from); got != want {
			t.Errorf("AllowsFrom(%q) = %v, want %v", from, got, want)
		}
	}
	if (Brand{}).AllowsFrom("hi@beta.test") {
		t.Error("a brand without From addresses allows nothing")
	}
}
