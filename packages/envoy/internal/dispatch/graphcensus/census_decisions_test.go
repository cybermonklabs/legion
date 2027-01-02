package graphcensus

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/agreements"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var unmarkedAskKinds = []string{graphstore.TupleFollowedBy, "ask_parent", "ask_anchor", "ask_answer"}

func TestTheCensusRefusesAskRowsThatNameNoNode(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seeded := seedAgreeingStore(t, database)
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, anchor, block_artifact_id, block_id, state, answer)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Ship it this week?', jsonb_build_object('artifact_id', $1::text),
		        $1::uuid, 'a1', 'answered',
		        jsonb_build_object('user', 'bob', 'text', 'Yes.', 'selected', '[]'::jsonb, 'at', now()))
		returning id::text
	`, seeded.document.artifactID).Scan(&ask); err != nil {
		t.Fatalf("write the earlier release's ask: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`,
		ask, agreeingSession); err != nil {
		t.Fatalf("write the earlier release's follower row: %v", err)
	}

	report := storeCensusOf(t, database)
	var printed strings.Builder
	report.Write(&printed)
	t.Logf("the census over the unmarked ask:\n%s", printed.String())
	for _, name := range unmarkedAskKinds {
		kind := censusKind(t, report, name)
		if kind.Rows != 0 || kind.Nodes != 0 || kind.Unmarked != 1 || kind.Empty() {
			t.Errorf("kind %s reads %d rows, %d tuples and %d unmarked row(s), empty=%t, want no row, no tuple, the one unmarked row and a kind that is not empty",
				name, kind.Rows, kind.Nodes, kind.Unmarked, kind.Empty())
		}
		if nothing := "census: store kind=" + name + " holds no row and no "; strings.Contains(printed.String(), nothing) {
			t.Errorf("the census prints that nothing of kind %s is written yet, over a table holding a row of it", name)
		}
		if checked := "census: store kind=" + name + " checked no row, so the census proves nothing of it\n"; !strings.Contains(printed.String(), checked) {
			t.Errorf("the census prints no line %q", checked)
		}
	}
	if unpopulated := report.Unpopulated(); !report.Refused() || report.Differences() != 0 ||
		strings.Join(unpopulated, ", ") != strings.Join(unmarkedAskKinds, ", ") {
		t.Fatalf("the census over rows that name no node reads refused=%t, %d difference(s) and the kinds %v unpopulated, want a refusal naming %v",
			report.Refused(), report.Differences(), unpopulated, unmarkedAskKinds)
	}
}

func statedMovedTo(t *testing.T, database *store.Store, from, to string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the moved_to's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: from, Kind: graphstore.LinkMovedTo, ToKind: refs.BlockNodeKind, ToID: to,
		At: time.Now().UTC(), Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		t.Fatalf("state the moved_to from %s to %s: %v", from, to, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the moved_to's write: %v", err)
	}
}

func storeOnlyKind(t *testing.T, report *StoreReport, name string) StoreOnlyReport {
	t.Helper()
	for _, kind := range report.StoreOnly {
		if kind.Kind == name {
			return kind
		}
	}
	t.Fatalf("the census reported no store-only kind %s", name)
	return StoreOnlyReport{}
}

func TestTheCensusLeavesOutAMovedToIntoADocumentThatOwesItsBlockIndex(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seeded := seedAgreeingStore(t, database)
	var owed bool
	if err := database.Pool.QueryRow(ctx, `
		select version is null from document_block_versions where artifact_id = $1::uuid
	`, seeded.document.artifactID).Scan(&owed); err != nil || !owed {
		t.Fatalf("the agreeing store's document owes its block index %t (%v), want it owed, so this test would prove nothing", owed, err)
	}
	statedMovedTo(t, database, seeded.document.refKey+"#moved", seeded.document.refKey+"#later")

	report := storeCensusOf(t, database)
	var printed strings.Builder
	report.Write(&printed)
	moved := storeOnlyKind(t, report, graphstore.TupleMovedTo)
	line := "census: store-only kind=moved_to tuples=1 unresolved=0 left_out=1\n"
	if moved.Tuples != 1 || moved.Unresolved != 0 || moved.LeftOut != 1 || report.Refused() || !strings.Contains(printed.String(), line) {
		t.Fatalf("a moved_to into a document that owes its block index reads %+v and refused=%t, want %q and a pass:\n%s",
			moved, report.Refused(), line, printed.String())
	}

	if _, err := database.Pool.Exec(ctx, `
		update document_block_versions set version = 1 where artifact_id = $1::uuid
	`, seeded.document.artifactID); err != nil {
		t.Fatalf("stand the document's block index at version 1: %v", err)
	}
	report = storeCensusOf(t, database)
	moved = storeOnlyKind(t, report, graphstore.TupleMovedTo)
	if moved.Tuples != 1 || moved.Unresolved != 1 || moved.LeftOut != 0 || !report.Refused() {
		t.Fatalf("a moved_to into a block no row holds of a document owing nothing reads %+v and refused=%t, want it unresolved and a refusal",
			moved, report.Refused())
	}
}

