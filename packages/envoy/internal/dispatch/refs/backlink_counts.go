package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BacklinkCounts is how many edges point at each of ids, in one grouped query: the number a
// list carries beside a row, counted the same way the rows behind it are listed. It unions only
// the arms of graph_edges that can point at a node of toKind - the six mention arms every kind
// has and the structural arms declared for that kind (backlinkArms) - and counts them in one
// statement, each arm read through its own index, rather than leaving the planner the whole
// 26-arm view on every call. The counts are the view's, arm for arm. A kind with no entry in the
// arm table is refused rather than counted from the mention arms alone, so a count is never
// silently low.
//
// It counts only edges whose source is a node kind this build reads, so the count is the rows its
// list shows, and counts a document's, comment's, message's or ask's mention once for each of its
// blocks' links to the node, in place of the item's own edge (heldByABlock): a comment citing a
// node from two paragraphs counts 2, and a document's block pointing at the node counts once
// whatever its link's kind. An edge at a current block of a counted item is counted as that
// item's, since the item's own read lists it (readEdgeRows): a comment citing one part of an ask
// counts once for that ask. A node with no inbound edge is absent from the result; the caller
// decides what zero means.
//
// It is the sequential half of the one count: QueueBacklinkCounts's statements, sent on q as a
// pipeline of their own, so the statement runs under the same bound (backlinkCountStatementTimeout)
// and is read with the same scan as for a caller that counts beside its other reads (the issue
// read's own count), and the two paths cannot drift. The pipeline is one round trip, the count's
// own.
func BacklinkCounts(
	ctx context.Context,
	q BatchQueryer,
	who model.Actor,
	toKind string,
	ids []string,
	excludeKinds []string,
) (map[string]int, error) {
	counts := make(map[string]int, len(ids))
	batch := &pgx.Batch{}
	if err := QueueBacklinkCounts(ctx, batch, who, toKind, ids, excludeKinds, counts); err != nil {
		return nil, err
	}
	if batch.Len() == 0 {
		return counts, nil
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return counts, nil
}

const backlinkCountStatementTimeout = 170 * time.Second

// The statement runs under backlinkCountStatementTimeout, set by a statement queued before it and
// given back by one queued after it (store.QueueStatementTimeout), so b's other statements keep
// the bound they have.
func QueueBacklinkCounts(ctx context.Context, b *pgx.Batch, who model.Actor, toKind string, ids, excludeKinds []string, counts map[string]int) error {
	if len(ids) == 0 {
		return nil
	}
	statement, args, err := backlinkCountStatement(ctx, who, toKind, ids, excludeKinds)
	if err != nil {
		return err
	}
	restore := store.QueueStatementTimeout(b, backlinkCountStatementTimeout)
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		return scanBacklinkCounts(rows, toKind, counts)
	})
	restore()
	return nil
}

func backlinkCountStatement(ctx context.Context, who model.Actor, toKind string, ids, excludeKinds []string) (string, []any, error) {
	one := len(ids) == 1
	statement, ok := backlinkCountSQL(toKind, excludeKinds, one)
	if !ok {
		return "", nil, fmt.Errorf("count %s backlinks: no arms declared for that node kind", toKind)
	}
	if rewrite, ok := ctx.Value(countStatementKey{}).(CountStatement); ok {
		statement = rewrite(statement, toKind, excludeKinds, one)
	}
	var addresses any = ids
	if one {
		addresses = ids[0]
	}
	args := []any{addresses, nodeKinds, VisibilityArg(who)}
	if len(excludeKinds) > 0 {
		args = append(args, excludeKinds)
	}
	return statement, args, nil
}

func BacklinkCountRead(toKind string, excludeKinds []string) (statement string, kinds, excluded any, err error) {
	statement, ok := backlinkCountSQL(toKind, excludeKinds, false)
	if !ok {
		return "", nil, nil, fmt.Errorf("count %s backlinks: no arms declared for that node kind", toKind)
	}
	if len(excludeKinds) > 0 {
		excluded = excludeKinds
	}
	return statement, nodeKinds, excluded, nil
}

