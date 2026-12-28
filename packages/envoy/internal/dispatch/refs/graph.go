package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
// GraphEdge.Block. A comment's or a message's read does the same with the item's blocks. A
// document's, comment's or message's own mention of a target one of its blocks also cites is
// listed from that block alone (heldByABlock), so each link shows once, where its block holds it.
// A reply that names a current block of the item read is listed once, under that block: its
// replies_to edge to the item itself (a comment's thread root, the message a message answers) is
// not listed.
// A reply whose answers names the comment its replies_to names is listed once, by replies_to,
// wherever replies_to is listed.
type Query struct {
	Origins        text.Origins
	Direction      string
	Kind           string
	ID             string
	Kinds          []string
	DependencyKind string
	ExcludeKinds   []string
	Since          *int64
	Through        *int64
	WholeDocuments bool
}

// AskBacklinkExclusions is what "referenced by" never means for an ask: its own clarification
// thread, which every ask surface renders inline, and its own parts, each part_of it, which are
// the ask's own text. The count on a card and the rows its panel opens read the same exclusion.
var AskBacklinkExclusions = []string{"replies_to", "part_of"}

type resolvedEdge struct {
	Edge
	refKey string
}

// Edge carries a graph edge and the source its excerpt was cut from. The unexported source stays
// off the wire; JSON has exactly model.GraphEdge's fields. ReplaceExcerpt changes the excerpt
// and its source together, and the source names the excerpt it was recorded for, so an excerpt
// written to the embedded field any other way carries no source.
type Edge struct {
	model.GraphEdge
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
// (StoredExcerpts).
func (e *Edge) ReplaceExcerpt(excerpt *model.GraphExcerpt, source ExcerptSource) {
	e.Excerpt, e.source, e.sourceOf = excerpt, source, excerpt
}

// ExcerptSource is what an edge's excerpt was cut from, as the read that answers the edge knows
// it (Edge.Source): a reader that draws the excerpt reads the excerpt's text against it.
type ExcerptSource struct {
	Head     string
	BlockSum string
}

type edgeRow struct {
	kind           string
	otherKind      string
	otherID        string
	createdAt      time.Time
	sourceSeq      *int64
	atBlock        *string
	dependencyKind *string
}

var itemKinds = []ItemKind{ItemComment, ItemMessage, ItemAsk}

var (
	itemBlockKinds = blockKindList()
	blockNodeKinds = blockKindList("block")
)

func blockKindList(kinds ...string) string {
	listed := slices.Clone(kinds)
	for _, item := range itemKinds {
		listed = append(listed, item.BlockKind())
	}
	return `(` + store.QuoteLiterals(listed) + `)`
}

func heldByABlock(alias string) string {
	holders := []string{blockHolds(alias, "artifact", "block_refs", "artifact_id")}
	for _, item := range itemKinds {
		tables, _ := item.tables()
		holders = append(holders, blockHolds(alias, string(item), tables.refs, tables.item))
	}
	return `(` + alias + `.kind = 'mentions' and (` + strings.Join(holders, " or ") + `))`
}

func blockHolds(alias, fromKind, table, column string) string {
	return `(` + alias + `.from_kind = '` + fromKind + `' and exists (
		select 1 from ` + table + ` b where b.to_kind = ` + alias + `.to_kind and b.to_id = ` + alias + `.to_id
		and b.` + column + `::text = ` + alias + `.from_id))`
}

func edgeFrom(alias string) string {
	return `(case when ` + alias + `.from_kind = 'artifact' and ` + alias + `.kind = '` + graphstore.TupleChangedByRun + `'
		then coalesce((select edge_artifact.id::text from artifacts edge_artifact where edge_artifact.ref_key = ` + alias + `.from_id), ` + alias + `.from_id)
		else ` + alias + `.from_id end)`
}

func blockRefListed(alias, target string) string {
	return `(case when ` + alias + `.node_kind is null
		then ` + alias + `.to_types is null or block_ref_listed(` + alias + `.to_types, ` + target + `)
		else ` + alias + `.kind = 'mentions' or block_ref_listed(block_pointer_targets(` + alias + `.from_node, ` + alias + `.kind), ` + target + `) end)`
}

func textLink(alias, linkKinds string) string {
	return `(` + alias + `.kind = 'mentions' or ` + alias + `.kind = any(` + linkKinds + `::text[]))`
}

func documentBlockIDs(param string) string {
	return `(select d.node_id from document_blocks d join artifacts a on a.id = d.artifact_id where a.ref_key = ` + param + `)`
}

func itemBlockIDs(kind ItemKind, param string) string {
	tables, _ := kind.tables()
	return `(select b.node_id from ` + tables.blocks + ` b where b.` + tables.item + ` = ` + param + `::uuid and ` + itemBlockCurrent + `)`
}

func itemBlockLinks(kind ItemKind) string {
	tables, _ := kind.tables()
	return tables.refs + ` r join ` + tables.blocks + ` b on b.` + tables.item + ` = r.` + tables.item + ` and b.block_id = r.block_id`
}

const itemBlockCurrent = `b.position is not null`

func keyedBlockArm(blockKind, ids, source string) string {
	arms := []string{
		`select r.from_kind, r.from_id, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
				from refs r where r.to_kind = '` + blockKind + `' and r.to_id = k.node_id`,
		`select 'block', b.from_node, b.kind, b.to_kind, b.to_id, b.created_at, b.source_seq
				from block_refs b where b.to_kind = '` + blockKind + `' and b.to_id = k.node_id
				and (b.to_types is null or block_ref_listed(b.to_types, b.to_id)) and ` + rowNamesNoNode(`b.node_kind`),
	}
	for _, item := range itemKinds {
		arms = append(arms, `select '`+item.BlockKind()+`', r.from_node, r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq
				from `+itemBlockLinks(item)+`
				where r.to_kind = '`+blockKind+`' and r.to_id = k.node_id and `+itemBlockCurrent)
	}
	for _, item := range itemKinds {
		if item.BlockKind() == blockKind {
			arms = append(arms, blockRepliesArm(item))
		}
	}
	arms = append(arms, keyedTupleArm(blockKind), keyedStoreArm(blockKind))
	return `select g.kind, g.from_kind, g.from_id, g.created_at, g.source_seq, g.to_id, null::text
			from ` + ids + ` k (node_id)
			cross join lateral (
				` + strings.Join(arms, `
				union all
				`) + `
			) g (from_kind, from_id, kind, to_kind, to_id, created_at, source_seq)
			where ` + source
}

const (
	blockRefTupleRelation = `t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id`
	blockRefTupleFilter   = `t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = b.kind
					and t.to_kind = b.to_kind and t.to_id = b.to_id and t.to_kind <> '` + graphstore.KindValue + `'`
)

func keyedTupleArm(blockKind string) string {
	return `select b.node_kind, b.node_address, b.kind, b.to_kind, b.to_id, newest.at, newest.legacy_source_seq
				from block_refs b
				cross join lateral (` + graphstore.CurrentTupleRead(blockRefTupleRelation,
		`t.at, t.legacy_source_seq, t.asserted`,
		blockRefTupleFilter) + `
				) newest
				where b.to_kind = '` + blockKind + `' and b.to_id = k.node_id and b.node_kind is not null and newest.asserted
				and (b.kind = 'mentions' or block_ref_listed(block_pointer_targets(b.node_address, b.kind), b.to_id))
				and exists (select 1 from graph_nodes live
					where live.kind = b.node_kind and live.id = b.node_address and live.state <> '` + graphstore.StateGone + `')`
}

func keyedStoreArm(blockKind string) string {
	finding := `t.from_kind = '` + BlockNodeKind + `' and ` + graphstore.FindingIDSQL(`t.from_id`)
	pointers := store.QuoteLiterals(storeArmPointers)
	placements := store.QuoteLiterals(slices.Concat(storeArmPlacements, []string{graphstore.TupleAuthoredBy}))
	sources := store.QuoteLiterals([]string{graphstore.KindInteraction, graphstore.KindLens, graphstore.KindRisk, graphstore.KindConstraint})
	return `select ` + graphstore.AddressKindSQL(`newest.from_kind`, `newest.from_id`) + `,
				       newest.from_id, newest.kind, newest.to_kind, newest.to_id, newest.at, newest.legacy_source_seq
				from (` + graphstore.CurrentTupleRead(`t.kind, t.from_kind, t.from_id`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.at, t.legacy_source_seq, t.asserted`,
		`t.to_kind = '`+blockKind+`' and t.to_id = k.node_id
					and (t.kind in (`+pointers+`) or t.kind in (`+placements+`) and (t.from_kind in (`+sources+`) or `+finding+`))`) + `
				) newest
				where newest.asserted and exists (select 1 from graph_nodes live
					where live.kind = newest.from_kind and live.id = newest.from_id and live.state <> '` + graphstore.StateGone + `')`
}

var storeArmPointers = append([]string{graphstore.TupleChangedByRun}, graphstore.PointerKinds()...)

var storeArmPlacements = []string{graphstore.TuplePartOf}

func blockRepliesArm(owner ItemKind) string {
	replies := repliesFrom(owner)
	tables, _ := replies.tables()
	prefix := ""
	switch {
	case owner == ItemAsk:
		prefix = ` and x.replies_to_block like 'ask/%'`
	case replies == ItemComment:
		prefix = ` and x.replies_to_block not like 'ask/%'`
	}
	return `select '` + string(replies) + `', x.id::text, 'replies_to', '` + owner.BlockKind() + `', x.replies_to_block, x.created_at, null::bigint
				from ` + tables.items + ` x where x.replies_to_block = k.node_id` + prefix
}

func repliesToABlockOf(replies, owner ItemKind, alias, param string) string {
	tables, _ := replies.tables()
	return `(` + alias + `.kind = 'replies_to' and ` + alias + `.from_kind = '` + string(replies) + `' and ` + alias + `.from_id in (
		select r.id::text from ` + tables.items + ` r where r.replies_to_block in ` + itemBlockIDs(owner, param) + `))`
}

func repliesFrom(kind ItemKind) ItemKind {
	if kind == ItemMessage {
		return ItemMessage
	}
	return ItemComment
}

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

func blockKindAt(kind string) string {
	if item := ItemKind(kind); slices.Contains(itemKinds, item) {
		return item.BlockKind()
	}
	return "block"
}

// Edges reads a node's edges from graph_edges, newest first, with the other end of each
// resolved to a node and an excerpt of its text. An edge whose other end no longer exists is
// omitted, and so is one whose other end is a node kind this build does not know; on a
// document's read, so is one at a block that no longer exists. An edge whose other end is a
// block carries that block's stored excerpt. Document mentions carry the source's name as
// excerpt; the API replaces it with the containing block.
//
// who is the person or session the read acts for, which decides which nodes it answers at all:
// an edge whose other end is reserved for its author is absent for every other reader, and so
// is one at a block that is (visibility.go), and so is an edge whose other end who's viewer may
// not read (nodeKind.access), as an edge to an address no node holds is. Each edge carries what
// its excerpt was cut from (Edge.Source): the string the node's loader scanned where the read cut
// the excerpt from it, and a document block's text_sha256 where the excerpt is the block's stored
// one.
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
	rows, err := readEdgeRows(ctx, q, who, query)
	if err != nil {
		return nil, err
	}
	lookups := rows
	atKind := blockKindAt(query.Kind)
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
		if !found {
			continue
		}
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
		if row.atBlock != nil {
			block, found := nodes[[2]string{atKind, *row.atBlock}]
			if !found {
				continue
			}
			edge.Block = &block.GraphNode
		}
		if excerpt := excerptOf(node, query.Origins); excerpt != nil {
			edge.ReplaceExcerpt(excerpt, excerptSourceOf(node))
		}
		edges = append(edges, edge)
	}
	return edges, nil
}

func excerptOf(node resolvedNode, origins text.Origins) *model.GraphExcerpt {
	switch {
	case node.BlockID != "":
		return &model.GraphExcerpt{BlockID: node.BlockID, Text: node.name(origins)}
	case node.text != "":
		return &model.GraphExcerpt{Text: node.name(origins)}
	}
	return nil
}

func excerptSourceOf(node resolvedNode) ExcerptSource {
	if node.Kind == graphstore.KindLensBlock || node.BlockID == "" {
		return ExcerptSource{Head: node.text}
	}
	return ExcerptSource{BlockSum: node.textSum}
}

// EdgesTag follows the select that opens the statement readEdgeRows sends, so that the query text
// pg_stat_statements and pg_stat_activity show for the graph's edge read names it apart from the
// node loads that follow it: resolveNodes' loaders send their statements with no such tag. It
// follows the select and does not start the statement because pg_stat_statements stores a
// statement's text from its first token, and so drops a comment before it.
const EdgesTag = "/* refs.Edges */"

func readEdgeRows(ctx context.Context, q BatchQueryer, who model.Actor, query Query) ([]edgeRow, error) {
	argument, err := readerAccess(who)
	if err != nil {
		return nil, err
	}
	known := slices.Index(nodeKinds, query.Kind)
	if known < 0 {
		return []edgeRow{}, nil
	}
	query.Kind = nodeKinds[known]
	kind := `'` + query.Kind + `'`
	args := []any{query.ID}
	id, blocks := "$1", "$2"
	document := query.Kind == "artifact"
	item, itemBlocks := itemRead(query)
	if itemBlocks || (query.Direction == "out" && document) {
		args = append(args, query.ID)
	}
	seen := "$" + strconv.Itoa(len(args)+1)
	args = append(args, VisibilityArg(who))
	var arms string
	switch {
	case query.Direction == "in":
		source := `not ` + heldByABlock("g")
		if document && query.WholeDocuments {
			source = `g.from_kind not in ` + blockNodeKinds
		}
		from := edgeFrom("g")
		source += ` and ` + gatedEnd("g.from_kind", from, false, seen)
		own := source
		if itemBlocks {
			own += ` and not ` + repliesToABlockOf(repliesFrom(item), item, "g", blocks)
		}
		arms = `select g.kind, g.from_kind, ` + from + `, g.created_at, g.source_seq, null::text, g.dependency_kind
			from graph_edges g where g.to_kind = ` + kind + ` and g.to_id = (select ` + id + `::text) and ` + own
		switch {
		case document:
			arms += `
			union all
			` + keyedBlockArm("block", documentBlockIDs(id), source+` and `+gatedKind("block", "g.to_id", seen))
			if query.WholeDocuments {
				arms += `
			union all
			` + asksCitingTheDocument(id, seen)
			}
		case itemBlocks:
			arms += `
			union all
			` + keyedBlockArm(item.BlockKind(), itemBlockIDs(item, blocks), source+` and `+gatedKind(item.BlockKind(), "g.to_id", seen))
		}
	case query.Direction == "out" && document:
		arms = `select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text, g.dependency_kind
			from graph_edges g where g.from_kind = ` + kind + ` and g.from_id = ` + id + ` and not ` + heldByABlock("g") +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text, g.dependency_kind
			from graph_edges g where g.from_kind = ` + kind + ` and g.kind = '` + graphstore.TupleChangedByRun + `'
			and g.from_id = (select a.ref_key from artifacts a where a.id = ` + blocks + `::uuid)` +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select b.kind, b.to_kind, b.to_id, b.created_at, b.source_seq, b.from_node, null::text
			from block_refs b where b.artifact_id = ` + blocks + `::uuid and ` + blockRefListed("b", "b.to_id") +
			` and ` + gatedKind("block", "b.from_node", seen) + ` and ` + gatedEnd("b.to_kind", "b.to_id", true, seen)
	case query.Direction == "out" && itemBlocks:
		tables, _ := item.tables()
		arms = `select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text, g.dependency_kind
			from graph_edges g where g.from_kind = ` + kind + ` and g.from_id = ` + id + ` and not ` + heldByABlock("g") +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen) + `
			union all
			select r.kind, r.to_kind, r.to_id, r.created_at, r.source_seq, r.from_node, null::text
			from ` + itemBlockLinks(item) + `
			where r.` + tables.item + ` = ` + blocks + `::uuid and ` + itemBlockCurrent +
			` and ` + gatedKind(item.BlockKind(), "r.from_node", seen) + ` and ` + gatedEnd("r.to_kind", "r.to_id", true, seen)
	case query.Direction == "out":
		arms = `select g.kind, g.to_kind, g.to_id, g.created_at, g.source_seq, null::text, g.dependency_kind
			from graph_edges g where g.from_kind = ` + kind + ` and g.from_id = ` + id +
			` and ` + gatedEnd("g.to_kind", "g.to_id", true, seen)
	default:
		return nil, fmt.Errorf("reference direction %q must be in or out", query.Direction)
	}
	var sql strings.Builder
	sql.WriteString(`select ` + EdgesTag + ` kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind from (` + arms + `)
		as e (kind, other_kind, other_id, created_at, source_seq, at_block, dependency_kind) where true`)
	if argument != nil {
		viewer := boundOnce(binder(&args), argument)
		if query.Direction == "out" {
			args = append(args, pmdoc.LinkKinds())
			sql.WriteString(" and (" + textLink("e", "$"+strconv.Itoa(len(args))) + " or " + sourceReadable("e.other_kind", "e.other_id", true, viewer) + ")")
		} else {
			sql.WriteString(" and " + sourceReadable("e.other_kind", "e.other_id", false, viewer))
		}
	}
	if len(query.Kinds) > 0 {
		args = append(args, query.Kinds)
		sql.WriteString(" and kind = any($" + strconv.Itoa(len(args)) + ")")
	}
	if len(query.ExcludeKinds) > 0 {
		args = append(args, query.ExcludeKinds)
		sql.WriteString(" and not (kind = any($" + strconv.Itoa(len(args)) + "))")
	}
	if query.DependencyKind != "" {
		args = append(args, query.DependencyKind)
		sql.WriteString(" and kind = 'depends_on' and dependency_kind = $" + strconv.Itoa(len(args)))
	}
	if foldsAnswers(query) {
		if query.Direction == "in" {
			sql.WriteString(" and not (kind = 'answers' and exists (select 1 from comments c where c.id::text = other_id and (c.reply_to::text = " + id)
			if itemBlocks {
				sql.WriteString(" or c.replies_to_block in " + itemBlockIDs(ItemComment, blocks))
			}
			sql.WriteString(")))")
		} else {
			sql.WriteString(` and not (kind = 'answers' and exists (
				select 1 from comments c where c.id::text = ` + id + ` and (c.reply_to::text = other_id or exists (
					select 1 from comment_blocks b where b.node_id = c.replies_to_block
					and b.comment_id::text = other_id and b.position is not null))))`)
		}
	}
	if query.Since != nil {
		args = append(args, *query.Since)
		sql.WriteString(" and source_seq > $" + strconv.Itoa(len(args)))
	}
	if query.Through != nil {
		args = append(args, *query.Through)
		sql.WriteString(" and source_seq <= $" + strconv.Itoa(len(args)))
	}
	sql.WriteString(" order by created_at desc, kind, other_kind, other_id, at_block")
	edges := []edgeRow{}
	batch := &pgx.Batch{}
	restore := store.QueueStatementTimeout(batch, edgesStatementTimeout)
	batch.Queue(sql.String(), args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var row edgeRow
			if err := rows.Scan(&row.kind, &row.otherKind, &row.otherID, &row.createdAt, &row.sourceSeq, &row.atBlock, &row.dependencyKind); err != nil {
				return fmt.Errorf("scan graph edge: %w", err)
			}
			edges = append(edges, row)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read graph edges: %w", err)
		}
		return nil
	})
	restore()
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return edges, nil
}

const edgesStatementTimeout = 120 * time.Second

func foldsAnswers(query Query) bool {
	return query.Kind == "comment" &&
		(len(query.Kinds) == 0 || slices.Contains(query.Kinds, "replies_to")) &&
		!slices.Contains(query.ExcludeKinds, "replies_to")
}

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

// Nodes resolves many nodes at once: each target resolved for who through its kind's loader, in
// one read per kind rather than one per node, and answered under the target it was asked by, as
// an edge at the node carries it - the whole text and the frames of a run are its own address's
// alone (Node). A target that names no node, and a node reserved for an author who is not who, is
// absent from the answer, exactly as Node answers it not found. The targets are addressed as the
// to side of an edge addresses them (TargetOf), so an artifact's id is its ref_key, as in
// TargetNames.
func Nodes(ctx context.Context, q store.Queryer, who model.Actor, targets []Target) (map[Target]model.GraphNode, error) {
	resolved, err := resolveTargets(ctx, q, who, true, targets)
	if err != nil {
		return nil, err
	}
	nodes := make(map[Target]model.GraphNode, len(resolved))
	for key, node := range resolved {
		nodes[Target{Kind: key[0], ID: key[1]}] = node.GraphNode
	}
	return nodes, nil
}

// ExcerptedNode is one node ExcerptedNodes resolves: the node, and the excerpt an edge at it
// shows (excerptOf), nil for a node that has no text.
type ExcerptedNode struct {
	Node    model.GraphNode
	Excerpt *model.GraphExcerpt
}

// ExcerptedNodes is Nodes with each node's excerpt beside it, cut as an edge at the node cuts it:
// a read that lists nodes rather than edges - the proposed nodes of an issue - answers each one
// with the words a reader recognises it by. What it answers and what it leaves out is Nodes'. The
// targets are addressed as the to side of an edge addresses them (TargetOf), so an artifact's id
// is its ref_key, as in TargetNames; origins are the server's, whose dashboard URLs each excerpt
// is cut around as references (excerptOf).
func ExcerptedNodes(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, origins text.Origins) (map[Target]ExcerptedNode, error) {
	resolved, err := resolveTargets(ctx, q, who, true, targets)
	if err != nil {
		return nil, err
	}
	nodes := make(map[Target]ExcerptedNode, len(resolved))
	for key, node := range resolved {
		nodes[Target{Kind: key[0], ID: key[1]}] = ExcerptedNode{Node: node.GraphNode, Excerpt: excerptOf(node, origins)}
	}
	return nodes, nil
}

// TargetName is what TargetNames answers for one target: Name, the words it is named by, and
// the marks of a comment or a message its author corrected, which a target naming the post or a
// block of it carries as the post's graph node does (model.GraphNode): EditedAt, the time of its
// author's last edit, and DeletedAt and DeletedBy, the mark of its author's delete. A target
// naming a document its delete marked carries that delete's DeletedAt and DeletedBy beside its
// name, which the delete keeps. All three are nil on a post that stands as first written, a live
// document and a target of any other kind. Gone is true on the one entry for a target nothing
// addresses now: a block of a deleted post.
//
// Author is the first maker the target's graph node carries (model.GraphNode.MadeBy), on an ask,
// a comment or a message and on a block of one (itemTarget): a comment's or a message's author,
// which a block of either records too, an ask's asker, and for a part of an ask the one that
// made that part, the answerer for its answer (ask_blocks.made_by). It is nil on a target of
// any other kind, on a Gone entry and on a node that records no maker. AskPart is the type of a
// part of an ask (AskParts), "" on every other target. DocumentName is the name of the project
// document an ask or a comment is written on (projectDocumentName), on that item and on a block
// of it, "" on an item of an issue and on every other target. Status is the issue's status as
// its issues.status column stores it ("in_progress", "done"), for a target of kind issue alone,
// since only an issue's node carries one (resolvedNode); every other target carries no status.
//
// TargetNames answers no node who's viewer may not read (nodeKind.access): such a target answers
// as an address no node holds.
type TargetName struct {
	Name         string
	Gone         bool
	EditedAt     *time.Time
	DeletedAt    *time.Time
	DeletedBy    *model.Actor
	Author       *model.Actor
	AskPart      string
	DocumentName string
	Status       string
}

// TargetNames is the words each of targets is named by where who is shown a reference to it
// rather than its own text: an issue's title, a document's name, an ask's question, a comment's
// or a message's body, a component's title and a block's text, each cut as an edge's excerpt is
// cut (resolvedNode.name), which is what GET /api/v1/references already shows beside an edge at
// that node; origins are the server's, whose dashboard URLs are references, so no cut splits
// one. The targets are addressed as the to side of an edge addresses them (TargetOf), so an
// artifact's id is its ref_key. A comment or a message, and a block of one, carries its post's
// marks beside its name (TargetName), and an issue its status, read in the statement that reads
// the issue's title (loadIssueNodes). A deleted post's node stands, with the empty body its
// delete left, so its name is "" beside its delete mark. An ask, a comment and a message, and a
// block of one, carry their maker, a part of an ask its type, and an item of a project document
// and a block of it that document's name (TargetName), each read by the statement that reads
// the node, so none of them costs a statement.
//
// One entry per target that resolves for who, as Nodes resolves it: a target with no entry is
// one nothing addresses now — its node was deleted or is gone, or its kind is one this build
// cannot address (resolveNodes) — or one who may not see, which each kind's loader leaves out as
// it leaves out a node that does not exist (visibility.go), a target reserved for an author who
// is not who among them, which answers as an address nobody holds does (Node). A caller draws
// either as a reference whose target is gone. A deleted document's block resolves to nothing here
// (loadBlockNodes); the reference-targets read then checks DeletedDocumentBlockNames, which can
// also check pinned versions. A block of a deleted comment or message resolves to nothing too,
// since the delete indexes the empty body, which takes every block out of its post (api's
// planEditedItem, in clearDeletedPostBody), but it has an entry: Gone, with no name and its
// post's marks, the delete's and, where its author edited the post before deleting it, the last
// edit's time, as a block read of it is refused naming the deletion (api's itemBlockNotFound).
// That entry is read for who too, so a block of a post who may not see has none. Each kind is
// read in one statement whatever the number of targets, so a batch costs a statement per kind,
// not per target; a block of a comment or a message that resolves to nothing, whose post targets
// does not name too, costs one statement more per kind of post, which reads whether its post was
// deleted.
func TargetNames(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, origins text.Origins) (map[Target]TargetName, error) {
	nodes, err := resolveTargets(ctx, q, who, true, targets)
	if err != nil {
		return nil, err
	}
	names := make(map[Target]TargetName, len(nodes))
	for key, node := range nodes {
		name := TargetName{
			Name: node.name(origins), EditedAt: node.EditedAt, DeletedAt: node.DeletedAt, DeletedBy: node.DeletedBy,
			AskPart: node.askPart, DocumentName: node.documentName, Status: node.status,
		}
		if itemTarget(key[0]) && len(node.MadeBy) > 0 {
			name.Author = &node.MadeBy[0]
		}
		names[Target{Kind: key[0], ID: key[1]}] = name
	}
	if err := deletedPostBlocks(ctx, q, who, targets, names); err != nil {
		return nil, err
	}
	return names, nil
}

// TargetNode is what TargetNodes answers for one target: its node's dispatch:// address (Ref,
// empty for a node that has none), the issue it belongs to (nil for a project document and the
// items written on one), the project it belongs to, the words it is named by, cut as TargetNames
// cuts them (resolvedNode.name), and, for a comment or a message its author deleted, the mark's
// time (nil on every other node).
type TargetNode struct {
	Ref       string
	IssueKey  *string
	Project   string
	Name      string
	DeletedAt *time.Time
}

// TargetNodes is each of targets' resolved node, for who: the same node a read of the graph
// resolves it to (resolveNodes), with the facts a reader of a list of targets is shown beside each
// in place of the node itself (TargetNode). One entry per target that resolves for who, exactly as
// TargetNames answers one: a target with no entry is one nothing addresses now - its node was
// deleted, or its kind is one this build cannot address - or one who may not see, which each kind's
// loader leaves out as it leaves out a node that does not exist (visibility.go). A deleted post's
// node stands, with the empty body its delete left, so it has an entry, named "" beside its
// delete's time. A target names an artifact by its uuid, as a search's hit of a document does
// (api's search record), where TargetNames takes its ref_key, as the to side of an edge does. Each
// kind is read in one statement whatever the number of targets, so a batch costs a statement per
// kind, not per target.
//
// It answers no node who's viewer may not read (nodeKind.access): such a target answers as an
// address no node holds.
func TargetNodes(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, origins text.Origins) (map[Target]TargetNode, error) {
	nodes, err := resolveTargets(ctx, q, who, false, targets)
	if err != nil {
		return nil, err
	}
	resolved := make(map[Target]TargetNode, len(nodes))
	for key, node := range nodes {
		resolved[Target{Kind: key[0], ID: key[1]}] = TargetNode{
			Ref: node.Ref, IssueKey: node.IssueKey, Project: node.Project, Name: node.name(origins), DeletedAt: node.DeletedAt,
		}
	}
	return resolved, nil
}

func resolveTargets(ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, targets []Target) (map[[2]string]resolvedNode, error) {
	rows := make([]edgeRow, len(targets))
	for index, target := range targets {
		rows[index] = edgeRow{otherKind: target.Kind, otherID: target.ID}
	}
	return resolveNodes(ctx, q, who, byRefKey, noScopes, rows)
}

func itemTarget(kind string) bool {
	return slices.ContainsFunc(itemKinds, func(item ItemKind) bool {
		return kind == string(item) || kind == item.BlockKind()
	})
}

func deletedPostBlocks(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, names map[Target]TargetName) error {
	var posts []edgeRow
	blocks := map[[2]string][]Target{}
	for _, target := range targets {
		if _, named := names[target]; named {
			continue
		}
		kind, itemID, _, ok := ParseItemBlockNode(target.ID)
		if !ok || kind == ItemAsk || target.Kind != kind.BlockKind() {
			continue
		}
		post := [2]string{string(kind), itemID}
		if _, held := blocks[post]; !held {
			if _, named := names[Target{Kind: post[0], ID: post[1]}]; !named {
				posts = append(posts, edgeRow{otherKind: post[0], otherID: post[1]})
			}
		}
		blocks[post] = append(blocks[post], target)
	}
	if len(blocks) == 0 {
		return nil
	}
	nodes, err := resolveNodes(ctx, q, who, true, noScopes, posts)
	if err != nil {
		return err
	}
	for post, held := range blocks {
		marks, named := names[Target{Kind: post[0], ID: post[1]}]
		if !named {
			node, found := nodes[post]
			if !found {
				continue
			}
			marks = TargetName{EditedAt: node.EditedAt, DeletedAt: node.DeletedAt, DeletedBy: node.DeletedBy}
		}
		if marks.DeletedAt == nil {
			continue
		}
		gone := TargetName{Gone: true, EditedAt: marks.EditedAt, DeletedAt: marks.DeletedAt, DeletedBy: marks.DeletedBy}
		for _, target := range held {
			names[target] = gone
		}
	}
	return nil
}

// DocumentBlockAddress is a block of a document by its ref_key and block id. A zero Pin names
// the current block; any other pin names the block as an indexed version held it.
type DocumentBlockAddress struct {
	Document string
	Block    string
	Pin      int
}

// DeletedDocumentBlockNames answers delete marks, keyed by index in blocks, for recorded blocks
// of visible deleted documents that the reader may see. The latest index verifies a current
// block; a pin checks the indexed version and the last record at or before that version. The
// query returns only the document's mark, never the block's text. It runs once per batch of
// unresolved blocks and not at all when every block was named by TargetNames.
func DeletedDocumentBlockNames(ctx context.Context, q store.Queryer, who model.Actor, blocks []DocumentBlockAddress) (map[int]TargetName, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	documents, ids, pins := make([]string, len(blocks)), make([]string, len(blocks)), make([]int64, len(blocks))
	for index, block := range blocks {
		documents[index], ids[index], pins[index] = block.Document, block.Block, int64(block.Pin)
	}
	args := []any{documents, ids, pins, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return nil, err
	}
	readable := documentAccess("a", viewer)
	rows, err := q.Query(ctx, `
		select b.n, mark.deleted_at, mark.deleted_by
		from unnest($1::text[], $2::text[], $3::bigint[]) with ordinality as b (document, block_id, pin, n)
		join artifacts a on a.ref_key = b.document
		join artifact_deletions mark on mark.artifact_id = a.id and mark.deleted_at is not null
		where `+VisibleKind("artifact", "a.ref_key", "$4")+` and
		      `+VisibleKind("block", "a.ref_key || '#' || b.block_id", "$4")+readable+`
		  and case when b.pin = 0 then exists (
		      select 1 from document_blocks d where d.artifact_id = a.id and d.block_id = b.block_id
		  ) else exists (
		      select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = b.pin
		  ) and coalesce((
		      select t.text is not null from document_block_texts t
		      where t.artifact_id = a.id and t.block_id = b.block_id and t.version <= b.pin
		      order by t.version desc limit 1
		  ), false) end`, args...)
	if err != nil {
		return nil, fmt.Errorf("name blocks of deleted documents: %w", err)
	}
	defer rows.Close()
	var names map[int]TargetName
	for rows.Next() {
		var ordinal int
		var deletedAt *time.Time
		var deletedBy []byte
		if err := rows.Scan(&ordinal, &deletedAt, &deletedBy); err != nil {
			return nil, fmt.Errorf("scan a deleted document block's mark: %w", err)
		}
		at, by, err := model.DeletedPostMark(deletedAt, deletedBy)
		if err != nil {
			return nil, fmt.Errorf("decode a deleted document block's mark: %w", err)
		}
		if names == nil {
			names = make(map[int]TargetName)
		}
		names[ordinal-1] = TargetName{DeletedAt: at, DeletedBy: by}
	}
	return names, rows.Err()
}

type resolvedNode struct {
	model.GraphNode
	text         string
	textSum      string
	refKey       string
	wholeText    bool
	askPart      string
	documentName string
	status       string
}

func (n resolvedNode) name(origins text.Origins) string {
	switch {
	case n.Kind == graphstore.KindLensBlock:
		return findingExcerpt(n.text, origins)
	case n.BlockID != "":
		return n.text
	}
	return ItemExcerpt(n.text, origins)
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

func resolveNodesWith(ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, scopes nodeScopes, rows []edgeRow, registry map[string]nodeKind) (map[[2]string]resolvedNode, error) {
	read, err := newNodeRead(ctx, q, who, scopes)
	if err != nil {
		return nil, err
	}
	byKind := make(map[string][]string)
	seen := make(map[[2]string]struct{})
	for _, row := range rows {
		if registry[row.otherKind].load == nil {
			continue
		}
		key := [2]string{row.otherKind, row.otherID}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		byKind[row.otherKind] = append(byKind[row.otherKind], row.otherID)
	}
	sender, batched := q.(nodeBatchSender)
	if batched {
		read.batch = &pgx.Batch{}
	}
	nodes := make(map[[2]string]resolvedNode, len(seen))
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		if err := registry[kind].load(read, kind, byRefKey, byKind[kind], nodes); err != nil {
			return nil, err
		}
	}
	if batched && read.batch.Len() != 0 {
		if err := sender.SendBatchInOneTrip(ctx, read.batch).Close(); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

type nodeRead struct {
	ctx        context.Context
	q          store.Queryer
	batch      *pgx.Batch
	credential any
	viewer     json.RawMessage
	scopes     nodeScopes
}

func newNodeRead(ctx context.Context, q store.Queryer, who model.Actor, scopes nodeScopes) (nodeRead, error) {
	viewer, err := readerAccess(who)
	if err != nil {
		return nodeRead{}, err
	}
	return nodeRead{ctx: ctx, q: q, credential: VisibilityArg(who), viewer: viewer, scopes: scopes}, nil
}

func (r nodeRead) bindViewer(args *[]any) func() string {
	if r.viewer == nil {
		return nil
	}
	return boundOnce(binder(args), r.viewer)
}

func (r nodeRead) heldAccess(args *[]any, kind, idExpr string, byRefKey bool) string {
	return heldAccessFor(r.bindViewer(args), kind, idExpr, byRefKey)
}

func (r nodeRead) query(kind, sql string, scan func(pgx.Rows) error, args ...any) error {
	if r.batch != nil {
		r.batch.Queue(sql, args...).Fn = func(results pgx.BatchResults) error {
			rows, err := results.Query()
			return scanNodeRows(kind, rows, err, scan)
		}
		return nil
	}
	rows, err := r.q.Query(r.ctx, sql, args...)
	return scanNodeRows(kind, rows, err, scan)
}

func scanNodeRows(kind string, rows pgx.Rows, err error, scan func(pgx.Rows) error) error {
	if err != nil {
		return fmt.Errorf("load %s nodes: %w", kind, err)
	}
	defer rows.Close()
	return scan(rows)
}

var _ = declareNodeKind(graphstore.KindPerson, resolvedKind(loadStoreNodes).withAccess(personSourceReadable))
var _ = declareNodeKind(graphstore.KindSession, resolvedKind(loadStoreNodes).withAccess(sessionSourceReadable))
var _ = declareNodeKind(graphstore.KindRole, resolvedKind(loadStoreNodes).withAccess(roleSourceReadable))
var _ = declareNodeKind(graphstore.KindPage, resolvedKind(loadStoreNodes).withAccess(pageSourceReadable))

func loadStoreNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	args := []any{kind, ids, graphstore.StateGone, read.credential}
	readable := read.heldAccess(&args, kind, "graph_nodes.id", false)
	return read.query(kind, `
		select id, made_by, made_at, state, visibility from graph_nodes
		where kind = $1 and id = any($2) and state <> $3 and `+VisibleRow("graph_nodes", "$4")+readable,
		func(rows pgx.Rows) error { return scanStoreNodes(rows, kind, nodes) }, args...)
}

func scanStoreNodes(rows pgx.Rows, kind string, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		node := model.GraphNode{Kind: kind}
		var madeBy []byte
		var madeAt time.Time
		if err := rows.Scan(&node.ID, &madeBy, &madeAt, &node.State, &node.Visibility); err != nil {
			return fmt.Errorf("scan %s node: %w", kind, err)
		}
		if err := setMadeAndChanged(&node, madeBy, madeAt, nil, nil, storedActors); err != nil {
			return err
		}
		nodes[[2]string{kind, node.ID}] = resolvedNode{GraphNode: node}
	}
	return rows.Err()
}

var _ = declareNodeKind("issue", resolvedKind(loadIssueNodes).withAccess(issueSourceReadable))

func loadIssueNodes(read nodeRead, kind string, _ bool, keys []string, nodes map[[2]string]resolvedNode) error {
	args := []any{keys, read.credential}
	statement := issueNodesStatement(`i.key = any($1)`, "$2", read.bindViewer(&args))
	return read.query(kind, statement, func(rows pgx.Rows) error { return scanIssueNodes(rows, nodes) }, args...)
}

func issueNodesStatement(addressed, credential string, viewer func() string) string {
	storedJoin, storedColumns := storedNode("issue", "i.key")
	readable, parent := heldAccessFor(viewer, "issue", "i.key", false), "i.parent_key"
	if viewer != nil {
		parent = `case when ` + access.IssueProjectClause("i.parent_key", viewer()) + ` then i.parent_key end`
	}
	return `
		select i.key, i.project_key, i.title, i.status, i.created_by, i.created_at, ` + parent + `, change.actor, change.created_at,
		       ` + storedColumns + `
		from issues i
		left join lateral (
			select e.actor, e.created_at from events e
			where e.issue_key = i.key and e.type = any('{issue.created,issue.updated,issue.closed}')
			order by e.seq desc limit 1
		) change on true
		` + storedJoin + `
		where ` + addressed + ` and ` + VisibleKind("issue", "i.key", credential) + readable
}

type issueNodeRow struct {
	key, project, title, status, parentKey *string
	createdBy, changedBy                   []byte
	createdAt, changedAt                   *time.Time
	stored                                 StoredNode
}

func (r *issueNodeRow) targets() []any {
	return []any{&r.key, &r.project, &r.title, &r.status, &r.createdBy, &r.createdAt, &r.parentKey,
		&r.changedBy, &r.changedAt, &r.stored.State, &r.stored.Visibility}
}

func (r issueNodeRow) node() (resolvedNode, error) {
	node := model.GraphNode{Kind: "issue", ID: *r.key, IssueKey: r.key, Project: *r.project,
		Ref: "dispatch://" + *r.key, Parent: issueParent(r.parentKey)}
	if err := setMadeAndChanged(&node, r.createdBy, *r.createdAt, r.changedBy, r.changedAt, storedActor); err != nil {
		return resolvedNode{}, err
	}
	setStored(&node, r.stored)
	return resolvedNode{GraphNode: node, text: *r.title, status: *r.status}, nil
}

func scanIssueNodes(rows pgx.Rows, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		var row issueNodeRow
		if err := rows.Scan(row.targets()...); err != nil {
			return fmt.Errorf("scan issue node: %w", err)
		}
		node, err := row.node()
		if err != nil {
			return err
		}
		nodes[[2]string{"issue", node.ID}] = node
	}
	return rows.Err()
}

var _ = declareNodeKind("artifact", resolvedKind(loadArtifactNodes).withAccess(artifactSourceReadable))

func loadArtifactNodes(read nodeRead, kind string, byRefKey bool, ids []string, nodes map[[2]string]resolvedNode) error {
	column := `a.id::text`
	if byRefKey {
		column = `a.ref_key`
	}
	var predicate string
	var addressed any
	if len(ids) == 1 {
		predicate, addressed = column+` = $1`, ids[0]
	} else {
		predicate, addressed = column+` = any($1)`, ids
	}
	storedJoin, storedColumns := storedNode("artifact", "a.ref_key")
	args := []any{addressed, read.credential}
	viewer := read.bindViewer(&args)
	readable := heldAccessFor(viewer, "artifact", column, byRefKey)
	var retiredIssueColumns, retiredIssueJoin string
	if byRefKey {
		retiredIssueColumns = `, retired_issue.*`
		retiredIssueJoin = `left join lateral (
			` + issueNodesStatement(`i.key = a.issue_key and retirement.retired is not null and deletion.deleted_at is null`, "$2", viewer) + `
		) retired_issue on true`
	}
	return read.query(kind, `
		select a.id::text, a.ref_key, a.issue_key, coalesce(a.project_key, ''), a.session_id, a.slug, a.name, a.kind, a.is_primary,
		       a.created_by, a.created_at, latest.authors, latest.created_at, deletion.deleted_at, deletion.deleted_by, `+storedColumns+`, retirement.retired is not null`+retiredIssueColumns+`
		from artifacts a
		left join lateral (
			select v.authors, v.created_at from artifact_versions v
			where v.artifact_id = a.id order by v.number desc limit 1
		) latest on true
		left join lateral (
			select true as retired from artifact_retirements r where r.artifact_id = a.id limit 1
		) retirement on true
		left join lateral (
			select d.deleted_at, d.deleted_by from artifact_deletions d where d.artifact_id = a.id limit 1
		) deletion on true
		`+retiredIssueJoin+`
		`+storedJoin+`
		where `+predicate+` and `+VisibleKind("artifact", "a.ref_key", "$2")+readable,
		func(rows pgx.Rows) error { return scanArtifactNodes(rows, byRefKey, nodes) }, args...)
}

func scanArtifactNodes(rows pgx.Rows, byRefKey bool, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		var id, refKey, project, slug, name, kind string
		var issueKey, session *string
		var primary, retired bool
		var createdBy, authors, deletedBy []byte
		var createdAt time.Time
		var versionAt, deletedAt *time.Time
		var stored StoredNode
		var issue issueNodeRow
		targets := []any{&id, &refKey, &issueKey, &project, &session, &slug, &name, &kind, &primary, &createdBy, &createdAt, &authors, &versionAt,
			&deletedAt, &deletedBy, &stored.State, &stored.Visibility, &retired}
		if byRefKey {
			targets = append(targets, issue.targets()...)
		}
		if err := rows.Scan(targets...); err != nil {
			return fmt.Errorf("scan artifact node: %w", err)
		}
		lookup := id
		if byRefKey {
			lookup = refKey
		}
		if byRefKey && retired && deletedAt == nil && issueKey != nil {
			if issue.key != nil {
				node, err := issue.node()
				if err != nil {
					return err
				}
				nodes[[2]string{"artifact", lookup}] = node
			}
			continue
		}
		node := model.GraphNode{Kind: "artifact", ID: id, IssueKey: issueKey, Project: project, Ref: ArtifactRef(issueKey, project, session, slug, kind, primary),
			NamedDocument: documentParentNamed(id)}
		if err := setMadeAndChanged(&node, createdBy, createdAt, authors, versionAt, storedActors); err != nil {
			return err
		}
		var err error
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("decode the deleted mark of document %s: %w", id, err)
		}
		setStored(&node, stored)
		switch {
		case issueKey != nil:
			node.Parent = issueParent(issueKey)
		case session != nil:
			node.Parent = &model.NodeParent{Kind: "session", ID: *session, NamedDocument: noParentDocument()}
		}
		nodes[[2]string{"artifact", lookup}] = resolvedNode{GraphNode: node, text: name, refKey: refKey}
	}
	return rows.Err()
}

var _ = declareNodeKind("block", resolvedKind(loadBlockNodes).withAccess(blockSourceReadable))

func loadBlockNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	from, held, args := blockNodesAddressed(ids, read.credential)
	readable := documentAccess("a", read.bindViewer(&args))
	storedJoin, storedColumns, seen := visibleStoredKind("block", "d.node_id", "$2")
	return read.query(kind, `
		select d.node_id, d.block_id, d.excerpt, d.text_sha256, d.changed_version, d.changed_at, changed.authors,
		       `+documentColumns("a")+`, `+blockFirstColumns("first")+`, `+storedColumns+`
		from `+from+`
		cross join lateral (
			select a.id, a.issue_key, a.project_key, a.session_id, a.slug, a.kind, a.is_primary
			from artifacts a where a.id = d.artifact_id`+readable+`
				and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = a.id and deletion.deleted_at is not null)
			limit 1
		) a
		left join lateral (
			select changed.authors from artifact_versions changed
			where changed.artifact_id = d.artifact_id and changed.number = d.changed_version limit 1
		) changed on true
		`+blockFirstVersion("first", "d.artifact_id", "d.block_id")+`
		`+storedJoin+`
		where `+held+` and `+seen,
		func(rows pgx.Rows) error { return scanBlockNodes(rows, nodes) }, args...)
}

func scanBlockNodes(rows pgx.Rows, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		var nodeID, blockID, excerpt, textSum string
		var changedVersion int
		var changedAt time.Time
		var changedBy []byte
		var document documentParent
		var first blockFirst
		var stored StoredNode
		targets := append([]any{&nodeID, &blockID, &excerpt, &textSum, &changedVersion, &changedAt, &changedBy}, document.targets()...)
		if err := rows.Scan(append(append(targets, first.targets()...), &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan block node: %w", err)
		}
		changers, err := storedActors(changedBy)
		if err != nil {
			return fmt.Errorf("decode the last change of block %s: %w", nodeID, err)
		}
		parent := document.parent()
		node := model.GraphNode{
			Kind:           "block",
			ID:             nodeID,
			BlockID:        blockID,
			IssueKey:       document.issueKey,
			Project:        document.project,
			Ref:            BlockRef(parent.Ref, blockID),
			Document:       parent.Ref,
			ChangedVersion: changedVersion,
			ChangedBy:      changers,
			ChangedAt:      &changedAt,
			Parent:         parent,
			ParentVersion:  &changedVersion,
		}
		if node.MadeBy, node.MadeAt, err = first.maker(); err != nil {
			return fmt.Errorf("decode the maker of block %s: %w", nodeID, err)
		}
		setStored(&node, stored)
		nodes[[2]string{"block", nodeID}] = resolvedNode{GraphNode: node, text: excerpt, textSum: textSum}
	}
	return rows.Err()
}

func blockNodesAddressed(ids []string, credential any) (source, held string, args []any) {
	if len(ids) == 1 {
		return `document_blocks d`, `d.node_id = $1`, []any{ids[0], credential}
	}
	return `unnest($1::text[]) requested(node_id)
		cross join lateral (
			select d.artifact_id, d.node_id, d.block_id, d.excerpt, d.text_sha256, d.changed_version, d.changed_at
			from document_blocks d where d.node_id = requested.node_id offset 0
		) d`, `true`, []any{ids, credential}
}

// BlockRef is the reference to block blockID of the document whose reference is document:
// `<document>#b-<text.EncodeBlockID(blockID)>`. A document with no address has none.
func BlockRef(document, blockID string) string {
	if document == "" {
		return ""
	}
	return document + "#b-" + text.EncodeBlockID(blockID)
}

func anchorVersion(alias string) string {
	return `case when ` + alias + `.anchor->>'version' ~ '^[1-9][0-9]{0,8}$' then (` + alias + `.anchor->>'version')::int end`
}

var _ = declareNodeKind("ask", resolvedKind(loadAskNodes).withAccess(itemSourceReadable(ItemAsk)))

func loadAskNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	anchorArtifact := store.CastableUUID(`k.anchor->>'artifact_id'`)
	storedJoin, storedColumns := storedNode("ask", "k.id::text")
	args := []any{ids, read.credential}
	readable := read.heldAccess(&args, "ask", "k.id::text", false)
	return read.query(kind, `
		select k.id::text, k.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), k.question,
		       k.author, k.created_at, k.edited_at, edit.edited_by, `+documentColumns("doc")+`,
		       case
		         when `+anchorArtifact+` is not null then `+anchorVersion("k")+`
		         when k.block_artifact_id is not null then case when first.known then first.version end
		         else k.written_version
		       end,
		       `+read.scopes.column(askNodeScope)+`, `+storedColumns+`
		from asks k
		left join lateral (select i.project_key from issues i where i.key = k.issue_key limit 1) i on true
		left join lateral (select a.project_key, a.slug, a.name from artifacts a where a.id = k.artifact_id limit 1) a on true
		left join lateral (
			select doc.id, doc.issue_key, doc.project_key, doc.session_id, doc.slug, doc.kind, doc.is_primary
			from artifacts doc where doc.id = case
			  when `+anchorArtifact+` is not null then `+anchorArtifact+`
			  when k.block_artifact_id is not null then k.block_artifact_id
			  when k.kind = 'approval' then (k.approval->>'artifact_id')::uuid
			  else k.artifact_id
			end
			limit 1
		) doc on true
		left join lateral (
			select e.payload->'edited_by' as edited_by from events e
			where e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') and e.type = 'ask.edited'
			  and e.payload->>'id' = k.id::text
			order by e.id desc limit 1
		) edit on k.edited_at is not null
		`+blockFirstVersion("first", "k.block_artifact_id", "k.block_id")+`
		`+storedJoin+`
		where k.id::text = any($1) and `+VisibleKind("ask", "k.id::text", "$2")+readable,
		func(rows pgx.Rows) error { return scanAskNodes(rows, read.scopes, nodes) }, args...)
}

