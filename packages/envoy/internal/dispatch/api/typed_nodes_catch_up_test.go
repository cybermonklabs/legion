package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// catchUpSpec is the spec the catch-up test's issue is created with: prose, the requirements r1
// and r2 a shaped names, and the ask blocks a1 and a2, neither giving a shaped yet.
const catchUpSpec = "The spec opens with prose.\n\n" +
	":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n" +
	":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n\n" +
	":::ask{#a2 urgency=\"med\" multiple=\"false\"}\nWhich store?\n\n- Postgres: Relational\n- Redis: In memory\n:::\n"

// catchUpMarkdown is the spec as the agent writes it on the issue key once a1's ask, askID, holds
// an answer: a1 gives shaped to r1 and closes with the reading g3, and the decision d1, settling
// a1 and shaping r1 with a level and a reason, holds the reading g1. later adds what a build
// without the typed-node pass accepts beside them, since the document already holds each element:
// a2's shaped to r2, the reading g2 in d1, and the decision d2.
func catchUpMarkdown(key, askID string, later bool) string {
	pointer := func(block string) string { return "dispatch://" + key + "/spec#b-" + block }
	fromAsk := "dispatch://" + key + "/ask/" + askID
	storeShaped, secondReading, secondDecision := "", "", ""
	if later {
		storeShaped = ` shaped="` + pointer("r2") + `"`
		secondReading = "\n:::reading{#g2}\nThe agent reads REST as the transport of the store's clients too.\n:::\n"
		secondDecision = "\n:::decision{#d2 shaped=\"" + pointer("r2") + "\" from_ask=\"" + fromAsk +
			"\" uncertainty=\"low\" uncertainty_reason=\"A store that needs streams would change it.\"}\nPostgres for every service.\n:::\n"
	}
	return "The spec opens with prose.\n\n" +
		":::requirement{#r1}\nOne.\n:::\n\n:::requirement{#r2}\nTwo.\n:::\n\n" +
		"::::ask{#a1 urgency=\"med\" multiple=\"false\" shaped=\"" + pointer("r1") + "\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n\n" +
		":::reading{#g3}\nThe agent reads the answer as REST.\n:::\n::::\n\n" +
		":::ask{#a2 urgency=\"med\" multiple=\"false\"" + storeShaped + "}\nWhich store?\n\n- Postgres: Relational\n- Redis: In memory\n:::\n\n" +
		"::::decision{#d1 shaped=\"" + pointer("r1") + "\" from_ask=\"" + fromAsk +
		"\" uncertainty=\"low\" uncertainty_reason=\"A client that needs streaming would change it.\"}\nREST for every service.\n\n" +
		":::reading{#g1}\nThe agent reads REST as the transport of every service.\n:::\n" + secondReading + "::::\n" + secondDecision
}

// uploadAsTheAgent uploads content as the issue's spec through an agent's session (sessionActor),
// over the version the spec holds now, and answers the number of the version it wrote.
func uploadAsTheAgent(t *testing.T, handler http.Handler, database *store.Store, issueKey, specID, content string) int {
	t.Helper()
	before := latestVersion(t, database, specID).Number
	requireAgentWrite(t, "the agent's upload of the spec", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]any{
		"actor": sessionActor(), "name": "spec.md", "content": content, "precondition": uploadBase(t, handler, specID),
	}), http.StatusCreated)
	written := latestVersion(t, database, specID).Number
	if written != before+1 {
		t.Fatalf("the agent's upload left the spec at version %d, want %d, the one version it writes", written, before+1)
	}
	return written
}

