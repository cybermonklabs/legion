package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// resolvedNode is a graph node with the text an excerpt is cut from: a block's is its stored
// excerpt, already cut, and a finding's (graphstore.KindLensBlock) its whole text, since the store
// holds no excerpt of a finding (loadReasoningNodes). wholeText says a read of the node's own
// address answers that text whole as the node's Text (Node), which an interaction's loader says
// of a run's words (spec requirement r-interaction): an edge at the run cuts them at excerptRunes,
// and the run's own address answers every word of them. askPart is the type of a part of an ask
// (AskParts), on that part's node alone, and documentName the name of the project document an ask
// or a comment is written on (projectDocumentName), on that item's node and on the node of a block
// of it; each is "" on every other node. An issue's carries its status too, as its issues.status
// column stores it. Only loadIssueNodes reads a status, so every other node's is "". uncutBlock says
// that a block's text is the whole of what the reader may read of it, not its stored excerpt
// (visibleBlockTextSQL). A document's
// block carries textSum, the text_sha256 its row holds beside its stored excerpt (loadBlockNodes),
// and every other node's is "".
type resolvedNode struct {
	model.GraphNode
	text         string
	textSum      string
	refKey       string
	wholeText    bool
	askPart      string
	documentName string
	status       string
	direct       bool
	piece        bool
	uncutBlock   bool
}

func (n resolvedNode) nameCut() (cut mentions.Cut, whole bool) {
	switch {
	case n.Kind == graphstore.KindLensBlock:
		return findingCut(n.text), false
	case n.uncutBlock:
		return BlockCut(n.text), false
	case n.BlockID != "":
		return mentions.Cut{}, true
	}
	return ItemCut(n.text), false
}

func nodeNames(ctx context.Context, reads *doctext.DisplayReads, nodes []resolvedNode, origins text.Origins) []string {
	names := make([]string, len(nodes))
	var cuts []mentions.Cut
	var of []int
	for index, node := range nodes {
		cut, whole := node.nameCut()
		if whole {
			names[index] = node.text
			continue
		}
		cuts, of = append(cuts, cut), append(of, index)
	}
	for at, head := range reads.Heads(ctx, cuts, origins) {
		names[of[at]] = head
	}
	return names
}

func nodeNamesByKey(ctx context.Context, reads *doctext.DisplayReads, nodes map[[2]string]resolvedNode, origins text.Origins) map[[2]string]string {
	keys := slices.SortedFunc(maps.Keys(nodes), func(left, right [2]string) int { return slices.Compare(left[:], right[:]) })
	listed := make([]resolvedNode, len(keys))
	for index, key := range keys {
		listed[index] = nodes[key]
	}
	names := make(map[[2]string]string, len(keys))
	for index, name := range nodeNames(ctx, reads, listed, origins) {
		names[keys[index]] = name
	}
	return names
}

func resolveNodes(ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, scopes nodeScopes, rows []edgeRow) (map[[2]string]resolvedNode, error) {
	return resolveNodesWith(ctx, q, who, byRefKey, scopes, rows, nodeRegistry)
}

type nodeScopes int

const (
	noScopes nodeScopes = iota
	allScopes
)

func (scopes nodeScopes) column(column func() string) string {
	if scopes == noScopes {
		return `null::text`
	}
	return column()
}

func (scopes nodeScopes) named(scope *string) model.NamedDocument {
	if scopes == noScopes {
		return model.NamedDocument{}
	}
	return model.NamedDocumentOf(model.ScopeNamed(scope))
}

// resolveNodesWith is resolveNodes resolving each kind through registry in place of nodeRegistry,
// as a build whose registry is registry would: a test reads an older build's answer through it
// without writing the package's registry under every other test of the process.
func resolveNodesWith(ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, scopes nodeScopes, rows []edgeRow, registry map[string]nodeKind) (map[[2]string]resolvedNode, error) {
	read, nodes, err := queueNodes(ctx, who, byRefKey, scopes, rows, registry)
	if err != nil {
		return nil, err
	}
	if err := read.send(ctx, q); err != nil {
		return nil, err
	}
	return nodes, nil
}

func queueNodes(ctx context.Context, who model.Actor, byRefKey bool, scopes nodeScopes, rows []edgeRow, registry map[string]nodeKind) (*nodeRead, map[[2]string]resolvedNode, error) {
	if _, err := readerAccess(who); err != nil {
		return nil, nil, err
	}
	byKind := make(map[string][]string)
	seen := make(map[[2]string]struct{})
	for _, row := range rows {
		key := [2]string{row.otherKind, row.otherID}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		byKind[row.otherKind] = append(byKind[row.otherKind], row.otherID)
	}
	nodes := make(map[[2]string]resolvedNode, len(seen))
	read := &nodeRead{who: who, scopes: scopes, results: allowsResultNodes(ctx), successorOf: confirmedSuccessorsOf(ctx)}
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		load := registry[kind].load
		if load == nil {
			// A kind this build cannot address is a node a newer build added, read while both
			// builds serve one graph_edges: its edges are omitted, as an edge whose other end no
			// longer exists is. A kind the registry resolves no nodes of is omitted the same way.
			continue
		}
		queued := len(read.loads)
		if err := load(read, kind, byRefKey, byKind[kind], nodes); err != nil {
			return nil, nil, err
		}
		for _, load := range read.loads[queued:] {
			load.kind = kind
		}
	}
	return read, nodes, nil
}

