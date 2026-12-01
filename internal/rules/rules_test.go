package rules

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/knadh/listmonk/internal/actions"
)

// fakeLookup: brand 1 owns list 10, tag 20, sequence 30 (step 31),
// campaign 40; brand 2 owns list 11, tag 21, sequence 32 (step 33),
// campaign 41.
type fakeLookup struct{}

func pick(ids []int, owner map[int]int) (map[int]int, error) {
	out := map[int]int{}
	for _, id := range ids {
		if b, ok := owner[id]; ok {
			out[id] = b
		}
	}
	return out, nil
}

func (fakeLookup) TagBrands(ids []int) (map[int]int, error) {
	return pick(ids, map[int]int{20: 1, 21: 2})
}
func (fakeLookup) ListBrands(ids []int) (map[int]int, error) {
	return pick(ids, map[int]int{10: 1, 11: 2})
}
func (fakeLookup) CampaignBrands(ids []int) (map[int]int, error) {
	return pick(ids, map[int]int{40: 1, 41: 2})
}
func (fakeLookup) SequenceBrands(ids []int) (map[int]int, error) {
	return pick(ids, map[int]int{30: 1, 32: 2})
}
func (fakeLookup) LinksExist(ids []int) (map[int]bool, error) { return map[int]bool{}, nil }
func (fakeLookup) StepSequences(ids []int) (map[int]int, error) {
	return pick(ids, map[int]int{31: 30, 33: 32})
}

func addTag(id int) json.RawMessage {
	return json.RawMessage(`[{"type": "add_tag", "tag_id": ` + itoa(id) + `}]`)
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func base() Rule {
	return Rule{BrandID: 1, Name: "R", TriggerType: EvTagAdded, TriggerTagID: 20, Actions: addTag(20), MaxRuns: 1}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(r *Rule)
		field string // "" for valid
	}{
		{"valid", func(r *Rule) {}, ""},
		{"no filter", func(r *Rule) { r.TriggerTagID = 0 }, ""},
		{"no name", func(r *Rule) { r.Name = "  " }, "name"},
		{"unknown type", func(r *Rule) { r.TriggerType = "nope" }, "trigger_type"},
		{"wrong filter for type", func(r *Rule) { r.TriggerListID = 10 }, fList},
		{"other brand's tag", func(r *Rule) { r.TriggerTagID = 21 }, fTag},
		{"missing tag", func(r *Rule) { r.TriggerTagID = 99 }, fTag},
		{"list", func(r *Rule) { *r = base(); r.TriggerType, r.TriggerTagID, r.TriggerListID = EvSubscribed, 0, 10 }, ""},
		{"other brand's list", func(r *Rule) { r.TriggerType, r.TriggerTagID, r.TriggerListID = EvUnsubscribed, 0, 11 }, fList},
		{"click with URL", func(r *Rule) {
			r.TriggerType, r.TriggerTagID, r.TriggerCampaignID, r.TriggerURL = EvLinkClicked, 0, 40, "https://x.test/a"
		}, ""},
		{"URL without campaign", func(r *Rule) { r.TriggerType, r.TriggerTagID, r.TriggerURL = EvLinkClicked, 0, "https://x.test/" }, fURL},
		{"other brand's campaign", func(r *Rule) { r.TriggerType, r.TriggerTagID, r.TriggerCampaignID = EvEmailOpened, 0, 41 }, fCampaign},
		{"URL on opens", func(r *Rule) {
			r.TriggerType, r.TriggerTagID, r.TriggerCampaignID, r.TriggerURL = EvEmailOpened, 0, 40, "https://x.test/"
		}, fURL},
		{"step", func(r *Rule) {
			r.TriggerType, r.TriggerTagID, r.TriggerSequenceID, r.TriggerStepID = EvStepSent, 0, 30, 31
		}, ""},
		{"step of another sequence", func(r *Rule) {
			r.TriggerType, r.TriggerTagID, r.TriggerSequenceID, r.TriggerStepID = EvStepSent, 0, 30, 33
		}, fStep},
		{"step without sequence", func(r *Rule) { r.TriggerType, r.TriggerTagID, r.TriggerStepID = EvStepSent, 0, 31 }, fStep},
		{"other brand's sequence", func(r *Rule) { r.TriggerType, r.TriggerTagID, r.TriggerSequenceID = EvSequenceCompleted, 0, 32 }, fSequence},
		{"no actions", func(r *Rule) { r.Actions = nil }, "actions"},
		{"empty actions", func(r *Rule) { r.Actions = json.RawMessage(`[]`) }, "actions"},
		{"other brand's action tag", func(r *Rule) { r.Actions = addTag(21) }, "actions"},
		{"bad conditions", func(r *Rule) { r.Conditions = json.RawMessage(`{"type": "has_tag", "tag_id": 21}`) }, "conditions"},
		{"conditions", func(r *Rule) { r.Conditions = json.RawMessage(`{"type": "has_tag", "tag_id": 20}`) }, ""},
		{"negative runs", func(r *Rule) { r.MaxRuns = -1 }, "max_runs_per_subscriber"},
		{"unlimited runs", func(r *Rule) { r.MaxRuns = 0 }, ""},
		{"too many runs", func(r *Rule) { r.MaxRuns = MaxRuns + 1 }, "max_runs_per_subscriber"},
		{"bad origin", func(r *Rule) { r.Origin = "x" }, "origin"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := base()
			c.edit(&r)
			err := validate(normalize(r), fakeLookup{})
			var fe *FieldError
			switch {
			case c.field == "" && err != nil:
				t.Fatalf("want valid, got %v", err)
			case c.field != "" && (!errors.As(err, &fe) || fe.Field != c.field):
				t.Fatalf("want an error on %s, got %v", c.field, err)
			}
		})
	}
}

