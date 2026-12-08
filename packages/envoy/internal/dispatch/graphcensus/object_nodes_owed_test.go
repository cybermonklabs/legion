package graphcensus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two migrations of the object queue: the table with its triggers on issues and artifacts, and
// the seed of the rows that stand before them.
const (
	objectQueueVersion     = 20261208100000
	objectQueueSeedVersion = 20261208100001
)

// The triggers of object_nodes_owed (migration 20261208100000) queue each insert of an issue or a
// document whose own node does not stand, whichever build sends it, and no insert whose node does:
// an issue and a document inserted with no node, as a build before this one writes them; a document
// over a node stated gone; a document over a live node whose address document_nodes_owed holds,
// which is then the removed row's; and an issue over a node that names no project or parties are
// queued, and an issue and a document whose nodes go in before them in their transaction, as this
// build's writers write them, and an issue over a live node of another project, are not. A
// document with a 1,024-byte address is queued, but one at 1,025 bytes is not, even where the orphan
// queue holds its address. The pass writes each owed node and deletes every queue row.
//
// Its control is triggers that queue nothing: the queue then holds no row, and the test names each
// insert with no node of its own that no queue row holds.
func TestTheObjectPassQueuesAnInsertWithNoNode(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Now().UTC().Add(-time.Hour)
	executeStatements(t, database, `
		insert into projects (key, name, default_assignee) values ('OWQ', 'Queued', 'alice'), ('ELSEWHERE', 'Elsewhere', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('OWQ-1', 'OWQ', 1, 'Before', '{"kind":"user","id":"alice"}', 'U');
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('OWQ-1', 'OWQ', 'before-md', 'Before', 'doc', '{"kind":"user","id":"alice"}');
	`)
	gone := graphstore.ArtifactNode("OWQ-2/gone-md", "OWQ", "", alice, at)
	gone.State = graphstore.StateGone
	goneIssue := graphstore.IssueNode("OWQ-5", "OWQ", alice, at)
	goneIssue.State = graphstore.StateGone
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode("OWQ-2", "OWQ", alice, at),
			graphstore.ArtifactNode("OWQ-2/node-md", "OWQ", "", alice, at),
			graphstore.ArtifactNode("OWQ-2/again-md", "OWQ", "", alice, at),
			gone, goneIssue,
			graphstore.IssueNode("OWQ-4", "ELSEWHERE", alice, at),
		}, nil); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('OWQ-2', 'OWQ', 2, 'This build''s', '{"kind":"user","id":"alice"}', 'V'),
			       ('OWQ-4', 'OWQ', 4, 'Over another project''s node', '{"kind":"user","id":"alice"}', 'X');
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('OWQ-2', 'OWQ', 'node-md', 'This build''s', 'doc', '{"kind":"user","id":"alice"}');
			insert into document_nodes_owed (ref_key) values ('OWQ-2/again-md');
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('OWQ-2', 'OWQ', 'again-md', 'Made again', 'doc', '{"kind":"user","id":"alice"}'),
			       ('OWQ-2', 'OWQ', 'gone-md', 'Over a gone node', 'doc', '{"kind":"user","id":"alice"}');
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ('issue', 'OWQ-3', 'issue', 'project', 'live', now(), '{}', 0),
			       ('artifact', 'OWQ-2/unscoped-md', 'document', 'project', 'live', now(), '{}', 0);
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('OWQ-3', 'OWQ', 3, 'Over an unscoped node', '{"kind":"user","id":"alice"}', 'W'),
			       ('OWQ-5', 'OWQ', 5, 'Over a gone node', '{"kind":"user","id":"alice"}', 'Y');
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('OWQ-2', 'OWQ', 'unscoped-md', 'Over an unscoped node', 'doc', '{"kind":"user","id":"alice"}');
		`)
		return err
	}); err != nil {
		t.Fatalf("seed the inserts: %v", err)
	}
	const prefix = "OWQ-2/"
	atBoundSlug := strings.Repeat("x", graphstore.MaxAddressBytes-len(prefix))
	atBound, pastBound := prefix+atBoundSlug, prefix+atBoundSlug+"x"
	if _, err := database.Pool.Exec(ctx, `insert into document_nodes_owed (ref_key) values ($1)`, pastBound); err != nil {
		t.Fatalf("queue the over-long address for the orphan sweep: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('OWQ-2', 'OWQ', $1, 'At the address bound', 'doc', '{"kind":"user","id":"alice"}'),
		       ('OWQ-2', 'OWQ', $2, 'Past the address bound', 'doc', '{"kind":"user","id":"alice"}')
	`, atBoundSlug, atBoundSlug+"x"); err != nil {
		t.Fatalf("insert documents at and past the address bound: %v", err)
	}
	t.Logf("document address lengths: at the bound %d bytes, past it %d bytes", len(atBound), len(pastBound))
	want := []string{"artifact OWQ-1/before-md", "artifact OWQ-2/again-md", "artifact OWQ-2/gone-md", "artifact OWQ-2/unscoped-md", "artifact " + atBound, "issue OWQ-1", "issue OWQ-3", "issue OWQ-5"}
	got := queuedObjects(t, database)
	for _, key := range want {
		if !slices.Contains(got, key) {
			t.Errorf("the insert of %s, which stood with no node of its own, left no queue row; object_nodes_owed holds %q", key, got)
		}
	}
	for _, key := range got {
		if !slices.Contains(want, key) {
			t.Errorf("the insert of %s, whose node stood or whose address exceeds the store's bound, was queued; object_nodes_owed holds %q", key, got)
		}
	}
	if t.Failed() {
		return
	}
	writeEveryOwedNode(t, database)
	if left := queuedObjects(t, database); len(left) != 0 {
		t.Errorf("after the pass object_nodes_owed holds %q, want no row", left)
	}
	for _, node := range []struct{ kind, id string }{
		{graphstore.KindIssue, "OWQ-1"}, {graphstore.KindArtifact, "OWQ-1/before-md"},
		{graphstore.KindArtifact, "OWQ-2/gone-md"}, {graphstore.KindIssue, "OWQ-3"}, {graphstore.KindArtifact, atBound},
		{graphstore.KindArtifact, "OWQ-2/unscoped-md"}, {graphstore.KindIssue, "OWQ-5"},
	} {
		if held, found, err := graphstore.ReadNode(ctx, database.Pool, node.kind, node.id); err != nil || !found ||
			held.State != graphstore.StateLive || held.Project != "OWQ" {
			t.Errorf("after the pass the node of %s %s is %+v (found %t, %v), want it live in OWQ", node.kind, node.id, held, found, err)
		}
	}
	if _, found, err := graphstore.ReadNode(ctx, database.Pool, graphstore.KindArtifact, pastBound); err != nil || found {
		t.Errorf("after the pass the over-long document holds a node: %t (%v), want no node", found, err)
	}
}