const censusLens = "00000000-0000-4000-8000-0000000004a1"

func writeCensusLens(t *testing.T, database *store.Store, state string, tuples ...graphstore.Tuple) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lens's write: %v", err)
	}
	defer tx.Rollback(ctx)
	at := time.Now().UTC()
	node, held, err := graphstore.ReadNode[graphstore.LensAttributes](ctx, tx, graphstore.KindLens, censusLens)
	if err != nil {
		t.Fatalf("read the lens %s: %v", censusLens, err)
	}
	if !held {
		node = graphstore.Node{Type: graphstore.TypeLens, ID: censusLens,
			Visibility: graphstore.VisibilityProject, Project: "CORE"}
		tuples = append(tuples, graphstore.Tuple{FromKind: graphstore.KindLens, FromID: censusLens, Kind: graphstore.LinkPartOf,
			ToKind: graphstore.KindIssue, ToID: "CORE-1"})
	}
	node.State, node.MadeAt, node.MadeBy, node.SourceEvent = state, at, censusWriter, graphstore.NoEvent
	node.KeepsCause, node.Changed = held, held
	for index := range tuples {
		tuples[index].At, tuples[index].Who, tuples[index].SourceEvent, tuples[index].Asserted = at, censusWriter, graphstore.NoEvent, true
	}
	if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, tuples); err != nil {
		t.Fatalf("write the lens %s %s: %v", censusLens, state, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the lens's write: %v", err)
	}
}

func TestTheCensusResolvesADocumentsMoveToItsLens(t *testing.T) {
	database := storetest.Open(t)
	seeded := seedAgreeingStore(t, database)
	writeCensusLens(t, database, graphstore.StateLive, graphstore.Tuple{
		FromKind: graphstore.KindArtifact, FromID: seeded.document.refKey, Kind: graphstore.LinkMovedTo,
		ToKind: graphstore.KindLens, ToID: censusLens,
	})

	report := storeCensusOf(t, database)
	var printed strings.Builder
	report.Write(&printed)
	moved := storeOnlyKind(t, report, graphstore.TupleMovedTo)
	line := "census: store-only kind=moved_to tuples=1 unresolved=0 left_out=0\n"
	if moved.Tuples != 1 || moved.Unresolved != 0 || report.Differences() != 0 || report.Refused() || !strings.Contains(printed.String(), line) {
		t.Fatalf("a document's move to the lens that stands reads %+v, %d difference(s) and refused=%t, want %q, none and a pass:\n%s",
			moved, report.Differences(), report.Refused(), line, printed.String())
	}

	writeCensusLens(t, database, graphstore.StateGone)
	report = storeCensusOf(t, database)
	moved = storeOnlyKind(t, report, graphstore.TupleMovedTo)
	if moved.Tuples != 1 || moved.Unresolved != 1 || !report.Refused() {
		t.Fatalf("a document's move to a lens that is gone reads %+v and refused=%t, want it unresolved and a refusal",
			moved, report.Refused())
	}
}

