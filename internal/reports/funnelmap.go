package reports

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jmoiron/sqlx"
	"github.com/knadh/listmonk/internal/actions"
	"github.com/knadh/listmonk/internal/rules"
	"github.com/lib/pq"
)

// The funnel map: how a brand's lists, tags, rules and sequences connect.
// Sequences start from lists (subscribing, confirming) or tags; rules
// start from list, tag, sequence and link events; their actions and
// sequence step actions lead to tags, lists and sequences. Rules and
// sequences that can trigger each other in a loop are marked, with the
// tags and lists the loop runs through.

// Node kinds.
const (
	NodeList     = "list"
	NodeTag      = "tag"
	NodeCampaign = "campaign"
	NodeRule     = "rule"
	NodeSequence = "sequence"
)

// MapObj is a list, tag or campaign on the map, with its subscriber count.
type MapObj struct {
	ID    int    `db:"id"`
	Name  string `db:"name"`
	Count int    `db:"count"`
}

// MapSequence is a sequence on the map.
type MapSequence struct {
	ID           int    `db:"id"`
	Name         string `db:"name"`
	ListID       int    `db:"list_id"`
	Status       string `db:"status"`
	Trigger      string `db:"trigger"`
	TriggerTagID int    `db:"trigger_tag_id"`
	Active       int    `db:"active"`
	Converted    int    `db:"converted"`
	Steps        []rules.GraphStep
}

// MapData is what the map is built from.
type MapData struct {
	Lists     []MapObj
	Tags      []MapObj
	Campaigns []MapObj
	Sequences []MapSequence
	Rules     []rules.Rule
}

// Node is a node of the map. Counts: a list's or tag's subscribers, a
// sequence's current and converted enrollments, a rule's runs.
type Node struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	ObjID  int    `json:"obj_id"`
	Name   string `json:"name"`
	Count  int    `json:"count"`
	Count2 int    `json:"count2"`
	Status string `json:"status,omitempty"`
	Loop   bool   `json:"loop"`
}

// Edge is a connection: Label is an event type (a trigger) or an action
// type.
type Edge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Label string `json:"label"`
	Loop  bool   `json:"loop"`
}

// Map is the funnel map.
type Map struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

func nodeID(kind string, id int) string { return fmt.Sprintf("%s%d", kind[:1], id) }