// The pass writes missing nodes, clears rows that owe nothing without restating nodes, and keeps
// moved rows and keys queued again while it reads.
func TestTheObjectPassWritesEachQueuedNodeAndEmptiesTheQueue(t *testing.T) {
	t.Run("missing nodes", objectPassWritesMissingNodes)
	t.Run("standing nodes", objectPassClearsStandingNodes)
	t.Run("moved node", objectPassKeepsMovedQueueRow)
	t.Run("key queued again", objectPassKeepsRequeuedKey)
}

// A queued issue and document whose own nodes stand owe nothing: the pass deletes both queue rows
// and writes nothing, so every node column, its physical row version and every tuple stay as they
// were.
//
// Its control is the pass writing every queued row: the nodes are then restated, and the snapshot
// moves.
func objectPassClearsStandingNodes(t *testing.T) {
	database := storetest.Open(t)
	seedOlderObjectRows(t, database, 1, 1)
	writeEveryOwedNode(t, database)
	requeueEveryObject(t, database)
	before := objectStoreSnapshot(t, database)
	pass, err := WriteOwedObjectNodes(t.Context(), database, 0)
	if err != nil || pass.Rows != 0 || pass.Cleared != 2 || pass.More || pass.Moved != nil {
		t.Fatalf("the pass over two queued rows whose nodes stand answered %+v (%v), want no row written and both queue rows cleared", pass, err)
	}
	if after := objectStoreSnapshot(t, database); after != before {
		t.Fatalf("clearing the queue rows changed node attributes, state history or tuple count:\nbefore %s\nafter %s", before, after)
	}
	if left := queuedObjects(t, database); len(left) != 0 {
		t.Errorf("after the pass object_nodes_owed holds %q, want no row", left)
	}
}

