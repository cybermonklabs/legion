package api

import (
	"context"
	"net/http"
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

// decisionsFormsOwed reports whether the live queue of the Decisions page's reading
// (refs_decisions_forms_owed) owes the document artifactID.
func decisionsFormsOwed(t *testing.T, database *store.Store, artifactID string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from refs_decisions_forms_owed where kind = 'artifact' and id = $1::uuid)`, artifactID).Scan(&owed); err != nil {
		t.Fatalf("read the decisions forms queue's row of %s: %v", artifactID, err)
	}
	return owed
}

// zeroFormsMemo is the zero memo of the forms drain's documents found live ahead, which a caller
// outside the drain's loop passes (docs.Service.ReconcileRefsForms).
func zeroFormsMemo[M any](func(context.Context, refs.OwedQueue, refs.Owed, M) (docs.RefsFormsTick, error)) M {
	var memo M
	return memo
}

// drainDecisionsForms runs passes of this build's drain of the live queue
// (docs.Service.ReconcileRefsForms over refs.RefsDecisionsFormsOwed), as the forms duty runs
// them, until the queue owes artifactID nothing, and answers how many documents those passes
// indexed. A pass that leaves the document owed and counts no document at all fails the test at
// once: the pass's index of it failed, which the document service only logs, and every later pass
// fails the same way, so a wait would only hold the test to the binary's deadline.
func drainDecisionsForms(t *testing.T, database *store.Store, documents *docs.Service, artifactID string) int {
	t.Helper()
	indexed := 0
	testwait.Until(t, "the decisions forms drain to index the spec", func() (int, bool) {
		tick, err := documents.ReconcileRefsForms(context.Background(), refs.RefsDecisionsFormsOwed, refs.Owed{}, zeroFormsMemo(documents.ReconcileRefsForms))
		if err != nil {
			t.Fatalf("one pass of the decisions forms drain: %v", err)
		}
		indexed += tick.Documents
		owed := decisionsFormsOwed(t, database, artifactID)
		if owed && !tick.Full && tick.Documents+tick.Gone+tick.LiveAhead+tick.Unindexed == 0 {
			t.Fatalf("a pass of the decisions forms drain left %s owed and counted no document indexed, gone, live ahead or unindexed: its index of the document failed, which the document service logs as a document it could not index", artifactID)
		}
		return indexed, !owed
	})
	return indexed
}

// withoutTheTypedNodePass rewrites by SQL what this build's write of the spec's version stated
// into what a build without the typed-node pass states of the same version, which accepts each
// element the document already holds and states none of its typed facts: the decision d2 and the
// reading g2 it added are nodes of the supertag block, with no value, no decided_by, from_ask or
// authored_by, and no row of either tie or author record (doc_ask_block_authors records ask blocks
// alone there); a2's shaped hangs on a2's block node, row and tuple; and its index of the version,
// whose pairs hold no decided_by or from_ask, deleted d1's rows of both and retracted their tuples,
// and placed the reading g3 under the block a1 rather than under a1's ask, both under the
// version's event. The issue is born converted, so the rows of the spec's blocks and their recorded
// authors are keyed by the issue room's tree artifact (spec.room), as the block index and the
// room's writes key them, and the spec's row of the forms queue by the spec itself.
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
			[]any{spec.room, ties}, 2},
		{"g2's authored_by", `delete from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3`,
			[]any{block, reading, graphstore.TupleAuthoredBy}, 1},
		{"the block_refs row of a2's shaped", `
			update block_refs set node_kind = $1, node_address = $2
			where artifact_id = $3::uuid and block_id = 'a2' and kind = $4 and to_kind = $1 and to_id = $5`,
			[]any{block, spec.address("a2"), spec.room, refs.TupleShaped, spec.address("r2")}, 1},
		{"the shaped tuple of a2", `
			update graph_tuples set from_kind = $1, from_id = $2
			where from_kind = $3 and from_id = $4 and kind = $5 and to_kind = $1 and to_id = $6`,
			[]any{block, spec.address("a2"), graphstore.KindAsk, storeAsk, refs.TupleShaped, spec.address("r2")}, 1},
		{"d1's rows of its decided_by and from_ask", `delete from block_refs where artifact_id = $1::uuid and block_id = 'd1' and kind = any($2::text[])`,
			[]any{spec.room, ties}, 2},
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
		spec.room, []string{"d2", "g2"}); err != nil {
		t.Fatalf("drop the recorded authors of d2 and g2: %v", err)
	}
	// That build settles the document's row of refs_forms_owed in the transaction that indexes
	// the version, which the relay of migration 20261126040100 turns into a row of the live queue.
	if _, err := seed.Exec(ctx, `insert into refs_forms_owed (kind, id) values ('artifact', $1::uuid) on conflict do nothing`, spec.id); err != nil {
		t.Fatalf("owe the spec's forms as that build's version does: %v", err)
	}
	if _, err := seed.Exec(ctx, `delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`, spec.id); err != nil {
		t.Fatalf("settle the spec's forms as that build's index does: %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
}

// catchUpSeed is the catch-up tests' spec as a build without the typed-node pass leaves it
// (seedTheCatchUp), and what their reads take: the server, its store and document service, the
// issue's key, the spec, the asks of a1 (transportAsk) and a2 (storeAsk), and written, the version
// whose write added d2 and g2.
type catchUpSeed struct {
	handler                http.Handler
	database               *store.Store
	documents              *docs.Service
	issueKey               string
	spec                   decisionDocument
	transportAsk, storeAsk string
	written                int
}

// seedTheCatchUp writes, through an agent's session, the catch-up tests' spec, then the version
// that adds d2, g2 and a2's shaped, and rewrites by SQL what that write stated into what a build
// without the typed-node pass leaves (withoutTheTypedNodePass), with the version's store_version
// at its version, no mark, and the relayed row of the live queue. firstAuthors, where it is not
// empty, is the JSON the seed then sets as that version's authors (artifact_versions.authors),
// once it has read that the version is the first one the block index stated the texts of d2 and
// g2 at, the one the drain reads their authors from; empty leaves the agent's session the
// version's one author. The texts of the spec's blocks are keyed by the issue room's tree artifact
// (spec.room), each recording a version of the spec.
func seedTheCatchUp(t *testing.T, firstAuthors string) catchUpSeed {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	seeded := catchUpSeed{handler: handler, database: database, documents: deps.Docs.(*docs.Service)}

	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", catchUpSpec)
	settleIssue(t, seeded.documents, issue.Key)
	seeded.issueKey = issue.Key
	seeded.spec = readDecisionDocument(t, database, issue.Key, "spec")
	seeded.transportAsk, seeded.storeAsk = blockAskID(t, handler, issue.Key, "a1"), blockAskID(t, handler, issue.Key, "a2")
	answerDecisionBlock(t, handler, seeded.transportAsk, "bob", []string{"REST"}, "", nil)

	uploadAsTheAgent(t, handler, database, issue.Key, seeded.spec.id, catchUpMarkdown(issue.Key, seeded.transportAsk, false))
	seeded.written = uploadAsTheAgent(t, handler, database, issue.Key, seeded.spec.id, catchUpMarkdown(issue.Key, seeded.transportAsk, true))
	event := versionEvent(t, database, seeded.spec.id, seeded.written)
	withoutTheTypedNodePass(t, database, seeded.spec, seeded.storeAsk, seeded.transportAsk, event)
	var stands bool
	if err := database.Pool.QueryRow(context.Background(), `
		select store_version = $2 and version = $2 and store_owed_at is null from document_block_versions where artifact_id = $1
	`, seeded.spec.id, seeded.written).Scan(&stands); err != nil || !stands || !decisionsFormsOwed(t, database, seeded.spec.id) {
		t.Fatalf("the spec's block index (%v) does not stand at version %d with no mark and its row of the live queue, as a build without the typed-node pass leaves it: this test proves nothing", err, seeded.written)
	}
	if firstAuthors == "" {
		return seeded
	}
	var first int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from (
			select block_id, min(version) as version from document_block_texts
			where artifact_id = $1::uuid and block_id = any($2::text[])
			group by block_id
		) first
		where first.version = $3
	`, seeded.spec.room, []string{"d2", "g2"}, seeded.written).Scan(&first); err != nil || first != 2 {
		t.Fatalf("the block index first stated %d of the texts of d2 and g2 at version %d (%v), want both: that version's authors are not the ones the drain reads, and this test proves nothing", first, seeded.written, err)
	}
	if tag, err := database.Pool.Exec(context.Background(), `update artifact_versions set authors = $3::jsonb where artifact_id = $1::uuid and number = $2`,
		seeded.spec.id, seeded.written, firstAuthors); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the authors of version %d to %s: %d rows (%v), want 1", seeded.written, firstAuthors, tag.RowsAffected(), err)
	}
	return seeded
}