func TestTheCensusResolvesAMovedToIntoAnAskOnlyToAnAskNodeNotGone(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seeded := seedAgreeingStore(t, database)
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which shelf?')
		returning id::text
	`).Scan(&ask); err != nil {
		t.Fatalf("write the ask: %v", err)
	}
	writeTestTuples(t, database, []graphstore.Node{graphstore.AskNode(ask, "CORE", nil, censusWriter, time.Now().UTC())}, nil)
	requireTheCensusAgrees(t, "the census of the agreeing store and the marked ask", storeCensusOf(t, database))
	heading := seeded.document.refKey + "#removed-heading"
	writeTestTuples(t, database, nil, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: heading, Kind: graphstore.LinkMovedTo, ToKind: graphstore.KindAsk, ToID: ask,
		At: time.Now().UTC(), Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
	}})

	report := storeCensusOf(t, database)
	var printed strings.Builder
	report.Write(&printed)
	moved := storeOnlyKind(t, report, graphstore.TupleMovedTo)
	line := "census: store-only kind=moved_to tuples=1 unresolved=0 left_out=0\n"
	if moved.Tuples != 1 || moved.Unresolved != 0 || moved.LeftOut != 0 || report.Refused() || !strings.Contains(printed.String(), line) {
		t.Fatalf("a moved_to into a live ask node reads %+v and refused=%t, want %q and a pass:\n%s",
			moved, report.Refused(), line, printed.String())
	}

	gone := graphstore.AskNode(ask, "CORE", nil, censusWriter, time.Now().UTC())
	gone.State = graphstore.StateGone
	writeTestTuples(t, database, []graphstore.Node{gone}, nil)
	var state string
	if err := database.Pool.QueryRow(ctx, `select state from graph_nodes where kind = 'ask' and id = $1`, ask).Scan(&state); err != nil || state != graphstore.StateGone {
		t.Fatalf("the ask's node reads state %q (%v), want gone, so this test would prove nothing", state, err)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from asks where id = $1::uuid`, ask).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("the ask's row reads %d rows (%v), want it standing, so this test would prove nothing", rows, err)
	}
	report = storeCensusOf(t, database)
	printed.Reset()
	report.Write(&printed)
	moved = storeOnlyKind(t, report, graphstore.TupleMovedTo)
	line = "census: store-only kind=moved_to tuples=1 unresolved=1 left_out=0\n"
	if moved.Tuples != 1 || moved.Unresolved != 1 || moved.LeftOut != 0 || !report.Refused() || !strings.Contains(printed.String(), line) {
		t.Fatalf("a moved_to into a gone ask node whose row stands reads %+v and refused=%t, want %q and a refusal:\n%s",
			moved, report.Refused(), line, printed.String())
	}
}

