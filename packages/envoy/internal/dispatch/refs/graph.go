package refs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Query selects one node's edges. Direction "in" reads edges pointing at the node (Kind, ID
// are its to_kind, to_id: ref_key for artifacts); "out" reads edges it writes (from_kind,
// from_id: the uuid for artifacts). Kinds narrows edge types; DependencyKind keeps the depends_on
// edges of that kind alone; Since keeps mentions whose source_seq is greater, and Through those
// whose source_seq is at or below it; either excludes every structural edge.
//
// A document's read also lists the edges at its current blocks: on "in", every edge pointing at
// one of them, and on "out", every link one of them holds; each such edge names that block as
// GraphEdge.Block. A comment's read does the same with the item's blocks. A document's or
// comment's own mention of a target one of its blocks also cites is listed from that block alone,
// so each link shows once, where its block holds it. A message's read, and a read of a message's
// block, is the read of the comment with the same id, or of its block (MovedPostTarget): no edge
// that starts at a message or at one of its blocks is listed (releaseOneEdge), and an edge that
// ends at one is listed at the comment, or at its block.
// A reply that names a current block of the item read is listed once, under that block: its
// replies_to edge to the item itself (a comment's thread root) is not listed.
// A reply whose answers names the comment its replies_to names is listed once, by replies_to,
// wherever replies_to is listed.
// A direct post, a comment of no issue and no document, counts as no reference of what its text
// names, for a reader of its conversation too: on "in" no mention and no link of a kind that the
// block schema declares is listed from one. Its replies_to and answers edges are listed, and "out"
// reads what the post itself names.
type Query struct {
	// Origins are the server's origins the caller reads with, whose dashboard URLs an edge's
	// excerpt is cut around as references (itemExcerpt).
	Origins        text.Origins
	Direction      string
	Kind           string
	ID             string
	Kinds          []string
	DependencyKind string
	// ExcludeKinds drops edge kinds the caller never means by "referenced by": an ask's
	// inbound `replies_to` edges are its own clarification thread, which its card renders.
	ExcludeKinds []string
	Since        *int64
	// Through bounds a Since read at a safe horizon of the event log (events.Horizon), at or
	// below which every event is final: event ids are not commit order, so a caller that moved
	// its since past a returned edge's source_seq would never be shown an edge whose event
	// drew a lower id and committed later.
	Through *int64
	// WholeDocuments, on a document's "in" read, lists the items and documents that cite it or
	// one of its current blocks, and no block: a citing document is listed by its own edges,
	// and an ask that cites it from a part by its ask row.
	WholeDocuments bool
	// Within, on an issue's "in" read of WithinKinds, reads the edges that end inside the issue beside
	// those that end at it: at a document, an ask, a comment or a message of the issue, or at a block
	// of one. Edge.At names where such an edge ends.
	Within bool
	list   listRead
}

type inEdgeKey struct {
	kind, fromKind, fromID string
}

// AskBacklinkExclusions is what "referenced by" never means for an ask: its own clarification
// thread, which every ask surface renders inline, and its own parts, each part_of it, which are
// the ask's own text. The count on a card and the rows its panel opens read the same exclusion.
var AskBacklinkExclusions = []string{"replies_to", "part_of"}

// resolvedEdge is an edge a read answers plus the ref_key of an artifact node, which the legacy
// referenced-by shape still reports.
type resolvedEdge struct {
	Edge
	refKey string
}

// Edge carries a graph edge and the source its excerpt was cut from. The unexported source stays
// off the wire; JSON has exactly model.GraphEdge's fields. ReplaceExcerpt changes the excerpt
// and its source together, and the source names the excerpt it was recorded for, so an excerpt
// written to the embedded field any other way carries no source. At is the node within an issue
// that the edge ends at, which Query.Within alone sets.
type Edge struct {
	model.GraphEdge
	At       *model.GraphNode `json:"-"`
	source   ExcerptSource
	sourceOf *model.GraphExcerpt
}

// Source is what the edge's excerpt was cut from: none for an edge with no excerpt, none for an
// excerpt cut from a text the read does not hold, and none for an excerpt that ReplaceExcerpt did
// not set.
func (e *Edge) Source() ExcerptSource {
	if e.Excerpt == nil || e.Excerpt != e.sourceOf {
		return ExcerptSource{}
	}
	return e.source
}