// An issue and a document a build before this one inserts with no node are queued by their
// inserts, and the pass writes the node of each, deletes each queue row in the transaction that
// writes the node, and leaves one live statement of each.
//
// Its control is the pass's delete of the written rows' queue rows taken out: both stay queued.
func objectPassWritesMissingNodes(t *testing.T) {
	database := storetest.Open(t)
	seedOlderObjectRows(t, database, 1, 1)
	if queued := queuedObjects(t, database); len(queued) != 2 {
		t.Fatalf("the older build's two inserts left %q in object_nodes_owed, want both queued", queued)
	}
	pass, err := WriteOwedObjectNodes(t.Context(), database, 0)
	if err != nil || pass.Rows != 2 || pass.Cleared != 0 || pass.More || pass.Moved != nil {
		t.Fatalf("the pass over the older build's rows answered %+v (%v), want both nodes written and no queue row left to clear", pass, err)
	}
	requireObjectNodesStanding(t, database, 2)
}

// The pass clears at most its budget of batches of queue rows that owe nothing, beside the same
// budget of nodes written, each bound of its own: over one batch and one more of queued issues whose
// nodes stand and one batch and one more of documents owed their nodes, a pass of one batch
// clears one batch, writes one batch and answers More; passes after it resume until the queue is
// empty and every row holds its node, and a pass over the store then writes and clears nothing.
//
// Its control is the two kinds of batch spending one budget: the first pass then writes no node.
func TestTheObjectPassBoundsItsQueueBatchesAndResumes(t *testing.T) {
	database := storetest.Open(t)
	owed := backfillBatch + 1
	seedOlderObjectRows(t, database, owed, 0)
	writeEveryOwedNode(t, database)
	requeueEveryObject(t, database)
	insertOlderObjectDocuments(t, database, owed)
	pass, err := WriteOwedObjectNodes(t.Context(), database, 1)
	if err != nil || pass.Moved != nil || !pass.More || pass.Rows != backfillBatch || pass.Cleared != backfillBatch {
		t.Fatalf("a pass of one batch answered %+v (%v); want Rows=%d Cleared=%d More=true: the clears and the writes keep a budget each",
			pass, err, backfillBatch, backfillBatch)
	}
	var queuedIssues, documentNodes, queuedDocuments int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from object_nodes_owed where kind = 'issue'),
		       (select count(*) from graph_nodes where kind = 'artifact'),
		       (select count(*) from object_nodes_owed where kind = 'artifact')
	`).Scan(&queuedIssues, &documentNodes, &queuedDocuments); err != nil {
		t.Fatal(err)
	}
	if queuedIssues != 1 || documentNodes != backfillBatch || queuedDocuments != 1 {
		t.Fatalf("after one batch: %d issues queued, %d document nodes and %d documents queued; want 1, %d and 1",
			queuedIssues, documentNodes, queuedDocuments, backfillBatch)
	}
	for pass.More {
		pass, err = WriteOwedObjectNodes(t.Context(), database, 1)
		if err != nil || pass.Moved != nil || pass.Rows > backfillBatch || pass.Cleared > backfillBatch {
			t.Fatalf("a resumed pass of one batch answered %+v (%v), want at most one batch of each", pass, err)
		}
		if pass.More && pass.Rows == 0 && pass.Cleared == 0 {
			t.Fatalf("a resumed pass made no progress and answered More: %+v", pass)
		}
	}
	requireObjectNodesStanding(t, database, 2*owed)
	before := objectStoreSnapshot(t, database)
	pass, err = WriteOwedObjectNodes(t.Context(), database, 1)
	if err != nil || pass.Rows != 0 || pass.Cleared != 0 || pass.More || pass.Moved != nil {
		t.Fatalf("a pass over a store that owes nothing answered %+v (%v), want nothing", pass, err)
	}
	if after := objectStoreSnapshot(t, database); after != before {
		t.Fatal("a pass over a store that owes nothing rewrote a node or a tuple")
	}
}

// A queued document whose node the store holds in another project, gone, is one no pass can write:
// each pass answers it in Moved and leaves its queue row, so the next pass reads it again, while the
// document beside it is written and its queue row deleted.
//
// Its control is the clear deleting every queue row whose row is owed nothing it can write: the
// moved document's queue row then goes after the first pass.
func objectPassKeepsMovedQueueRow(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('QMV', 'Moved', 'alice'), ('ELSEWHERE', 'Elsewhere', 'alice')`); err != nil {
			return err
		}
		moved := graphstore.ArtifactNode("QMV-1/a-md", "ELSEWHERE", "", alice, time.Now().UTC().Add(-time.Hour))
		if err := graphstore.Write(ctx, tx, []graphstore.Node{graphstore.IssueNode("QMV-1", "QMV", alice, time.Now().UTC()), moved}, nil); err != nil {
			return err
		}
		moved.State, moved.MadeAt = graphstore.StateGone, time.Now().UTC().Add(-time.Minute)
		if err := graphstore.Write(ctx, tx, []graphstore.Node{moved}, nil); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('QMV-1', 'QMV', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('QMV-1', 'QMV', 'a-md', 'A', 'doc', '{"kind":"user","id":"alice"}'),
			       ('QMV-1', 'QMV', 'b-md', 'B', 'doc', '{"kind":"user","id":"alice"}')
		`)
		return err
	}); err != nil {
		t.Fatalf("seed the moved node and the two documents: %v", err)
	}
	for run := 1; run <= 2; run++ {
		pass, err := WriteOwedObjectNodes(ctx, database, 0)
		if err != nil || !errors.Is(pass.Moved, graphstore.ErrProjectMoved) || !strings.Contains(pass.Moved.Error(), "QMV-1/a-md") {
			t.Fatalf("pass %d answered %+v (%v), want QMV-1/a-md in Moved and no failure", run, pass, err)
		}
		if queued := queuedObjects(t, database); !slices.Equal(queued, []string{"artifact QMV-1/a-md"}) {
			t.Errorf("after pass %d object_nodes_owed holds %q, want the moved document's row alone", run, queued)
		}
	}
	if node, found, err := graphstore.ReadNode(ctx, database.Pool, graphstore.KindArtifact, "QMV-1/b-md"); err != nil || !found ||
		node.State != graphstore.StateLive || node.Project != "QMV" {
		t.Errorf("after the passes the node of QMV-1/b-md is %+v (found %t, %v), want it live in QMV", node, found, err)
	}
}

// An insert that queues a key again while the pass clears it, as the trigger's `do update` queues
// a key already queued, holds the queue row until its transaction ends: the pass's delete waits for
// it and, once it commits, finds enqueued_at moved and leaves the row, so the next pass reads the
// key again. Here the queued issue's node stands, so the second pass clears it.
//
// Its control is the clear's delete matching no enqueued_at: the pass then deletes the row the
// insert queued again, and the queue loses the key.
func objectPassKeepsRequeuedKey(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	seedOlderObjectRows(t, database, 1, 0)
	writeEveryOwedNode(t, database)
	requeueEveryObject(t, database)
	const queueAgain = `
		insert into object_nodes_owed (kind, key) values ('issue', $1)
		on conflict (kind, key) do update set enqueued_at = excluded.enqueued_at`
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the insert that queues the key again: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, queueAgain, "MRK-000001"); err != nil {
		t.Fatalf("queue MRK-000001 again: %v", err)
	}
	passer := storetest.SingleConnection(t, database)
	var pid uint32
	if err := passer.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the pass's backend: %v", err)
	}
	type passAnswer struct {
		pass ObjectPass
		err  error
	}
	answered := make(chan passAnswer, 1)
	go func() {
		pass, err := WriteOwedObjectNodes(ctx, passer, 0)
		answered <- passAnswer{pass, err}
	}()
	got, early := storetest.WaitForQueuedBehind(t, holder, pid, answered)
	if early {
		t.Fatalf("the pass answered %+v (%v) without waiting for the insert that queued MRK-000001 again, whose queue row it reads", got.pass, got.err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the insert that queued the key again: %v", err)
	}
	got = testwait.Receive(t, "the pass once the insert committed", answered)
	if got.err != nil || got.pass.Cleared != 0 {
		t.Fatalf("the pass answered %+v (%v), want the key queued again left in the queue", got.pass, got.err)
	}
	if queued := queuedObjects(t, database); !slices.Equal(queued, []string{"issue MRK-000001"}) {
		t.Fatalf("after the pass object_nodes_owed holds %q, want the key the insert queued again", queued)
	}
	pass, err := WriteOwedObjectNodes(ctx, database, 0)
	if err != nil || pass.Cleared != 1 || pass.Rows != 0 {
		t.Fatalf("the next pass answered %+v (%v), want the key cleared and no node written", pass, err)
	}
}

// The rows that stand before the queue's migrations are queued by its seed (migration
// 20261208100001), every issue and each document within the store's address bound, so the pass tests
// each once: over a store migrated through the version before the triggers', an issue and a document
// written with no node and an issue and a document whose nodes stand are queued once the migrations
// run. A document with a 1,025-byte address is not queued. The pass writes the two nodes owed and
// clears the two other queue rows without restating their nodes, leaving the queue empty.
//
// Its control is a seed that queues nothing: the test then names the issue and the document the
// older store held with no node, which no queue row holds.
func TestTheObjectPassQueuesTheRowsThatStandAtDeploy(t *testing.T) {
	ctx := context.Background()
	database := openBefore(t, objectQueueVersion, "rows that stood before the object queue")
	alice := model.Actor{Kind: "user", ID: "alice"}
	pastSlug := strings.Repeat("x", graphstore.MaxAddressBytes+1-len("QST-1/"))
	pastAddress := "QST-1/" + pastSlug
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('QST', 'Stood', 'alice')`); err != nil {
			return err
		}
		if err := graphstore.Write(ctx, tx, []graphstore.Node{
			graphstore.IssueNode("QST-2", "QST", alice, time.Now().UTC()),
			graphstore.ArtifactNode("QST-2/notes-md", "QST", "", alice, time.Now().UTC()),
		}, nil); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('QST-1', 'QST', 1, 'No node', '{"kind":"user","id":"alice"}', 'U'),
			       ('QST-2', 'QST', 2, 'Its node', '{"kind":"user","id":"alice"}', 'V');
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('QST-1', 'QST', 'notes-md', 'Notes', 'doc', '{"kind":"user","id":"alice"}'),
			       ('QST-2', 'QST', 'notes-md', 'Notes', 'doc', '{"kind":"user","id":"alice"}')
		`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('QST-1', 'QST', $1, 'Past the address bound', 'doc', '{"kind":"user","id":"alice"}')
		`, pastSlug)
		return err
	}); err != nil {
		t.Fatalf("seed the rows that stand before the queue: %v", err)
	}
	if err := database.MigrateThrough(ctx, objectQueueSeedVersion); err != nil {
		t.Fatalf("migrate through %d: %v", objectQueueSeedVersion, err)
	}
	queued := queuedObjects(t, database)
	for _, row := range []struct{ what, key string }{
		{"the issue QST-1, which the store held with no node", "issue QST-1"},
		{"the document QST-1/notes-md, which the store held with no node", "artifact QST-1/notes-md"},
		{"the issue QST-2", "issue QST-2"},
		{"the document QST-2/notes-md", "artifact QST-2/notes-md"},
	} {
		if !slices.Contains(queued, row.key) {
			t.Errorf("%s before %d holds no queue row after %d; object_nodes_owed holds %q",
				row.what, objectQueueVersion, objectQueueSeedVersion, queued)
		}
	}
	if slices.Contains(queued, graphstore.KindArtifact+" "+pastAddress) {
		t.Errorf("the document with a %d-byte address was queued by the migration, want it left out", len(pastAddress))
	}
	if len(queued) != 4 {
		t.Errorf("the migration queued %d rows, want the four standing rows within the address bound", len(queued))
	}
	if t.Failed() {
		t.FailNow()
	}
	standing := func() string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(ctx, `
			select jsonb_build_object(
			  'nodes', (select jsonb_agg(to_jsonb(n) || jsonb_build_object('xmin', n.xmin::text) order by n.kind, n.id)
			            from graph_nodes n where (n.kind, n.id) in (('issue', 'QST-2'), ('artifact', 'QST-2/notes-md'))),
			  'tuples', (select count(*) from graph_tuples where (from_kind, from_id) in (('issue', 'QST-2'), ('artifact', 'QST-2/notes-md'))))::text
		`).Scan(&held); err != nil {
			t.Fatalf("read the nodes of QST-2 and QST-2/notes-md: %v", err)
		}
		return held
	}
	before := standing()
	pass, err := WriteOwedObjectNodes(ctx, database, 0)
	if err != nil || pass.Rows != 2 || pass.Cleared != 2 || pass.More || pass.Moved != nil {
		t.Fatalf("the pass over the queued rows answered %+v (%v), want the two nodes owed written and the two queue rows of the nodes that stand cleared", pass, err)
	}
	if after := standing(); after != before {
		t.Errorf("the pass restated the nodes of QST-2 and QST-2/notes-md, which stood:\nbefore %s\nafter %s", before, after)
	}
	for _, node := range []struct{ kind, id string }{{graphstore.KindIssue, "QST-1"}, {graphstore.KindArtifact, "QST-1/notes-md"}} {
		if held, found, err := graphstore.ReadNode(ctx, database.Pool, node.kind, node.id); err != nil || !found ||
			held.State != graphstore.StateLive || held.Project != "QST" {
			t.Errorf("after the pass the node of %s %s is %+v (found %t, %v), want it live in QST", node.kind, node.id, held, found, err)
		}
	}
	if left := queuedObjects(t, database); len(left) != 0 {
		t.Errorf("after the pass object_nodes_owed holds %q, want no row", left)
	}
}

