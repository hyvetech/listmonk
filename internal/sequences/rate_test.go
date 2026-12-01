package sequences

import "testing"

func TestRates(t *testing.T) {
	s := Stats{Sent: 8, Views: 3, Clicks: 0, Enrolled: 0, Converted: 0}
	if s.OpenRate() != "37.5%" || s.ClickRate() != "0.0%" || s.ConversionRate() != "—" {
		t.Errorf("rates %s %s %s", s.OpenRate(), s.ClickRate(), s.ConversionRate())
	}
	if (Stats{}).OpenRate() != "—" {
		t.Error("no sends should read —")
	}
}