// blockIndexEventCursor is the highest event id this build's block-index ticks have read or
// passed (block_index_event_cursors), 0 before its first tick that read a proven horizon.
func blockIndexEventCursor(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(event_id), 0) from block_index_event_cursors`).Scan(&cursor); err != nil {
		t.Fatalf("read this build's block-index event cursor: %v", err)
	}
	return cursor
}

// documentMarked reports whether the document holds a block-index mark (store_owed_at).
func documentMarked(t *testing.T, database *store.Store, artifactID string) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(context.Background(),
		`select store_owed_at is not null from document_block_versions where artifact_id = $1`, artifactID).Scan(&marked); err != nil {
		t.Fatalf("read the block-index mark of %s: %v", artifactID, err)
	}
	return marked
}

// ticksUntil runs this build's block-index ticks (docs.Service.ReconcileBlockIndex), as its loop
// runs them, until done holds, and answers how many documents those ticks marked.
func ticksUntil(t *testing.T, documents *docs.Service, what string, done func() bool) int {
	t.Helper()
	marked := 0
	testwait.UntilPolling(t, 20*time.Millisecond, what, func() (int, bool) {
		tick, err := documents.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
		if err != nil {
			t.Fatalf("one tick of the block-index reconciliation: %v", err)
		}
		marked += tick.Marked
		return marked, done()
	})
	return marked
}

// ticksPast runs ticks until one has read event and the document holds no mark, the tick's drain
// having stated what its marking owed, and answers how many documents those ticks marked.
func ticksPast(t *testing.T, database *store.Store, documents *docs.Service, artifactID string, event int64) int {
	t.Helper()
	return ticksUntil(t, documents, "a block-index tick to read the event of the version and drain what it marked", func() bool {
		return blockIndexEventCursor(t, database) >= event && !documentMarked(t, database, artifactID)
	})
}

// withoutTheTypedNodePass rewrites by SQL what this build's write of the spec's version stated
// into what a build without the typed-node pass states of the same version, which accepts each
// element the document already holds and states none of its typed facts: the decision d2 and the
// reading g2 it added are nodes of the supertag block, with no value, no decided_by, from_ask or
// authored_by, and no row of either tie or author record (doc_ask_block_authors records ask blocks
// alone there); a2's shaped hangs on a2's block node, row and tuple; and its index of the version,
// whose pairs hold no decided_by or from_ask, deleted d1's rows of both and retracted their tuples,
// and placed the reading g3 under the block a1 rather than under a1's ask, both under the
// version's event.
func withoutTheTypedNodePass(t *testing.T, database *store.Store, spec decisionDocument, storeAsk, transportAsk string, event int64) {
	t.Helper()
	ctx := context.Background()
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer seed.Rollback(context.Background())
	block, decision, reading := refs.BlockNodeKind, spec.address("d2"), spec.address("g2")
	decisionFacts := []string{graphstore.TupleDecidedBy, refs.TupleFromAsk, refs.ValueUncertainty, refs.ValueUncertaintyReason}
	ties := []string{graphstore.TupleDecidedBy, refs.TupleFromAsk}
	for _, statement := range []struct {
		what, sql string
		args      []any
		rows      int64
	}{
		{"the supertags of d2 and g2", `update graph_nodes set supertag = $1 where kind = $2 and id = any($3::text[])`,
			[]any{refs.BlockSupertag, block, []string{decision, reading}}, 2},
		{"d2's values, decided_by and from_ask", `delete from graph_tuples where from_kind = $1 and from_id = $2 and kind = any($3::text[])`,
			[]any{block, decision, decisionFacts}, 4},
		{"d2's rows of its decided_by and from_ask", `delete from block_refs where artifact_id = $1::uuid and block_id = 'd2' and kind = any($2::text[])`,
			[]any{spec.id, ties}, 2},
		{"g2's authored_by", `delete from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3`,
			[]any{block, reading, graphstore.TupleAuthoredBy}, 1},
		{"the block_refs row of a2's shaped", `
			update block_refs set node_kind = $1, node_address = $2
			where artifact_id = $3::uuid and block_id = 'a2' and kind = $4 and to_kind = $1 and to_id = $5`,
			[]any{block, spec.address("a2"), spec.id, refs.TupleShaped, spec.address("r2")}, 1},
		{"the shaped tuple of a2", `
			update graph_tuples set from_kind = $1, from_id = $2
			where from_kind = $3 and from_id = $4 and kind = $5 and to_kind = $1 and to_id = $6`,
			[]any{block, spec.address("a2"), graphstore.KindAsk, storeAsk, refs.TupleShaped, spec.address("r2")}, 1},
		{"d1's rows of its decided_by and from_ask", `delete from block_refs where artifact_id = $1::uuid and block_id = 'd1' and kind = any($2::text[])`,
			[]any{spec.id, ties}, 2},
		{"the retractions of d1's decided_by and from_ask", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, now(), who, $4, false from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = any($3::text[]) and asserted`,
			[]any{block, spec.address("d1"), ties, event}, 2},
		{"g3's part_of under the block a1", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select from_kind, from_id, kind, to_kind, to_id, now(), who, $5::bigint, false from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $6 and asserted
			union all
			select from_kind, from_id, kind, $1::text, $7::text, now(), who, $5::bigint, true from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $6 and asserted`,
			[]any{block, spec.address("g3"), graphstore.TuplePartOf, graphstore.KindAsk, event, transportAsk, spec.address("a1")}, 2},
	} {
		if tag, err := seed.Exec(ctx, statement.sql, statement.args...); err != nil || tag.RowsAffected() != statement.rows {
			t.Fatalf("seed %s as a build without the typed-node pass leaves it: %d rows (%v), want %d", statement.what, tag.RowsAffected(), err, statement.rows)
		}
	}
	if _, err := seed.Exec(ctx, `delete from doc_ask_block_authors where artifact_id = $1::uuid and block_id = any($2::text[])`,
		spec.id, []string{"d2", "g2"}); err != nil {
		t.Fatalf("drop the recorded authors of d2 and g2: %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
}

// A build without the typed-node pass, during a roll or after a rollback, accepts a decision, a
// reading or an ask's shaped in a document that already holds that element, and states none of
// its typed facts, while its index of the version moves store_version as this build's does. This
// build's block-index tick states them: it marks the document whose blocks at the version the
// store stands at lack them, and its drain's pass at that same version wins under the mark.
//
// The test writes, through an agent's session, a spec whose answered ask a1 gives shaped and
// closes with the reading g3, and whose decision d1 settles a1 and holds the reading g1; the ticks
// that read that version mark nothing, since this build's own write states every typed fact. The
// agent then adds the decision d2, the reading g2 in d1 and a2's shaped, and the test rewrites by
// SQL what that write stated into what such a build leaves (withoutTheTypedNodePass), with the
// version's store_version at its version and no mark. The ticks that read the version's event then
// mark the spec once, and the store holds d2 as a decision node with its decided_by, its values,
// its from_ask and its shaped, g2 as a reading node with its authored_by, one shaped into r2 from
// a2's ask and none from a2's block node, with the row naming the ask's node, d1's decided_by and
// from_ask standing again, and g3 under a1's ask. Each author is the agent's session, the one
// writer of the version that first holds the block. A later write of this build is marked by no
// tick.
func TestATypedFactABuildWithoutTheTypedNodePassLeftOutIsStatedByTheTick(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	documents := deps.Docs.(*docs.Service)

	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", catchUpSpec)
	settleIssue(t, documents, issue.Key)
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	transportAsk, storeAsk := blockAskID(t, handler, issue.Key, "a1"), blockAskID(t, handler, issue.Key, "a2")
	answerDecisionBlock(t, handler, transportAsk, "bob", []string{"REST"}, "", nil)
	// The cursor stands before the agent's writes, as a serving build's does: the issue's own
	// events hold the log above zero, so a tick proves a horizon and starts the cursor there.
	ticksUntil(t, documents, "this build's block-index event cursor to stand", func() bool {
		return blockIndexEventCursor(t, database) > 0
	})

	own := uploadAsTheAgent(t, handler, database, issue.Key, spec.id, catchUpMarkdown(issue.Key, transportAsk, false))
	if marked := ticksPast(t, database, documents, spec.id, versionEvent(t, database, spec.id, own)); marked != 0 {
		t.Fatalf("the ticks that read this build's own versions of the spec marked %d document(s), want none: its write states every typed fact", marked)
	}

	written := uploadAsTheAgent(t, handler, database, issue.Key, spec.id, catchUpMarkdown(issue.Key, transportAsk, true))
	event := versionEvent(t, database, spec.id, written)
	withoutTheTypedNodePass(t, database, spec, storeAsk, transportAsk, event)
	var stands bool
	if err := database.Pool.QueryRow(context.Background(), `
		select store_version = $2 and version = $2 and store_owed_at is null from document_block_versions where artifact_id = $1
	`, spec.id, written).Scan(&stands); err != nil || !stands {
		t.Fatalf("the spec's block index (%v) does not stand at version %d with no mark, as a build without the typed-node pass leaves it: this test proves nothing", err, written)
	}

	marked := ticksPast(t, database, documents, spec.id, event)
	decision, reading := spec.address("d2"), spec.address("g2")
	if node, held, err := graphstore.ReadNode(context.Background(), database.Pool, refs.BlockNodeKind, decision); err != nil || !held || node.Supertag != refs.DecisionSupertag {
		t.Fatalf("the decision block %s that a build without the typed-node pass added is not a decision node after this build's tick: its supertag is %s (held %t, %v); the ticks marked %d document(s)",
			decision, node.Supertag, held, err, marked)
	}
	if marked != 1 {
		t.Errorf("the ticks that read the version marked %d document(s), want the spec once", marked)
	}
	requireDecidedByNode(t, database, "d2 after this build's tick", decision, graphstore.KindSession, decidingSession)
	requireValue(t, database, decision, refs.ValueUncertainty, "low")
	requireValue(t, database, decision, refs.ValueUncertaintyReason, "A store that needs streams would change it.")
	if held := currentTies(t, database, decision, refs.TupleFromAsk); len(held) != 1 || held[0].ToKind != graphstore.KindAsk || held[0].ToID != transportAsk {
		t.Errorf("after this build's tick d2 states the from_ask %s, want one, to the ask %s", tuplesText(held), transportAsk)
	}
	requireSupertag(t, database, reading, refs.ReadingSupertag)
	if held := currentTies(t, database, reading, graphstore.TupleAuthoredBy); len(held) != 1 || held[0].ToKind != graphstore.KindSession || held[0].ToID != decidingSession {
		t.Errorf("after this build's tick g2 states the authored_by %s, want one, to the session %s", tuplesText(held), decidingSession)
	}
	requireShapedFrom(t, database, "r2 after this build's tick", spec.address("r2"),
		refs.BlockNodeKind+":"+decision, graphstore.KindAsk+":"+storeAsk)
	if held := currentTies(t, database, spec.address("a2"), refs.TupleShaped); len(held) != 0 {
		t.Errorf("after this build's tick a2's block node states the shaped %s, want none: the tie is the ask's", tuplesText(held))
	}
	var nodeKind, nodeAddress string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(node_kind, ''), coalesce(node_address, '') from block_refs
		where artifact_id = $1::uuid and block_id = 'a2' and kind = $2 and to_kind = $3 and to_id = $4
	`, spec.id, refs.TupleShaped, refs.BlockNodeKind, spec.address("r2")).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the block_refs row of a2's shaped: %v", err)
	}
	if nodeKind != graphstore.KindAsk || nodeAddress != storeAsk {
		t.Errorf("after this build's tick the block_refs row of a2's shaped names the node (%s, %s), want the ask's node (%s, %s)", nodeKind, nodeAddress, graphstore.KindAsk, storeAsk)
	}
	requireDecidedByNode(t, database, "d1 after this build's tick", spec.address("d1"), graphstore.KindSession, decidingSession)
	if held := currentTies(t, database, spec.address("d1"), refs.TupleFromAsk); len(held) != 1 || held[0].ToID != transportAsk {
		t.Errorf("after this build's tick d1 states the from_ask %s, want one, to the ask %s", tuplesText(held), transportAsk)
	}
	if held := currentTies(t, database, spec.address("g3"), graphstore.TuplePartOf); len(held) != 1 || held[0].ToKind != graphstore.KindAsk || held[0].ToID != transportAsk {
		t.Errorf("after this build's tick g3 states the part_of %s, want one, to the ask %s whose answer it reads", tuplesText(held), transportAsk)
	}

	// A later version this build writes holds every typed fact, so no tick marks it.
	later := uploadAsTheAgent(t, handler, database, issue.Key, spec.id,
		strings.Replace(catchUpMarkdown(issue.Key, transportAsk, true), "The spec opens with prose.", "The spec opens with words.", 1))
	if marked := ticksPast(t, database, documents, spec.id, versionEvent(t, database, spec.id, later)); marked != 0 {
		t.Errorf("the ticks that read this build's version %d after the catch-up marked %d document(s), want none", later, marked)
	}
}
