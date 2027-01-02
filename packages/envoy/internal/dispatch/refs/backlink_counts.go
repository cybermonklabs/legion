package refs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const backlinkCountStatementTimeout = 170 * time.Second

// QueueBacklinkCounts queues in b the count of the edges that point at each of ids, in one grouped
// query, and reads its rows into counts: the number a
// list carries beside a row, counted the same way the rows behind it are listed. It unions only
// the arms of graph_edges that can point at a node of toKind - the six mention arms every kind
// has and the structural arms declared for that kind (backlinkArms) - and counts them in one
// statement, each arm read through its own index, rather than leaving the planner the whole
// 26-arm view on every call. The counts are the view's, arm for arm. A kind with no entry in the
// arm table is refused rather than counted from the mention arms alone, so a count is never
// silently low.
//
// It counts only edges whose source is a node kind this build reads, so the count is the rows its
// list shows, and counts a document's, comment's or ask's mention once for each of its blocks'
// links to the node, in place of the item's own edge (heldByABlock): a comment citing a node from
// two paragraphs counts 2, and a document's block pointing at the node counts once whatever its
// link's kind. An edge at a current block of a counted item is counted as that item's, since the
// item's own read lists it (readEdgeRows): a comment citing one part of an ask counts once for
// that ask. An edge that starts at a message or at one of its blocks counts for nothing, and an
// edge that ends at one counts for the comment with the same id, as the list reads them
// (releaseOneEdge): a message's count is its comment's. A node with no inbound edge is absent
// from counts; the caller decides what zero means.
//
// It is for a caller that counts beside its other reads instead of spending a round trip on it (the
// issue read's own count, issues.getIssue). No id queues nothing and leaves counts as it is, so a
// caller need not ask whether it has any. A kind the arm table does not declare is refused before
// anything is queued.
//
// The statement runs under backlinkCountStatementTimeout, set by a statement queued before it and
// given back by one queued after it (store.QueueStatementTimeout), so b's other statements keep
// the bound they have.
func QueueBacklinkCounts(ctx context.Context, b *pgx.Batch, who model.Actor, toKind string, ids []string, counts map[string]int) error {
	if len(ids) == 0 {
		return nil
	}
	statement, args, err := backlinkCountStatement(ctx, who, toKind, ids, nil)
	if err != nil {
		return err
	}
	queueCountStatement(b, toKind, statement, args, counts)
	return nil
}

func queueCountStatement(b *pgx.Batch, toKind, statement string, args []any, counts map[string]int) {
	restore := store.QueueStatementTimeout(b, backlinkCountStatementTimeout)
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		return scanBacklinkCounts(rows, toKind, counts)
	})
	restore()
}

// backlinkCountStatement is the count's statement and its arguments. A kind that is no key of
// the arm table is refused before any SQL is built: the count has no arms to read for it, and
// would otherwise be silently low.
//
// The acting credential is bound as $3, which every arm's visibility predicate names: an edge
// whose source who may not see raises no count. Each arm binds its source's predicate whole,
// whatever the source's kind, where the list (readEdgeRows) binds it through the gate
// (authorOnlyGate). The gate and predicate agree on every row the store's writers store, so a count
// and its list agree on every such row. The count is
// held to main's statement at 16d6d3e2 (refstest.Main16d6d3e2BacklinkCountSQL), which tests every
// source, over whatever rows the tables hold, a row that reserves for its author a node of a kind
// no writer reserves so among them.
//
// One address is bound as itself rather than as an array, so the planner knows the read
// addresses one node. A multi-address read binds an array. Direct calls can use PostgreSQL's
// generic plan; the issue read forces a custom plan because its backlink counts vary widely.
func backlinkCountStatement(ctx context.Context, who model.Actor, toKind string, ids, excludeKinds []string) (string, []any, error) {
	one := len(ids) == 1
	if toKind == ItemMessage.BlockKind() {
		blocks := make([]string, len(ids))
		for index, id := range ids {
			blocks[index] = movedPostBlockNode(id)
		}
		ids = blocks
	}
	statement, ok := backlinkCountSQL(toKind, excludeKinds, one)
	if !ok {
		return "", nil, fmt.Errorf("count %s backlinks: no arms declared for that node kind", toKind)
	}
	runBeforeCountStatement(ctx, &statement, toKind, excludeKinds, one)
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
		if toKind == ItemMessage.BlockKind() {
			id = string(ItemMessage) + strings.TrimPrefix(id, string(ItemComment))
		}
		counts[id] = count
	}
	return rows.Err()
}