func scanAskNodes(rows pgx.Rows, scopes nodeScopes, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		var id, project, slug, name, question string
		var issueKey, scope *string
		var author, editedBy []byte
		var createdAt time.Time
		var editedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &question, &author, &createdAt, &editedAt, &editedBy}, document.targets()...)
		if err := rows.Scan(append(targets, &version, &scope, &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan ask node: %w", err)
		}
		node := model.GraphNode{Kind: "ask", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("ask", issueKey, project, slug, id)}
		if err := setMadeAndChanged(&node, author, createdAt, editedBy, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		node.NamedDocument = scopes.named(scope)
		node.Parent = issueParent(issueKey)
		if parent := document.parent(); parent != nil {
			node.Parent, node.ParentVersion = parent, version
		}
		nodes[[2]string{"ask", id}] = resolvedNode{GraphNode: node, text: question, documentName: projectDocumentName(issueKey, project, slug, name)}
	}
	return rows.Err()
}

var _ = declareNodeKind("comment", resolvedKind(loadCommentNodes).withAccess(itemSourceReadable(ItemComment)))

func loadCommentNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	statement, args := read.itemStatement(commentNodesStatement(), ids)
	return read.query(kind, statement, func(rows pgx.Rows) error {
		return scanCommentNodes(rows, kind, read.scopes, nodes)
	}, args...)
}