// BuildMap builds the map. Lists, tags and campaigns appear only when
// something connects to them; every sequence and rule appears.
func BuildMap(d MapData) Map {
	out := Map{Nodes: []Node{}, Edges: []Edge{}}
	objs := map[string]Node{}
	for _, o := range d.Lists {
		objs[nodeID(NodeList, o.ID)] = Node{ID: nodeID(NodeList, o.ID), Kind: NodeList, ObjID: o.ID, Name: o.Name, Count: o.Count}
	}
	for _, o := range d.Tags {
		objs[nodeID(NodeTag, o.ID)] = Node{ID: nodeID(NodeTag, o.ID), Kind: NodeTag, ObjID: o.ID, Name: o.Name, Count: o.Count}
	}
	for _, o := range d.Campaigns {
		objs[nodeID(NodeCampaign, o.ID)] = Node{ID: nodeID(NodeCampaign, o.ID), Kind: NodeCampaign, ObjID: o.ID, Name: o.Name}
	}

	// Actors (rules and sequences) in one list, for the loops.
	var actors []rules.Actor
	actorNode := map[string]int{} // node ID -> actor index
	seqIDs := map[int]bool{}
	for _, s := range d.Sequences {
		id := nodeID(NodeSequence, s.ID)
		seqIDs[s.ID] = true
		actorNode[id] = len(actors)
		actors = append(actors, rules.SequenceActor(rules.GraphSequence{ID: s.ID, Name: s.Name, ListID: s.ListID,
			Trigger: s.Trigger, TriggerTagID: s.TriggerTagID, Steps: s.Steps}))
		out.Nodes = append(out.Nodes, Node{ID: id, Kind: NodeSequence, ObjID: s.ID, Name: s.Name, Count: s.Active, Count2: s.Converted, Status: s.Status})
	}
	for _, r := range d.Rules {
		id := nodeID(NodeRule, r.ID)
		// A disabled rule never fires, so it's on no loop (as when saving).
		if r.Enabled {
			actorNode[id] = len(actors)
			actors = append(actors, rules.RuleActor(r))
		}
		status := "enabled"
		if !r.Enabled {
			status = "disabled"
		}
		out.Nodes = append(out.Nodes, Node{ID: id, Kind: NodeRule, ObjID: r.ID, Name: r.Name, Count: r.Runs, Status: status})
	}

	onMap := map[string]bool{}
	for _, n := range out.Nodes {
		onMap[n.ID] = true
	}
	used := map[string]bool{}
	edge := func(from, to, label string) {
		_, fromObj := objs[from]
		_, toObj := objs[to]
		if (!fromObj && !onMap[from]) || (!toObj && !onMap[to]) {
			return // An object outside the map (another brand's, or hidden).
		}
		used[from], used[to] = true, true
		out.Edges = append(out.Edges, Edge{From: from, To: to, Label: label})
	}
	actEdges := func(from string, acts []actions.Action) {
		for _, a := range acts {
			switch {
			case a.TagID != 0:
				edge(from, nodeID(NodeTag, a.TagID), a.Type)
			case a.ListID != 0:
				edge(from, nodeID(NodeList, a.ListID), a.Type)
			case a.SequenceID != 0:
				edge(from, nodeID(NodeSequence, a.SequenceID), a.Type)
			}
		}
	}

	for _, s := range d.Sequences {
		id := nodeID(NodeSequence, s.ID)
		switch s.Trigger {
		case "on_subscribe":
			edge(nodeID(NodeList, s.ListID), id, rules.EvSubscribed)
		case "on_confirm":
			edge(nodeID(NodeList, s.ListID), id, rules.EvConfirmed)
		case "tag_added":
			edge(nodeID(NodeTag, s.TriggerTagID), id, rules.EvTagAdded)
		}
		for _, st := range s.Steps {
			actEdges(id, st.Actions)
		}
	}
	for _, r := range d.Rules {
		id := nodeID(NodeRule, r.ID)
		var from string
		switch {
		case r.TriggerListID != 0:
			from = nodeID(NodeList, r.TriggerListID)
		case r.TriggerTagID != 0:
			from = nodeID(NodeTag, r.TriggerTagID)
		case r.TriggerSequenceID != 0:
			from = nodeID(NodeSequence, r.TriggerSequenceID)
		case r.TriggerCampaignID != 0:
			from = nodeID(NodeCampaign, r.TriggerCampaignID)
		}
		if from != "" {
			edge(from, id, r.TriggerType)
		}
		actEdges(id, r.ParsedActions())
	}

	// Loops: actors in the same loop group, and the objects and edges
	// between them.
	groups := rules.Loops(actors)
	group := func(n string) int {
		if i, ok := actorNode[n]; ok {
			return groups[i]
		}
		return -1
	}
	// An object is on a loop if an actor of a loop leads into it and an
	// actor of the same loop leads out of it.
	in, outOf := map[string]map[int]bool{}, map[string]map[int]bool{}
	for _, e := range out.Edges {
		if e.Label == actions.RemoveFromList {
			continue
		}
		if g := group(e.From); g >= 0 && group(e.To) < 0 {
			if in[e.To] == nil {
				in[e.To] = map[int]bool{}
			}
			in[e.To][g] = true
		}
		if g := group(e.To); g >= 0 && group(e.From) < 0 {
			if outOf[e.From] == nil {
				outOf[e.From] = map[int]bool{}
			}
			outOf[e.From][g] = true
		}
	}
	objGroups := func(n string) map[int]bool {
		gs := map[int]bool{}
		for g := range in[n] {
			if outOf[n][g] {
				gs[g] = true
			}
		}
		return gs
	}
	for i := range out.Edges {
		e := &out.Edges[i]
		if e.Label == actions.RemoveFromList {
			continue // Deleting a subscription writes no event: it starts nothing.
		}
		gf, gt := group(e.From), group(e.To)
		switch {
		case gf >= 0 && gt >= 0:
			e.Loop = gf == gt
		// Through a list, tag or e-mail only (a disabled rule is on no loop).
		case gf >= 0:
			_, obj := objs[e.To]
			e.Loop = obj && objGroups(e.To)[gf]
		case gt >= 0:
			_, obj := objs[e.From]
			e.Loop = obj && objGroups(e.From)[gt]
		}
	}
	for i := range out.Nodes {
		out.Nodes[i].Loop = group(out.Nodes[i].ID) >= 0
	}

	// The objects something connects to, in a stable order.
	for _, kind := range []struct {
		k    string
		list []MapObj
	}{{NodeList, d.Lists}, {NodeTag, d.Tags}, {NodeCampaign, d.Campaigns}} {
		for _, o := range kind.list {
			id := nodeID(kind.k, o.ID)
			if used[id] {
				n := objs[id]
				n.Loop = len(objGroups(id)) > 0
				out.Nodes = append(out.Nodes, n)
			}
		}
	}
	return out
}

