package reports_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/brands"
	"github.com/knadh/listmonk/internal/forktest"
	"github.com/knadh/listmonk/internal/reports"
	"github.com/knadh/listmonk/internal/rules"
)

// fixture: brand A (list 101, sequence 7 with steps 71 (campaign 801) and
// 72 (campaign 802)), brand B (list 201); subscribers 1-4 on 101, 4 also on
// 201.
func fixture(t *testing.T) (*sqlx.DB, int, int) {
	t.Helper()
	db := forktest.NewDB(t, true)
	st, err := brands.NewStore(db)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := st.All()
	a := all[0].ID
	b, err := st.Create(brands.Brand{Name: "Beta", RootURL: "https://mail.beta.test"})
	if err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO lists (id, uuid, name, type, optin, brand_id) VALUES
		(101, GEN_RANDOM_UUID(), 'A', 'public', 'single', $1), (201, GEN_RANDOM_UUID(), 'B', 'public', 'single', $2)`, a, b.ID)
	forktest.MustExec(t, db, `INSERT INTO subscribers (id, uuid, email, name, status) VALUES
		(1, GEN_RANDOM_UUID(), 'one@x.test', 'One', 'enabled'), (2, GEN_RANDOM_UUID(), 'two@x.test', 'Two', 'enabled'),
		(3, GEN_RANDOM_UUID(), 'three@x.test', 'Three', 'enabled'), (4, GEN_RANDOM_UUID(), 'four@x.test', 'Four', 'enabled')`)
	forktest.MustExec(t, db, `INSERT INTO subscriber_lists (subscriber_id, list_id, status) VALUES
		(1, 101, 'confirmed'), (2, 101, 'confirmed'), (3, 101, 'confirmed'), (4, 101, 'confirmed'), (4, 201, 'confirmed')`)
	forktest.MustExec(t, db, `INSERT INTO campaigns (id, uuid, name, subject, from_email, body, messenger, type) VALUES
		(801, GEN_RANDOM_UUID(), 'S1', 'Welcome', 'a@a.test', 'x', 'email', 'sequence'),
		(802, GEN_RANDOM_UUID(), 'S2', 'Offer', 'a@a.test', 'x', 'email', 'sequence')`)
	forktest.MustExec(t, db, `INSERT INTO sequences (id, brand_id, list_id, name, status) VALUES (7, $1, 101, 'Welcome', 'active')`, a)
	forktest.MustExec(t, db, `INSERT INTO sequence_steps (id, sequence_id, position, campaign_id) VALUES (71, 7, 1, 801), (72, 7, 2, 802)`)
	return db, a, b.ID
}

func TestSequenceReport(t *testing.T) {
	db, a, _ := fixture(t)
	old := "NOW() - INTERVAL '60 days'"
	// Enrollments: 1 and 2 got both steps, 3 only the first, 4 the first
	// long ago (outside the range).
	forktest.MustExec(t, db, `INSERT INTO sequence_enrollments (id, sequence_id, subscriber_id, last_position_sent, status) VALUES
		(1, 7, 1, 2, 'completed'), (2, 7, 2, 2, 'converted'), (3, 7, 3, 1, 'stopped'), (4, 7, 4, 1, 'active')`)
	forktest.MustExec(t, db, `INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status, sent_at, created_at) VALUES
		(1, 71, 1, 801, 'sent', NOW(), NOW()), (1, 72, 1, 802, 'sent', NOW(), NOW()),
		(2, 71, 2, 801, 'sent', NOW(), NOW()), (2, 72, 2, 802, 'skipped', NULL, NOW()),
		(3, 71, 3, 801, 'sent', NOW(), NOW()),
		(4, 71, 4, 801, 'sent', `+old+`, `+old+`)`)
	// Opens: 801 by 1 (twice) and 2; clicks: 801 by 1 on two links, 3 on one.
	forktest.MustExec(t, db, `INSERT INTO links (id, uuid, url) VALUES (1, GEN_RANDOM_UUID(), 'https://a.test/1'), (2, GEN_RANDOM_UUID(), 'https://a.test/2');
		INSERT INTO campaign_views (campaign_id, subscriber_id) VALUES (801, 1), (801, 1), (801, 2);
		INSERT INTO link_clicks (campaign_id, link_id, subscriber_id) VALUES (801, 1, 1), (801, 2, 1), (801, 1, 3);
		INSERT INTO campaign_views (campaign_id, subscriber_id, created_at) VALUES (801, 4, `+old+`)`)
	// Events: conversion of 2 after step 1; 3 unsubscribed after step 1;
	// an exit without a step (an old event).
	forktest.MustExec(t, db, `INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref) VALUES
		($1, 1, 'sequence_entered', '{"sequence_id": 7}'), ($1, 2, 'sequence_entered', '{"sequence_id": 7}'),
		($1, 3, 'sequence_entered', '{"sequence_id": 7}'), ($1, 1, 'sequence_completed', '{"sequence_id": 7}'),
		($1, 2, 'sequence_converted', '{"sequence_id": 7, "step_id": 71}'),
		($1, 3, 'sequence_exited', '{"sequence_id": 7, "reason": "unsubscribed", "step_id": 71}'),
		($1, 4, 'sequence_exited', '{"sequence_id": 7, "reason": "manual"}'),
		($1, 4, 'sequence_entered', '{"sequence_id": 8}')`, a)

	to := time.Now().Add(time.Minute)
	r, err := reports.Sequence(context.Background(), db, 7, to.AddDate(0, 0, -30), to, "nope")
	if err != nil {
		t.Fatal(err)
	}
	if r.Interval != "day" || r.Entered != 3 || r.Completed != 1 || r.Converted != 1 || r.Exited != 2 {
		t.Fatalf("summary: %+v", r)
	}
	s1, s2 := r.Steps[0], r.Steps[1]
	if s1.Sent != 3 || s1.Opens != 3 || s1.UniqueOpens != 2 || s1.Clicks != 3 || s1.UniqueClicks != 2 ||
		s1.Conversions != 1 || s1.Unsubscribes != 1 {
		t.Fatalf("step 1: %+v", s1)
	}
	if s1.OpenRate(true) != "66.7%" || s1.ClickRate(false) != "100.0%" {
		t.Fatalf("rates: %s %s", s1.OpenRate(true), s1.ClickRate(false))
	}
	if !reflect.DeepEqual(s1.TopLinks, []reports.Link{{URL: "https://a.test/1", Clicks: 2}, {URL: "https://a.test/2", Clicks: 1}}) {
		t.Fatalf("top links: %+v", s1.TopLinks)
	}
	if s2.Sent != 1 || s2.Skipped != 1 || s2.Opens != 0 || len(s2.TopLinks) != 0 {
		t.Fatalf("step 2: %+v", s2)
	}
	if !reflect.DeepEqual(r.Exits, []reports.Reason{{Reason: "manual", Count: 1}, {Reason: "unsubscribed", Count: 1}}) {
		t.Fatalf("exits: %+v", r.Exits)
	}
	if len(r.SentSeries) != 1 || r.SentSeries[0].Count != 4 || len(r.ConversionSeries) != 1 {
		t.Fatalf("series: %+v %+v", r.SentSeries, r.ConversionSeries)
	}
}

func TestSubscriberAutomation(t *testing.T) {
	db, a, b := fixture(t)
	forktest.MustExec(t, db, `INSERT INTO sequence_enrollments (id, sequence_id, subscriber_id, last_position_sent, status) VALUES (1, 7, 4, 1, 'active')`)
	forktest.MustExec(t, db, `INSERT INTO sequence_sends (enrollment_id, step_id, subscriber_id, campaign_id, status, sent_at) VALUES
		(1, 71, 4, 801, 'sent', NOW())`)
	forktest.MustExec(t, db, `INSERT INTO links (id, uuid, url) VALUES (1, GEN_RANDOM_UUID(), 'https://a.test/1');
		INSERT INTO link_clicks (campaign_id, link_id, subscriber_id) VALUES (801, 1, 4)`)
	forktest.MustExec(t, db, `INSERT INTO rules (id, brand_id, name, trigger_type, actions) VALUES
		(1, $1, 'A rule', 'tag_added', '[]'), (2, $2, 'B rule', 'tag_added', '[]')`, a, b)
	var ev []int64
	if err := db.Select(&ev, `INSERT INTO subscriber_events (brand_id, subscriber_id, type) VALUES ($1, 4, 'tag_added'), ($2, 4, 'tag_added')
		RETURNING id`, a, b); err != nil {
		t.Fatal(err)
	}
	forktest.MustExec(t, db, `INSERT INTO rule_runs (rule_id, event_id, brand_id, subscriber_id, status, actions) VALUES
		(1, $3, $1, 4, 'done', 1), (2, $4, $2, 4, 'done', 1)`, a, b, ev[0], ev[1])

	got, err := reports.Subscriber(context.Background(), db, a, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Enrollments) != 1 || got.Enrollments[0].SequenceName != "Welcome" || len(got.Enrollments[0].Sends) != 1 {
		t.Fatalf("enrollments: %+v", got.Enrollments)
	}
	if s := got.Enrollments[0].Sends[0]; s.Subject != "Welcome" || s.Opened || !s.Clicked {
		t.Fatalf("send: %+v", s)
	}
	if len(got.RuleRuns) != 1 || got.RuleRuns[0].RuleName != "A rule" {
		t.Fatalf("rule runs: %+v", got.RuleRuns)
	}

	// Brand B sees none of brand A's sequences, only its own rule run.
	got, err = reports.Subscriber(context.Background(), db, b, 4)
	if err != nil || len(got.Enrollments) != 0 || len(got.RuleRuns) != 1 || got.RuleRuns[0].RuleName != "B rule" {
		t.Fatalf("brand B: %+v %v", got, err)
	}
}

func TestParseStages(t *testing.T) {
	st, err := reports.ParseStages(" list:101, tag:3 ,sequence_converted:7")
	if err != nil || !reflect.DeepEqual(st, []reports.Stage{{"list", 101}, {"tag", 3}, {"sequence_converted", 7}}) {
		t.Fatalf("%v %v", st, err)
	}
	if reports.FormatStages(st) != "list:101,tag:3,sequence_converted:7" {
		t.Fatal(reports.FormatStages(st))
	}
	for _, bad := range []string{"", "list:1", "list:99999999999,tag:1", "list:1,nope:2", "list:x,tag:1", "list:0,tag:1", "tag:1,tag:2,tag:3,tag:4,tag:5,tag:6,tag:7", "list:1,tag"} {
		if _, err := reports.ParseStages(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestFunnel(t *testing.T) {
	db, a, b := fixture(t)
	ctx := context.Background()
	forktest.MustExec(t, db, `INSERT INTO tags (id, brand_id, name, slug) VALUES (3, $1, 'Hot', 'hot'), (4, $2, 'B', 'b')`, a, b)
	// All four subscribed to list 101 now. Entered sequence 7: 1, 2, 3
	// (3 entered an hour before subscribing: out of order). Tag 3: 1 (after
	// entering), 2 (before entering: out of order); 4 tagged in brand B.
	ev := func(brand, sub int, typ, ref, at string) {
		t.Helper()
		forktest.MustExec(t, db, `INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref, created_at)
			VALUES ($1, $2, $3, $4::JSONB, NOW() + $5::INTERVAL)`, brand, sub, typ, ref, at)
	}
	ev(a, 1, "sequence_entered", `{"sequence_id": 7}`, "1 minute")
	ev(a, 2, "sequence_entered", `{"sequence_id": 7}`, "2 minutes")
	ev(a, 3, "sequence_entered", `{"sequence_id": 7}`, "-1 hour")
	ev(a, 1, "tag_added", `{"tag_id": 3}`, "1 hour")
	ev(a, 2, "tag_added", `{"tag_id": 3}`, "-1 day")
	ev(b, 4, "tag_added", `{"tag_id": 3}`, "1 hour")

	from, to := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	st := []reports.Stage{{"list", 101}, {"sequence_entered", 7}, {"tag", 3}}
	got, err := reports.Funnel(ctx, db, a, st, from, to, nil)
	if err != nil {
		t.Fatal(err)
	}
	counts := []int{got[0].Count, got[1].Count, got[2].Count}
	if !reflect.DeepEqual(counts, []int{4, 2, 1}) {
		t.Fatalf("counts = %v", counts)
	}
	if got[1].FromPrevious != 0.5 || got[2].FromFirst != 0.25 || got[2].MedianSeconds < 3000 || got[2].MedianSeconds > 3600 {
		t.Fatalf("rates: %+v", got)
	}

	// The first stage must be in the range.
	if got, _ := reports.Funnel(ctx, db, a, st, from.Add(-48*time.Hour), from.Add(-24*time.Hour), nil); got[0].Count != 0 {
		t.Fatalf("out of range: %+v", got[0])
	}
	// A user limited to list 201 (brand B's, so none of A's subscribers
	// but 4) counts only subscriber 4: the tag stage starts with nobody.
	tagFirst := []reports.Stage{{"tag", 3}, {"sequence_entered", 7}}
	if got, _ := reports.Funnel(ctx, db, a, tagFirst, from.Add(-48*time.Hour), to, nil); got[0].Count != 2 {
		t.Fatalf("tag first: %+v", got[0])
	}
	if got, _ := reports.Funnel(ctx, db, a, tagFirst, from.Add(-48*time.Hour), to, []int{201}); got[0].Count != 0 {
		t.Fatalf("limited to other lists: %+v", got[0])
	}
	// Brand B sees none of A's list.
	if got, _ := reports.Funnel(ctx, db, b, st, from, to, nil); got[0].Count != 0 {
		t.Fatalf("brand B: %+v", got[0])
	}
	if _, err := reports.Funnel(ctx, db, a, []reports.Stage{{"list", 1}, {"x' OR '1", 1}}, from, to, nil); err == nil {
		t.Fatal("unknown stage type accepted")
	}
}

func TestBuildMap(t *testing.T) {
	on := time.Now()
	d := reports.MapData{
		Lists: []reports.MapObj{{ID: 1, Name: "L", Count: 5}, {ID: 2, Name: "Unused"}},
		Tags:  []reports.MapObj{{ID: 10, Name: "Hot", Count: 2}, {ID: 11, Name: "Buyer"}, {ID: 12, Name: "Off"}},
		Sequences: []reports.MapSequence{
			{ID: 7, Name: "Welcome", ListID: 1, Trigger: "on_subscribe", Active: 3, Converted: 1},
			{ID: 8, Name: "Nurture", ListID: 1, Trigger: "tag_added", TriggerTagID: 10},
		},
		Rules: []rules.Rule{
			// Completing Welcome tags Hot (which starts Nurture).
			{ID: 1, Name: "Done", Enabled: true, EnabledAt: &on, TriggerType: rules.EvSequenceCompleted, TriggerSequenceID: 7,
				Actions: json.RawMessage(`[{"type": "add_tag", "tag_id": 10}]`)},
			// A loop: Buyer added -> add Buyer.
			{ID: 2, Name: "Loop", Enabled: true, EnabledAt: &on, TriggerType: rules.EvTagAdded, TriggerTagID: 11,
				Actions: json.RawMessage(`[{"type": "add_tag", "tag_id": 11}]`)},
			// A disabled loop: drawn, not marked.
			{ID: 4, Name: "Off", TriggerType: rules.EvTagAdded, TriggerTagID: 12,
				Actions: json.RawMessage(`[{"type": "add_tag", "tag_id": 12}]`)},
			// Another brand's tag (not in the data): no edge.
			{ID: 3, Name: "Foreign", TriggerType: rules.EvTagAdded, TriggerTagID: 99, Actions: json.RawMessage(`[{"type": "add_tag", "tag_id": 98}]`)},
		},
	}
	m := reports.BuildMap(d)
	ids := map[string]reports.Node{}
	for _, n := range m.Nodes {
		ids[n.ID] = n
	}
	if _, ok := ids["l2"]; ok {
		t.Error("an unconnected list is on the map")
	}
	if n := ids["s7"]; n.Count != 3 || n.Count2 != 1 || n.Loop {
		t.Errorf("Welcome: %+v", n)
	}
	if !ids["r2"].Loop || !ids["t11"].Loop || ids["r1"].Loop || ids["t10"].Loop || ids["r4"].Loop || ids["t12"].Loop {
		t.Errorf("loops: %+v", m.Nodes)
	}
	if _, ok := ids["r3"]; !ok {
		t.Error("a rule is missing")
	}
	edges := map[string]reports.Edge{}
	for _, e := range m.Edges {
		edges[e.From+">"+e.To] = e
	}
	for _, k := range []string{"l1>s7", "t10>s8", "s7>r1", "r1>t10", "t11>r2", "r2>t11"} {
		if _, ok := edges[k]; !ok {
			t.Errorf("missing edge %s (%v)", k, m.Edges)
		}
	}
	if !edges["r2>t11"].Loop || !edges["t11>r2"].Loop || edges["r1>t10"].Loop {
		t.Errorf("loop edges: %+v", m.Edges)
	}
	if len(m.Edges) != 8 {
		t.Errorf("edges: %+v", m.Edges)
	}
}

// A disabled rule between two sequences on a loop isn't drawn as part of
// it.
func TestBuildMapDisabledRuleOnLoop(t *testing.T) {
	d := reports.MapData{
		Tags: []reports.MapObj{{ID: 10, Name: "A"}, {ID: 11, Name: "B"}},
		Sequences: []reports.MapSequence{
			{ID: 1, Name: "S1", Trigger: "tag_added", TriggerTagID: 10, Steps: []rules.GraphStep{{ID: 1, Actions: []actions.Action{{Type: actions.AddTag, TagID: 11}}}}},
			{ID: 2, Name: "S2", Trigger: "tag_added", TriggerTagID: 11, Steps: []rules.GraphStep{{ID: 2, Actions: []actions.Action{{Type: actions.AddTag, TagID: 10}}}}},
		},
		Rules: []rules.Rule{{ID: 9, Name: "Off", TriggerType: rules.EvSequenceCompleted, TriggerSequenceID: 1,
			Actions: json.RawMessage(`[{"type": "enroll_in_sequence", "sequence_id": 1}]`)}},
	}
	m := reports.BuildMap(d)
	for _, n := range m.Nodes {
		if n.Loop != (n.ID != "r9") {
			t.Errorf("node %s loop = %v", n.ID, n.Loop)
		}
	}
	for _, e := range m.Edges {
		if want := e.From != "r9" && e.To != "r9"; e.Loop != want {
			t.Errorf("edge %s>%s loop = %v, want %v", e.From, e.To, e.Loop, want)
		}
	}
}

func TestSubscriberEvents(t *testing.T) {
	db, a, b := fixture(t)
	ctx := context.Background()
	forktest.MustExec(t, db, `DELETE FROM subscriber_events`) // the fixture's subscriptions
	forktest.MustExec(t, db, `INSERT INTO campaign_brands (campaign_id, brand_id) VALUES (801, $1), (802, $1)
		ON CONFLICT (campaign_id) DO NOTHING`, a)
	forktest.MustExec(t, db, `INSERT INTO tags (id, brand_id, name, slug) VALUES (5, $1, 'Buyer', 'buyer'), (6, $2, 'Other', 'other')`, a, b)
	forktest.MustExec(t, db, `INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref) VALUES
		($1, 4, 'subscribed', '{"list_id": 101, "status": "confirmed"}'),
		($1, 4, 'step_sent', '{"sequence_id": 7, "step_id": 72}'),
		($1, 4, 'link_clicked', '{"campaign_id": 802, "link_id": 1, "url": "https://a.test/1"}'),
		($1, 4, 'tag_added', '{"tag_id": 5, "source": "rule"}'),
		($1, 4, 'tag_added', '{"tag_id": 6, "source": "manual"}'),
		($2, 4, 'tag_added', '{"tag_id": 6, "source": "manual"}'),
		($1, 3, 'tag_added', '{"tag_id": 5, "source": "manual"}')`, a, b)

	got, err := reports.SubscriberEvents(ctx, db, a, 4, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range got {
		types = append(types, e.Type)
	}
	// Newest first; brand B's event and subscriber 3's aren't there.
	if want := []string{"tag_added", "tag_added", "link_clicked", "step_sent", "subscribed"}; !reflect.DeepEqual(types, want) {
		t.Fatalf("types = %v, want %v", types, want)
	}
	// Names: only the brand's objects (tag 6 is brand B's, so no name).
	if got[0].TagName != "" || got[1].TagName != "Buyer" || got[2].CampaignName != "S2" ||
		got[3].SequenceName != "Welcome" || got[3].StepPosition != 2 || got[4].ListName != "A" {
		t.Errorf("names: %+v", got)
	}
	var ref map[string]any
	if err := json.Unmarshal(got[2].Ref, &ref); err != nil || ref["url"] != "https://a.test/1" {
		t.Errorf("click ref = %s", got[2].Ref)
	}

	// Paging: two at a time, then the rest older than the last one.
	page, err := reports.SubscriberEvents(ctx, db, a, 4, 0, 2)
	if err != nil || len(page) != 2 || page[1].ID != got[1].ID {
		t.Fatalf("page 1 = %+v, %v", page, err)
	}
	page, err = reports.SubscriberEvents(ctx, db, a, 4, page[1].ID, 2)
	if err != nil || len(page) != 2 || page[0].ID != got[2].ID {
		t.Fatalf("page 2 = %+v, %v", page, err)
	}

	// Malformed refs (not a number, too large) don't fail the history.
	forktest.MustExec(t, db, `INSERT INTO subscriber_events (brand_id, subscriber_id, type, ref) VALUES
		($1, 4, 'tag_removed', '{"tag_id": "x5"}'), ($1, 4, 'tag_removed', '{"tag_id": 99999999999999999999}')`, a)
	if bad, err := reports.SubscriberEvents(ctx, db, a, 4, 0, 2); err != nil || len(bad) != 2 || bad[0].TagName != "" {
		t.Fatalf("malformed refs = %+v, %v", bad, err)
	}

	// Brand B: only its own event.
	inB, err := reports.SubscriberEvents(ctx, db, b, 4, 0, 0)
	if err != nil || len(inB) != 1 || inB[0].TagName != "Other" {
		t.Fatalf("brand B = %+v, %v", inB, err)
	}
}