// QueueCommentNode resolves one comment as Node does, beside the other reads of its item blocks.
func QueueCommentNode(ctx context.Context, b *pgx.Batch, who model.Actor, id string, node *model.GraphNode) error {
	const kind = "comment"
	read, err := newNodeRead(ctx, nil, who, allScopes)
	if err != nil {
		return err
	}
	read.batch = b
	statement, args := read.itemStatement(commentNodesStatement(), []string{id})
	return read.query(kind, statement, func(rows pgx.Rows) error {
		nodes := make(map[[2]string]resolvedNode, 1)
		if err := scanCommentNodes(rows, kind, read.scopes, nodes); err != nil {
			return err
		}
		resolved, found := nodes[[2]string{kind, id}]
		if !found {
			return pgx.ErrNoRows
		}
		*node = resolved.GraphNode
		return nil
	}, args...)
}

type itemStatements [2][2]string

func newItemStatements(kind, idExpr string, statement func(scopes nodeScopes, readable string) string) itemStatements {
	readable := heldAccessFor(func() string { return "$3" }, kind, idExpr, false)
	var statements itemStatements
	for scopes := range statements {
		statements[scopes] = [2]string{statement(nodeScopes(scopes), ""), statement(nodeScopes(scopes), readable)}
	}
	return statements
}