func TestListIDs(t *testing.T) {
	r := Rule{TriggerListID: 10,
		Conditions: json.RawMessage(`{"all": [{"type": "on_list", "list_id": 12}, {"type": "not_on_list", "list_id": 10}]}`),
		Actions:    json.RawMessage(`[{"type": "add_to_list", "list_id": 13}, {"type": "remove_from_list", "list_id": 12}]`)}
	read, act := listIDs(r)
	if !reflect.DeepEqual(sortedUnique(read), []int{10, 12}) || !reflect.DeepEqual(act, []int{13, 12}) {
		t.Fatalf("got %v, %v", read, act)
	}
	r.Conditions = json.RawMessage(`{"any": [{"type": "in_sequence", "sequence_id": 5}, {"not": {"type": "clicked", "campaign_id": 6}}]}`)
	r.TriggerSequenceID = 7
	r.Actions = json.RawMessage(`[{"type": "stop_sequence", "sequence_id": 8}]`)
	if got := ruleRefs(r); !reflect.DeepEqual(got, refs{readSeqs: []int{7, 5}, readCamps: []int{6}, actSeqs: []int{8}}) {
		t.Fatalf("refs: %+v", got)
	}
}

func TestFires(t *testing.T) {
	on := time.Now().Add(-time.Hour)
	r := Rule{BrandID: 1, Enabled: true, EnabledAt: &on, TriggerType: EvLinkClicked, TriggerCampaignID: 40, TriggerURL: "https://x.test/a"}
	ev := Event{Type: EvLinkClicked, BrandID: 1, CreatedAt: time.Now(), CampaignID: 40, URL: "https://x.test/a"}
	if !r.Fires(ev) {
		t.Fatal("should fire")
	}
	for name, e := range map[string]func(e *Event){
		"other brand":    func(e *Event) { e.BrandID = 2 },
		"other type":     func(e *Event) { e.Type = EvEmailOpened },
		"other campaign": func(e *Event) { e.CampaignID = 41 },
		"other URL":      func(e *Event) { e.URL = "https://x.test/b" },
		"before enabled": func(e *Event) { e.CreatedAt = on.Add(-time.Second) },
	} {
		got := ev
		e(&got)
		if r.Fires(got) {
			t.Errorf("%s: should not fire", name)
		}
	}
	r.Enabled = false
	if r.Fires(ev) {
		t.Error("disabled: should not fire")
	}
	// No filters: any event of the type in the brand.
	any := Rule{BrandID: 1, Enabled: true, EnabledAt: &on, TriggerType: EvTagAdded}
	if !any.Fires(Event{Type: EvTagAdded, BrandID: 1, CreatedAt: time.Now(), TagID: 7}) {
		t.Error("unfiltered rule should fire")
	}
}

func TestTrackedURLs(t *testing.T) {
	body := `<a href="{{ TrackLink "https://x.test/a" . }}">a</a>
<a href="https://x.test/b?q=1&r=2@TrackLink">b</a>
<a href="{{TrackLink "https://x.test/a"}}">again</a>
<a href="{{ TrackLink "https://x.test/u/{{ .Subscriber.UUID }}" . }}">per subscriber</a>
<a href="https://x.test/untracked">c</a>`
	got := TrackedURLs(body, "Plain: https://x.test/c@TrackLink")
	want := []string{"https://x.test/a", "https://x.test/b?q=1&r=2", "https://x.test/c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := TrackedURLs(""); got == nil || len(got) != 0 {
		t.Fatalf("want an empty list, got %#v", got)
	}
}

func names(path []Actor) []string {
	var out []string
	for _, a := range path {
		out = append(out, a.Name)
	}
	return out
}