// A build without the typed-node pass, during a roll or after a rollback, accepts a decision, a
// reading or an ask's shaped in a document that already holds that element, and states none of
// its typed facts, while its index of the version moves store_version as this build's does. It
// settles the document's row of refs_forms_owed as it indexes the version, which the relay of
// migration 20261126040100 turns into a row of the live queue of the Decisions page's reading,
// refs_decisions_forms_owed. This build's drain of that queue indexes the document with this
// build's own pass, which states them.
//
// The test writes, through an agent's session, a spec whose answered ask a1 gives shaped and
// closes with the reading g3, and whose decision d1 settles a1 and holds the reading g1. The
// agent then adds the decision d2, the reading g2 in d1 and a2's shaped, and the test rewrites by
// SQL what that write stated into what such a build leaves (withoutTheTypedNodePass), with the
// version's store_version at its version, no mark, and the relayed row of the live queue. The
// drain's passes then index the spec once, and the store holds d2 as a decision node with its
// decided_by, its values, its from_ask and its shaped, g2 as a reading node with its authored_by,
// one shaped into r2 from a2's ask and none from a2's block node, with the row naming the ask's
// node, d1's decided_by and from_ask standing again, and g3 under a1's ask. Each author is the
// agent's session, the one writer of the version that first holds the block.
func TestATypedFactABuildWithoutTheTypedNodePassLeftOutIsStatedByTheDrain(t *testing.T) {
	t.Parallel()
	seeded := seedTheCatchUp(t, "")
	database, spec, transportAsk, storeAsk := seeded.database, seeded.spec, seeded.transportAsk, seeded.storeAsk

	indexed := drainDecisionsForms(t, database, seeded.documents, spec.id)
	decision, reading := spec.address("d2"), spec.address("g2")
	if node, held, err := graphstore.ReadNode(context.Background(), database.Pool, refs.BlockNodeKind, decision); err != nil || !held || node.Supertag != refs.DecisionSupertag {
		t.Fatalf("the decision block %s that a build without the typed-node pass added is not a decision node after this build's drain: its supertag is %s (held %t, %v); the drain indexed %d document(s)",
			decision, node.Supertag, held, err, indexed)
	}
	if indexed != 1 {
		t.Errorf("the drain's passes indexed %d document(s), want the spec once", indexed)
	}
	requireDecidedByNode(t, database, "d2 after this build's drain", decision, graphstore.KindSession, decidingSession)
	requireValue(t, database, decision, refs.ValueUncertainty, "low")
	requireValue(t, database, decision, refs.ValueUncertaintyReason, "A store that needs streams would change it.")
	if held := currentTies(t, database, decision, refs.TupleFromAsk); len(held) != 1 || held[0].ToKind != graphstore.KindAsk || held[0].ToID != transportAsk {
		t.Errorf("after this build's drain d2 states the from_ask %s, want one, to the ask %s", tuplesText(held), transportAsk)
	}
	requireSupertag(t, database, reading, refs.ReadingSupertag)
	if held := currentTies(t, database, reading, graphstore.TupleAuthoredBy); len(held) != 1 || held[0].ToKind != graphstore.KindSession || held[0].ToID != decidingSession {
		t.Errorf("after this build's drain g2 states the authored_by %s, want one, to the session %s", tuplesText(held), decidingSession)
	}
	requireShapedFrom(t, database, "r2 after this build's drain", spec.address("r2"),
		refs.BlockNodeKind+":"+decision, graphstore.KindAsk+":"+storeAsk)
	if held := currentTies(t, database, spec.address("a2"), refs.TupleShaped); len(held) != 0 {
		t.Errorf("after this build's drain a2's block node states the shaped %s, want none: the tie is the ask's", tuplesText(held))
	}
	var nodeKind, nodeAddress string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(node_kind, ''), coalesce(node_address, '') from block_refs
		where artifact_id = $1::uuid and block_id = 'a2' and kind = $2 and to_kind = $3 and to_id = $4
	`, spec.room, refs.TupleShaped, refs.BlockNodeKind, spec.address("r2")).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the block_refs row of a2's shaped: %v", err)
	}
	if nodeKind != graphstore.KindAsk || nodeAddress != storeAsk {
		t.Errorf("after this build's drain the block_refs row of a2's shaped names the node (%s, %s), want the ask's node (%s, %s)", nodeKind, nodeAddress, graphstore.KindAsk, storeAsk)
	}
	requireDecidedByNode(t, database, "d1 after this build's drain", spec.address("d1"), graphstore.KindSession, decidingSession)
	if held := currentTies(t, database, spec.address("d1"), refs.TupleFromAsk); len(held) != 1 || held[0].ToID != transportAsk {
		t.Errorf("after this build's drain d1 states the from_ask %s, want one, to the ask %s", tuplesText(held), transportAsk)
	}
	if held := currentTies(t, database, spec.address("g3"), graphstore.TuplePartOf); len(held) != 1 || held[0].ToKind != graphstore.KindAsk || held[0].ToID != transportAsk {
		t.Errorf("after this build's drain g3 states the part_of %s, want one, to the ask %s whose answer it reads", tuplesText(held), transportAsk)
	}
}

// The drain names the author of a decision or a reading no write recorded by the one writer of
// the first version that holds the block only where that writer is a session (docs.blockAuthors).
// That writer is inferred, not recorded, and is not always the block's author, and a person named
// so would make the decision that person's own, which waits for nobody's review.
//
// Each row seeds the spec as the catch-up test does (seedTheCatchUp) and then sets the authors of
// the version that first holds d2 and g2: to the JSON null, which a row of artifact_versions can
// hold and which is no array; to alice alone; to two sessions, neither of which wrote it alone;
// and to the empty array, which names no author. The drain's passes index the spec once and
// settle its row; d2 is a decision node no decided_by names and g2 a reading node no authored_by
// names; and the Decisions read answers d2 waiting for a person's review, decided by nobody.
func TestTheDrainNamesNoAuthorOfABlockByAFirstVersionNoSessionWroteAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, authors string }{
		{"authors that are the JSON null", `null`},
		{"a version alice wrote alone", `[{"kind":"user","id":"alice"}]`},
		{"a version two sessions wrote", `[{"kind":"session","id":"ses_first_a"},{"kind":"session","id":"ses_first_b"}]`},
		{"a version that names no author", `[]`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seeded := seedTheCatchUp(t, row.authors)
			database, spec := seeded.database, seeded.spec

			if indexed := drainDecisionsForms(t, database, seeded.documents, spec.id); indexed != 1 {
				t.Errorf("the drain's passes indexed %d document(s), want the spec once", indexed)
			}
			decision, reading := spec.address("d2"), spec.address("g2")
			requireSupertag(t, database, decision, refs.DecisionSupertag)
			requireSupertag(t, database, reading, refs.ReadingSupertag)
			if held := currentTies(t, database, decision, graphstore.TupleDecidedBy); len(held) != 0 {
				t.Errorf("after this build's drain d2 states the decided_by %s, want none: version %d, which first holds it, records the authors %s, which name no session as its one writer", tuplesText(held), seeded.written, row.authors)
			}
			if held := currentTies(t, database, reading, graphstore.TupleAuthoredBy); len(held) != 0 {
				t.Errorf("after this build's drain g2 states the authored_by %s, want none: version %d, which first holds it, records the authors %s, which name no session as its one writer", tuplesText(held), seeded.written, row.authors)
			}
			var entry *decisionEntry
			view := readIssueDecisions(t, seeded.handler, seeded.issueKey)
			for index := range view.Entries {
				if held := &view.Entries[index]; held.Document != nil && held.Document.BlockID == "d2" {
					entry = held
				}
			}
			if entry == nil {
				t.Fatalf("the Decisions read of %s holds no entry of d2: %#v", seeded.issueKey, view.Entries)
			}
			if !entry.WaitingReview || entry.DecidedBy != nil {
				t.Errorf("the Decisions read answers d2 waiting for review %t, decided by %+v; want it waiting for a person's review, decided by nobody", entry.WaitingReview, entry.DecidedBy)
			}
		})
	}
}

// The drain names the author of a decision or a reading no write recorded by the one writer of
// the first version that holds the block (docs.blockAuthors), not by the writer of a later
// version, who kept a block that was already there.
//
// The test seeds the spec as the catch-up test does (seedTheCatchUp), where the agent's session
// wrote version written, the first and the latest that holds d2 and g2. It then copies by SQL the
// texts the block index stated of d2 and g2 at that version to the version before it, the
// agent's first upload, and sets that version's authors to the session ses_first_writer alone.
// That version is then the first that holds both blocks, and version written, which the agent's
// session wrote alone, is still the latest. After the drain's passes d2's one decided_by and g2's
// one authored_by name the session ses_first_writer, not the agent's session.
func TestTheDrainNamesTheSessionThatWroteTheFirstVersionHoldingTheBlock(t *testing.T) {
	t.Parallel()
	const firstWriter = "ses_first_writer"
	seeded := seedTheCatchUp(t, "")
	database, spec := seeded.database, seeded.spec
	ctx := context.Background()
	first := seeded.written - 1
	if tag, err := database.Pool.Exec(ctx, `
		insert into document_block_texts (artifact_id, block_id, version, text)
		select artifact_id, block_id, $3, text from document_block_texts
		where artifact_id = $1::uuid and block_id = any($2::text[]) and version = $4
	`, spec.room, []string{"d2", "g2"}, first, seeded.written); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("copy the texts of d2 and g2 at version %d to version %d: %d rows (%v), want 2", seeded.written, first, tag.RowsAffected(), err)
	}
	if tag, err := database.Pool.Exec(ctx, `update artifact_versions set authors = $3::jsonb where artifact_id = $1::uuid and number = $2`,
		spec.id, first, `[{"kind":"session","id":"`+firstWriter+`"}]`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the authors of version %d to the session %s: %d rows (%v), want 1", first, firstWriter, tag.RowsAffected(), err)
	}
	var earliest, latest int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where held.first = $3), count(*) filter (where held.latest = $4)
		from (
			select block_id, min(version) as first, max(version) as latest from document_block_texts
			where artifact_id = $1::uuid and block_id = any($2::text[])
			group by block_id
		) held
	`, spec.room, []string{"d2", "g2"}, first, seeded.written).Scan(&earliest, &latest); err != nil || earliest != 2 || latest != 2 {
		t.Fatalf("the block index first states %d of the texts of d2 and g2 at version %d and last states %d of them at version %d (%v), want both at each: the first version that holds them is not told from the latest, and this test proves nothing",
			earliest, first, latest, seeded.written, err)
	}

	if indexed := drainDecisionsForms(t, database, seeded.documents, spec.id); indexed != 1 {
		t.Errorf("the drain's passes indexed %d document(s), want the spec once", indexed)
	}
	for _, block := range []struct{ id, kind string }{{"d2", graphstore.TupleDecidedBy}, {"g2", graphstore.TupleAuthoredBy}} {
		if held := currentTies(t, database, spec.address(block.id), block.kind); len(held) != 1 || held[0].ToKind != graphstore.KindSession || held[0].ToID != firstWriter {
			t.Errorf("after this build's drain %s states the %s %s, want one, to the session %s, the one writer of version %d, the first that holds it, not the session %s, which wrote version %d, the latest",
				block.id, block.kind, tuplesText(held), firstWriter, first, decidingSession, seeded.written)
		}
	}
}