func (r nodeRead) itemStatement(statements itemStatements, ids []string) (statement string, args []any) {
	if r.viewer == nil {
		return statements[r.scopes][0], []any{ids, r.credential}
	}
	return statements[r.scopes][1], []any{ids, r.credential, r.viewer}
}

var commentNodesStatement = sync.OnceValue(func() itemStatements {
	storedJoin, storedColumns := storedNode("comment", "c.id::text")
	return newItemStatements("comment", "c.id::text", func(scopes nodeScopes, readable string) string {
		return `
		select c.id::text, c.issue_key, coalesce(i.project_key, a.project_key, ''), coalesce(a.slug, ''), coalesce(a.name, ''), left(c.body, ` + strconv.Itoa(itemExcerptWindowRunes) + `),
		       c.author, c.created_at, c.edited_at, c.deleted_at, c.deleted_by, c.reply_to::text, c.replies_to_block, c.ask_id::text, ` + documentColumns("doc") + `,
		       case when c.anchor->>'artifact_id' is not null then ` + anchorVersion("c") + ` else c.written_version end,
		       ` + scopes.column(commentNodeScope) + `, ` + scopes.column(commentParentScope) + `,
		       ` + storedColumns + `
		from comments c
		left join lateral (select i.project_key from issues i where i.key = c.issue_key limit 1) i on true
		left join lateral (select a.project_key, a.slug, a.name from artifacts a where a.id = c.artifact_id limit 1) a on true
		left join lateral (
			select doc.id, doc.issue_key, doc.project_key, doc.session_id, doc.slug, doc.kind, doc.is_primary
			from artifacts doc where doc.id = coalesce((c.anchor->>'artifact_id')::uuid, c.artifact_id) limit 1
		) doc on true
		` + storedJoin + `
		where c.id::text = any($1) and ` + VisibleKind("comment", "c.id::text", "$2") + readable
	})
})