type nodeRead struct {
	who         model.Actor
	scopes      nodeScopes
	results     bool
	successorOf []string
	loads       []*nodeLoad
}

type nodeLoad struct {
	what, sql string
	args      []any
	ownPlan   bool
	scan      func(pgx.CollectableRow) error
	kind      string
	identity  rowIdentity
}

type rowIdentity struct{ columns, node, direct string }

func rowIs(kind, columns string) rowIdentity {
	return rowIdentity{columns: columns, node: `node_id, '` + kind + `', node_id, coalesce(node_project, '')`}
}

func (r *nodeRead) queue(what, sql string, args []any, scan func(pgx.CollectableRow) error) *nodeLoad {
	load := &nodeLoad{what: what, sql: sql, args: args, scan: scan}
	r.loads = append(r.loads, load)
	return load
}

type oneTripSender interface {
	SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

const (
	planForItsValues = `select set_config('plan_cache_mode', 'force_custom_plan', true)`
	planAsTheSession = `select set_config('plan_cache_mode', null, true)`
)

func (r *nodeRead) send(ctx context.Context, q store.Queryer) error {
	sender, batched := q.(oneTripSender)
	if !batched {
		for _, load := range r.loads {
			args := load.args
			if load.ownPlan {
				args = plannedWithValues(args)
			}
			if err := load.read(q.Query(ctx, load.sql, args...)); err != nil {
				return err
			}
		}
		return nil
	}
	if len(r.loads) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	r.queueIn(batch)
	return sender.SendBatchInOneTrip(ctx, batch).Close()
}

func (r *nodeRead) queueIn(batch *pgx.Batch) {
	for _, load := range r.loads {
		if load.ownPlan {
			batch.Queue(planForItsValues)
		}
		batch.Queue(load.sql, load.args...).Fn = func(results pgx.BatchResults) error { return load.read(results.Query()) }
		if load.ownPlan {
			batch.Queue(planAsTheSession)
		}
	}
}

func (l *nodeLoad) read(rows pgx.Rows, err error) error {
	if err != nil {
		return fmt.Errorf("load %s nodes: %w", l.what, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := l.scan(rows); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("load %s nodes: %w", l.what, err)
	}
	return nil
}

// storedActor decodes a single-actor column (a creator, an author, an event's actor, an edit's
// editor) as a node's actors, a list of that one actor. SQL NULL (a left join that found no row,
// an edit that names no editor) and JSON null are nobody recorded, the empty list; any other value
// that does not decode as a model.Actor fails the read.
func storedActor(raw []byte) ([]model.Actor, error) {
	var actor *model.Actor
	if raw != nil {
		if err := json.Unmarshal(raw, &actor); err != nil {
			return nil, fmt.Errorf("decode actor: %w", err)
		}
	}
	if actor == nil {
		return []model.Actor{}, nil
	}
	return []model.Actor{*actor}, nil
}

// storedActors decodes a list column (a version's authors) as a node's actors. SQL NULL (a left
// join that found no version) and JSON null are nobody recorded, the empty list, as is an empty
// list; any other value that does not decode as a list of model.Actor fails the read.
func storedActors(raw []byte) ([]model.Actor, error) {
	var actors []model.Actor
	if raw != nil {
		if err := json.Unmarshal(raw, &actors); err != nil {
			return nil, fmt.Errorf("decode actors: %w", err)
		}
	}
	if actors == nil {
		return []model.Actor{}, nil
	}
	return actors, nil
}

// setMadeAndChanged sets node's maker, the single-actor column madeBy (storedActor), and its last
// change, which is the maker until changedAt is set and then changedBy as decodeChanged reads it
// (storedActor or storedActors). A column that does not decode fails, naming node's kind and id.
func setMadeAndChanged(node *model.GraphNode, madeBy []byte, madeAt time.Time, changedBy []byte, changedAt *time.Time, decodeChanged func([]byte) ([]model.Actor, error)) error {
	makers, err := storedActor(madeBy)
	if err != nil {
		return fmt.Errorf("decode the maker of %s %s: %w", node.Kind, node.ID, err)
	}
	node.MadeBy, node.MadeAt = makers, &madeAt
	node.ChangedBy, node.ChangedAt = node.MadeBy, node.MadeAt
	if changedAt != nil {
		changers, err := decodeChanged(changedBy)
		if err != nil {
			return fmt.Errorf("decode the last change of %s %s: %w", node.Kind, node.ID, err)
		}
		node.ChangedBy, node.ChangedAt = changers, changedAt
	}
	return nil
}