func rule(id int, name, typ string, filter int, acts ...actions.Action) Rule {
	b, _ := json.Marshal(acts)
	r := Rule{ID: id, Name: name, TriggerType: typ, Actions: b}
	switch typ {
	case EvTagAdded, EvTagRemoved:
		r.TriggerTagID = filter
	case EvSubscribed, EvConfirmed, EvUnsubscribed:
		r.TriggerListID = filter
	default:
		r.TriggerSequenceID = filter
	}
	return r
}

func TestCycle(t *testing.T) {
	tagA := actions.Action{Type: actions.AddTag, TagID: 1}
	tagB := actions.Action{Type: actions.AddTag, TagID: 2}
	untagA := actions.Action{Type: actions.RemoveTag, TagID: 1}
	enroll5 := actions.Action{Type: actions.EnrollInSequence, SequenceID: 5}

	cases := []struct {
		name   string
		actors []Actor
		want   []string
	}{
		{"self loop", []Actor{RuleActor(rule(1, "R1", EvTagAdded, 1, tagA))}, []string{"R1", "R1"}},
		{"remove isn't add", []Actor{RuleActor(rule(1, "R1", EvTagAdded, 1, untagA))}, nil},
		{"two rules", []Actor{
			RuleActor(rule(1, "R1", EvTagAdded, 1, tagB)),
			RuleActor(rule(2, "R2", EvTagAdded, 2, tagA)),
		}, []string{"R1", "R2", "R1"}},
		{"any-tag trigger", []Actor{
			RuleActor(rule(1, "R1", EvTagAdded, 0, tagB)),
		}, []string{"R1", "R1"}},
		{"through a sequence's step action", []Actor{
			RuleActor(rule(1, "R1", EvTagAdded, 1, enroll5)),
			SequenceActor(GraphSequence{ID: 5, Name: "S5", Trigger: "manual", Steps: []GraphStep{{ID: 50, Actions: []actions.Action{tagA}}}}),
		}, []string{"R1", "S5", "R1"}},
		{"sequence completion", []Actor{
			RuleActor(rule(1, "R1", EvSequenceCompleted, 5, enroll5)),
			SequenceActor(GraphSequence{ID: 5, Name: "S5", Trigger: "manual"}),
		}, []string{"R1", "S5", "R1"}},
		{"list subscription", []Actor{
			RuleActor(rule(1, "R1", EvSequenceEntered, 6, actions.Action{Type: actions.AddToList, ListID: 9})),
			SequenceActor(GraphSequence{ID: 6, Name: "S6", Trigger: "on_subscribe", ListID: 9}),
		}, []string{"R1", "S6", "R1"}},
		{"chain, no loop", []Actor{
			RuleActor(rule(1, "R1", EvTagAdded, 1, tagB)),
			RuleActor(rule(2, "R2", EvTagAdded, 2, enroll5)),
			SequenceActor(GraphSequence{ID: 5, Name: "S5", Trigger: "manual"}),
		}, nil},
		{"clicks start no loop", []Actor{
			RuleActor(Rule{ID: 1, Name: "R1", TriggerType: EvLinkClicked, TriggerCampaignID: 3, Actions: json.RawMessage(`[{"type": "add_tag", "tag_id": 1}]`)}),
			RuleActor(rule(2, "R2", EvTagAdded, 1, tagB)),
		}, nil},
		{"loop elsewhere isn't this rule's", []Actor{
			RuleActor(rule(1, "R1", EvTagAdded, 3, tagB)),
			RuleActor(rule(2, "R2", EvTagAdded, 2, tagA)),
			RuleActor(rule(3, "R3", EvTagAdded, 1, tagB)),
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := names(Cycle(c.actors, 0)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestLoops(t *testing.T) {
	tagA := actions.Action{Type: actions.AddTag, TagID: 1}
	tagB := actions.Action{Type: actions.AddTag, TagID: 2}
	actors := []Actor{
		RuleActor(rule(1, "R1", EvTagAdded, 1, tagB)),                                           // 1 -> 2
		RuleActor(rule(2, "R2", EvTagAdded, 2, tagA)),                                           // 2 -> 1: loop with R1
		RuleActor(rule(3, "R3", EvTagAdded, 3, actions.Action{Type: actions.AddTag, TagID: 3})), // self loop
		RuleActor(rule(4, "R4", EvTagAdded, 1, actions.Action{Type: actions.AddTag, TagID: 9})), // no loop
	}
	got := Loops(actors)
	if got[0] < 0 || got[0] != got[1] || got[2] < 0 || got[2] == got[0] || got[3] != -1 {
		t.Fatalf("loops = %v", got)
	}
}
