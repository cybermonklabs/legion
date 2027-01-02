package refs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// LinkedThing is one thing that a node's links join to it: the document, the ask, the comment or
// the message that holds the other end of a link, or that end itself where it is a part of none of
// these. MadeAt is when the thing was made, nil where nothing records it, and never changes;
// CitedAt is when the newest of its links was made, and moves with each new link.
type LinkedThing struct {
	Kind, ID string
	MadeAt   *time.Time
	CitedAt  time.Time
	rows     []edgeRow
	within   []Edge
}

// Links is how many links join the thing to the node.
func (t LinkedThing) Links() int { return len(t.rows) + len(t.within) }

// NamedThing is a thing's node and the words the thing is named by.
type NamedThing struct {
	Node model.GraphNode
	Name string
}

// LinkedThings is each thing that the links of query's node join to it, for who, in the order of
// its newest link. It loads no node. A link counts where Edges answers it. LoadLinkedThings reads
// the nodes of the things it is given, and both must read one snapshot, so that a thing that is
// listed is also there to load.
func LinkedThings(ctx context.Context, q BatchQueryer, who model.Actor, query Query) ([]LinkedThing, error) {
	if query.Within {
		return linkedWithin(ctx, q, who, query)
	}
	rows, err := readEdgeRows(ctx, q, who, query)
	if err != nil {
		return nil, err
	}
	ends, err := placedNodes(ctx, q, who, query.Direction == "out", edgeEnds(query, rows))
	if err != nil {
		return nil, err
	}
	held := make(map[Target]placedNode, len(ends))
	for _, end := range ends {
		held[Target{Kind: end.kind, ID: end.id}] = end
	}
	var holders []edgeRow
	for _, end := range ends {
		if _, found := held[end.thing]; !found {
			holders = append(holders, edgeRow{otherKind: end.thing.Kind, otherID: end.thing.ID})
		}
	}
	read, err := placedNodes(ctx, q, who, false, holders)
	if err != nil {
		return nil, err
	}
	for lookup, holder := range read {
		held[Target{Kind: lookup[0], ID: lookup[1]}] = holder
	}
	things, listed := []LinkedThing{}, map[Target]int{}
	for _, row := range rows {
		end, found := ends[[2]string{row.otherKind, row.otherID}]
		if !found {
			continue
		}
		if row.atBlock != nil {
			if _, found := ends[[2]string{blockKindAt(query.Kind), *row.atBlock}]; !found {
				continue
			}
		}
		thing, found := held[end.thing]
		if !found || query.leavesOut(thing) {
			continue
		}
		at, seen := listed[end.thing]
		if !seen {
			at = len(things)
			listed[end.thing] = at
			things = append(things, LinkedThing{Kind: thing.kind, ID: thing.id, MadeAt: thing.madeAt, CitedAt: row.createdAt})
		}
		things[at].rows = append(things[at].rows, row)
	}
	return things, nil
}

func linkedWithin(ctx context.Context, q BatchQueryer, who model.Actor, query Query) ([]LinkedThing, error) {
	edges, err := EdgesWithin(ctx, q, who, query)
	if err != nil {
		return nil, err
	}
	things, listed := []LinkedThing{}, map[Target]int{}
	for _, edge := range edges {
		if edge.At != nil && edge.At.Kind == query.Kind && edge.At.ID == query.ID {
			edge.At = nil
		}
		source := Target{Kind: edge.Node.Kind, ID: edge.Node.ID}
		at, seen := listed[source]
		if !seen {
			at = len(things)
			listed[source] = at
			things = append(things, LinkedThing{Kind: source.Kind, ID: source.ID, MadeAt: edge.Node.MadeAt, CitedAt: edge.CreatedAt})
		}
		things[at].within = append(things[at].within, edge)
	}
	return things, nil
}

func (query Query) leavesOut(thing placedNode) bool {
	return query.ExcludeOwn && thing.issue != nil && *thing.issue == query.ID
}

