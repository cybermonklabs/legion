package graphcensus

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachIncompleteLineNamesItsCureAndTheBackfillCuresAnUnscopedNode(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 18, 9, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CURE', 'Cures', 'alice'), ('OTHR', 'Other', 'alice')
	`); err != nil {
		t.Fatalf("seed the projects: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, created_at)
		values ('CURE-1', 'CURE', 1, 'Unscoped', '{"kind":"user","id":"alice"}', 'U', $1),
		       ('CURE-2', 'CURE', 2, 'Differs', '{"kind":"user","id":"alice"}', 'V', $1)
	`, at); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode("CURE-1", "", alice, at),
			graphstore.IssueNode("CURE-2", "OTHR", alice, at),
		}, nil)
	}); err != nil {
		t.Fatalf("write the two issues' nodes: %v", err)
	}
	const ask = "33333333-3333-4333-8333-333333333333"
	facts.LetRowsDiffer(t, database.Pool)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, []graphstore.Node{graphstore.AskNode(ask, "", nil, alice, at)}, nil); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into asks (id, issue_key, author, question, created_at, node_kind, node_address)
			values ($1::uuid, 'CURE-1', '{"kind":"user","id":"alice"}', 'Which project?', $2, 'ask', $1)`, ask, at)
		return err
	}); err != nil {
		t.Fatalf("store a question whose node names no project: %v", err)
	}
	unscoped := "issue CURE-1: unscoped" + backfillCure
	question := "ask " + ask + ": unscoped" + differsCure
	differs := "issue CURE-2: differs" + differsCure
	incomplete, err := ProjectComplete(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	if want := []string{question, unscoped, differs}; !slices.Equal(incomplete, want) {
		t.Fatalf("ProjectComplete answers %q, want %q", incomplete, want)
	}
	if _, err := Backfill(ctx, database, &bytes.Buffer{}); err != nil {
		t.Fatalf("run the backfill: %v", err)
	}
	if incomplete, err = ProjectComplete(ctx, database.Pool); err != nil {
		t.Fatalf("read the incomplete rows after the backfill: %v", err)
	}
	if want := []string{question, differs}; !slices.Equal(incomplete, want) {
		t.Errorf("after the backfill ProjectComplete answers %q, want %q: the unscoped issue given its project, the question and the differing issue left", incomplete, want)
	}
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindIssue, "CURE-1")
	if err != nil || !held || node.Project != "CURE" {
		t.Errorf("after the backfill the node of CURE-1 is %+v (held %t, %v), want it in project CURE", node, held, err)
	}
	history, err := graphstore.History(ctx, database.Pool, graphstore.KindIssue, "CURE-1", graphstore.AttributeState)
	if err != nil || len(history) != 1 || history[0].ToID != graphstore.StateLive {
		t.Errorf("after the backfill the state history of CURE-1 is %+v, %v; want its one live statement", history, err)
	}
}

func TestTheObjectBatchWaitsForARemovalOnTheIssueRowAndWritesNoNode(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	created := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIdentityIssue(t, database, created, alice)
	document := insertIdentityDocument(t, database, "alice", created)
	kind := objectKindOf(t, graphstore.KindArtifact)
	nodes, err := readObjectNodes(ctx, database, kind, kind.start, backfillBatch)
	if err != nil || len(nodes) != 1 {
		t.Fatalf("read the document no node marks: %d node(s), %v; want 1", len(nodes), err)
	}

	removal, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	defer removal.Rollback(ctx)
	if err := store.LockOwners(ctx, removal, store.IssueOwner("IDEN-1")); err != nil {
		t.Fatalf("take the issue's owner lock as the removal does: %v", err)
	}
	gone := graphstore.ArtifactNode("IDEN-1/notes-md", "IDEN", "", alice, created)
	gone.State = graphstore.StateGone
	if err := graphstore.Write(ctx, removal, []graphstore.Node{gone}, nil); err != nil {
		t.Fatalf("state the node gone: %v", err)
	}
	if _, err := removal.Exec(ctx, `delete from artifacts where id = $1`, document); err != nil {
		t.Fatalf("delete the document's row: %v", err)
	}
	type answer struct {
		written KindBackfill
		err     error
	}
	answered := make(chan answer, 1)
	batch := storetest.NewRunningStatementsWhere(func(sql string, _ []any) bool {
		return strings.Contains(sql, store.OwnerLockStatement) || strings.Contains(sql, batchNodeWrite)
	})
	batchStore := storetest.TracedStore(t, database, batch)
	go func() {
		written, err := writeObjectBatch(ctx, batchStore, kind, nodes)
		answered <- answer{written, err}
	}()
	if _, got, early := storetest.WaitForRunningQueuedBehind(t, removal, batch, answered); early {
		t.Fatalf("the batch answered %+v, %v and never queued behind the removal, so this test proves nothing", got.written, got.err)
	}
	if err := removal.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
	got := testwait.Receive(t, "the batch's answer once the removal committed", answered)
	if got.err != nil || got.written.Nodes != 0 {
		t.Errorf("the batch answered %+v, %v; want no node written for a row the removal took", got.written, got.err)
	}
	requireComplete(t, ctx, database, "after the removal and the batch")
}

const batchNodeWrite = "insert into graph_nodes ("

func TestTheBackfillSkipsARowBetweenARefusedPartyAndWritesTheRest(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	created := time.Date(2026, 11, 17, 11, 0, 0, 0, time.UTC)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedIdentityIssue(t, database, created, alice)
	insertIdentityDocument(t, database, "alice", created)
	var badRef string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by, created_at)
		values ('ses bad', 'notes-md', 'Notes', 'file', '{"kind":"session","id":"ses bad"}', $1)
		returning ref_key
	`, created).Scan(&badRef); err != nil {
		t.Fatalf("write the conversation file whose session holds white space: %v", err)
	}

	report, err := Backfill(ctx, database, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("the backfill answered %v, want it to skip the row between a refused party", err)
	}
	if done := reportedKind(t, report, graphstore.KindArtifact); done.Skipped != 1 || done.Nodes != 1 {
		t.Errorf("the backfill reports %+v for documents, want one node written and one row skipped", done)
	}
	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, "IDEN-1/notes-md"); err != nil || !held || node.State != graphstore.StateLive {
		t.Errorf("the issue's document's node is %+v (held %t, %v), want live: one bad row stops nothing else", node, held, err)
	}
	incomplete, err := ProjectComplete(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	if !slices.Contains(incomplete, "artifact "+badRef+": missing"+refusedCure) {
		t.Errorf("ProjectComplete answers %q, want it to name the skipped file missing, with no command to cure it", incomplete)
	}
}