type CountStatement func(statement, toKind string, excludeKinds []string, one bool) string

type countStatementKey struct{}

func WithCountStatement(ctx context.Context, rewrite CountStatement) context.Context {
	return context.WithValue(ctx, countStatementKey{}, rewrite)
}

// scanBacklinkCounts reads the rows the count statement returns into counts, which a node with no
// inbound edge stays absent from. The batch hands it rows that already hold the statement's own
// error where it failed, and that error is wrapped here, naming the count; an error that arrives
// while the rows are read is the last rows.Err(), unwrapped.
func scanBacklinkCounts(rows pgx.Rows, toKind string, counts map[string]int) error {
	if err := rows.Err(); err != nil {
		return fmt.Errorf("count %s backlinks: %w", toKind, err)
	}
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return fmt.Errorf("scan %s backlink count: %w", toKind, err)
		}
		counts[id] = count
	}
	return rows.Err()
}

func backlinkCountSQL(toKind string, excludeKinds []string, one bool) (string, bool) {
	arms, ok := backlinkTargetArms(backlinkTarget{kind: toKind, one: one}, excludeKinds)
	if !ok {
		return "", false
	}
	if item := ItemKind(toKind); slices.Contains(itemKinds, item) {
		tables, _ := item.tables()
		target := backlinkTarget{kind: item.BlockKind(), blocks: tables.blocks, item: tables.item, one: one}
		atBlocks, ok := backlinkTargetArms(target, excludeKinds)
		if !ok {
			return "", false
		}
		arms = append(arms, atBlocks...)
	}
	return `select to_id, count(*)::int from (` + strings.Join(arms, " union all ") + `) edge (to_id) group by to_id`, true
}

func backlinkTargetArms(target backlinkTarget, excludeKinds []string) ([]string, bool) {
	structural, ok := backlinkArms[target.kind]
	if !ok {
		return nil, false
	}
	arms := mentionBacklinkArms(target, excludeKinds)
	for _, arm := range structural {
		if slices.Contains(excludeKinds, arm.kind) {
			continue
		}
		arms = append(arms, arm.sql(target))
	}
	return arms, true
}

type backlinkTarget struct {
	kind   string
	blocks string
	item   string
	// one says the count is over a single address, bound as itself rather than as an array
	// of one (backlinkCountStatement), as a read of one node's page does.
	one bool
}

func (t backlinkTarget) read(toID string) (counted, join, keyed, address string) {
	if t.blocks == "" {
		return toID, "", toID + t.addressed(), toID
	}
	counted, keyed = t.currentBlockOfItem()
	return counted, ` join ` + t.blocks + ` part on part.node_id = ` + toID, keyed, `part.node_id`
}

func (t backlinkTarget) readOnce(rows func(toIDIs string) string, where string) string {
	if t.blocks == "" {
		return `select r.to_id from (` + rows(t.addressed()) + `) r where ` + where
	}
	counted, keyed := t.currentBlockOfItem()
	return `select ` + counted + ` from ` + t.blocks + ` part cross join lateral (` + rows(` = part.node_id`) + `) r where ` +
		keyed + ` and ` + where
}

func (t backlinkTarget) currentBlockOfItem() (counted, keyed string) {
	counted = `part.` + t.item + `::text`
	return counted, counted + t.addressed() + ` and part.position is not null`
}

func (t backlinkTarget) addressed() string {
	if t.one {
		return ` = $1`
	}
	return ` = any($1)`
}

const backlinkSeen = "$3"

func rowNamesNoNode(column string) string { return column + ` is null` }

func projectionCarries(table, fromKind, alias string) string {
	session := ""
	// kept for one release: asks-arms
	if table == "ask_followers" {
		session = ` and projected.session_id = ` + alias + `.to_id`
	}
	return `exists (select 1 from ` + table + ` projected
		where projected.node_kind = '` + fromKind + `' and projected.node_address = ` + alias + `.from_id` + session + `)`
}

