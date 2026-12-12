package prioritystore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// tupleColumns is what every tuple read answers, in the order scanTuples takes them.
const tupleColumns = `seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted`

// nodeColumns is what every node read answers, in the order scanNode takes them.
const nodeColumns = `kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event`

// AdvancesTupleRead is the one reading of the tuple log the `advances` relation is answered by:
// the newest tuple of each (from_id, to_id) pair of the relation, which a `where asserted` over
// its answer then cuts to the relations standing now. It is SQL text rather than a read, because
// every caller splices it into a statement over a page of issues or over a whole corpus: the
// priorities read and the issue reads (api/priority_queries.go, api/issue_queries.go) and the
// seed's report of its corpus (cmd/dispatch-seed). Those readings differ only in the columns each
// carries out and the one predicate that narrows it, and one reading of the log written in each
// of them would be several to keep in step, which is how the seed's report once counted a
// retracted relation the route did not.
//
// columns is what each row carries beside the two ids, written to follow them, and narrow is the
// predicate that bounds the read, written inside the `where` so it cuts the rows the `distinct
// on` sorts rather than its answer; an empty narrow reads the whole relation. The caller writes
// both from its own text and never from a value a request carried.
//
// to_kind is bound by equality and not by `<> 'value'`: every `advances` tuple is written with
// ToKind KindPriority (relate), so the two read the same rows, and only the equality is a path
// key of priority_tuples_current, whose column order this `distinct on` walks (from_kind,
// from_id, kind, to_kind, to_id, seq desc). With `<>` there the planner can use the index no
// further than `kind` and sorts what it finds.
func AdvancesTupleRead(columns, narrow string) string {
	return `select distinct on (t.from_id, t.to_id) t.from_id, t.to_id` + columns + `
		from priority_tuples t
		where t.from_kind = '` + KindIssue + `' and t.kind = '` + RelationAdvances + `'
			and t.to_kind = '` + KindPriority + `'
			` + narrow + `
		order by t.from_id, t.to_id, t.seq desc`
}

// AdvancesMemberWalk is the one descent the `advances` membership is answered by: the recursive
// term `members_spread` of a `with recursive`, which starts at each (key, priority) row of the
// statement's term `members_seed`, the issues whose own newest tuple asserts the relation
// (AdvancesTupleRead), and steps from an issue to each of its children through the statement's
// term children, (parent_key, key) pairs of issues, at most depthCap links down. Each of its rows
// is (key, priority, depth): depth 0 where the issue states the priority itself, and the links
// from the stating issue otherwise. It is SQL text for the reason AdvancesTupleRead is: the
// priorities read walks it on every request until the stored membership is filled
// (api/priority_queries.go), and the census of the stored membership compares
// `priority_members` with it (graphcensus.CensusPriorityMembers), so the two hold one rule.
//
// depthCap bounds the descent so that a raced reparent that committed a cycle still terminates;
// every caller passes the server's one bound on issue walks (refs.IssueDepthCap). The caller
// writes children from its own text and never from a value a request carried.
func AdvancesMemberWalk(children string, depthCap int) string {
	return `members_spread as (
		select s.key, s.priority, 0 as depth from members_seed s
		union all
		select c.key, m.priority, m.depth + 1
		from members_spread m join ` + children + ` c on c.parent_key = m.key
		where m.depth < ` + strconv.Itoa(depthCap) + `
	)`
}

// AdvancesLiveJoin joins the priority a relation names (cu.to_id) to the priority live now.
const AdvancesLiveJoin = `priority_nodes live on live.kind = '` + KindPriority + `' and live.id = cu.to_id
			and live.state = '` + StateLive + `'`

// AdvancesWalk climbs each subject's parent chain, at most depthCap links.
// The caller defines issues and subjects before this recursive term.
func AdvancesWalk(depthCap int) string {
	return `advances_chain as (
		select s.key as start, s.key as issue_key, 0 as depth
		from subjects s
		union all
		select c.start, p.parent_key, c.depth + 1
		from advances_chain c join issues p on p.key = c.issue_key
		where p.parent_key is not null and c.depth < ` + strconv.Itoa(depthCap) + `
	)`
}

// AdvancesLiveAtCut joins the priority a relation names (cu.to_id) to the one live at the cut, in
// place of AdvancesLiveJoin, for a read at a cut. It reads the term PrioritiesLiveAtCut, which the
// statement defines before it.
const AdvancesLiveAtCut = `priorities_live_at_cut live on live.id = cu.to_id`

