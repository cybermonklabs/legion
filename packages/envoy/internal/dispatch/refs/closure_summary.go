package refs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// SummaryLink is one node an issue links to, or that links to the issue. AlsoReferences says that
// a node the issue links to links to the issue too; such a node is no row of the incoming links.
type SummaryLink struct {
	model.ReferenceLink
	AlsoReferences bool
}

// DirectionSummary is an issue's links in one direction: Deliberate every node a link other than a
// mention joins to the issue, in either direction, in Closure's order; MentionCount how many other
// nodes there are, and Mentions the newest of them, newest first by the node's links both ways.
type DirectionSummary struct {
	Deliberate, Mentions []SummaryLink
	MentionCount         int
}

// ClosureSummary is the links of issueKey that Closure lists, out of its own content and into it,
// with the newest mentions of each direction alone. It loads only the nodes it answers. seen says
// whether the reader may be told of a node of a project, empty for a node that has none. Its
// statements must read one snapshot.
func ClosureSummary(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, seen func(project string) bool, mentions int, origins text.Origins) (out, in DirectionSummary, err error) {
	return summarizeClosure(ctx, q, who, issueKey, seen, timedClosureLinks, mentions, origins)
}

// ClosureDeliberate is ClosureSummary over the links other than mentions alone. So a node that both
// kinds of link join to issueKey has here the kinds, the Via, the AlsoReferences and the direction
// of the links other than mentions.
func ClosureDeliberate(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, seen func(project string) bool, origins text.Origins) (out, in []SummaryLink, err error) {
	outgoing, incoming, err := summarizeClosure(ctx, q, who, issueKey, seen, deliberateClosureLinks, 0, origins)
	return outgoing.Deliberate, incoming.Deliberate, err
}

func summarizeClosure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, seen func(project string) bool, links closureStatements, mentions int, origins text.Origins) (out, in DirectionSummary, err error) {
	tagged := taggedQueryer{q}
	outgoing, incoming, err := splitClosure(ctx, tagged, who, issueKey, seen, links)
	if err != nil {
		return out, in, err
	}
	lists := [...][]summaryLink{
		outgoing.deliberate, outgoing.page(0, mentions), incoming.deliberate, incoming.page(0, mentions),
	}
	named, err := loadSummaryLinks(ctx, tagged, who, slices.Concat(lists[:]...), origins)
	if err != nil {
		return out, in, err
	}
	next := func(list []summaryLink) []SummaryLink {
		links := named[:len(list):len(list)]
		named = named[len(list):]
		return links
	}
	out = DirectionSummary{Deliberate: next(lists[0]), Mentions: next(lists[1]), MentionCount: len(outgoing.mentions)}
	in = DirectionSummary{Deliberate: next(lists[2]), Mentions: next(lists[3]), MentionCount: len(incoming.mentions)}
	return out, in, nil
}

// ClosureMentions is limit mentions from offset on of one direction of ClosureSummary, in its
// order, and how many mentions that direction has. It loads only the nodes it answers, and its
// statements must read one snapshot.
func ClosureMentions(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, seen func(project string) bool, incoming bool, offset, limit int, origins text.Origins) ([]SummaryLink, int, error) {
	tagged := taggedQueryer{q}
	list, into, err := splitClosure(ctx, tagged, who, issueKey, seen, timedClosureLinks)
	if err != nil {
		return nil, 0, err
	}
	if incoming {
		list = into
	}
	links, err := loadSummaryLinks(ctx, tagged, who, list.page(offset, limit), origins)
	return links, len(list.mentions), err
}

type summaryLink struct {
	mergedLink
	alsoReferences bool
}

type summaryList struct{ deliberate, mentions []summaryLink }

func (list summaryList) page(offset, limit int) []summaryLink {
	start := min(offset, len(list.mentions))
	return list.mentions[start:min(start+limit, len(list.mentions))]
}

func splitClosure(ctx context.Context, q store.Queryer, who model.Actor, issueKey string, seen func(project string) bool, links closureStatements) (out, in summaryList, err error) {
	outRows, inRows, err := readClosureLinks(ctx, q, who, issueKey, links)
	if err != nil {
		return out, in, err
	}
	nodes, err := nodeIdentities(ctx, q, who, slices.Concat(outRows, inRows))
	if err != nil {
		return out, in, err
	}
	nodeOf := func(lookup [2]string) (nodeIdentity, bool) {
		node, found := nodes[lookup]
		return node, found && seen(node.project)
	}
	outgoing, incoming := mergeLinks(outRows, nodeOf), mergeLinks(inRows, nodeOf)
	type directions struct {
		out, in, deliberate bool
		newest              time.Time
	}
	joined := make(map[nodeIdentity]directions, len(outgoing)+len(incoming))
	for index, links := range [...][]mergedLink{outgoing, incoming} {
		for _, link := range links {
			ways := joined[link.node]
			ways.out, ways.in = ways.out || index == 0, ways.in || index == 1
			if link.newest.After(ways.newest) {
				ways.newest = link.newest
			}
			ways.deliberate = ways.deliberate || slices.ContainsFunc(link.kinds, func(kind string) bool { return kind != "mentions" })
			joined[link.node] = ways
		}
	}
	split := func(links []mergedLink, incoming bool) (list summaryList) {
		for _, link := range links {
			ways := joined[link.node]
			link.newest = ways.newest
			switch {
			case incoming && ways.out:
			case ways.deliberate:
				list.deliberate = append(list.deliberate, summaryLink{link, ways.in && !incoming})
			default:
				list.mentions = append(list.mentions, summaryLink{link, ways.in && !incoming})
			}
		}
		slices.SortFunc(list.mentions, func(left, right summaryLink) int {
			return cmp.Or(right.newest.Compare(left.newest), strings.Compare(left.node.kind, right.node.kind), strings.Compare(left.node.id, right.node.id))
		})
		return list
	}
	return split(outgoing, false), split(incoming, true), nil
}