func scanCommentNodes(rows pgx.Rows, kind string, scopes nodeScopes, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		var id, project, slug, name, body string
		var issueKey, replyTo, replyBlock, askID, scope, parentScope *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var document documentParent
		var version *int
		var stored StoredNode
		targets := append([]any{&id, &issueKey, &project, &slug, &name, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &replyTo, &replyBlock, &askID}, document.targets()...)
		if err := rows.Scan(append(targets, &version, &scope, &parentScope, &stored.State, &stored.Visibility)...); err != nil {
			return fmt.Errorf("scan comment node: %w", err)
		}
		node := model.GraphNode{Kind: "comment", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("comment", issueKey, project, slug, id), EditedAt: editedAt}
		if err := setMadeAndChanged(&node, author, createdAt, author, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		var err error
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("comment node %s: %w", id, err)
		}
		node.NamedDocument = scopes.named(scope)
		parentNamed := scopes.named(parentScope)
		switch parent := document.parent(); {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, slug, *replyBlock, parentNamed)
		case replyTo != nil:
			node.Parent = itemParentNamed("comment", issueKey, project, slug, *replyTo, parentNamed)
		case askID != nil:
			node.Parent = itemParentNamed("ask", issueKey, project, slug, *askID, parentNamed)
		case parent != nil:
			node.Parent, node.ParentVersion = parent, version
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{kind, id}] = resolvedNode{GraphNode: node, text: body, documentName: projectDocumentName(issueKey, project, slug, name)}
	}
	return rows.Err()
}