// PrioritiesLiveAtCut is the term priorities_live_at_cut: each priority that was live at the cut,
// for a read at a cut. priority_nodes keeps only the state that a priority has now, so a priority
// deleted or restored after the cut would read in its present state. The state of a priority is
// its newest state tuple (Create, SetState), and the shadow of priority_tuples holds the tuples at
// the cut.
const PrioritiesLiveAtCut = `priorities_live_at_cut as (
		select stated.id from (
			select distinct on (t.from_id) t.from_id as id, t.to_id as state
			from priority_tuples t
			where t.from_kind = '` + KindPriority + `' and t.kind = '` + AttributeState + `'
				and t.to_kind = '` + KindValue + `'
			order by t.from_id, t.seq desc
		) stated
		where stated.state = '` + StateLive + `'
	)`

// AdvancesChainOf is advances_chain read from chain, a refs.IssueChainTerm the statement
// defines before it that climbs every link, rather than walked: each of its rows, with the
// issue's key as issue_key, which are the rows AdvancesWalk makes for every subject and
// parent an issue carries. The walk also keeps a key no issue carries, since it reads no row for
// a subject and none for a parent before it steps to it, and chain, which reads both, does not:
// the listing's subjects are its rows' keys, but for the null key `api.listed` names beside an empty
// filtered set, which no row joins, and the issues table's foreign key on parent_key refuses a
// parent no issue carries. The term is not materialized: the two terms that read it each scan
// chain, so its rows are not copied into a store of their own first.
//
// Its start, the subject's key, is in collation "C". `advances` groups by it with ordered
// aggregates, so its rows are sorted by subject and id, and under the database's collation (glibc
// en_US on a deployment) each comparison of two subjects' keys is a strcoll call, where in "C" it
// is a comparison of bytes: production's 5,715 rows of a priority's whole list sorted in about
// 27 ms. The groups are the same, since en_US is deterministic and so holds two keys equal exactly
// when their bytes are; the listing joins the answer back to its rows in the same collation
// (api.issueListAdvancesJoin), which Postgres would also take without the clause, since of two
// implicit collations it takes the one that is not the database's default.
func AdvancesChainOf(chain string) string {
	return `advances_chain as not materialized (
		select c.start collate "C" as start, c.key as issue_key, c.depth
		from ` + chain + ` c
	)`
}

// AdvancesTermsJoining writes api.issueAdvancesTerms over chain, the term advances_chain
// (AdvancesWalk, or AdvancesChainOf a walk the statement shares), with live, the join
// of the priority that a relation names (cu.to_id) to a live priority, aliased live
// (AdvancesLiveJoin, AdvancesLiveAtCut).
func AdvancesTermsJoining(chain, live string) string {
	return chain + `, advances_current as (
		` + AdvancesTupleRead(`, t.seq, t.asserted`, `and t.from_id in (select issue_key from advances_chain)`) + `
	), advances as (
		select c.start as issue_key,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as ids,
		       coalesce(max(cu.seq) filter (where c.depth = 0), 0) as revision,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited
		from advances_chain c
		left join advances_current cu on cu.from_id = c.issue_key
		left join ` + live + `
		group by c.start
	)`
}