// seedOlderObjectRows writes project MRK, issues issues of it and artifacts documents of the
// project, every one with no node, as a build before this one writes them, so each insert queues
// its row.
func seedOlderObjectRows(t *testing.T, database *store.Store, issues, artifacts int) {
	t.Helper()
	executeStatements(t, database, `insert into projects (key, name, default_assignee) values ('MRK', 'Older', 'alice')`)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'MRK-' || lpad(n::text, 6, '0'), 'MRK', n, 'An older issue', '{"kind":"user","id":"alice"}', 'U' || n
		from generate_series(1, $1::integer) n
	`, issues); err != nil {
		t.Fatalf("insert the older build's issues: %v", err)
	}
	insertOlderObjectDocuments(t, database, artifacts)
}

// insertOlderObjectDocuments writes count documents of project MRK with no node.
func insertOlderObjectDocuments(t *testing.T, database *store.Store, count int) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		insert into artifacts (project_key, slug, name, kind, is_primary, created_by)
		select 'MRK', 'notes-' || n, 'Notes ' || n, 'doc', false, '{"kind":"user","id":"alice"}'
		from generate_series(1, $1::integer) n
	`, count); err != nil {
		t.Fatalf("insert the older build's documents: %v", err)
	}
}

// requeueEveryObject queues every issue and document the store holds, whatever node stands, as the
// trigger's insert of a key already queued writes it.
func requeueEveryObject(t *testing.T, database *store.Store) {
	t.Helper()
	executeStatements(t, database, `
		insert into object_nodes_owed (kind, key)
		select 'issue', key from issues union all select 'artifact', ref_key from artifacts
		on conflict (kind, key) do update set enqueued_at = excluded.enqueued_at`)
}

