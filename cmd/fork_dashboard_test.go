package main

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/knadh/listmonk/internal/i18n"
	"github.com/knadh/listmonk/internal/reports"
)

func TestDashTiles(t *testing.T) {
	b, err := os.ReadFile("../i18n/fork/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	m["_.code"], m["_.name"] = "en", "English"
	b, _ = json.Marshal(m)
	in, err := i18n.New(b)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	d := forkDashboard{}
	d.Range = reports.ParseDashRange("7d", "", "", time.UTC, now, time.Time{})
	d.Totals = reports.Totals{Broadcast: 900, Sequence: 100, Bounces: 30, Complaints: 1, UniqueOpens: 250, Subscribed: 12, Unsubscribed: 2}
	d.Prev = reports.Totals{Broadcast: 400, Sequence: 100, Bounces: 5, UniqueOpens: 150, Subscribed: 5, Unsubscribed: 5}

	got := map[string]dashTile{}
	for _, tl := range dashTiles(d, in) {
		got[tl.ID] = tl
	}
	for id, want := range map[string]dashTile{
		"sent":      {Value: "1,000", Sub: "900 broadcast · 100 seq", Delta: "▲ 100%", Trend: "good"},
		"delivered": {Value: "97.0%", Delta: "▼ 2.0 pts", Trend: "bad"},
		"bounces":   {Value: "3.0%", Sub: "Complaints 0.10%", Delta: "▲ 2.0 pts", Trend: "bad", Level: "bad"},
		"opens":     {Value: "25.0%", Delta: "▼ 5.0 pts", Trend: "bad"},
		"growth":    {Value: "+10", Sub: "+12 new · 2 unsubscribed", Delta: "▲ 10", Trend: "good"},
	} {
		g := got[id]
		if g.Value != want.Value || g.Delta != want.Delta || g.Trend != want.Trend || g.Level != want.Level || (want.Sub != "" && g.Sub != want.Sub) {
			t.Errorf("%s = %+v, want %+v", id, g, want)
		}
	}

	// All time has nothing to compare with; nothing sent shows dashes.
	d.Range = reports.ParseDashRange("all", "", "", time.UTC, now, time.Time{})
	d.Totals = reports.Totals{}
	for _, tl := range dashTiles(d, in) {
		if tl.Delta != "" {
			t.Errorf("%s delta %q for all time", tl.ID, tl.Delta)
		}
		if (tl.ID == "delivered" || tl.ID == "opens") && tl.Value != "—" {
			t.Errorf("%s = %q with nothing sent", tl.ID, tl.Value)
		}
	}
}