func TestTheCensusResolvesAMovedToOutOfAnItemWhereItsChainEndsAtANodeTheStoreHolds(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seeded := seedAgreeingStore(t, database)
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which shelf?')
		returning id::text
	`).Scan(&ask); err != nil {
		t.Fatalf("write the ask: %v", err)
	}
	writeTestTuples(t, database, []graphstore.Node{graphstore.AskNode(ask, "CORE", nil, censusWriter, time.Now().UTC())}, nil)
	newID := func() string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `select gen_random_uuid()::text`).Scan(&id); err != nil {
			t.Fatalf("make an id: %v", err)
		}
		return id
	}
	held := func(kind string) string {
		t.Helper()
		id := newID()
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ($1, $2, $1, 'project', 'proposed', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'CORE')
		`, kind, id); err != nil {
			t.Fatalf("write the %s's node: %v", kind, err)
		}
		return id
	}
	requirement := held(graphstore.KindRequirement)
	moved := func(fromKind, fromID, toKind, toID string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, 'moved_to', $3, $4, now(), '{"kind":"user","id":"alice"}', 0, true)
		`, fromKind, fromID, toKind, toID); err != nil {
			t.Fatalf("state the moved_to from %s %s to %s %s: %v", fromKind, fromID, toKind, toID, err)
		}
	}
	counted := func(what string, tuples, unresolved int64) {
		t.Helper()
		requireMovesCounted(t, database, what, tuples, unresolved)
	}

	moved(graphstore.KindComment, seeded.comment, graphstore.KindAsk, ask)
	moved(graphstore.KindAsk, ask, graphstore.KindRequirement, requirement)
	counted("a comment that became an ask that became a requirement the store holds", 2, 0)
	moved(graphstore.KindCheck, newID(), graphstore.KindComment, newID())
	counted("beside them, a check that became a comment no node holds", 3, 1)
	first, second := newID(), newID()
	moved(graphstore.KindRequirement, first, graphstore.KindAsk, second)
	moved(graphstore.KindAsk, second, graphstore.KindRequirement, first)
	counted("beside them, a requirement and an ask that became each other", 5, 3)
	upstream, asked := newID(), newID()
	moved(graphstore.KindComment, upstream, graphstore.KindAsk, asked)
	moved(graphstore.KindAsk, asked, graphstore.KindRequirement, held(graphstore.KindRequirement))
	counted("beside them, another comment that became an ask that became a requirement the store holds", 7, 3)
	moved(graphstore.KindAsk, asked, graphstore.KindCheck, newID())
	counted("after that ask became, later, a check no node holds", 8, 5)
	for _, start := range [][2]string{{graphstore.KindComment, upstream}, {graphstore.KindAsk, asked}} {
		var kind, id *string
		if err := database.Pool.QueryRow(ctx, `select kind, id from public.item_moved_to($1, $2)`, start[0], start[1]).Scan(&kind, &id); err != nil {
			t.Fatalf("follow the %s %s: %v", start[0], start[1], err)
		}
		if kind != nil || id != nil {
			t.Errorf("item_moved_to of the %s %s answers %v %v, want none: its newest step reaches no node", start[0], start[1], kind, id)
		}
	}
}

func requireMovesCounted(t *testing.T, database *store.Store, what string, tuples, unresolved int64) {
	t.Helper()
	report := storeCensusOf(t, database)
	var printed strings.Builder
	report.Write(&printed)
	stated := storeOnlyKind(t, report, graphstore.TupleMovedTo)
	line := "census: store-only kind=moved_to tuples=" + strconv.FormatInt(tuples, 10) + " unresolved=" + strconv.FormatInt(unresolved, 10) + " left_out=0\n"
	if stated.Tuples != tuples || stated.Unresolved != unresolved || stated.LeftOut != 0 || report.Refused() != (unresolved != 0) || !strings.Contains(printed.String(), line) {
		t.Fatalf("%s reads %+v and refused=%t, want %q:\n%s", what, stated, report.Refused(), line, printed.String())
	}
}

func TestTheCensusFollowsTheNewestMoveOutOfABlockAsItsReaderDoes(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seeded := seedAgreeingStore(t, database)
	if _, err := database.Pool.Exec(ctx, `
		update document_block_versions set version = 1 where artifact_id = $1::uuid
	`, seeded.document.artifactID); err != nil {
		t.Fatalf("stand the document's block index at version 1: %v", err)
	}
	reached := func(address string) string {
		t.Helper()
		var kind, id *string
		if err := database.Pool.QueryRow(ctx, `select kind, id from moved_to_reach($1)`, address).Scan(&kind, &id); err != nil {
			t.Fatalf("read where %s leads: %v", address, err)
		}
		if kind == nil || id == nil {
			return ""
		}
		return *kind + " " + *id
	}
	heading, renamed, lost := seeded.document.refKey+"#gone-heading", seeded.document.refKey+"#renamed", seeded.document.refKey+"#lost"

	statedMovedTo(t, database, heading, renamed)
	statedMovedTo(t, database, renamed, seeded.outer)
	if got, want := reached(heading), refs.BlockNodeKind+" "+seeded.outer; got != want {
		t.Fatalf("a heading moved to a block that moved to a block that stands leads its reader to %q, want %q", got, want)
	}
	requireMovesCounted(t, database, "a heading moved to a block that moved to a block that stands", 2, 0)

	statedMovedTo(t, database, renamed, lost)
	if got := reached(heading); got != "" {
		t.Fatalf("after a newer move of the middle block to a block no document holds, the heading leads its reader to %q, want nowhere, so this test would prove nothing", got)
	}
	requireMovesCounted(t, database, "the same, after a newer move of the middle block to a block no document holds", 3, 2)
}

func planWithoutSeqScans(t *testing.T, database *store.Store, statement string, arguments ...any) json.RawMessage {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the statement: %v", err)
	}
	return explaintest.OnePlan(t, raw)
}

func requireKeyedTupleReads(t *testing.T, keys *explaintest.IndexKeys, what string, plan json.RawMessage, indexes ...string) int {
	t.Helper()
	if explaintest.SeqScansRelation(t, plan, "graph_tuples") {
		t.Errorf("%s reads graph_tuples whole: %s", what, plan)
	}
	keyed := 0
	for _, scan := range explaintest.IndexScans(t, plan) {
		if !strings.HasPrefix(scan.Index, "graph_tuples") {
			continue
		}
		first := keys.FirstKey(t, scan.Index)
		if scan.Cond == "" || !explaintest.CondNamesFirstKey(scan.Cond, first) ||
			(len(indexes) > 0 && !slices.Contains(indexes, scan.Index)) {
			t.Errorf("%s reads %s under the condition %q, want a scan keying its first column %s through one of %v: %s",
				what, scan, scan.Cond, first, indexes, plan)
			continue
		}
		keyed++
	}
	t.Logf("%s reads graph_tuples through %d keyed index scan(s)", what, keyed)
	return keyed
}

func TestTheCensusReadsTheStoresLogThroughItsIndexes(t *testing.T) {
	database := storetest.Open(t)
	keys := explaintest.NewIndexKeys(database.Pool)
	if keyed := requireKeyedTupleReads(t, keys, "the stored authors' one read",
		planWithoutSeqScans(t, database, storedAuthors)); keyed == 0 {
		t.Errorf("the stored authors' one read reads graph_tuples through no index")
	}
	bound := []any{[]string{}, []string{}}
	if keyed := requireKeyedTupleReads(t, keys, "the person row side",
		planWithoutSeqScans(t, database, `select p.login from (`+commentPeople+`) p`, bound...),
		"graph_tuples_current"); keyed != 1 {
		t.Errorf("the person row side reads graph_tuples through %d keyed scan(s), want the one of the owners' alias_of", keyed)
	}
	if keyed := requireKeyedTupleReads(t, keys, "the session row side",
		planWithoutSeqScans(t, database, `select s.id from (`+recordedSessions+`) s`, bound...),
		"graph_tuples_current"); keyed != 0 {
		t.Errorf("the session row side reads graph_tuples through %d scan(s), want none: the stored authors are bound", keyed)
	}

	if keyed := requireKeyedTupleReads(t, keys, "the store-only read",
		planWithoutSeqScans(t, database, storeOnlyRead), "graph_tuples_current"); keyed != 3 {
		t.Errorf("the store-only read reads graph_tuples through %d keyed scan(s), want 3: the walk's first node of each kind, its next node and the probe of each node's tuples",
			keyed)
	}

	var edges []string
	for _, held := range projections {
		if held.table != "graph_edges" {
			continue
		}
		edges = append(edges, held.name)
		plan := planWithoutSeqScans(t, database, held.rows)
		if keyed := requireKeyedTupleReads(t, keys, "graph_edges' "+held.name, plan); keyed != 1 {
			t.Errorf("graph_edges' %s reads graph_tuples through %d keyed scan(s), want 1: the probe of each node's tuples",
				held.name, keyed)
		}
		for _, scan := range explaintest.IndexScans(t, plan) {
			if strings.HasPrefix(scan.Index, "graph_tuples") && !strings.Contains(scan.Cond, "from_id = n.id") {
				t.Errorf("graph_edges' %s reads %s under the condition %q, want it keyed by each node's id: %s",
					held.name, scan, scan.Cond, plan)
			}
		}
	}
	for _, tie := range []string{graphstore.TupleShaped, graphstore.TupleFromAsk, graphstore.TupleDecidedBy,
		graphstore.TupleFollowedBy, "ask_parent", "ask_anchor"} {
		if !slices.Contains(edges, tie+edgeSuffix) {
			t.Errorf("the census holds graph_edges' answer of %v, and not of %s, a tie graph_edges answers", edges, tie)
		}
	}
}

func typedBlock(t *testing.T, database *store.Store, document preStoreDocument, address, supertag, state string) {
	t.Helper()
	now := time.Now().UTC()
	node := graphstore.Node{
		Type: graphseedtest.Type(refs.BlockNodeKind, supertag), ID: address, Visibility: graphstore.VisibilityProject,
		State: state, Project: "CORE", MadeAt: now, MadeBy: censusWriter, SourceEvent: graphstore.NoEvent,
	}
	var tuples []graphstore.Tuple
	for _, kind := range []string{graphstore.TupleInDocument, graphstore.TuplePartOf} {
		tuples = append(tuples, graphseedtest.Named(kind, graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: address, ToKind: graphstore.KindArtifact, ToID: document.refKey,
			At: now, Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: true,
		}))
	}
	writeTestTuples(t, database, []graphstore.Node{node}, tuples)
}

func TestTheCensusOwesTheRowsOfADecisionADeferredVersionRemoved(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seeded := seedAgreeingStore(t, database)
	decision, reading := seeded.document.refKey+"#d1", seeded.document.refKey+"#g1"
	typedBlock(t, database, seeded.document, decision, refs.DecisionSupertag, graphstore.StateGone)
	typedBlock(t, database, seeded.document, reading, refs.ReadingSupertag, graphstore.StateGone)
	dave := model.Actor{Kind: "user", ID: "dave"}
	writeTestTuples(t, database, []graphstore.Node{graphstore.PersonNode("dave", dave, time.Now().UTC(), graphstore.NoEvent)}, nil)
	if _, err := database.Pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt,
		                             changed_version, changed_at, parent_block_id)
		values ($1::uuid, 'd1', $2, 'block', $2, 'decision', '', 'Keep one.', 1, now(), null),
		       ($1::uuid, 'g1', $3, 'block', $3, 'reading', '', 'The agent reads it.', 1, now(), 'd1')
	`, seeded.document.artifactID, decision, reading); err != nil {
		t.Fatalf("write the rows of the decision and the reading: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
		values ($1::uuid, 'd1', $2, 'person', 'dave', 'decided_by', 1, 'block', $2),
		       ($1::uuid, 'd1', $2, 'issue', 'CORE-1', 'mentions', 1, 'block', $2)
	`, seeded.document.artifactID, decision); err != nil {
		t.Fatalf("write the decision's block_refs rows: %v", err)
	}
	requireTheCensusAgrees(t, "the census of a decision and a reading a deferred version removed", storeCensusOf(t, database))

	if _, err := database.Pool.Exec(ctx, `
		update document_block_versions set version = 1 where artifact_id = $1::uuid
	`, seeded.document.artifactID); err != nil {
		t.Fatalf("stand the document's block index at version 1: %v", err)
	}
	report := storeCensusOf(t, database)
	const gone = "the row names a node the store holds gone"
	for kind, at := range map[string]string{
		"block":                   "block " + decision,
		"block_ref":               "block_ref " + decision + " mentions -> issue CORE-1",
		graphstore.TupleDecidedBy: "block_ref " + decision + " decided_by -> person dave",
		"reading_parent":          "reading " + reading + " part_of -> block " + decision,
	} {
		if !slices.Contains(censusKind(t, report, kind).ReportedRows, Difference{Cause: gone, At: at}) {
			t.Errorf("once the document owes nothing the census reads kind %s as %+v, want the row %s under %q",
				kind, censusKind(t, report, kind).ReportedRows, at, gone)
		}
	}
	if !slices.Contains(censusKind(t, report, "block").ReportedRows, Difference{Cause: gone, At: "block " + reading}) || !report.Refused() {
		t.Fatalf("once the document owes nothing the census reads kind block as %+v and refused=%t, want the reading's row under %q and a refusal",
			censusKind(t, report, "block").ReportedRows, report.Refused(), gone)
	}
}

func TestTheCensusHoldsTheNodeOfEachPersonWhoAgreed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	document := seedAgreeingStore(t, database).document
	typedBlock(t, database, document, document.refKey+"#d1", refs.DecisionSupertag, graphstore.StateLive)
	decision := agreements.Decision{ArtifactID: document.artifactID, BlockID: "d1", TextSHA256: strings.Repeat("a", 64), ChangedVersion: 1}
	differences := func(when string) (found []Difference) {
		t.Helper()
		var nodes int
		if err := database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = 'person' and id = 'dora'`).Scan(&nodes); err != nil || nodes != 1 {
			t.Fatalf("%s the store holds %d nodes of dora (%v), want one", when, nodes, err)
		}
		held := censusKind(t, storeCensusOf(t, database), graphstore.KindPerson)
		return append(slices.Clone(held.ReportedRows), held.ReportedNodes...)
	}
	write := func(act func(pgx.Tx) error) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, act); err != nil {
			t.Fatal(err)
		}
	}
	write(func(tx pgx.Tx) error {
		_, _, err := agreements.Agree(ctx, tx, "dora", decision, agreements.Maker{})
		return err
	})
	if found := differences("while dora agrees"); len(found) > 0 {
		t.Errorf("while dora agrees the census finds the differences %+v among the people", found)
	}
	write(func(tx pgx.Tx) error {
		_, _, err := agreements.TakeBack(ctx, tx, "dora", decision, agreements.Maker{})
		return err
	})
	if found := differences("with no event"); len(found) != 1 || !strings.Contains(found[0].At, "dora") {
		t.Fatalf("with neither an agreement nor an event of dora the census finds %+v, want one difference, about dora: this test would hold nothing", found)
	}
	write(func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `with bumped as (update issues set last_seq = last_seq + 1 where key = 'CORE-1' returning last_seq)
			insert into events (issue_key, seq, type, actor, payload, notify)
			select 'CORE-1', last_seq, 'decision.kept', '{"kind":"user","id":"dora"}',
				jsonb_build_object('artifact_id', $1::text, 'block_id', 'd1', 'changed_version', 1), false from bumped`, document.artifactID)
		return err
	})
	if found := differences("once dora took it back"); len(found) > 0 {
		t.Errorf("once dora took it back the census finds the differences %+v among the people", found)
	}
}