var _ = declareNodeKind("message", resolvedKind(loadMessageNodes).withAccess(itemSourceReadable(ItemMessage)))

func loadMessageNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	statement, args := read.itemStatement(messageNodesStatement(), ids)
	return read.query(kind, statement, func(rows pgx.Rows) error { return scanMessageNodes(rows, read.scopes, nodes) }, args...)
}

var messageNodesStatement = sync.OnceValue(func() itemStatements {
	storedJoin, storedColumns := storedNode("message", "m.id::text")
	return newItemStatements("message", "m.id::text", func(scopes nodeScopes, readable string) string {
		return `
		select m.id::text, m.issue_key, coalesce(i.project_key, ''), left(m.body, ` + strconv.Itoa(itemExcerptWindowRunes) + `), m.author, m.created_at, m.edited_at,
		       m.deleted_at, m.deleted_by, m.in_reply_to::text, m.replies_to_block,
		       ` + scopes.column(messageNodeScope) + `, ` + scopes.column(messageParentScope) + `, ` + storedColumns + `
		from messages m
		left join lateral (select i.project_key from issues i where i.key = m.issue_key limit 1) i on true
		` + storedJoin + `
		where m.id::text = any($1) and ` + VisibleKind("message", "m.id::text", "$2") + readable
	})
})