func nodeIdentities(ctx context.Context, q store.Queryer, who model.Actor, rows []linkRow) (map[[2]string]nodeIdentity, error) {
	lookups := make([]edgeRow, len(rows))
	for index, row := range rows {
		lookups[index] = edgeRow{otherKind: row.kind, otherID: row.id}
	}
	placed, err := placedNodes(ctx, q, who, true, lookups)
	if err != nil {
		return nil, err
	}
	nodes := make(map[[2]string]nodeIdentity, len(placed))
	for lookup, node := range placed {
		nodes[lookup] = node.nodeIdentity
	}
	return nodes, nil
}

type placedNode struct {
	nodeIdentity
	thing  Target
	madeAt *time.Time
	issue  *string
}

func placedNodes(ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, lookups []edgeRow) (map[[2]string]placedNode, error) {
	read, _, err := queueNodes(ctx, who, byRefKey, noScopes, lookups, nodeRegistry)
	if err != nil {
		return nil, err
	}
	return read.placed(ctx, q)
}

func (r *nodeRead) placed(ctx context.Context, q store.Queryer) (map[[2]string]placedNode, error) {
	nodes := map[[2]string]placedNode{}
	for _, load := range r.loads {
		if err := load.identify(nodes); err != nil {
			return nil, err
		}
	}
	return nodes, r.send(ctx, q)
}

type rowIdentity struct{ columns, node, holder, madeAt, issue string }

func rowIs(kind, columns string) rowIdentity {
	return rowIdentity{columns: columns, node: `node_id, '` + kind + `', node_id, coalesce(node_project, '')`, madeAt: `node_made_at`}
}

func itemRowIs(kind ItemKind, columns string) rowIdentity {
	row := rowIs(string(kind), columns)
	row.issue = `node_issue`
	return row
}

func blockRowOf(holder, columns string) rowIdentity {
	return rowIdentity{columns: columns, node: `node_id, 'block', node_id, coalesce(node_project, '')`, holder: `'` + holder + `', holder_id`}
}

func (l *nodeLoad) identify(nodes map[[2]string]placedNode) error {
	if l.identity.node == "" {
		return fmt.Errorf("refs: the loader of the kind %s does not say which node a row of its statement is", l.kind)
	}
	l.sql = `select ` + l.identity.node + `, ` + cmp.Or(l.identity.holder, `null, null`) + `, ` + cmp.Or(l.identity.madeAt, `null::timestamptz`) + `, ` + cmp.Or(l.identity.issue, `null`) + ` from (` + l.sql + `
		) loaded (` + l.identity.columns + `)`
	l.scan = func(row pgx.CollectableRow) error {
		var lookup string
		var node placedNode
		var id, holderKind, holderID *string
		if err := row.Scan(&lookup, &node.kind, &id, &node.project, &holderKind, &holderID, &node.madeAt, &node.issue); err != nil {
			return fmt.Errorf("scan which node a %s is: %w", l.kind, err)
		}
		if id == nil {
			return nil
		}
		node.id = *id
		node.thing = Target{Kind: node.kind, ID: node.id}
		if holderKind != nil && holderID != nil {
			node.thing = Target{Kind: *holderKind, ID: *holderID}
		}
		nodes[[2]string{l.kind, lookup}] = node
		return nil
	}
	return nil
}

func loadSummaryLinks(ctx context.Context, q store.Queryer, who model.Actor, links []summaryLink, origins text.Origins) ([]SummaryLink, error) {
	lookups := make([]edgeRow, len(links))
	for index, link := range links {
		lookups[index] = edgeRow{otherKind: link.lookup[0], otherID: link.lookup[1]}
	}
	nodes, err := resolveNodes(ctx, q, who, true, allScopes, lookups)
	if err != nil {
		return nil, err
	}
	loaded := make([]SummaryLink, len(links))
	for index, link := range links {
		node, found := nodes[link.lookup]
		if !found {
			return nil, fmt.Errorf("refs: the %s %s was listed and did not load in the same snapshot", link.lookup[0], link.lookup[1])
		}
		loaded[index] = SummaryLink{ReferenceLink: link.named(node, origins), AlsoReferences: link.alsoReferences}
	}
	return loaded, nil
}