// LoadLinkedThings is the node and the name of each of things, and the links of each thing in
// turn, newest first, as Edges answers them, with the words of a document's mention in the place
// of the document's name (SetDocumentMentionExcerpts). query is the one that LinkedThings listed
// things for.
func LoadLinkedThings(ctx context.Context, q BatchQueryer, who model.Actor, query Query, things []LinkedThing) ([]NamedThing, []Edge, error) {
	lookups, rows := make([]edgeRow, len(things)), []edgeRow{}
	for index, thing := range things {
		lookups[index] = edgeRow{otherKind: thing.Kind, otherID: thing.ID}
		rows = append(rows, thing.rows...)
	}
	read, nodes, err := queueNodes(ctx, who, false, allScopes, lookups, nodeRegistry)
	if err != nil {
		return nil, nil, err
	}
	readEnds, ends, err := queueNodes(ctx, who, query.Direction == "out", allScopes, edgeEnds(query, rows), nodeRegistry)
	if err != nil {
		return nil, nil, err
	}
	read.loads = append(read.loads, readEnds.loads...)
	if err := read.send(ctx, q); err != nil {
		return nil, nil, err
	}
	named := make([]NamedThing, len(things))
	for index, thing := range things {
		node, found := nodes[[2]string{thing.Kind, thing.ID}]
		if !found {
			return nil, nil, fmt.Errorf("refs: the %s %s was listed and did not load in the same snapshot", thing.Kind, thing.ID)
		}
		named[index] = NamedThing{Node: node.GraphNode, Name: node.name(query.Origins)}
	}
	edges := make([]Edge, 0, len(rows))
	for _, edge := range edgesOf(query, rows, ends) {
		edges = append(edges, edge.Edge)
	}
	if len(edges) != len(rows) {
		return nil, nil, fmt.Errorf("refs: %d links of %s %s were listed and %d loaded in the same snapshot", len(rows), query.Kind, query.ID, len(edges))
	}
	for _, thing := range things {
		edges = append(edges, thing.within...)
	}
	if query.Direction == "in" {
		if err := SetDocumentMentionExcerpts(ctx, q, who, query, edges); err != nil {
			return nil, nil, err
		}
	}
	return named, edges, nil
}

// LinkedPageLinks is the most links that a page of linked things holds.
const LinkedPageLinks = 5000

const linkedByNewestLink = "cited_at"

// LinkedOrders are the orders of a list of linked things: by when each was made, which never
// changes, and by its newest link, which moves. Each is read backwards to start with the newest,
// and a thing whose time nothing records is then the last. The order by the newest link is read
// backwards alone.
var LinkedOrders = []keyset.Order{
	{Name: "made_at", Fixed: true, Columns: []keyset.Column{{Type: keyset.Time, Empty: keyset.EmptyFirst}, {Type: keyset.Text}, {Type: keyset.Text}}},
	{Name: linkedByNewestLink, Columns: []keyset.Column{{Type: keyset.Time}, {Type: keyset.Text}, {Type: keyset.Text}}},
}

// Place is where the thing stands in one of LinkedOrders.
func (t LinkedThing) Place(order keyset.Order) keyset.Place {
	place, at := keyset.Place{{}, keyset.TextValue(t.Kind), keyset.TextValue(t.ID)}, t.MadeAt
	if order.Name == linkedByNewestLink {
		at = &t.CitedAt
	}
	if at != nil {
		place[0] = keyset.IntegerValue(at.UnixMicro())
	}
	return place
}

// LinkedPage is the page of things that window asks for, and the address of the page behind it, or
// nil where none is. It sorts things. The page ends before a thing whose links would take it past
// LinkedPageLinks, and a thing that has more alone is a page of its own, since a page never holds a
// part of a thing's links.
func LinkedPage(window keyset.Page, order keyset.Order, things []LinkedThing) ([]LinkedThing, *string) {
	place := func(thing LinkedThing) keyset.Place { return thing.Place(order) }
	whole := window
	whole.Limit = len(things) + 1
	behind, _ := keyset.Sort(whole, things, place)
	links := 0
	for at, thing := range behind[:min(len(behind), window.Limit)] {
		if links += thing.Links(); at > 0 && links > LinkedPageLinks {
			window.Limit = at
			break
		}
	}
	return keyset.Cut(window, behind[:min(len(behind), window.Fetch())], place)
}

// LinkedIntoIssue is LinkedPage of LinkedThings for a query of what links into an issue. It reads
// the links without the rule of who may read them, puts the things they come from in order, and
// holds the links of a few things at a time to that rule until the page is full. So the page of an
// issue with very many links costs what the links on it do, and not the rule for each link.
func LinkedIntoIssue(ctx context.Context, q BatchQueryer, who model.Actor, query Query, window keyset.Page, order keyset.Order) ([]LinkedThing, *string, error) {
	waiting, err := waitingThings(ctx, q, who, query, window, order)
	if err != nil {
		return nil, nil, err
	}
	found := []LinkedThing{}
	for batch := referencedByFirstChecks; len(waiting) > 0; batch = min(2*batch, referencedByMostChecks) {
		certain := slices.DeleteFunc(slices.Clone(found), func(thing LinkedThing) bool { return !standsBefore(thing, waiting[0], order) })
		if page, next := LinkedPage(window, order, certain); next != nil {
			return page, next, nil
		}
		var keys []inEdgeKey
		for len(waiting) > 0 && (len(keys) == 0 || len(keys)+len(waiting[0].links) <= batch) {
			keys, waiting = append(keys, waiting[0].links...), waiting[1:]
		}
		checked := query
		checked.list = checkRead(keys)
		things, err := LinkedThings(ctx, q, who, checked)
		if err != nil {
			return nil, nil, err
		}
		found = append(found, things...)
	}
	page, next := LinkedPage(window, order, found)
	return page, next, nil
}