func openBlockAsk(t *testing.T, database *store.Store, artifactID, blockID, question string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the ask of block %.20s: %v", blockID, err)
	}
	defer tx.Rollback(ctx)
	issue := "CORE-1"
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(issue))
	if err != nil {
		t.Fatalf("hold %s: %v", issue, err)
	}
	writes := writequeue.New(tx, writequeue.Hooks{})
	defer writes.Discard()
	ask, opened, err := asks.Open(ctx, asks.NewUnsent(writes, text.Origins{}), lock, asks.New{
		IssueKey: &issue, Author: model.Actor{Kind: "user", ID: "alice"}, Kind: "question", Question: question, Urgency: "med",
		Block: &asks.Block{ID: blockID, Document: model.AskBlockArtifact{ID: artifactID, Slug: "asks"}},
	})
	if err != nil {
		t.Fatalf("open the ask of block %.20s: %v", blockID, err)
	}
	if err := writes.Queue(func(b *store.WriteBatch) error {
		return opened.Append(b, events.NewBroker(), func(model.Event) {})
	}); err != nil {
		t.Fatalf("queue the event of the ask of block %.20s: %v", blockID, err)
	}
	if err := writes.Commit(ctx); err != nil {
		t.Fatalf("commit the ask of block %.20s: %v", blockID, err)
	}
	return ask.ID
}