func scanMessageNodes(rows pgx.Rows, scopes nodeScopes, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		var id, project, body string
		var issueKey, inReplyTo, replyBlock, scope, parentScope *string
		var author, deletedBy []byte
		var createdAt time.Time
		var editedAt, deletedAt *time.Time
		var stored StoredNode
		if err := rows.Scan(&id, &issueKey, &project, &body, &author, &createdAt, &editedAt, &deletedAt, &deletedBy, &inReplyTo, &replyBlock,
			&scope, &parentScope, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan message node: %w", err)
		}
		node := model.GraphNode{Kind: "message", ID: id, IssueKey: issueKey, Project: project, Ref: itemRef("message", issueKey, project, "", id), EditedAt: editedAt}
		if err := setMadeAndChanged(&node, author, createdAt, author, editedAt, storedActor); err != nil {
			return err
		}
		setStored(&node, stored)
		var err error
		if node.DeletedAt, node.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return fmt.Errorf("message node %s: %w", id, err)
		}
		node.NamedDocument = scopes.named(scope)
		parentNamed := scopes.named(parentScope)
		switch {
		case replyBlock != nil:
			node.Parent = itemBlockParent(issueKey, project, "", *replyBlock, parentNamed)
		case inReplyTo != nil:
			node.Parent = itemParentNamed("message", issueKey, project, "", *inReplyTo, parentNamed)
		default:
			node.Parent = issueParent(issueKey)
		}
		nodes[[2]string{"message", id}] = resolvedNode{GraphNode: node, text: body}
	}
	return rows.Err()
}

