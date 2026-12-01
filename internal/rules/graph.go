package rules

import (
	"github.com/knadh/listmonk/internal/actions"
)

// The automation graph: rules and sequences are actors, each triggered by
// some events and producing others (a rule's actions; a sequence's
// enrollments, sends and step actions). An actor leads to another when it
// produces an event the other is triggered by. A cycle through a rule can
// make it fire again and again for the same subscriber, which the run
// limits only cap, so saving such a rule needs confirmation.

// Actor kinds.
const (
	KindRule     = "rule"
	KindSequence = "sequence"
)

// evEnroll is the pseudo-event of an enroll_in_sequence action: it starts
// the sequence whatever its trigger.
const evEnroll = "enroll"

// GraphEvent is an event an actor produces or is triggered by. In a
// trigger, a zero ID or Step matches any.
type GraphEvent struct {
	Type string
	ID   int // list, tag or sequence
	Step int
}

func (t GraphEvent) matches(e GraphEvent) bool {
	return t.Type == e.Type && (t.ID == 0 || t.ID == e.ID) && (t.Step == 0 || t.Step == e.Step)
}

// Actor is a rule or a sequence in the graph.
type Actor struct {
	Kind     string       `json:"kind"`
	ID       int          `json:"id"`
	Name     string       `json:"name"`
	Triggers []GraphEvent `json:"-"`
	Produces []GraphEvent `json:"-"`

	// Lists are the lists the actor depends on (who may see it).
	Lists []int `json:"-"`
}

// GraphSequence is what the graph needs of a sequence.
type GraphSequence struct {
	ID           int
	Name         string
	ListID       int
	Trigger      string
	TriggerTagID int
	Steps        []GraphStep
}

// GraphStep is a sequence step and its on-send actions.
type GraphStep struct {
	ID      int
	Actions []actions.Action
}

// produced returns the events actions produce. Removing someone from a
// list deletes the subscription, which writes no event.
func produced(acts []actions.Action) []GraphEvent {
	var out []GraphEvent
	for _, a := range acts {
		switch a.Type {
		case actions.AddTag:
			out = append(out, GraphEvent{Type: EvTagAdded, ID: a.TagID})
		case actions.RemoveTag:
			out = append(out, GraphEvent{Type: EvTagRemoved, ID: a.TagID})
		case actions.AddToList:
			out = append(out, GraphEvent{Type: EvSubscribed, ID: a.ListID})
		case actions.EnrollInSequence:
			out = append(out, GraphEvent{Type: evEnroll, ID: a.SequenceID}, GraphEvent{Type: EvSequenceEntered, ID: a.SequenceID})
		case actions.StopSequence:
			out = append(out, GraphEvent{Type: EvSequenceExited, ID: a.SequenceID})
		}
	}
	return out
}

// RuleActor returns a rule as an actor. Clicks and opens are people's
// doing, so they're never produced (a rule on them starts no cycle).
func RuleActor(r Rule) Actor {
	t := GraphEvent{Type: r.TriggerType, Step: r.TriggerStepID}
	switch r.TriggerType {
	case EvSubscribed, EvConfirmed, EvUnsubscribed:
		t.ID = r.TriggerListID
	case EvTagAdded, EvTagRemoved:
		t.ID = r.TriggerTagID
	case EvLinkClicked, EvEmailOpened:
		t.ID = r.TriggerCampaignID
	default:
		t.ID = r.TriggerSequenceID
	}
	lists := make([]int, len(r.ListIDs))
	for i, id := range r.ListIDs {
		lists[i] = int(id)
	}
	return Actor{Kind: KindRule, ID: r.ID, Name: r.Name, Triggers: []GraphEvent{t}, Produces: produced(r.ParsedActions()), Lists: lists}
}

// SequenceActor returns a sequence as an actor. An on_subscribe sequence
// on a double opt-in list starts on the confirmation, so both count.
func SequenceActor(s GraphSequence) Actor {
	a := Actor{Kind: KindSequence, ID: s.ID, Name: s.Name, Triggers: []GraphEvent{{Type: evEnroll, ID: s.ID}}, Lists: []int{s.ListID}}
	switch s.Trigger {
	case "on_subscribe":
		a.Triggers = append(a.Triggers, GraphEvent{Type: EvSubscribed, ID: s.ListID}, GraphEvent{Type: EvConfirmed, ID: s.ListID})
	case "on_confirm":
		a.Triggers = append(a.Triggers, GraphEvent{Type: EvConfirmed, ID: s.ListID})
	case "tag_added":
		a.Triggers = append(a.Triggers, GraphEvent{Type: EvTagAdded, ID: s.TriggerTagID})
	}
	a.Produces = []GraphEvent{
		{Type: EvSequenceEntered, ID: s.ID}, {Type: EvSequenceCompleted, ID: s.ID},
		{Type: EvSequenceConverted, ID: s.ID}, {Type: EvSequenceExited, ID: s.ID},
	}
	for _, st := range s.Steps {
		a.Produces = append(a.Produces, GraphEvent{Type: EvStepSent, ID: s.ID, Step: st.ID})
		a.Produces = append(a.Produces, produced(st.Actions)...)
	}
	return a
}

// leadsTo reports whether actor a produces an event b is triggered by.
func leadsTo(a, b Actor) bool {
	for _, p := range a.Produces {
		for _, t := range b.Triggers {
			if t.matches(p) {
				return true
			}
		}
	}
	return false
}

// Cycle returns the shortest cycle through actors[start] (the path from it
// back to it, both ends included), or nil if there's none.
func Cycle(actors []Actor, start int) []Actor {
	if start < 0 || start >= len(actors) {
		return nil
	}
	// Breadth-first from start; the first edge back to start closes the
	// shortest cycle.
	prev := make([]int, len(actors))
	for i := range prev {
		prev[i] = -1
	}
	seen := make([]bool, len(actors))
	queue := []int{start}
	seen[start] = true
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for next := range actors {
			if !leadsTo(actors[cur], actors[next]) {
				continue
			}
			if next == start {
				var path []Actor
				for at := cur; at != -1; at = prev[at] {
					path = append([]Actor{actors[at]}, path...)
				}
				return append(path, actors[start])
			}
			if !seen[next] {
				seen[next] = true
				prev[next] = cur
				queue = append(queue, next)
			}
		}
	}
	return nil
}

// Loops returns, for each actor, the loop it's on (a group number shared
// by the actors that can lead to each other), or -1 if it's on none. An
// actor that leads to itself is on a loop of its own.
func Loops(actors []Actor) []int {
	n := len(actors)
	adj := make([][]int, n)
	self := make([]bool, n)
	for i := range actors {
		for j := range actors {
			if leadsTo(actors[i], actors[j]) {
				adj[i] = append(adj[i], j)
				if i == j {
					self[i] = true
				}
			}
		}
	}

	// Tarjan's strongly connected components.
	var (
		index   = make([]int, n)
		low     = make([]int, n)
		onStack = make([]bool, n)
		stack   []int
		next    = 1
		group   = 0
		out     = make([]int, n)
	)
	for i := range out {
		out[i] = -1
	}
	var visit func(v int)
	visit = func(v int) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range adj[v] {
			if index[w] == 0 {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] != index[v] {
			return
		}
		var comp []int
		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[w] = false
			comp = append(comp, w)
			if w == v {
				break
			}
		}
		if len(comp) > 1 || self[v] {
			for _, w := range comp {
				out[w] = group
			}
			group++
		}
	}
	for v := range n {
		if index[v] == 0 {
			visit(v)
		}
	}
	return out
}