// ReplaceExcerpt sets the edge's excerpt to excerpt, which was cut from source: the zero
// ExcerptSource where the read holds no text the excerpt was cut from, as for a stored cut
// (StoredExcerptsOf).
func (e *Edge) ReplaceExcerpt(excerpt *model.GraphExcerpt, source ExcerptSource) {
	e.Excerpt, e.source, e.sourceOf = excerpt, source, excerpt
}

// ExcerptSource is what an edge's excerpt was cut from, as the read that answers the edge knows
// it (Edge.Source): a reader that draws the excerpt reads the excerpt's text against it.
type ExcerptSource struct {
	// Head is the text the read cut the excerpt from: the string the node's loader scanned - an
	// issue's title, a document's name, an ask's question, the start of a comment's or a message's
	// body (itemExcerptWindowSQL), a component's title, a finding's or a run's words, and each other
	// node's own text - whose head the excerpt is (resolvedNode.name). It is "" for an excerpt the
	// read did not cut, a block's stored excerpt.
	Head string
	// BlockSum is, for a document block's stored excerpt, the text_sha256 of its document_blocks
	// row: the SHA-256 (hex, BlockTextSum) of the block's text, which the index writes in the row
	// that holds the excerpt it cut from that text (BlockIndexing). It is "" for every other
	// excerpt, a block of an ask, a comment or a message among them.
	BlockSum string
}

type edgeRow struct {
	kind      string
	otherKind string
	otherID   string
	createdAt time.Time
	sourceSeq *int64
	// atBlock is the node id of the queried document's, comment's, message's or ask's block at
	// the queried end — a part, for an ask — on such a read of an edge at one of its blocks.
	atBlock        *string
	dependencyKind *string
}

//carry:part edge_statement.go

func itemRead(query Query) (ItemKind, bool) {
	kind := ItemKind(query.Kind)
	if !slices.Contains(itemKinds, kind) {
		return "", false
	}
	if id, err := uuid.Parse(query.ID); err != nil || id.String() != query.ID {
		return "", false
	}
	return kind, true
}

// blockKindAt is the storage kind of the blocks a read of a node of kind lists edges at: a
// document's blocks, or an ask's or a comment's.
func blockKindAt(kind string) string {
	if item := ItemKind(kind); slices.Contains(itemKinds, item) {
		return item.BlockKind()
	}
	return "block"
}

// Edges reads a node's edges from text_links and graph_ties, newest first, with the other end of each
// resolved to a node and an excerpt of its text. An edge whose other end no longer exists is
// omitted, and so is one whose other end is a node kind this build does not know; on a
// document's read, so is one at a block that no longer exists. An edge whose other end is a
// block carries that block's stored excerpt. Document mentions carry the source's name as
// excerpt; SetDocumentMentionExcerpts replaces it with the first block that holds the link.
//
// who is the person or session the read acts for, which decides which nodes it answers at all:
// an edge whose other end is reserved for its author is absent for every other reader, and so
// is one at a block that is (visibility.go), and so is an edge whose other end who's viewer may
// not read (nodeKind.access), as an edge to an address no node holds is. Each edge carries what
// its excerpt was cut from (Edge.Source): the string the node's loader scanned where the read cut
// the excerpt from it, and a document block's text_sha256 where the excerpt is the block's stored
// one.
//
// All the edges into an issue and all the edges out of a document (query.Within false) are read under
// force_generic_plan. For these two, Postgres costs each custom plan below the generic one, so by its
// own choice it plans the whole view again at every read. A read of named edges is planned for its
// values at every read.
func Edges(ctx context.Context, q BatchQueryer, who model.Actor, query Query) ([]Edge, error) {
	resolved, err := resolveEdges(ctx, q, who, query)
	if err != nil {
		return nil, err
	}
	edges := make([]Edge, len(resolved))
	for index := range resolved {
		edges[index] = resolved[index].Edge
	}
	return edges, nil
}