var _ = declareNodeKind("component", resolvedKind(loadComponentNodes).withAccess(componentSourceReadable))

func loadComponentNodes(read nodeRead, kind string, _ bool, ids []string, nodes map[[2]string]resolvedNode) error {
	storedJoin, storedColumns := storedNode("component", "c.project_key || '/' || c.id")
	args := []any{ids, read.credential}
	readable := read.heldAccess(&args, "component", "c.project_key || '/' || c.id", false)
	return read.query(kind, `
		select c.project_key, c.id, c.title, f.made_at, f.changed_at, p.id, `+storedColumns+`
		from components c
		left join component_facts f on f.project_key = c.project_key and f.id = c.id
		left join components p on p.project_key = c.project_key and p.id = c.parent
		`+storedJoin+`
		where c.project_key || '/' || c.id = any($1)
		and `+VisibleKind("component", "c.project_key || '/' || c.id", "$2")+readable,
		func(rows pgx.Rows) error { return scanComponentNodes(rows, nodes) }, args...)
}

func scanComponentNodes(rows pgx.Rows, nodes map[[2]string]resolvedNode) error {
	for rows.Next() {
		var project, id, title string
		var madeAt, changedAt *time.Time
		var parent *string
		var stored StoredNode
		if err := rows.Scan(&project, &id, &title, &madeAt, &changedAt, &parent, &stored.State, &stored.Visibility); err != nil {
			return fmt.Errorf("scan component node: %w", err)
		}
		address := project + "/" + id
		node := model.GraphNode{
			Kind: "component", ID: address, Project: project, Ref: componentRef(project, id),
			MadeBy: []model.Actor{}, MadeAt: madeAt, ChangedBy: []model.Actor{}, ChangedAt: changedAt,
		}
		setStored(&node, stored)
		if parent != nil {
			node.Parent = &model.NodeParent{Kind: "component", ID: project + "/" + *parent, Ref: componentRef(project, *parent), NamedDocument: noParentDocument()}
		}
		nodes[[2]string{"component", address}] = resolvedNode{GraphNode: node, text: title}
	}
	return rows.Err()
}

func componentRef(project, id string) string {
	return "dispatch://" + project + "/component/" + id
}

func issueParent(key *string) *model.NodeParent {
	if key == nil {
		return nil
	}
	return &model.NodeParent{Kind: "issue", ID: *key, Ref: "dispatch://" + *key, NamedDocument: noParentDocument()}
}

func itemParentNamed(kind string, issueKey *string, project, slug, id string, named model.NamedDocument) *model.NodeParent {
	return &model.NodeParent{Kind: kind, ID: id, Ref: itemRef(kind, issueKey, project, slug, id), NamedDocument: named}
}

var (
	askNodeScope       = sync.OnceValue(func() string { return ScopeColumn("ask", "k.id", "$2") })
	commentNodeScope   = sync.OnceValue(func() string { return ScopeColumn("comment", "c.id", "$2") })
	commentParentScope = sync.OnceValue(func() string {
		return `case
		         when c.replies_to_block is not null then ` + ReplyBlockScopeColumn("c.replies_to_block", "$2") + `
		         when c.reply_to is not null then ` + ScopeColumn("comment", "c.reply_to", "$2") + `
		         when c.ask_id is not null then ` + ScopeColumn("ask", "c.ask_id", "$2") + `
		       end`
	})
	messageNodeScope   = sync.OnceValue(func() string { return ScopeColumn("message", "m.id", "$2") })
	messageParentScope = sync.OnceValue(func() string {
		return `case when m.in_reply_to is not null then ` + ScopeColumn("message", "m.in_reply_to", "$2") + ` end`
	})
)

func noParentDocument() model.NamedDocument {
	return model.NamedDocumentOf(model.TextScope{Named: true})
}

func documentParentNamed(id string) model.NamedDocument {
	return model.NamedDocumentOf(model.TextScope{Named: true, Document: id})
}

func documentColumns(alias string) string {
	return alias + `.id::text, ` + alias + `.issue_key, coalesce(` + alias + `.project_key, ''), ` +
		alias + `.session_id, ` + alias + `.slug, ` + alias + `.kind, ` + alias + `.is_primary`
}

type documentParent struct {
	id, issueKey, session, slug, kind *string
	project                           string
	primary                           *bool
}

func (d *documentParent) targets() []any {
	return []any{&d.id, &d.issueKey, &d.project, &d.session, &d.slug, &d.kind, &d.primary}
}

func (d documentParent) parent() *model.NodeParent {
	if d.id == nil {
		return nil
	}
	return &model.NodeParent{Kind: "artifact", ID: *d.id, Ref: ArtifactRef(d.issueKey, d.project, d.session, *d.slug, *d.kind, *d.primary), NamedDocument: documentParentNamed(*d.id)}
}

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

// ArtifactRef is the address the dashboard copies for a document: an issue's primary document
// is its spec, another issue artifact sits under artifact/<slug>, a project document under
// its project, and an agent's conversation's file under agent/<session id>.
func ArtifactRef(issueKey *string, project string, session *string, slug, kind string, primary bool) string {
	if session != nil {
		return "dispatch://agent/" + *session + "/artifact/" + slug
	}
	if issueKey == nil {
		if project == "" {
			return ""
		}
		return "dispatch://" + project + "/artifact/" + slug
	}
	if primary && kind == "doc" {
		return "dispatch://" + *issueKey + "/spec"
	}
	return "dispatch://" + *issueKey + "/artifact/" + slug
}

func itemRef(kind string, issueKey *string, project, slug, id string) string {
	if issueKey != nil {
		return "dispatch://" + *issueKey + "/" + kind + "/" + id
	}
	if !documentOwned(issueKey, project, slug) {
		return ""
	}
	return "dispatch://" + project + "/artifact/" + slug + "/" + kind + "/" + id
}

func documentOwned(issueKey *string, project, slug string) bool {
	return issueKey == nil && slug != "" && project != ""
}

func projectDocumentName(issueKey *string, project, slug, name string) string {
	if !documentOwned(issueKey, project, slug) {
		return ""
	}
	return name
}