func blockRefCarries(fromKind, alias string) string {
	return `exists (select 1 from block_refs projected
		where projected.node_kind = '` + fromKind + `' and projected.node_address = ` + alias + `.from_id
			and projected.kind = ` + alias + `.kind and projected.to_kind = ` + alias + `.to_kind
			and projected.to_id = ` + alias + `.to_id)`
}

func TupleKinds() []string {
	kinds := slices.Concat([]string{
		TupleInDocument, "mentions", graphstore.TupleAnchoredTo, graphstore.TupleOwnedBy,
		graphstore.TupleFollowedBy, TupleFromAsk, graphstore.TupleDecidedBy, graphstore.TupleAuthoredBy,
	}, storeArmPointers, storeArmPlacements, pmdoc.LinkKinds())
	slices.Sort(kinds)
	return slices.Compact(kinds)
}

func currentRelations(toKind, toIDIs, narrow string) string {
	return graphstore.CurrentTupleRead(`t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C"`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.to_kind = '`+toKind+`' and t.to_id`+toIDIs+` and `+narrow)
}

func currentRelationsFrom(toKind, toIDIs, fromKind, narrow string) string {
	return currentRelations(toKind, toIDIs, `t.from_kind = '`+fromKind+`' collate "C" and `+narrow)
}

func liveVisibleNode(kind, address string) string {
	return liveNode(`'`+kind+`'`, address, VisibleKindRow(kind, "live", backlinkSeen))
}

func liveVisibleNodeOf(kindExpr, address string) string {
	return liveNode(kindExpr, address, VisibleRow("live", backlinkSeen))
}

func liveNode(kindExpr, address, visible string) string {
	return `exists (select 1 from graph_nodes live
		where live.kind = ` + kindExpr + ` and live.id = ` + address + ` and live.state <> '` + graphstore.StateGone + `'
			and ` + visible + `
		offset 0)`
}

type backlinkArm struct {
	kind string
	from string
	// fromKind and fromID are the node the arm's edge comes from: the kind the view writes as
	// that arm's from_kind, and the expression that names the node under it. They are what the
	// arm binds its visibility predicate over, whole (backlinkCountStatement), so an edge whose
	// source the acting person may not see raises no count, exactly as it is no row of the list
	// (readEdgeRows).
	fromKind string
	fromID   string
	// addressIs is the test the view's arm makes of the address itself, written as the tail of
	// a predicate over it: a reply names an ask's part and a comment's block in one column, and
	// the node id's prefix is what tells the two kinds apart. It is written over whichever
	// expression carries the address in the arm the count builds, so the same test reaches the
	// relation the arm is keyed on. Written instead over the replies' own column, the prefix
	// test reads as a near-certain filter on comments, which prices that table as the selective
	// side of the arm over an ask's parts: the planner then reads comments_replies_to_block
	// whole, with no index condition, under the custom and the generic plan alike
	// (TestBacklinkCountStatementReadsEveryArmThroughAnIndex).
	addressIs string
	where     string
	toID      string
	// projected and tupleKind are how the arm reads an edge the node and tuple store now
	// writes: projected is the node_kind column of the arm's own row, which the arm answers
	// only while it is null, and tupleKind the kind the store states the edge under, which is
	// the view's kind except for a block's membership of its document, stated as in_document
	// and rendered as part_of. projectedIn is the table that row is in, which the store's
	// reading joins (projectionCarries). An arm that names none of them reads its own table
	// alone, as every arm did before the store existed.
	projected   string
	tupleKind   string
	projectedIn string
	// storedFrom makes the arm the store's alone: the current tuples of kind out of a node of one
	// of these kinds, which graph_edges answers from the tuples with no projection row behind
	// them (its tuple arm's store class, migration 20261126050002). Such an arm reads no table
	// of its own, so it names no from, where, toID, fromKind or fromID (storedSQL).
	storedFrom []string
}

func (a backlinkArm) sql(target backlinkTarget) string {
	if len(a.storedFrom) > 0 {
		return a.storedSQL(target)
	}
	counted, join, keyed, address := target.read(a.toID)
	where := a.where
	if a.addressIs != "" {
		if where != "" {
			where += ` and `
		}
		where += address + a.addressIs
	}
	if a.projected != "" {
		if where != "" {
			where += ` and `
		}
		where += rowNamesNoNode(a.projected)
	}
	if where != "" {
		where += ` and `
	}
	read := `select ` + counted + ` from ` + a.from + join + ` where ` + where + keyed +
		` and ` + VisibleKind(a.fromKind, a.fromID, backlinkSeen)
	if a.tupleKind == "" {
		return read
	}
	return read + ` union all ` + a.tupleSQL(target)
}

func (a backlinkArm) tupleSQL(target backlinkTarget) string {
	where := `r.asserted`
	if a.addressIs != "" {
		where += ` and r.to_id` + a.addressIs
	}
	where += ` and ` + projectionCarries(a.projectedIn, a.fromKind, "r") +
		` and ` + liveVisibleNode(a.fromKind, `r.from_id`)
	return target.readOnce(func(toIDIs string) string {
		return currentRelationsFrom(target.kind, toIDIs, a.fromKind, `t.kind = '`+a.tupleKind+`'`)
	}, where)
}

func (a backlinkArm) storedSQL(target backlinkTarget) string {
	stored := make([]string, 0, len(a.storedFrom))
	for _, kind := range a.storedFrom {
		if kind := StoredKindOf(kind); !slices.Contains(stored, kind) {
			stored = append(stored, kind)
		}
	}
	relations := `t.kind = '` + a.kind + `' and t.from_kind in (` + store.QuoteLiterals(stored) + `)
			and ` + graphstore.AddressKindSQL(`t.from_kind`, `t.from_id`) + ` in (` + store.QuoteLiterals(a.storedFrom) + `)`
	return target.readOnce(func(toIDIs string) string {
		return currentRelations(target.kind, toIDIs, relations)
	}, `r.asserted and `+liveVisibleNodeOf(`r.from_kind`, `r.from_id`))
}

var authoredByReasoning = backlinkArm{kind: graphstore.TupleAuthoredBy, storedFrom: []string{
	graphstore.KindConstraint, graphstore.KindInteraction, graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk,
}}

var lensStandsOn = backlinkArm{kind: graphstore.TuplePartOf, storedFrom: []string{graphstore.KindLens}}

var changedByRun = backlinkArm{kind: graphstore.TupleChangedByRun, storedFrom: []string{
	graphstore.KindArtifact, graphstore.KindAsk, BlockNodeKind, graphstore.KindComment, graphstore.KindConstraint, graphstore.KindIssue,
	graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindMessage, graphstore.KindRisk,
}}

var backlinkArms = map[string][]backlinkArm{
	"issue": {
		{kind: "child_of", from: `issues i`, where: `i.parent_key is not null`, toID: `i.parent_key`,
			fromKind: "issue", fromID: `i.key`},
		{kind: "blocked_by", from: `issue_links l`, where: `l.kind = 'blocked_by'`, toID: `l.target_key`,
			fromKind: "issue", fromID: `l.issue_key`},
		{kind: "attached_to", from: `artifacts a`, where: `a.issue_key is not null`, toID: `a.issue_key`,
			fromKind: "artifact", fromID: `a.ref_key`},
		{kind: graphstore.TuplePartOf, storedFrom: []string{graphstore.KindConstraint, graphstore.KindLens}},
	},
	"artifact": {
		// kept for one release: asks-arms
		{kind: "anchored_to", from: `artifacts a join asks k on coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = a.id`, toID: `a.ref_key`,
			fromKind: "ask", fromID: `k.id::text`, projected: `k.node_kind`, tupleKind: graphstore.TupleAnchoredTo, projectedIn: "asks"},
		{kind: "anchored_to", from: `artifacts a join comments c on (c.anchor->>'artifact_id')::uuid = a.id`, toID: `a.ref_key`,
			fromKind: graphstore.KindComment, fromID: `c.id::text`, projected: `c.node_kind`, tupleKind: graphstore.TupleAnchoredTo, projectedIn: "comments"},
		// kept for one release: asks-arms
		{kind: "owned_by", from: `artifacts a join asks k on k.artifact_id = a.id`, toID: `a.ref_key`,
			fromKind: "ask", fromID: `k.id::text`, projected: `k.node_kind`, tupleKind: graphstore.TupleOwnedBy, projectedIn: "asks"},
		{kind: "owned_by", from: `artifacts a join comments c on c.artifact_id = a.id`, toID: `a.ref_key`,
			fromKind: graphstore.KindComment, fromID: `c.id::text`, projected: `c.node_kind`, tupleKind: graphstore.TupleOwnedBy, projectedIn: "comments"},
		{kind: "part_of", from: `artifacts a join document_blocks d on d.artifact_id = a.id`, toID: `a.ref_key`,
			fromKind: "block", fromID: `d.node_id`, projected: `d.node_kind`, tupleKind: TupleInDocument, projectedIn: "document_blocks"},
		lensStandsOn,
	},
	"ask": {
		{kind: "replies_to", from: `comments c`, where: `c.ask_id is not null`, toID: `c.ask_id::text`,
			fromKind: "comment", fromID: `c.id::text`},
		{kind: "part_of", from: `ask_blocks b`, where: `b.position is not null`, toID: `b.ask_id::text`,
			fromKind: "ask_block", fromID: `b.node_id`},
		lensStandsOn,
	},
	"comment": {
		{kind: "replies_to", from: `comments c`, where: `c.reply_to is not null`, toID: `c.reply_to::text`,
			fromKind: "comment", fromID: `c.id::text`},
		{kind: "answers", from: `comments c`, where: `c.answers is not null`, toID: `c.answers::text`,
			fromKind: "comment", fromID: `c.id::text`},
		{kind: "part_of", from: `comment_blocks b`, where: `b.position is not null`, toID: `b.comment_id::text`,
			fromKind: "comment_block", fromID: `b.node_id`},
		lensStandsOn,
	},
	"message": {
		{kind: "replies_to", from: `messages m`, where: `m.in_reply_to is not null`, toID: `m.in_reply_to::text`,
			fromKind: "message", fromID: `m.id::text`},
		{kind: "part_of", from: `message_blocks b`, where: `b.position is not null`, toID: `b.message_id::text`,
			fromKind: "message_block", fromID: `b.node_id`},
		lensStandsOn,
	},
	"component": {
		{kind: "part_of", from: `components c`, where: `c.parent is not null`, toID: `c.project_key || '/' || c.parent`,
			fromKind: "component", fromID: `c.project_key || '/' || c.id`},
		{kind: "depends_on", from: `component_depends d`, toID: `d.project_key || '/' || d.to_id`,
			fromKind: "component", fromID: `d.project_key || '/' || d.from_id`},
		{kind: "affects", from: `issue_component_members m`, toID: `m.project_key || '/' || m.component_id`,
			fromKind: "issue", fromID: `m.issue_key`},
	},
	"session": {
		// kept for one release: asks-arms
		{kind: "followed_by", from: `ask_followers f`, toID: `f.session_id`,
			fromKind: "ask", fromID: `f.ask_id::text`, projected: `f.node_kind`, tupleKind: graphstore.TupleFollowedBy, projectedIn: "ask_followers"},
		authoredByReasoning,
	},
	// A person is pointed at by mentions and by the authored_by tuples the view answers from the
	// store (authoredByReasoning); a role and a page by mentions alone. The other tuples the
	// store holds of them - a comment's authored_by, delivered_to, held_by and part_of - are no
	// arm of graph_edges, so no count reads one. The two empty entries are present so their kind
	// is counted from the mention arms rather than refused.
	"person": {authoredByReasoning},
	"role":   {},
	"page":   {},
	// A kind of the lens catalogue is pointed at by the has_kind tuple of each lens of that kind,
	// and a constraint by the constrained_by tuples of each requirement block held to it and of
	// the lens kind whose source it is, and by the part_of of a lens invoked on it: the view
	// answers each from the tuples alone, so each is an arm of the store alone, counted through the
	// predicate of the kind its tuple comes from.
	graphstore.KindLensKind: {{kind: graphstore.TupleHasKind, storedFrom: []string{graphstore.KindLens}}},
	graphstore.KindConstraint: {
		{kind: graphstore.TupleConstrainedBy, storedFrom: []string{BlockNodeKind, graphstore.KindLensKind}},
		lensStandsOn,
	},
	graphstore.KindLens: {
		{kind: graphstore.TuplePartOf, storedFrom: []string{graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk}},
		{kind: graphstore.TupleTriggeredBy, storedFrom: []string{graphstore.KindLens}},
	},
	graphstore.KindLensBlock: {lensStandsOn},
	graphstore.KindRisk:      {lensStandsOn},
	ResultNodeKind:           {lensStandsOn},
	// A run's interaction node is pointed at by the changed_by_run tuple of each node a write made
	// for the run changed (changedByRun), an arm of the store alone. Its own authored_by points
	// away from it, at its author, whose count holds it (authoredByReasoning).
	graphstore.KindInteraction: {changedByRun},
	// No arm of the view whose edge kind is a literal targets a document's block: such a block
	// is pointed at by mentions, a reply naming the block of an ask, a comment or a message
	// instead, and by the tuples of the store alone - a lens invoked on it, and the prevented_by of
	// each risk its check covers.
	"block": {lensStandsOn, {kind: graphstore.TuplePreventedBy, storedFrom: []string{graphstore.KindRisk}}},
	// A reply names the block it answers by node id, and the prefix of that id is what tells an
	// ask's part from a comment's block, so each of these two arms carries the test the view's
	// own arm carries. Both read comments_replies_to_block, partial on replies_to_block is not
	// null, and neither carries a position filter, as the view's arms do not. A lens invoked on an
	// item's block points at it too.
	"comment_block": {
		{kind: "replies_to", from: `comments c`, where: `c.replies_to_block is not null`, addressIs: ` not like 'ask/%'`, toID: `c.replies_to_block`,
			fromKind: "comment", fromID: `c.id::text`},
		lensStandsOn,
	},
	"ask_block": {
		{kind: "replies_to", from: `comments c`, where: `c.replies_to_block is not null`, addressIs: ` like 'ask/%'`, toID: `c.replies_to_block`,
			fromKind: "comment", fromID: `c.id::text`},
		lensStandsOn,
	},
	"message_block": {
		{kind: "replies_to", from: `messages m`, where: `m.replies_to_block is not null`, toID: `m.replies_to_block`,
			fromKind: "message", fromID: `m.id::text`},
		lensStandsOn,
	},
}

func mentionBacklinkArms(target backlinkTarget, excludeKinds []string) []string {
	exclude := ""
	if len(excludeKinds) > 0 {
		exclude = ` and not (r.kind = any($4))`
	}
	counted, join, keyed, _ := target.read(`r.to_id`)
	arm := func(relation, rest, source string) string {
		return `select ` + counted + ` from ` + relation + join + `
			where r.to_kind = '` + target.kind + `' and ` + keyed + ` and ` + rest + exclude + ` and ` + source
	}
	arms := []string{
		heldMentionsArm(target, exclude),
		arm(`block_refs r`, `(r.to_types is null or block_ref_listed(r.to_types, r.to_id))
			and `+rowNamesNoNode(`r.node_kind`),
			VisibleKind("block", `r.from_node`, backlinkSeen)),
		blockTupleArm(target, excludeKinds),
	}
	if target.kind == BlockNodeKind {
		arms = append(arms, askShapedArm(target, excludeKinds))
	}
	for _, item := range itemKinds {
		if target.kind == "issue" && target.blocks == "" && item == ItemComment {
			arms = append(arms, issueCommentBlockArm(target, exclude))
			continue
		}
		arms = append(arms, arm(itemBlockLinks(item), itemBlockCurrent,
			VisibleKind(item.BlockKind(), `r.from_node`, backlinkSeen)))
	}
	return arms
}

func heldMentionsArm(target backlinkTarget, exclude string) string {
	if target.kind == "issue" && target.blocks == "" {
		return heldIssueMentionsArm(target, exclude)
	}
	return target.readOnce(func(toIDIs string) string {
		return `select r.to_id, r.from_kind, r.from_id from refs r
			where r.to_kind = '` + target.kind + `' and r.to_id` + toIDIs + ` and r.from_kind = any($2)` + exclude + `
			and not ` + heldByABlock("r") + `
			offset 0`
	}, VisibleEnd(refsSources, `r.from_kind`, `r.from_id`, false, backlinkSeen))
}

func blockTupleArm(target backlinkTarget, excludeKinds []string) string {
	return carriedTupleArm(target, excludeKinds, BlockNodeKind,
		`t.kind <> '`+TupleInDocument+`' and t.kind <> '`+graphstore.TuplePartOf+`'`,
		`(r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_id, r.kind), r.to_id))`)
}

func askShapedArm(target backlinkTarget, excludeKinds []string) string {
	return carriedTupleArm(target, excludeKinds, graphstore.KindAsk, `t.kind = '`+TupleShaped+`'`, "")
}

func carriedTupleArm(target backlinkTarget, excludeKinds []string, fromKind, relations, listed string) string {
	exclude := ""
	if len(excludeKinds) > 0 {
		exclude = ` and not (t.kind = any($4))`
	}
	kept := `r.asserted`
	if listed != "" {
		kept += ` and ` + listed
	}
	if target.blocks != "" {
		return target.readOnce(func(toIDIs string) string {
			return currentRelationsFrom(target.kind, toIDIs, fromKind, relations+exclude)
		}, kept+` and `+blockRefCarries(fromKind, "r")+` and `+liveVisibleNode(fromKind, `r.from_id`))
	}
	return carriedInOnePass(target, fromKind, relations+exclude, kept)
}

func carriedInOnePass(target backlinkTarget, fromKind, narrow, kept string) string {
	related := `select r.to_id, r.from_id, r.kind from (` +
		currentRelationsFrom(target.kind, target.addressed(), fromKind, narrow) + `) r where ` + kept
	return `select edge.to_id from (
		with related as materialized (` + related + `)
		select side.to_id, bool_or(side.stated) and bool_or(side.carried) as stands,
			bool_or(bool_or(side.live)) over (partition by side.from_id collate "C") as live
		from (
			select related.to_id, related.from_id, related.kind, true as stated, false as carried, false as live
			from related
			union all
			select projected.to_id, projected.node_address, projected.kind, false, true, false
			from block_refs projected
			where projected.to_kind = '` + target.kind + `' and projected.to_id` + target.addressed() + `
				and projected.node_kind = '` + fromKind + `'
			union all
			select null, live.id, null, false, false, true
			from graph_nodes live
			where live.kind = '` + fromKind + `' and live.id = any (array(select related.from_id from related))
				and live.state <> '` + graphstore.StateGone + `' and ` + VisibleKindRow(fromKind, "live", backlinkSeen) + `
		) side
		group by side.from_id collate "C", side.to_id, side.kind
	) edge where edge.stands and edge.live`
}