// LoadMap reads brand brandID's map data: its lists, tags, the campaigns
// rules use, sequences (not archived) and rules.
func LoadMap(ctx context.Context, db *sqlx.DB, brandID int) (MapData, error) {
	var d MapData
	// Counts come later (MapCounts), for the lists and tags on the map.
	if err := db.SelectContext(ctx, &d.Lists, `SELECT id, name, 0 AS count FROM lists WHERE brand_id = $1 ORDER BY id`, brandID); err != nil {
		return d, err
	}
	if err := db.SelectContext(ctx, &d.Tags, `SELECT id, name, 0 AS count FROM tags WHERE brand_id = $1 ORDER BY id`, brandID); err != nil {
		return d, err
	}
	if err := db.SelectContext(ctx, &d.Campaigns, `SELECT c.id, c.name, 0 AS count FROM campaigns c
		JOIN campaign_brands cb ON cb.campaign_id = c.id AND cb.brand_id = $1
		WHERE c.id IN (SELECT trigger_campaign_id FROM rules WHERE brand_id = $1) ORDER BY c.id`, brandID); err != nil {
		return d, err
	}
	if err := db.SelectContext(ctx, &d.Sequences, `SELECT s.id, s.name, s.list_id, s.status::TEXT AS status, s.trigger::TEXT AS trigger,
		COALESCE(s.trigger_tag_id, 0) AS trigger_tag_id,
		(SELECT COUNT(*) FROM sequence_enrollments e WHERE e.sequence_id = s.id AND e.status IN ('active', 'paused')) AS active,
		(SELECT COUNT(*) FROM sequence_enrollments e WHERE e.sequence_id = s.id AND e.converted_at IS NOT NULL) AS converted
		FROM sequences s WHERE s.brand_id = $1 AND s.status != 'archived' ORDER BY s.id`, brandID); err != nil {
		return d, err
	}
	ids := make([]int, len(d.Sequences))
	for i, s := range d.Sequences {
		ids[i] = s.ID
	}
	var steps []struct {
		ID         int             `db:"id"`
		SequenceID int             `db:"sequence_id"`
		Actions    json.RawMessage `db:"on_send_actions"`
	}
	if err := db.SelectContext(ctx, &steps, `SELECT id, sequence_id, COALESCE(on_send_actions, 'null') AS on_send_actions
		FROM sequence_steps WHERE sequence_id = ANY($1::INT[]) AND status != 'archived' ORDER BY sequence_id, position`, pq.Array(ids)); err != nil {
		return d, err
	}
	bySeq := map[int][]rules.GraphStep{}
	for _, st := range steps {
		acts, _ := actions.Parse(st.Actions)
		bySeq[st.SequenceID] = append(bySeq[st.SequenceID], rules.GraphStep{ID: st.ID, Actions: acts})
	}
	for i := range d.Sequences {
		d.Sequences[i].Steps = bySeq[d.Sequences[i].ID]
	}

	all, err := rules.NewStore(db).List(brandID)
	if err != nil {
		return d, err
	}
	d.Rules = all
	return d, nil
}

// MapCounts sets the subscriber counts of the map's list and tag nodes.
// With subLists (not nil), only subscribers on those lists count (a user
// limited to some lists).
func MapCounts(ctx context.Context, db *sqlx.DB, m *Map, subLists []int) error {
	var lists, tags []int
	for _, n := range m.Nodes {
		switch n.Kind {
		case NodeList:
			lists = append(lists, n.ObjID)
		case NodeTag:
			tags = append(tags, n.ObjID)
		}
	}
	type row struct {
		ID    int `db:"id"`
		Count int `db:"count"`
	}
	var lc, tc []row
	if len(lists) > 0 {
		if err := db.SelectContext(ctx, &lc, `SELECT list_id AS id, COUNT(*) AS count FROM subscriber_lists
			WHERE list_id = ANY($1::INT[]) AND status != 'unsubscribed' GROUP BY list_id`, pq.Array(lists)); err != nil {
			return err
		}
	}
	if len(tags) > 0 {
		if err := db.SelectContext(ctx, &tc, `SELECT st.tag_id AS id, COUNT(*) AS count FROM subscriber_tags st
			WHERE st.tag_id = ANY($1::INT[]) AND ($2::INT[] IS NULL OR EXISTS (
				SELECT 1 FROM subscriber_lists sl WHERE sl.subscriber_id = st.subscriber_id AND sl.list_id = ANY($2::INT[])))
			GROUP BY st.tag_id`, pq.Array(tags), pq.Array(subLists)); err != nil {
			return err
		}
	}
	counts := map[string]int{}
	for _, r := range lc {
		counts[nodeID(NodeList, r.ID)] = r.Count
	}
	for _, r := range tc {
		counts[nodeID(NodeTag, r.ID)] = r.Count
	}
	for i := range m.Nodes {
		if k := m.Nodes[i].Kind; k == NodeList || k == NodeTag {
			m.Nodes[i].Count = counts[m.Nodes[i].ID]
		}
	}
	return nil
}