// queuedObjects is every row object_nodes_owed holds, as "kind key", in that order.
func queuedObjects(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select kind || ' ' || key from object_nodes_owed order by kind, key`)
	if err != nil {
		t.Fatalf("read object_nodes_owed: %v", err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read object_nodes_owed: %v", err)
	}
	return queued
}

// objectStoreSnapshot is every node of the store with its physical row version, and every tuple, as
// one text, so a pass that writes or restates anything moves it.
func objectStoreSnapshot(t *testing.T, database *store.Store) string {
	t.Helper()
	var snapshot string
	if err := database.Pool.QueryRow(context.Background(), `
		select jsonb_build_object(
		  'nodes', (select jsonb_agg(to_jsonb(n) || jsonb_build_object('xmin', n.xmin::text) order by n.kind, n.id) from graph_nodes n),
		  'tuples', (select jsonb_agg(to_jsonb(t) order by t.seq) from graph_tuples t),
		  'tuple_count', (select count(*) from graph_tuples))::text
	`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot the nodes and the tuples: %v", err)
	}
	return snapshot
}

// requireObjectNodesStanding fails unless the store holds want issue and document rows, each with
// its own node live and in its project and one live state statement, and object_nodes_owed holds no
// row.
func requireObjectNodesStanding(t *testing.T, database *store.Store, want int) {
	t.Helper()
	var rows, standing, states, duplicates int
	if err := database.Pool.QueryRow(t.Context(), `
		with objects as (
		  select 'issue' as kind, key as address, project_key from issues
		  union all
		  select 'artifact', ref_key, project_key from artifacts
		)
		select count(*),
		       count(*) filter (where n.state = 'live' and n.project_key = o.project_key),
		       (select count(*) from graph_tuples where from_kind in ('issue', 'artifact') and kind = 'state' and asserted and to_id = 'live'),
		       (select count(*) from (select from_kind, from_id from graph_tuples where from_kind in ('issue', 'artifact') and kind = 'state'
		          group by from_kind, from_id having count(*) <> 1) repeated)
		from objects o left join graph_nodes n on n.kind = o.kind and n.id = o.address
	`).Scan(&rows, &standing, &states, &duplicates); err != nil {
		t.Fatal(err)
	}
	if rows != want || standing != want || states != want || duplicates != 0 {
		t.Fatalf("%d of %d rows hold their own live node in their project, with %d live state statements and %d nodes stated more than once; want %d rows, each with its node and one live statement",
			standing, rows, states, duplicates, want)
	}
	if left := queuedObjects(t, database); len(left) != 0 {
		t.Fatalf("object_nodes_owed holds %q once every row holds its node, want no row", left)
	}
}