func TestTheCensusReadsAReadingInACopyAsTheCopysChildOnlyWhereTheCopyNamesItsAsk(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seeded := seedAgreeingStore(t, database)
	copied := seeded.document
	if _, err := database.Pool.Exec(ctx, `
		update document_block_versions set version = 1 where artifact_id = $1::uuid
	`, copied.artifactID); err != nil {
		t.Fatalf("stand the copy's block index at version 1, so its readings owe nothing: %v", err)
	}
	document := func(slug string) preStoreDocument {
		t.Helper()
		var made preStoreDocument
		if err := database.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('CORE-1', 'CORE', $1, 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, slug).Scan(&made.artifactID, &made.refKey); err != nil {
			t.Fatalf("create the document %.20s: %v", slug, err)
		}
		return made
	}
	source := document("asks")
	long := document(strings.Repeat("l", graphstore.MaxAddressBytes-100-len("CORE-1/")))
	longID := "a" + strings.Repeat("x", 199)
	asked := map[string]string{}
	for _, block := range []struct{ id, question string }{{"a1", "Which transport?"}, {"a2", "Which region?"}, {longID, "Which shelf?"}} {
		asked[block.id] = openBlockAsk(t, database, source.artifactID, block.id, block.question)
	}
	writeTestTuples(t, database, []graphstore.Node{
		graphstore.ArtifactNode(source.refKey, "CORE", "", censusWriter, time.Now().UTC()),
		graphstore.ArtifactNode(long.refKey, "CORE", "", censusWriter, time.Now().UTC()),
	}, nil)
	copyBlock, reading, longReading := copied.refKey+"#a1", copied.refKey+"#g1", long.refKey+"#g2"
	if len(long.refKey+"#"+longID) <= graphstore.MaxAddressBytes || len(longReading) > graphstore.MaxAddressBytes {
		t.Fatalf("the long document's copy is %d bytes and its reading %d against the bound %d, want the copy past it and the reading inside, so this test would prove nothing",
			len(long.refKey+"#"+longID), len(longReading), graphstore.MaxAddressBytes)
	}
	now := time.Now().UTC()
	node := func(address, supertag string) graphstore.Node {
		return graphstore.Node{
			Type: graphseedtest.Type(refs.BlockNodeKind, supertag), ID: address, Visibility: graphstore.VisibilityProject,
			State: graphstore.StateLive, Project: "CORE", MadeAt: now, MadeBy: censusWriter, SourceEvent: graphstore.NoEvent,
		}
	}
	tie := func(from, kind, toKind, toID string, asserted bool) graphstore.Tuple {
		return graphseedtest.Named(kind, graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: from, ToKind: toKind, ToID: toID,
			At: time.Now().UTC(), Who: censusWriter, SourceEvent: graphstore.NoEvent, Asserted: asserted,
		})
	}
	writeTestTuples(t, database, []graphstore.Node{
		node(copyBlock, refs.BlockSupertag), node(reading, refs.ReadingSupertag), node(longReading, refs.ReadingSupertag),
	}, []graphstore.Tuple{
		tie(copyBlock, graphstore.TupleInDocument, graphstore.KindArtifact, copied.refKey, true),
		tie(copyBlock, graphstore.TuplePartOf, graphstore.KindArtifact, copied.refKey, true),
		tie(copyBlock, graphstore.TupleCopiedFrom, graphstore.KindAsk, asked["a1"], true),
		tie(reading, graphstore.TupleInDocument, graphstore.KindArtifact, copied.refKey, true),
		tie(reading, graphstore.TuplePartOf, graphstore.KindAsk, asked["a1"], true),
		tie(longReading, graphstore.TupleInDocument, graphstore.KindArtifact, long.refKey, true),
		tie(longReading, graphstore.TuplePartOf, graphstore.KindAsk, asked[longID], true),
	})
	if _, err := database.Pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt,
		                             changed_version, changed_at, parent_block_id)
		values ($1::uuid, 'a1', $2, 'block', $2, 'ask', '', 'Which transport?', 1, now(), null),
		       ($1::uuid, 'g1', $3, 'block', $3, 'reading', '', 'The agent reads it.', 1, now(), 'a1'),
		       ($4::uuid, $5, $6, null, null, 'ask', '', 'Which shelf?', 1, now(), null),
		       ($4::uuid, 'g2', $7, 'block', $7, 'reading', '', 'The agent reads it.', 1, now(), $5)
	`, copied.artifactID, copyBlock, reading, long.artifactID, longID, long.refKey+"#"+longID, longReading); err != nil {
		t.Fatalf("write the rows of the copies and their readings: %v", err)
	}
	honest := storeCensusOf(t, database)
	requireTheCensusAgrees(t, "the census of readings in copies that name their asks", honest)
	if parents := censusKind(t, honest, "reading_parent"); parents.Rows != 2 || parents.Nodes != 2 {
		t.Fatalf("reading_parent read %d rows and %d tuples, want g1's and g2's, so its zero differences would prove nothing", parents.Rows, parents.Nodes)
	}

	requireDiffers := func(what, ask string) {
		t.Helper()
		report := storeCensusOf(t, database)
		parents := censusKind(t, report, "reading_parent")
		if row := (Difference{Cause: "a row no tuple states", At: "reading " + reading + " part_of -> block " + copyBlock}); !slices.Contains(parents.ReportedRows, row) {
			t.Errorf("%s: reading_parent reads the rows %+v, want %+v", what, parents.ReportedRows, row)
		}
		if tuple := (Difference{Cause: "a tuple no row projects", At: refs.BlockNodeKind + ":" + reading + " part_of -> ask:" + ask}); !slices.Contains(parents.ReportedNodes, tuple) {
			t.Errorf("%s: reading_parent reads the tuples %+v, want %+v", what, parents.ReportedNodes, tuple)
		}
		blocks := censusKind(t, report, "block")
		if !slices.ContainsFunc(blocks.ReportedRows, func(difference Difference) bool {
			return difference.At == "block "+reading && strings.HasPrefix(difference.Cause, "the row and its node disagree")
		}) {
			t.Errorf("%s: the block kind reads the rows %+v, want g1's row and node apart", what, blocks.ReportedRows)
		}
		if !report.Refused() {
			t.Errorf("%s: the census passes, want a refusal", what)
		}
	}
	writeTestTuples(t, database, nil, []graphstore.Tuple{
		tie(reading, graphstore.TuplePartOf, graphstore.KindAsk, asked["a1"], false),
		tie(reading, graphstore.TuplePartOf, graphstore.KindAsk, asked["a2"], true),
	})
	requireDiffers("g1's part_of to the ask its parent does not copy", asked["a2"])

	writeTestTuples(t, database, nil, []graphstore.Tuple{
		tie(reading, graphstore.TuplePartOf, graphstore.KindAsk, asked["a2"], false),
		tie(reading, graphstore.TuplePartOf, graphstore.KindAsk, asked["a1"], true),
		tie(copyBlock, graphstore.TupleCopiedFrom, graphstore.KindAsk, asked["a1"], false),
	})
	requireDiffers("g1's part_of to a1 once its parent states no copied_from", asked["a1"])

	if _, err := database.Pool.Exec(ctx, `insert into doc_settlements_pending (artifact_id) values ($1::uuid)`, copied.artifactID); err != nil {
		t.Fatalf("leave the copy owing a settlement: %v", err)
	}
	requireTheCensusAgrees(t, "the census of a copy whose document owes the settlement that claims it", storeCensusOf(t, database))
}

func TestTheCensusCountsATieEdgePastTheBoundApart(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seeded := seedAgreeingStore(t, database)
	decision := seeded.document.refKey + "#d1"
	typedBlock(t, database, seeded.document, decision, refs.DecisionSupertag, graphstore.StateLive)
	far := seeded.document.refKey + "#" + strings.Repeat("x", graphstore.MaxAddressBytes)
	if _, err := database.Pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt,
		                             changed_version, changed_at)
		values ($1::uuid, 'd1', $2, 'block', $2, 'decision', '', 'Keep one.', 1, now())
	`, seeded.document.artifactID, decision); err != nil {
		t.Fatalf("write the decision's row: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'd1', $2, 'block', $3, 'shaped', 1)
	`, seeded.document.artifactID, decision, far); err != nil {
		t.Fatalf("write the decision's shaped row past the bound: %v", err)
	}
	var answered int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_edges where from_kind = 'block' and from_id = $1 and kind = 'shaped' and to_id = $2
	`, decision, far).Scan(&answered); err != nil || answered != 1 {
		t.Fatalf("graph_edges answers the shaped row past the bound %d time(s) (%v), want once, so this test would hold nothing", answered, err)
	}
	report := storeCensusOf(t, database)
	requireTheCensusAgrees(t, "the census of a shaped row past the bound", report)
	for _, kind := range []string{graphstore.TupleShaped, graphstore.TupleShaped + edgeSuffix} {
		if held := censusKind(t, report, kind); held.PastBound != 1 {
			t.Errorf("the census counts %d row(s) of kind %s past the bound, want the shaped row", held.PastBound, kind)
		}
	}
}

func writeTestTuples(t *testing.T, database *store.Store, nodes []graphstore.Node, tuples []graphstore.Tuple) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the store write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("write the store: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the store write: %v", err)
	}
}