// History answers every tuple of one node under one kind, in the order they were written, each
// with its value or its far end, its time and its writer. It is one read for an attribute and a
// relation alike: an attribute's history is three values under one name, a relation's is the
// asserting and retracting of far ends, and the rows have one shape, so a caller cannot tell from
// the answer which of the two it asked for.
//
// It is written as two legs over one bound, an attribute's and a relation's, because every tuple
// index is partial on to_kind: priority_tuples_values holds the rows where it is KindValue and
// priority_tuples_current the rows where it is not. A single arm binding from_kind, from_id and
// kind alone implies neither partial predicate, so the planner can take neither index and reads
// the whole log. The column is `not null`, so the two legs are every row the one arm answered
// and no row twice.
func History(ctx context.Context, q store.Queryer, fromKind, fromID, kind string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = '`+KindValue+`'
			union all
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind <> '`+KindValue+`'
		) stated
		order by seq
	`, fromKind, fromID, kind)
	if err != nil {
		return nil, fmt.Errorf("read history of %s on %s/%s: %w", kind, fromKind, fromID, err)
	}
	return scanTuples(rows)
}

// Read answers one priority's node row, the projection of its tuples, and whether the store holds
// it. It answers a node whose state is StateGone too: a caller that serves the page of a priority
// somebody deleted reads the row and says so.
func Read(ctx context.Context, q store.Queryer, id string) (Node, bool, error) {
	node, err := scanNode(q.QueryRow(ctx, `
		select `+nodeColumns+`
		from priority_nodes
		where kind = '`+KindPriority+`' and id = $1
	`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, false, nil
	}
	if err != nil {
		return Node{}, false, fmt.Errorf("read priority %s: %w", id, err)
	}
	return node, true, nil
}

// ReadForWrite answers one live priority's node row and holds that row's lock until the caller's
// transaction ends, for a write that compares the row with what its writer last read before it
// writes (api/priorities.go, a patch's expected). Every other write of the row waits on that lock
// — a second ReadForWrite and the update each write makes (moveNode) alike — and in Postgres's
// read committed reads the row again once the holder ends, so two writes that compare against
// one value cannot both find it there. It refuses an id the store does not hold, and an id whose
// priority is gone, with ErrNoPriority, as the writes do (liveRow).
func ReadForWrite(ctx context.Context, tx pgx.Tx, id string) (Node, error) {
	node, err := scanNode(tx.QueryRow(ctx, `
		select `+nodeColumns+`
		from priority_nodes
		where kind = '`+KindPriority+`' and id = $1`+liveRow+`
		for update
	`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, fmt.Errorf("read priority %s: %w", id, ErrNoPriority)
	}
	if err != nil {
		return Node{}, fmt.Errorf("read priority %s: %w", id, err)
	}
	return node, nil
}

// List answers every live priority with its attributes, in the order they are ranked, which is
// the order the priorities page draws. It reads through the primary key, whose leading column it
// binds, so it costs the priorities the store holds and nothing else. The id breaks a tie,
// because nothing makes a rank unique. The order is the key's own byte order, which is what
// rankKey (rank.go) names and why.
func List(ctx context.Context, q store.Queryer) ([]Node, error) {
	rows, err := q.Query(ctx, `
		select `+nodeColumns+`
		from priority_nodes
		where kind = '`+KindPriority+`' and state = $1
		order by `+rankKey+`, id
	`, StateLive)
	if err != nil {
		return nil, fmt.Errorf("read the live priorities: %w", err)
	}
	defer rows.Close()
	var nodes []Node
	for rows.Next() {
		node, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live priorities: %w", err)
	}
	return nodes, nil
}

// Timeline answers one priority's whole history, newest first: every attribute it was written
// with, and every `advances` relation asserted or retracted on it, each with its writer and its
// time. It is what the priority page's margin lists, and it is three index scans — the
// attributes written on the node, the relations written on it, and the `advances` tuples into it
// — merged on the log position they were appended at, which is the order they happened in.
//
// The tuples out of the node are read as two legs for the reason History's are: every tuple
// index is partial on to_kind, so one leg binds KindValue and takes priority_tuples_values while
// the other excludes it and takes priority_tuples_current. The column is `not null`, so the two
// are every row out of the node and no row twice. The third leg binds to_kind to KindPriority,
// which implies the inbound index's own predicate.
func Timeline(ctx context.Context, q store.Queryer, id string) ([]Tuple, error) {
	rows, err := q.Query(ctx, `
		select `+tupleColumns+` from (
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = '`+KindPriority+`' and from_id = $1 and to_kind = '`+KindValue+`'
			union all
			select `+tupleColumns+`
			from priority_tuples
			where from_kind = '`+KindPriority+`' and from_id = $1 and to_kind <> '`+KindValue+`'
			union all
			select `+tupleColumns+`
			from priority_tuples
			where to_kind = '`+KindPriority+`' and to_id = $1 and kind = '`+RelationAdvances+`'
		) stated
		order by seq desc
	`, id)
	if err != nil {
		return nil, fmt.Errorf("read the history of priority %s: %w", id, err)
	}
	return scanTuples(rows)
}

// scanNode reads one node row, as Read and List both take it.
func scanNode(row pgx.Row) (Node, error) {
	var node Node
	var attributes, madeBy []byte
	if err := row.Scan(&node.Kind, &node.ID, &node.Supertag, &node.Visibility, &node.State,
		&attributes, &node.MadeAt, &madeBy, &node.SourceEvent); err != nil {
		return Node{}, err
	}
	if err := graphstore.DecodeAttributes(attributes, &node.Attributes); err != nil {
		return Node{}, fmt.Errorf("decode attributes of priority %s: %w", node.ID, err)
	}
	if err := json.Unmarshal(madeBy, &node.MadeBy); err != nil {
		return Node{}, fmt.Errorf("decode writer of priority %s: %w", node.ID, err)
	}
	return node, nil
}

func scanTuples(rows pgx.Rows) ([]Tuple, error) {
	defer rows.Close()
	var tuples []Tuple
	for rows.Next() {
		var tuple Tuple
		var who []byte
		if err := rows.Scan(&tuple.Seq, &tuple.FromKind, &tuple.FromID, &tuple.Kind, &tuple.ToKind,
			&tuple.ToID, &tuple.At, &who, &tuple.SourceEvent, &tuple.Asserted); err != nil {
			return nil, fmt.Errorf("read priority tuple: %w", err)
		}
		if err := json.Unmarshal(who, &tuple.Who); err != nil {
			return nil, fmt.Errorf("decode priority tuple writer: %w", err)
		}
		tuples = append(tuples, tuple)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read priority tuples: %w", err)
	}
	return tuples, nil
}