// backlinkCountSQL is the statement QueueBacklinkCounts runs: the union of the arms of graph_edges
// that can point at a node of toKind, grouped by target, with the arms a caller's excludeKinds
// rule out left out. It binds the addresses as $1 - one address as itself and two or more as an
// array, which is what one says (backlinkCountStatement) - the node kinds this build reads as
// $2, the acting credential as $3 (backlinkSeen) and, when excludeKinds is not empty, those
// kinds as $4. ok is false for a kind backlinkArms does not declare, the one kind
// QueueBacklinkCounts refuses; it is a builder of its own so a test can read the statement
// QueueBacklinkCounts runs and hold its plan to an index on every arm.
//
// The kind is written into each arm as a literal rather than a parameter because the statement
// text already differs per kind, and a literal lets the planner know how selective each arm's
// to_kind predicate is; only a kind backlinkArms declares reaches that, so nothing a caller names
// is ever written into a statement.
func backlinkCountSQL(toKind string, excludeKinds []string, one bool) (string, bool) {
	toKind, _ = MovedPostTarget(toKind, "")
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
	switch toKind {
	case string(ItemComment):
		arms = append(arms, mentionBacklinkArms(backlinkTarget{kind: string(ItemMessage), one: one}, excludeKinds)...)
		arms = append(arms, mentionBacklinkArms(backlinkTarget{
			kind: ItemMessage.BlockKind(), blocks: "comment_blocks", item: "comment_id", movedBlocks: true, one: one,
		}, excludeKinds)...)
	case ItemComment.BlockKind():
		arms = append(arms, mentionBacklinkArms(backlinkTarget{kind: ItemMessage.BlockKind(), movedNodes: true, one: one}, excludeKinds)...)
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

// backlinkTarget is what the arms built for it count: kind is the node kind their edges point
// at, written into each mention arm as a literal. The address counted is the edge's own to_id,
// unless blocks names an item's blocks table and item the column of it that names the item, when
// each arm counts the item holding the current block its edge points at instead, because that
// item's own read lists the edge (readEdgeRows). movedBlocks says the edges point at the blocks
// of the message a comment is, each named as the message's block of the comment block's id
// (partAddress), and movedNodes that the addresses bound are comment blocks whose edges point at
// the message's block of the same id (addressed, countedAt).
type backlinkTarget struct {
	kind        string
	blocks      string
	item        string
	movedBlocks bool
	movedNodes  bool
	// one says the count is over a single address, bound as itself rather than as an array
	// of one (backlinkCountStatement), as a read of one node's page does.
	one bool
}

func (t backlinkTarget) partAddress() string {
	if t.movedBlocks {
		return messageBlockSpelling(`part.node_id`)
	}
	return `part.node_id`
}

func (t backlinkTarget) read(toID string) (counted, join, keyed, address string) {
	if t.blocks == "" {
		return t.countedAt(toID), "", toID + t.addressed(), toID
	}
	counted, keyed = t.currentBlockOfItem()
	return counted, ` join ` + t.blocks + ` part on ` + t.partAddress() + ` = ` + toID, keyed, t.partAddress()
}

func (t backlinkTarget) readOnce(rows func(toIDIs string) string, where string) string {
	if t.blocks == "" {
		return `select ` + t.countedAt(`r.to_id`) + ` from (` + rows(t.addressed()) + `) r where ` + where
	}
	counted, keyed := t.currentBlockOfItem()
	return `select ` + counted + ` from ` + t.blocks + ` part cross join lateral (` + rows(` = `+t.partAddress()) + `) r where ` +
		keyed + ` and ` + where
}

func (t backlinkTarget) currentBlockOfItem() (counted, keyed string) {
	counted = `part.` + t.item + `::text`
	return counted, counted + t.addressed() + ` and part.position is not null`
}

// addressed is the test every arm is keyed on: the one address bound as $1, or membership of
// the array of them. Both read the same index the same way; which is written decides only what
// the planner may assume about how many addresses there are, and so whether it can keep one
// plan for the statement (backlinkCountStatement). For a target of moved nodes the addresses are
// comment blocks', each tested in its message block's spelling (movedPostBlockNode).
func (t backlinkTarget) addressed() string {
	switch {
	case t.movedNodes && t.one:
		return ` = ` + messageBlockSpelling(`$1`)
	case t.movedNodes:
		return ` = any(array(select ` + messageBlockSpelling(`address`) + ` from unnest($1::text[]) address))`
	case t.one:
		return ` = $1`
	}
	return ` = any($1)`
}

func (t backlinkTarget) countedAt(expr string) string {
	if t.movedNodes {
		return commentBlockSpelling(expr)
	}
	return expr
}

func messageBlockSpelling(expr string) string {
	return `'` + string(ItemMessage) + `/' || substr(` + expr + `, ` + strconv.Itoa(len(ItemComment)+2) + `)`
}

func commentBlockSpelling(expr string) string {
	return `'` + string(ItemComment) + `/' || substr(` + expr + `, ` + strconv.Itoa(len(ItemMessage)+2) + `)`
}

const backlinkSeen = "$3"

// A projection row says for itself which relation holds its edges: while it names no node the
// table does, and from the moment it names one the tuples do (migration 20261109215947). The
// two sets never overlap, because the writer that states a row's tuples names its node on the
// row in the same transaction, and the store's reading answers a tuple only while the row that
// names it carries its node (projectionCarries). graph_edges carries both tests the same way, so
// an arm of this count answers exactly what the view's arm answers at every instant, including
// for the rows a previous release wrote and for a block past the address bound, which name no
// node and are answered by the table for as long as that is so, and for a row a previous release
// deleted, which neither answers. A document_blocks row alone holds its edge on both sides of that
// moment, in the view and here (backlinkArm.named).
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

// TupleKinds is every relation kind this build writes as tuples and graph_edges answers, from
// them but for in_document, sorted: a block's in_document, which the view answers from the block's
// document_blocks row, and its mentions, the pointer kinds the installed block schema
// declares (pmdoc.LinkKinds), a comment's and an ask's anchored_to and owned_by, an ask's
// followed_by, and a decision block's from_ask and decided_by, which the
// arm renders through the block_refs row of the pair as it renders a block's every other link, and
// the kinds the view answers from the tuples alone, with no projection row behind them (its store
// class, migration 20261126050002), which the graph read's store arm reads by the same lists
// (keyedStoreArm): storeArmPointers out of any node, and storeArmPlacements and authored_by out of
// a node of the kinds cybermonklabs/legion#4193 adds (graphstore.KindInteraction and the three
// beside it). It is the list the view's tuple arm renders (migrations 20261109215947,
// 20261125163554 and 20261126050002), in_document aside, and
// the list the announcer writes into server_build_announcements.tuple_kinds (startup.Deps), which
// is how the release that deletes an old arm of the view reads whether the release a rollback
// would reach writes that arm's kinds as tuples too. A child that moves another relation into the
// store adds its kinds here, so the arm and the announcement read one list; a relation the view
// answers from the tuples alone goes into graphstore's pointerRules instead: a pointer there
// alone, which storeArmPointers (edge_statement.go) reads from graphstore.PointerKinds, and a placement
// there and then in storeArmPlacements (edge_statement.go). A kind with no pointer
// rule, such as changed_by_run, goes into storeArmPointers itself.
//
// The announcement names a kind alone, and part_of in it is no claim about every part_of the store
// holds: this build writes a part_of the view answers only out of a lens, a lens_block, a risk or
// a constraint. A session's, a page's and a block's placement are part_of tuples no arm renders,
// and a block's membership of its document stays in_document.
func TupleKinds() []string {
	kinds := slices.Concat([]string{
		graphstore.TupleInDocument, "mentions", graphstore.TupleAnchoredTo, graphstore.TupleOwnedBy,
		graphstore.TupleFollowedBy, graphstore.TupleFromAsk, graphstore.TupleDecidedBy, graphstore.TupleAuthoredBy,
	}, storeArmPointers, storeArmPlacements, pmdoc.LinkKinds())
	slices.Sort(kinds)
	return slices.Compact(kinds)
}

// currentRelations is the newest tuple of each relation pointing at the node or nodes toIDIs keys,
// of the kind toKind, among the tuples narrow keeps: the way the store reads a current relation
// (graphstore.CurrentTupleRead) and the way the view's own tuple arm reads the tuples pointing at
// one node, in one read of an index that leads with the far end and one sort of what that read
// reaches. Four indexes lead with it. graph_tuples_as_of_in holds every tuple into a node.
// graph_tuples_current_in and graph_tuples_requirement_check_in key the far end, then the near
// end, for the graph's own reads into a node, and graph_tuples_person_nodes_in for a person's list
// of nodes, under predicates of literals: kinds of node and those reads' own tests of kinds; this
// read writes toKind as a literal, so the planner reads through one of those where its callers'
// narrow proves its test and it costs less. Its rows
// answer asserted, which the caller keeps them by, so a relation whose newest tuple retracts it
// is absent rather than answered as ended. narrow tests columns of the relation's key alone, so it
// keeps or drops whole relations and changes no newest tuple. The sort is in byte order
// (`collate "C"`): the default collation is deterministic, so it groups exactly the rows byte
// order groups, and a sort under it compares each pair of ids by locale rules, 72 ms against
// 24 ms for the 4,680 tuples pointing at one issue of 5,083 backlinks on production.
func currentRelations(toKind, toIDIs, narrow string) string {
	return graphstore.CurrentTupleRead(`t.to_id collate "C", t.kind collate "C", t.from_kind collate "C", t.from_id collate "C"`,
		`t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted`,
		`t.to_kind = '`+toKind+`' and t.to_id`+toIDIs+` and `+narrow)
}

// currentRelationsFrom is currentRelations over the relations out of a node of fromKind alone.
//
// The test of fromKind is in byte order, written on the literal (`from_kind = 'block' collate
// "C"`), so that no index can key it and the read stays keyed on the far end whatever the
// statistics say: it answers what the default collation answers, which is deterministic, and
// every index of graph_tuples that the near end could key leads with from_kind under the default
// collation (graph_tuples_as_of_out, graph_tuples_current, graph_tuples_values). Were it keyable, a
// plan under statistics taken before the store held a block, which read `from_kind = 'block'` as
// about one row, would key graph_tuples_as_of_out on the kind alone and read and sort every block
// tuple once for each current part an ask's count reads (blockTupleArm), where the far end reaches
// the few tuples pointing at that part. TestAskBacklinkCountStaysKeyedUnderStaleStatistics holds
// the count to its keys under those statistics.
func currentRelationsFrom(toKind, toIDIs, fromKind, narrow string) string {
	return currentRelations(toKind, toIDIs, `t.from_kind = '`+fromKind+`' collate "C" and `+narrow)
}

// liveVisibleNode is the two tests a tuple arm makes of the node an edge comes from, answered
// by one read of that node's row.
//
// The first is the view's: the store answers an edge only for a node it holds whose current
// state is not gone, which is what keeps the tuples level with a projection row that is really
// deleted - a block a version no longer holds. The state is the node row's, the projection of
// its own state tuples, so a block a later version restores holds its edges again. The second
// is that node kind's predicate from the registry, which keeps an edge whose source the acting
// person may not see out of the count exactly as it is out of the list (visibility.go). Both are
// made on every arm, the second whole, whatever the source's kind (backlinkCountStatement).
//
// Written apart - an `exists` over the node's primary key for the state, and the predicate's
// own scalar subquery over the same key - the arm read that one row twice for every candidate
// tuple: two index probes and eight buffer hits a row, which on a node with 5,000 inbound
// tuples is 10,000 probes and 40,000 hits for 5,000 edges. The row the predicate needs is the
// row the state test has already found, so both tests are made of one read of it. A node the
// store holds no row for answers false here, as it did before: the state test refuses it, and
// the registry's rule that such a node is visible is never reached for an edge this arm can
// answer, since the tuples are the store's own and a node of the store has a row.
//
// It is keyed as the view's join is, over the node's own primary key, so the count and the
// view cannot read one tuple differently.
//
// The `exists` ends in `offset 0`, which keeps the planner from pulling it up into a join of the
// arm (simplify_EXISTS_query refuses a subquery with an offset), so it stays a subplan probed by
// graph_nodes_pkey on (kind, id) once for each candidate tuple whatever the statistics say.
// Pulled up, it is a semi-join the planner may drive from either side: under statistics taken
// before the store held a block, which read `kind = 'block'` as about one row, a plan would drive
// it from graph_nodes read by its primary key on the kind alone, the id left to a join filter,
// and run the arm's other side once for each block node in the database.
// TestAskBacklinkCountStaysKeyedUnderStaleStatistics holds the count to its keys under those
// statistics.
func liveVisibleNode(kind, address string) string {
	return liveNode(`'`+kind+`'`, address, VisibleKindRow(kind, "live", backlinkSeen))
}

func liveVisibleNodeOf(kindExpr, address string) string {
	return liveNode(kindExpr, address, VisibleRow("live", backlinkSeen))
}

// liveNode is the one read of the node's row that liveVisibleNode and liveVisibleNodeOf make: the
// row of the node kindExpr and address name, aliased live, whose state is not gone and which
// visible, a predicate of the node, holds: one over live, or one that reads the node by its address.
// It ends in `offset 0` for both, so it stays a subplan probed by the node's primary key, for the
// reason liveVisibleNode gives.
func liveNode(kindExpr, address, visible string) string {
	return `exists (select 1 from graph_nodes live
		where live.kind = ` + kindExpr + ` and live.id = ` + address + ` and live.state <> '` + graphstore.StateGone + `'
			and ` + visible + `
		offset 0)`
}

func ownedComment(alias string) string {
	return `(` + alias + `.issue_key is not null or ` + alias + `.artifact_id is not null)`
}

// backlinkArm is one arm of graph_edges whose edge kind is a SQL literal rather than a column:
// kind is that literal, from the relations the arm reads, alias the one of them whose row the
// arm's edge comes from, where the arm's own predicates and toID the address the view selects as
// its to_id. Because the kind is fixed, a caller excluding it excludes the whole arm. An arm is
// held in parts rather than as finished SQL because the count reads each of them two ways, keyed
// on the address the arm points at and keyed on the item whose current block that address is.
type backlinkArm struct {
	kind  string
	from  string
	alias string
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
	// projected is the node_kind column of the arm's own row, which the arm answers only while it is
	// null: the store answers the edges of kind whose row names a node. projectedIn is the table that
	// row is in, which the store's reading joins (projectionCarries). An arm that names neither reads
	// its own table alone.
	projected   string
	projectedIn string
	// named is the node_kind column of an arm whose own row holds the edge whether or not it names
	// its node, as the view's two arms over that table do. A row that names one counts only while
	// that node is not gone, tested with its visibility in one read (liveVisibleNode).
	named string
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
	visible := VisibleKind(a.fromKind, a.fromID, backlinkSeen)
	if a.named != "" {
		visible = `case when ` + rowNamesNoNode(a.named) + ` then ` + visible + ` else ` + liveVisibleNode(a.fromKind, a.fromID) + ` end`
	}
	read := `select ` + counted + ` from ` + a.from + join + ` where ` + where + keyed + ` and ` + visible
	if a.projectedIn == "" {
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
		return currentRelationsFrom(target.kind, toIDIs, a.fromKind, `t.kind = '`+a.kind+`'`)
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
	kept := `r.asserted and ` + liveVisibleNodeOf(`r.from_kind`, `r.from_id`)
	if slices.Contains(a.storedFrom, graphstore.KindComment) {
		kept += ` and not ` + DirectPostSource(`r.from_kind`, `r.from_id`)
	}
	return target.readOnce(func(toIDIs string) string {
		return currentRelations(target.kind, toIDIs, relations)
	}, kept)
}

var authoredByReasoning = backlinkArm{kind: graphstore.TupleAuthoredBy, storedFrom: []string{
	graphstore.KindConstraint, graphstore.KindInteraction, graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindRisk,
}}

var lensStandsOn = backlinkArm{kind: graphstore.TuplePartOf, storedFrom: []string{graphstore.KindLens}}

var changedByRun = backlinkArm{kind: graphstore.TupleChangedByRun, storedFrom: []string{
	graphstore.KindArtifact, graphstore.KindAsk, BlockNodeKind, graphstore.KindComment, graphstore.KindConstraint, graphstore.KindIssue,
	graphstore.KindLens, graphstore.KindLensBlock, graphstore.KindMessage, graphstore.KindRisk,
}}

// backlinkArms is, for each node kind nodeRegistry resolves, every arm of graph_edges whose edge
// kind is a literal and whose target is a node of that kind, and each edge kind the view's tuple
// arm answers into that kind from the store alone, as an arm of that kind (storedFrom).
// QueueBacklinkCounts refuses a kind that is no key of this table, so a node kind a newer build adds
// to the graph is counted only once its arms are declared here; a role and a page are present
// and empty, because no arm of the view but the mention arms targets either, and an entry that is
// present but empty is counted from the mention arms alone rather than refused. Tests outside this
// package use a copy of these keys (refstest.BacklinkKinds).
//
// Each arm reads only the relations it needs to reach the address it points at and leaves out
// the joins the view makes only to date an edge. Dropping them preserves every row:
// components.snapshot_id (0037 line 38), component_depends' (project_key, from_id) and
// (project_key, to_id) foreign keys (0037 lines 47-48) and issue_component_members.issue_key
// (0038 line 21) are each a not-null foreign key to the primary key the view joins, so each of
// those joins finds exactly one row.
var backlinkArms = map[string][]backlinkArm{
	"issue": {
		{kind: "child_of", from: `issues i`, alias: "i", where: `i.parent_key is not null`, toID: `i.parent_key`,
			fromKind: "issue", fromID: `i.key`},
		{kind: "blocked_by", from: `issue_links l`, alias: "l", where: `l.kind = 'blocked_by'`, toID: `l.target_key`,
			fromKind: "issue", fromID: `l.issue_key`},
		{kind: "attached_to", from: `artifacts a`, alias: "a", where: `a.issue_key is not null`, toID: `a.issue_key`,
			fromKind: "artifact", fromID: `a.ref_key`},
		// graph_tuples_as_of_in: a lens invoked on the issue, and a constraint written under it,
		// each placed there by its part_of tuple (lensStandsOn).
		{kind: graphstore.TuplePartOf, storedFrom: []string{graphstore.KindConstraint, graphstore.KindLens}},
	},
	"artifact": {
		// asks_anchor_artifact, on the same coalesce the join makes; the store states the same
		// fact as an ask's anchored_to, answered while the ask's row carries its node. It goes
		// with graph_edges' arm over asks, and the store's reading of an ask's anchored_to then
		// joins no asks row, as the view's tuple arm does then.
		// kept for one release: asks-arms
		{kind: "anchored_to", from: `artifacts a join asks k on coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = a.id`, alias: "k", toID: `a.ref_key`,
			fromKind: "ask", fromID: `k.id::text`, projected: `k.node_kind`, projectedIn: "asks"},
		{kind: "anchored_to", from: `artifacts a join comments c on (c.anchor->>'artifact_id')::uuid = a.id`, alias: "c", toID: `a.ref_key`,
			fromKind: graphstore.KindComment, fromID: `c.id::text`, projected: `c.node_kind`, projectedIn: "comments"},
		// asks_artifact_id, and the ask's owned_by in the store, which go as an ask's anchored_to does.
		// kept for one release: asks-arms
		{kind: "owned_by", from: `artifacts a join asks k on k.artifact_id = a.id`, alias: "k", toID: `a.ref_key`,
			fromKind: "ask", fromID: `k.id::text`, projected: `k.node_kind`, projectedIn: "asks"},
		// comments_artifact_created, and the comment's owned_by in the store.
		{kind: "owned_by", from: `artifacts a join comments c on c.artifact_id = a.id`, alias: "c", toID: `a.ref_key`,
			fromKind: graphstore.KindComment, fromID: `c.id::text`, projected: `c.node_kind`, projectedIn: "comments"},
		// The document_blocks primary key (artifact_id, block_id). The row holds the block's
		// membership of its document, also for a block that states no in_document.
		{kind: "part_of", from: `artifacts a join document_blocks d on d.artifact_id = a.id`, alias: "d", toID: `a.ref_key`,
			fromKind: "block", fromID: `d.node_id`, named: `d.node_kind`},
		// graph_tuples_as_of_in: a lens invoked on the document, its part_of at the document's
		// ref_key, and no block's membership.
		lensStandsOn,
	},
	"ask": {
		{kind: "replies_to", from: `comments c`, alias: "c", where: `c.ask_id is not null`, toID: `c.ask_id::text`,
			fromKind: "comment", fromID: `c.id::text`},
		{kind: "part_of", from: `ask_blocks b`, alias: "b", where: `b.position is not null`, toID: `b.ask_id::text`,
			fromKind: "ask_block", fromID: `b.node_id`},
		lensStandsOn,
	},
	"comment": {
		{kind: "replies_to", from: `comments c`, alias: "c", where: `c.reply_to is not null and ` + ownedComment("c"), toID: `c.reply_to::text`,
			fromKind: "comment", fromID: `c.id::text`},
		{kind: "answers", from: `comments c`, alias: "c", where: `c.answers is not null and ` + ownedComment("c"), toID: `c.answers::text`,
			fromKind: "comment", fromID: `c.id::text`},
		{kind: "part_of", from: `comment_blocks b`, alias: "b", where: `b.position is not null and not ` + directPost(`b.comment_id`), toID: `b.comment_id::text`,
			fromKind: "comment_block", fromID: `b.node_id`},
		lensStandsOn,
	},
	"message": {},
	"component": {
		{kind: "part_of", from: `components c`, alias: "c", where: `c.parent is not null`, toID: `c.project_key || '/' || c.parent`,
			fromKind: "component", fromID: `c.project_key || '/' || c.id`},
		{kind: "depends_on", from: `component_depends d`, alias: "d", toID: `d.project_key || '/' || d.to_id`,
			fromKind: "component", fromID: `d.project_key || '/' || d.from_id`},
		{kind: "affects", from: `issue_component_members m`, alias: "m", toID: `m.project_key || '/' || m.component_id`,
			fromKind: "issue", fromID: `m.issue_key`},
	},
	"session": {
		// ask_followers_session_id (migration 20261101182419), which exists for this arm; the
		// store states the same fact as an ask's followed_by, answered while the follower row of
		// that ask and that session carries the ask's node (projectionCarries' session test). It
		// goes as the artifact's arms over asks do.
		// kept for one release: asks-arms
		{kind: "followed_by", from: `ask_followers f`, alias: "f", toID: `f.session_id`,
			fromKind: "ask", fromID: `f.ask_id::text`, projected: `f.node_kind`, projectedIn: "ask_followers"},
		// graph_tuples_as_of_in: what a session wrote of the kinds the view answers its
		// authored_by from.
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
		{kind: "replies_to", from: `comments c`, alias: "c", where: `c.replies_to_block is not null and ` + ownedComment("c"), addressIs: ` not like 'ask/%'`,
			toID: `c.replies_to_block`, fromKind: "comment", fromID: `c.id::text`},
		lensStandsOn,
	},
	"ask_block": {
		{kind: "replies_to", from: `comments c`, alias: "c", where: `c.replies_to_block is not null`, addressIs: ` like 'ask/%'`, toID: `c.replies_to_block`,
			fromKind: "comment", fromID: `c.id::text`},
		lensStandsOn,
	},
	"message_block": {},
}

// mentionBacklinkArms is the arms of graph_edges whose edge kind and target kind are columns
// rather than literals: refs, the four tables of block references, and the store's own tuples,
// which hold the links of a document block whose row names its node. Every node kind gets those
// six, since a mention can name any node; a document's block gets a seventh, an answered ask's
// shaped, which points at a block alone. The target kind is written as a literal (see
// QueueBacklinkCounts), and excludeKinds the caller's excluded edge kinds, bound as $4 - on these arms
// the edge kind is a column, so an exclusion is a predicate and never drops an arm, and an empty
// list adds nothing.
//
// Each arm carries the visibility predicate of the node its mention comes from, whole
// (backlinkCountStatement): the refs arm's source kind is a column of the kinds a refs row's source
// can be (refsSources), so it binds the registry over every one of them at once (VisibleEnd, over
// the from side's spelling of an id), and each block arm's source is a block of the kind its table
// holds (VisibleKind). The arms over the store's tuples test the source's state and its predicate
// out of one read of its row (liveVisibleNode).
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
		source := VisibleKind(item.BlockKind(), `r.from_node`, backlinkSeen)
		if item == ItemComment {
			source += ` and not ` + directPost(`r.comment_id`)
		}
		tables, _ := item.tables()
		arms = append(arms, arm(tables.refs+` r`, `true`, source))
	}
	return arms
}

// heldMentionsArm is the refs arm, read through refs_to (to_kind, to_id): every mention whose
// source is a node kind this build reads, but one that starts at a message (releaseOneEdge) and
// the item mentions a block of that item holds, whose blocks' own edges are counted in their
// place (heldByABlock). heldByABlock belongs on this arm alone: it is gated on kind = 'mentions'
// and from_kind in artifact, comment, ask, and refs is the only arm of the view that can emit that
// pair, every other arm fixing from_kind as a literal that is none of the three. Its exists
// probes carry no position filter, as the view's readers do not. The source-kind filter is this
// arm's alone for the same reason: every other arm's from_kind is a literal, or one of a list of
// literals (storedSQL), of a kind nodeRegistry resolves, so the filter would drop nothing there.
// Its source's predicate is VisibleEnd's over the kinds a refs row's source can be (refsSources).
// An issue's own count takes the same rule over sets (heldIssueMentionsArm).
//
// The rows a block holds are left out before the visibility predicate of their source is read,
// in a subquery of their own that `offset 0` keeps the planner from merging into the arm: the
// planner orders one filter's tests by their estimated cost, and it put the predicate's read of
// the source's node first. On production that read ran for each of the 2,454 rows pointing at
// one issue of 5,083 backlinks before heldByABlock dropped every one of them, a third of the time
// of that issue's count. Leaving a held row out first counts the same rows, since a row the count
// keeps passes both tests in either order.
func heldMentionsArm(target backlinkTarget, exclude string) string {
	if target.kind == "issue" && target.blocks == "" {
		return heldIssueMentionsArm(target, exclude)
	}
	return target.readOnce(func(toIDIs string) string {
		return `select r.to_id, r.from_kind, r.from_id from refs r
			where r.to_kind = '` + target.kind + `' and r.to_id` + toIDIs + ` and r.from_kind = any($2) and ` + releaseOneEdge("r") + exclude + `
			and not ` + heldByABlock("r") + `
			offset 0`
	}, VisibleEnd(refsSources, `r.from_kind`, `r.from_id`, false, backlinkSeen)+` and not `+DirectPostSource(`r.from_kind`, `r.from_id`))
}

func blockTupleArm(target backlinkTarget, excludeKinds []string) string {
	return carriedTupleArm(target, excludeKinds, BlockNodeKind,
		`t.kind <> '`+graphstore.TupleInDocument+`' and t.kind <> '`+graphstore.TuplePartOf+`'`,
		`(r.kind = 'mentions' or block_ref_listed(block_pointer_targets(r.from_id, r.kind), r.to_id))`)
}

// askShapedArm is an answered ask's shaped in the store, read as blockTupleArm reads a block's
// links: the current relations of that kind from an ask pointing at the node, read once for it
// (currentRelations), each kept while its newest tuple asserts, while the block_refs row of its
// pair, marked with the ask's node, carries it (blockRefCarries), and while the ask's node is live
// and the acting person may see it (liveVisibleNode).
func askShapedArm(target backlinkTarget, excludeKinds []string) string {
	return carriedTupleArm(target, excludeKinds, graphstore.KindAsk, `t.kind = '`+graphstore.TupleShaped+`'`, "")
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
	return `select ` + target.countedAt(`edge.to_id`) + ` from (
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