func resolveEdges(ctx context.Context, q BatchQueryer, who model.Actor, query Query) ([]resolvedEdge, error) {
	if query.Within {
		return edgesWithin(ctx, q, who, query)
	}
	rows, err := readEdgeRows(ctx, q, who, query)
	if err != nil {
		return nil, err
	}
	lookups := rows
	readKind, _ := MovedPostTarget(query.Kind, query.ID)
	atKind := blockKindAt(readKind)
	for _, row := range rows {
		if row.atBlock != nil {
			lookups = append(lookups, edgeRow{otherKind: atKind, otherID: *row.atBlock})
		}
	}
	nodes, err := resolveNodes(ctx, q, who, query.Direction == "out", allScopes, lookups)
	if err != nil {
		return nil, err
	}
	edges := make([]resolvedEdge, 0, len(rows))
	for _, row := range rows {
		node, found := nodes[[2]string{row.otherKind, row.otherID}]
		if !found || (query.Direction == "in" && node.direct && isTextLink(row.kind)) {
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
	return edges, nil
}

func edgeOf(row edgeRow, node resolvedNode, query Query) resolvedEdge {
	edge := resolvedEdge{
		Edge: Edge{GraphEdge: model.GraphEdge{
			Kind:      row.kind,
			Direction: query.Direction,
			Node:      node.GraphNode,
			CreatedAt: row.createdAt,
			SourceSeq: row.sourceSeq,
		}},
		refKey: node.refKey,
	}
	if row.dependencyKind != nil {
		edge.DependencyKind = *row.dependencyKind
	}
	if excerpt := excerptOf(node, query.Origins); excerpt != nil {
		edge.ReplaceExcerpt(excerpt, excerptSourceOf(node))
	}
	return edge
}

// excerptOf is the excerpt an edge at node shows: its name under origins, the server's
// (resolvedNode.name), a block's stored excerpt with its block id and the head of any other
// node's own text, and nil for a node that has no text.
func excerptOf(node resolvedNode, origins text.Origins) *model.GraphExcerpt {
	switch {
	case node.uncutBlock && node.text == "":
		return nil
	case node.BlockID != "":
		// A block's stored excerpt is already cut by BlockExcerpt, the excerpt a document's
		// mention shows.
		return &model.GraphExcerpt{BlockID: node.BlockID, Text: node.name(origins)}
	case node.text != "":
		return &model.GraphExcerpt{Text: node.name(origins)}
	}
	return nil
}

// excerptSourceOf is what the excerpt an edge at node shows was cut from (excerptOf): the node's
// own text, where the read cuts the excerpt from it (resolvedNode.name), and for a block's stored
// excerpt the sum of the text its document's index cut it from, which only a document's block
// carries (resolvedNode.textSum).
func excerptSourceOf(node resolvedNode) ExcerptSource {
	if isFinding(node.GraphNode) || node.BlockID == "" || node.uncutBlock {
		return ExcerptSource{Head: node.text}
	}
	return ExcerptSource{BlockSum: node.textSum}
}

// EdgesTag follows the select that opens the statement readEdgeRows sends, so that the query text
// pg_stat_statements and pg_stat_activity show for the graph's edge read names it apart from the
// node loads that follow it: resolveNodes' loaders send their statements without it. It
// follows the select and does not start the statement because pg_stat_statements stores a
// statement's text from its first token, and so drops a comment before it.
const EdgesTag = "/* refs.Edges */"

<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
// readEdgeRows reads the rows a query lists, as arms over graph_edges that its filters then
// narrow. A read of a message, or of a block of one, is the read of the comment, or the comment's
// block, with the same id (MovedPostTarget). A document's, comment's or ask's read adds the edges
// at its blocks — an ask's parts among them (see Query) — and every inbound read lists an item's
// mention from the block holding it (heldByABlock). A whole-document read lists each citer by its
// item instead, an ask citing the document from a part included (asksCitingTheDocument). The
// statement it sends opens with `select` and then EdgesTag.
//
// An inbound read's arm over the node's blocks reads the node's current block ids once, and then
// each link table by its index of targets for each id (keyedBlockArm), never graph_edges with
// to_id in those ids: the planner does not push that set into the view's arms, so that form read
// refs by to_kind alone and hash-joined every block of that kind before a semi-join kept the
// node's own. Measured at --scale 1 with jit off, it took 165 of the 166 ms of the statement for
// the seed's root message with the most replies and 205 of the 261 ms of the one for the seed's
// anchored document, and it grew with every block link of that kind in the database. The arm over
// the node itself (nodeEdges) reads the links that the tables of comments, asks, documents and
// components hold from those tables, by their keys, and the other links from graph_edges by
// to_kind and to_id, which reach each arm's index.
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
// readEdgeRows reads the rows a query lists, as arms over graph_edges that its filters then
// narrow. A read of a message, or of a block of one, is the read of the comment, or the comment's
// block, with the same id (MovedPostTarget). A document's, comment's or ask's read adds the edges
// at its blocks — an ask's parts among them (see Query) — and every inbound read lists an item's
// mention from the block holding it (heldByABlock). A whole-document read lists each citer by its
// item instead, an ask citing the document from a part included (asksCitingTheDocument). The
// statement it sends opens with `select` and then EdgesTag.
//
// An inbound read's arm over the node's blocks reads the node's current block ids once, and then
// each link table by its index of targets for each id (keyedBlockArm), never graph_edges with
// to_id in those ids: the planner does not push that set into the view's arms, so that form read
// refs by to_kind alone and hash-joined every block of that kind before a semi-join kept the
// node's own. Measured at --scale 1 with jit off, it took 165 of the 166 ms of the statement for
// the seed's root message with the most replies and 205 of the 261 ms of the one for the seed's
// anchored document, and it grew with every block link of that kind in the database. The arm over
// the node itself reads graph_edges by to_kind and to_id, which reach each arm's index.
=======
// readEdgeRows reads the rows a query lists, the links of text_links and the edges of graph_ties. A
// read of a message, or of a block of one, is the read of the comment, or the comment's block, with
// the same id (MovedPostTarget). The statement it sends opens with `select` and then EdgesTag.
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
//
// Every arm carries the visibility predicate of the end it answers, bound from the registry
// (visibility.go) and never applied to the rows in Go: an edge whose far end who may not see is
// no row of this read, and neither is one at a block who may not see. Each predicate is bound
// through the gate (authorOnlyGate), so it reads `graph_nodes` only for an end that can be
// reserved for its author: the far end of an edge, whose kind is a column, is tested on its kind
// in SQL first, and an end whose kind is a literal of the build - a block of the node read, or the
// block holding an edge out of it - binds its kind's predicate only where the gate keeps it
// (gatedKind): a document's block does, and a block of an ask, a comment or a message, which the
// store reserves for nobody, binds none. The count binds each source's predicate whole
// (QueueBacklinkCounts), which the gate equals on every row a writer stores, so a count and the list
// behind it agree on every such row.
//
// Where who's viewer does not see every row (readerAccess), the statement holds each row to the
// access rule of its other end's kind (sourceReadable) before it orders the rows: on an inbound
// read every row, whose other end is the node that cites the one read; on an outbound read only a
// tie, a row that is no text link (textLink), which goes with its far end. A text link out of the
// node stays a row, as the text that holds it does without the far end: the loader withholds that
// end.
//
// The node's own kind is written into the statement as a literal and only its id is bound, as
// the count writes the kind it counts for (backlinkCountSQL). graph_ties is a union of
// arms, most of which fix their from_kind and to_kind as literals of their own, and a kind the
// statement states lets the planner throw every arm that cannot match away before it plans it.
// With the kind bound instead, it can only do that while it plans for the values in hand, so
// Postgres finds its generic plan far dearer than the custom one, keeps making a custom plan
// for every execution, and the read pays for planning the whole view again every time:
// measured on this pod over the chain of 200 blocks, 6.9 ms a step of which 6.5 ms was that
// planning, against 0.4 ms a step once the statement is one plan the connection keeps.
//
// An inbound read compares the far end with its id as a value Postgres reads once, before the
// read, `(select $1::text)`, and not with $1 itself, so the plan it makes for the id in hand is the
// plan it makes for any id. With $1, the custom plan of a node with a handful of edges into it is
// costed far below the generic plan, whose estimate of the edges into a node is the store's
// average (the 5,000 into one node of the read-cost corpus among them), while the custom plan of
// that 5,000-edge node costs far above it. Postgres keeps the generic plan or a custom plan for
// each execution by comparing the two costs over the executions each pooled connection has made of
// the statement, so which plan a read got depended on which nodes that connection happened to read
// first: a connection that had read the 5,000-edge node kept the generic plan, 1.5 ms; one that
// had read only small nodes planned the whole view again for every execution, 20 ms (on this pod,
// for a node with 7 edges into it). With the id read as a value, the generic plan walks
// graph_tuples_as_of_in and the arms' own indexes keyed on the far end, as the custom plan does
// (check c-read-cost).
func readEdgeRows(ctx context.Context, q BatchQueryer, who model.Actor, query Query) ([]edgeRow, error) {
	query.Kind, query.ID = MovedPostTarget(query.Kind, query.ID)
	argument, err := readerAccess(who)
	if err != nil {
		return nil, err
	}
	known := slices.Index(nodeKinds, query.Kind)
	if known < 0 {
		// A kind no loader resolves is the address of no node this build knows, and the
		// arms answer nothing for it, which is what the read answered while the kind was
		// bound: every arm of the view states a kind of its own. The route reaches this
		// read for a node it has already resolved (resolveNodes drops such an end), so this
		// is what keeps a kind out of the statement rather than a case a caller meets.
		return []edgeRow{}, nil
	}
	query.Kind = nodeKinds[known]
	statement, args, err := edgeRowsStatement(who, argument, query)
	if err != nil {
		return nil, err
	}
	if query.list.checked {
		rows, err := q.Query(ctx, statement+edgeRowsOrder, plannedWithValues(args)...)
		if err != nil {
			return nil, fmt.Errorf("read graph edges: %w", err)
		}
		defer rows.Close()
		return scanEdgeRows(rows)
	}
	keepPlan := query.Direction == "in" && query.Kind == "issue" || query.Direction == "out" && query.Kind == "artifact"
	var edges []edgeRow
	err = sendEdgeRead(ctx, q, statement+edgeRowsOrder, args, keepPlan, func(rows pgx.Rows) error {
		edges, err = scanEdgeRows(rows)
		return err
	})
	return edges, err
}

func sendEdgeRead(ctx context.Context, q BatchQueryer, statement string, args []any, keepPlan bool, read func(pgx.Rows) error) error {
	batch := &pgx.Batch{}
	restoreMode := func() {}
	if keepPlan {
		restoreMode = store.QueuePlanCacheMode(batch, "force_generic_plan")
	}
	restoreTimeout := store.QueueStatementTimeout(batch, edgesStatementTimeout)
	batch.Queue(statement, args...).Query(read)
	restoreTimeout()
	restoreMode()
	return q.SendBatch(ctx, batch).Close()
}

func scanEdgeRows(rows pgx.Rows) ([]edgeRow, error) {
	edges := []edgeRow{}
	for rows.Next() {
		var row edgeRow
		if err := rows.Scan(&row.kind, &row.otherKind, &row.otherID, &row.createdAt, &row.sourceSeq, &row.atBlock, &row.dependencyKind); err != nil {
			return nil, fmt.Errorf("scan graph edge: %w", err)
		}
		edges = append(edges, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read graph edges: %w", err)
	}
	return edges, nil
}

//carry:part edge_statement.go

const edgesStatementTimeout = 120 * time.Second

//carry:part edge_statement.go

// Node resolves the node a query addresses, for the person or session who the read acts for.
// Artifacts are addressed by ref_key on the to side of an edge and by uuid on the from side;
// found is false when no such node exists, and false too for a node reserved for an author who
// is not who - a read of such an address answers, byte for byte, what an address nobody holds
// answers (visibility.go).
//
// It is the read of the node's own address, which answers two things no other read of the node
// does: a node whose own address answers its whole text (resolvedNode's wholeText: a run's words)
// carries it as its Text, from the same read and so behind the same predicate, and a run carries
// its frames (interactionFrames), read behind that predicate too. An edge at either shows only the
// head of that text (excerptOf), and an edge at a run no frame of it.
func Node(ctx context.Context, q store.Queryer, who model.Actor, kind, id string, byRefKey bool) (model.GraphNode, bool, error) {
	nodes, err := resolveNodes(ctx, q, who, byRefKey, allScopes, []edgeRow{{otherKind: kind, otherID: id}})
	if err != nil {
		return model.GraphNode{}, false, err
	}
	node, found := nodes[[2]string{kind, id}]
	if node.wholeText {
		node.GraphNode.Text = node.text
	}
	if found && node.Kind == graphstore.KindInteraction {
		if node.Frames, err = interactionFrames(ctx, q, who, node.ID); err != nil {
			return model.GraphNode{}, false, err
		}
	}
	return node.GraphNode, found, nil
}

// QueueItemNode queues in b the read that Node makes of the ask, comment or message id for who.
// Once b's results close with no error, the function it returns answers what Node answers.
func QueueItemNode(b *pgx.Batch, who model.Actor, kind ItemKind, id string) (func() (model.GraphNode, bool), error) {
	if _, err := readerAccess(who); err != nil {
		return nil, err
	}
	read, nodes := &nodeRead{who: who, scopes: allScopes}, map[[2]string]resolvedNode{}
	if err := nodeRegistry[string(kind)].load(read, string(kind), false, []string{id}, nodes); err != nil {
		return nil, err
	}
	read.queueIn(b)
	return func() (model.GraphNode, bool) {
		node, found := nodes[[2]string{string(kind), id}]
		return node.GraphNode, found
	}, nil
}