type waitingThing struct {
	LinkedThing
	links []inEdgeKey
}

func standsBefore(thing LinkedThing, waiting waitingThing, order keyset.Order) bool {
	byTime := keyset.Order{Name: order.Name, Columns: order.Columns[:1]}
	return byTime.Compare(thing.Place(order), waiting.Place(order)) < 0
}

func waitingThings(ctx context.Context, q BatchQueryer, who model.Actor, query Query, window keyset.Page, order keyset.Order) ([]waitingThing, error) {
	candidates, err := readReferencedByCandidates(ctx, q, candidatesStatement(), query.ID)
	if err != nil {
		return nil, err
	}
	waiting, listed := []waitingThing{}, map[string]int{}
	for _, candidate := range candidates {
		if !query.mayAnswer(candidate.key.kind) {
			continue
		}
		at, seen := listed[candidate.source]
		if !seen {
			at = len(waiting)
			listed[candidate.source] = at
			source := candidate.sourceTarget()
			waiting = append(waiting, waitingThing{LinkedThing: LinkedThing{Kind: source.Kind, ID: source.ID, CitedAt: candidate.createdAt}})
		}
		waiting[at].links = append(waiting[at].links, candidate.key)
	}
	if order.Fixed {
		if waiting, err = madeThings(ctx, q, who, query, waiting); err != nil {
			return nil, err
		}
		waiting = slices.DeleteFunc(waiting, func(thing waitingThing) bool {
			return window.After != nil && order.Compare(thing.Place(order), window.After) <= 0
		})
	}
	slices.SortStableFunc(waiting, func(left, right waitingThing) int { return order.Compare(left.Place(order), right.Place(order)) })
	return waiting, nil
}

func (query Query) mayAnswer(kind string) bool {
	names := []string{kind}
	for _, edge := range blockwire.RenamedEdges {
		switch kind {
		case edge.Old:
			names = append(names, edge.New)
		case edge.New:
			names = append(names, edge.Old)
		}
	}
	asked := func(name string) bool { return slices.Contains(query.Kinds, name) }
	left := func(name string) bool { return !slices.Contains(query.ExcludeKinds, name) }
	return (len(query.Kinds) == 0 || slices.ContainsFunc(names, asked)) && slices.ContainsFunc(names, left)
}

func madeThings(ctx context.Context, q BatchQueryer, who model.Actor, query Query, waiting []waitingThing) ([]waitingThing, error) {
	lookups := make([]edgeRow, len(waiting))
	for index, thing := range waiting {
		lookups[index] = edgeRow{otherKind: thing.Kind, otherID: thing.ID}
	}
	read, _, err := queueNodes(ctx, who, true, noScopes, lookups, nodeRegistry)
	if err != nil {
		return nil, err
	}
	for _, load := range read.loads {
		if load.kind == graphstore.KindArtifact {
			load.identity = unretiredRowIdentity
		}
	}
	placed, err := read.placed(ctx, q)
	if err != nil {
		return nil, err
	}
	made := waiting[:0]
	for _, thing := range waiting {
		if held, found := placed[[2]string{thing.Kind, thing.ID}]; found && !query.leavesOut(held) {
			thing.Kind, thing.ID, thing.MadeAt = held.kind, held.id, held.madeAt
			made = append(made, thing)
		}
	}
	return made, nil
}

func edgeEnds(query Query, rows []edgeRow) []edgeRow {
	ends, atKind := slices.Clone(rows), blockKindAt(query.Kind)
	for _, row := range rows {
		if row.atBlock != nil {
			ends = append(ends, edgeRow{otherKind: atKind, otherID: *row.atBlock})
		}
	}
	return ends
}

func edgesOf(query Query, rows []edgeRow, nodes map[[2]string]resolvedNode) []resolvedEdge {
	atKind := blockKindAt(query.Kind)
	edges := make([]resolvedEdge, 0, len(rows))
	for _, row := range rows {
		node, found := nodes[[2]string{row.otherKind, row.otherID}]
		if !found {
			continue
		}
		edge := edgeOf(row, node, query)
		if row.atBlock != nil {
			block, found := nodes[[2]string{atKind, *row.atBlock}]
			if !found {
				continue
			}
			edge.Block = &block.GraphNode
		}
		edges = append(edges, edge)
	}
	return edges
}
