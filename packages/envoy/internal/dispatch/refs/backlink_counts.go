package refs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// It is the sequential half of the one count: QueueBacklinkCounts queues the same statement and
// reads it with the same scan, for a caller that counts beside its other reads (the issue read's
// own count, and api.queueAskDetails for every list of asks), so the two paths cannot drift.
func BacklinkCounts(
	ctx context.Context,
	q store.Queryer,
	who model.Actor,
	toKind string,
	ids []string,
	excludeKinds []string,
) (map[string]int, error) {
	counts := make(map[string]int, len(ids))
	if len(ids) == 0 {
		return counts, nil
	}
	statement, args, err := backlinkCountStatement(ctx, who, toKind, ids, excludeKinds)
	if err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("count %s backlinks: %w", toKind, err)
	}
	defer rows.Close()
	if err := scanBacklinkCounts(rows, toKind, counts); err != nil {
		return nil, err
	}
	return counts, nil
}

// QueueBacklinkCounts is the batched half: it queues BacklinkCounts's statement in b and reads its
// rows into counts, for a caller that counts beside its other reads instead of spending a round
// trip on it (the issue read's own count, api.getIssue, and api.queueAskDetails). No id queues
// nothing and leaves counts as it is, so a caller need not ask whether it has any. A kind the arm
// table does not declare is refused here as BacklinkCounts refuses it, before anything is queued.
// ctx is the read's, which names the statement a test reads the count under (WithCountStatement).
func QueueBacklinkCounts(ctx context.Context, b *pgx.Batch, who model.Actor, toKind string, ids, excludeKinds []string, counts map[string]int) error {
	if len(ids) == 0 {
		return nil
	}
	statement, args, err := backlinkCountStatement(ctx, who, toKind, ids, excludeKinds)
	if err != nil {
		return err
	}
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		return scanBacklinkCounts(rows, toKind, counts)
	})
	return nil
}

// backlinkCountStatement is the statement and arguments both halves run. A kind that is no key of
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
//
// Under a context that holds a viewer (WithViewer), every arm also holds the node its edge comes
// from to what that viewer sees (SeenNode), bound after the other parameters, so an edge from a
// node of a project or a conversation the viewer does not see raises no count, as it is no row of
// the list. A context that holds none sends the statement every count sent before a project could
// be private, and only that statement is a test's to rewrite (WithCountStatement): main's frozen
// statements bind no viewer.
func backlinkCountStatement(ctx context.Context, who model.Actor, toKind string, ids, excludeKinds []string) (string, []any, error) {
	one := len(ids) == 1
	var addresses any = ids
	if one {
		addresses = ids[0]
	}
	args := []any{addresses, nodeKinds, VisibilityArg(who)}
	if len(excludeKinds) > 0 {
		args = append(args, excludeKinds)
	}
	seen := ""
	if sees := HeldViewer(ctx); sees != nil {
		args = append(args, access.VisibilityArgument(*sees))
		seen = "$" + strconv.Itoa(len(args))
	}
	statement, ok := backlinkCountSQL(toKind, excludeKinds, one, seen)
	if !ok {
		return "", nil, fmt.Errorf("count %s backlinks: no arms declared for that node kind", toKind)
	}
	if rewrite, ok := ctx.Value(countStatementKey{}).(CountStatement); ok && seen == "" {
		statement = rewrite(statement, toKind, excludeKinds, one)
	}
	return statement, args, nil
}

// CountStatement is a test's rewrite of a count's statement: given the statement this build sends
// for toKind's addresses (backlinkCountSQL), with the kinds it excludes and whether it binds one
// address as itself, it answers the statement to send in its place, which binds the same
// parameters. Tests compare route answers against frozen statements from main at 16d6d3e2 and
// 1c54deae, and use statements with a count or an arm doubled as negative controls. They also
// use the frozen statements as slow controls for count plan checks.
type CountStatement func(statement, toKind string, excludeKinds []string, one bool) string

// countStatementKey is the context key WithCountStatement stores a rewrite under.
type countStatementKey struct{}

// WithCountStatement is ctx with rewrite, which every count read under it (BacklinkCounts,
// QueueBacklinkCounts) sends its statement through. Only a test sets it: no code of Dispatch
// does, so every count a deployment reads is backlinkCountSQL's.
func WithCountStatement(ctx context.Context, rewrite CountStatement) context.Context {
	return context.WithValue(ctx, countStatementKey{}, rewrite)
}

// scanBacklinkCounts reads the rows the count statement returns into counts, which a node with no
// inbound edge stays absent from. A batch can hand it rows that already hold an error - one the
// sequential Query would have returned itself - and that error is wrapped here as BacklinkCounts
// wraps its Query's; an error that arrives while the rows are read is the last rows.Err(),
// unwrapped on both paths.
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

// backlinkCountSQL is the statement BacklinkCounts runs: the union of the arms of graph_edges
// that can point at a node of toKind, grouped by target, with the arms a caller's excludeKinds
// rule out left out. It binds the addresses as $1 - one address as itself and two or more as an
// array, which is what one says (backlinkCountStatement) - the node kinds this build reads as
// $2, the acting credential as $3 (backlinkSeen), when excludeKinds is not empty, those kinds as
// $4, and, where seen names a parameter, the viewer every arm holds its source to there
// (backlinkTarget.seen); an empty seen adds nothing to the statement. ok is false for a kind
// backlinkArms does not declare, the one kind BacklinkCounts refuses; it is a builder of its own
// so a test can read the statement BacklinkCounts runs and hold its plan to an index on every arm.
//
// The kind is written into each arm as a literal rather than a parameter because the statement
// text already differs per kind, and a literal lets the planner know how selective each arm's
// to_kind predicate is; only a kind backlinkArms declares reaches that, so nothing a caller names
// is ever written into a statement.
func backlinkCountSQL(toKind string, excludeKinds []string, one bool, seen string) (string, bool) {
	arms, ok := backlinkTargetArms(backlinkTarget{kind: toKind, one: one, seen: seen}, excludeKinds)
	if !ok {
		return "", false
	}
	// An ask, a comment and a message are each read with the edges at their current blocks, so
	// the count adds the arms that point at a block of the counted item, each counted under the
	// item that holds it. A block kind whose arms are not declared would count those edges low,
	// so it is refused for the same reason the counted kind's own are.
	if item := ItemKind(toKind); slices.Contains(itemKinds, item) {
		tables, _ := item.tables()
		target := backlinkTarget{kind: item.BlockKind(), blocks: tables.blocks, item: tables.item, one: one, seen: seen}
		atBlocks, ok := backlinkTargetArms(target, excludeKinds)
		if !ok {
			return "", false
		}
		arms = append(arms, atBlocks...)
	}
	return `select to_id, count(*)::int from (` + strings.Join(arms, " union all ") + `) edge (to_id) group by to_id`, true
}

// backlinkTargetArms is every arm of graph_edges that can point at target: the mention arms
// every node kind has and the structural arms declared for that kind, with the arms a caller's
// excludeKinds rule out left out. ok is false for a kind backlinkArms does not declare.
func backlinkTargetArms(target backlinkTarget, excludeKinds []string) ([]string, bool) {
	structural, ok := backlinkArms[target.kind]
	if !ok {
		return nil, false
	}
	arms := mentionBacklinkArms(target, excludeKinds)
	for _, arm := range structural {
		// A structural arm emits one edge kind, written as a literal, so excluding that kind
		// excludes every row the arm can produce: the arm is dropped rather than filtered.
		if slices.Contains(excludeKinds, arm.kind) {
			continue
		}
		arms = append(arms, arm.sql(target))
	}
	return arms, true
}
