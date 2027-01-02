package graphcensus

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

type preStoreDocument struct {
	artifactID, refKey string
}

func seedPreStoreDocument(t *testing.T, database *store.Store, blockIDs ...string) preStoreDocument {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue CORE-1: %v", err)
	}
	var document preStoreDocument
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`).Scan(&document.artifactID, &document.refKey); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, 'Written before the store existed.', '[{"kind":"user","id":"alice"}]')
	`, document.artifactID); err != nil {
		t.Fatalf("write version 1 of the document: %v", err)
	}
	for _, blockID := range blockIDs {
		if _, err := database.Pool.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, 'paragraph', '', $4, 1, now())
		`, document.artifactID, blockID, document.refKey+"#"+blockID, "Block "+blockID+"."); err != nil {
			t.Fatalf("write block %s of the document: %v", blockID, err)
		}
	}
	var owed bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (select 1 from document_block_versions where artifact_id = $1)
	`, document.artifactID).Scan(&owed); err != nil || !owed {
		t.Fatalf("the document has no document_block_versions row to hold (err %v), so this test would hold nothing", err)
	}
	return document
}

type backfillAnswer struct {
	report BackfillReport
	err    error
}

type backfillRun func(ctx context.Context, database *store.Store) (BackfillReport, error)

func wholeBackfill(ctx context.Context, database *store.Store) (BackfillReport, error) {
	return Backfill(ctx, database, io.Discard)
}

func startBackfill(t *testing.T, database *store.Store) (uint32, <-chan backfillAnswer) {
	t.Helper()
	return startRun(t, database, wholeBackfill)
}

func startRun(t *testing.T, database *store.Store, run backfillRun) (uint32, <-chan backfillAnswer) {
	t.Helper()
	const application = "backfill-under-test"
	backfiller := storetest.SingleConnectionNamed(t, database, application)
	answered := make(chan backfillAnswer, 1)
	go func() {
		report, err := run(context.Background(), backfiller)
		answered <- backfillAnswer{report, err}
	}()
	return storetest.LockWaitingBackend(t, database, application, answered), answered
}

func awaitBackfill(t *testing.T, answered <-chan backfillAnswer) BackfillReport {
	t.Helper()
	answer := testwait.Receive(t, "the backfill to finish once the lock it waited on was released", answered)
	if answer.err != nil {
		t.Fatalf("the backfill failed: %v", answer.err)
	}
	return answer.report
}

func blockKind(t *testing.T, report BackfillReport) KindBackfill {
	t.Helper()
	for _, done := range report.Kinds {
		if done.Kind == refs.BlockNodeKind {
			return done
		}
	}
	t.Fatalf("the backfill reports no %s kind: %#v", refs.BlockNodeKind, report)
	return KindBackfill{}
}

func TestTheBackfillWritesNoNodeForABlockAVersionDeletedWhileItWaited(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	document := seedPreStoreDocument(t, database, "deleted", "kept")
	deleted, kept := document.refKey+"#deleted", document.refKey+"#kept"

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version write: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("the version write could not take the owner lock: %v", err)
	}
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"take the owed row", `select 1 from document_block_versions where artifact_id = $1 for no key update`, []any{document.artifactID}},
		{"delete the block", `delete from document_blocks where artifact_id = $1 and block_id = 'deleted'`, []any{document.artifactID}},
	} {
		if _, err := holder.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("the version write could not %s: %v", statement.what, err)
		}
	}

	pid, answered := startBackfill(t, database)
	if early, done := storetest.WaitForQueuedBehind(t, holder, pid, answered); done {
		t.Fatalf("the backfill answered (report %#v, err %v) without waiting on the version write's locks", early.report, early.err)
	}
	waited := lockstep.WaitingStatement(t, database, pid)
	t.Logf("the backfill waits behind the version write at: %s", waited)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the version write: %v", err)
	}
	report := awaitBackfill(t, answered)

	var nodes, tuples int64
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from graph_nodes where kind = $1 and id = $2),
		       (select count(*) from graph_tuples where from_kind = $1 and from_id = $2)
	`, refs.BlockNodeKind, deleted).Scan(&nodes, &tuples); err != nil {
		t.Fatalf("read what the store holds of %s: %v", deleted, err)
	}
	if nodes != 0 || tuples != 0 {
		t.Errorf("the backfill wrote %d node(s) and %d tuple(s) for %s, a block a version write deleted while the backfill waited: the deleted block came back as a node no projection row names",
			nodes, tuples, deleted)
	}

	var state string
	var memberships int64
	var nodeKind, nodeAddress *string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce((select state from graph_nodes where kind = $1 and id = $2), ''),
		       (select count(*) from graph_tuples
		        where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = 'artifact' and to_id = $4 and asserted),
		       d.node_kind, d.node_address
		from document_blocks d where d.artifact_id = $5::uuid and d.block_id = 'kept'
	`, refs.BlockNodeKind, kept, graphstore.TupleInDocument, document.refKey, document.artifactID).Scan(
		&state, &memberships, &nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read what the store holds of %s: %v", kept, err)
	}
	if state != graphstore.StateLive || memberships != 1 || nodeKind == nil || *nodeKind != refs.BlockNodeKind ||
		nodeAddress == nil || *nodeAddress != kept {
		t.Errorf("the block the version write kept has node state %q, %d in_document tuple(s) and a row naming (%v, %v); want a live node, one tuple and its row naming (%s, %s)",
			state, memberships, nodeKind, nodeAddress, refs.BlockNodeKind, kept)
	}

	if blocks := blockKind(t, report); blocks.Rows != 1 || blocks.Nodes != 1 || blocks.Tuples != 4 ||
		blocks.Owed != 1 || !blocks.Complete {
		t.Errorf("the backfill reports %#v for blocks, want 1 row, 1 node, 4 tuples, 1 document owed and the cutover complete", blocks)
	}

	if !strings.HasPrefix(strings.ToLower(waited), lockstep.OwnerLockStatement) {
		t.Errorf("the backfill waited behind the version write at %q, want the document's owner lock (%q)", waited, lockstep.OwnerLockStatement)
	}
}

func TestTheBackfillHoldsTheOwnerRowWhileItWaitsForTheOwedRow(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	document := seedPreStoreDocument(t, database, "only")

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx,
		`select 1 from document_block_versions where artifact_id = $1 for no key update`, document.artifactID); err != nil {
		t.Fatalf("hold the owed row: %v", err)
	}

	pid, answered := startBackfill(t, database)
	if early, done := storetest.WaitForQueuedBehind(t, holder, pid, answered); done {
		t.Fatalf("the backfill answered (report %#v, err %v) without waiting on the owed row", early.report, early.err)
	}
	waited := lockstep.WaitingStatement(t, database, pid)
	t.Logf("the backfill waits behind the owed row at: %s", waited)
	if !strings.Contains(waited, "document_block_versions") {
		t.Errorf("the backfill waited behind the owed row at %q, want its lock of document_block_versions", waited)
	}
	var taken []store.Owner
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		taken, err = store.TryLockOwners(ctx, tx, store.IssueOwner("CORE-1"))
		return err
	}); err != nil || len(taken) != 0 {
		t.Errorf("while the backfill waited at the owed row the owner lock was free to take (took %v, err %v), want it held by the backfill: R23 takes the owner lock, then the owed row", taken, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the owed row: %v", err)
	}
	if blocks := blockKind(t, awaitBackfill(t, answered)); blocks.Rows != 1 || blocks.Nodes != 1 {
		t.Errorf("the backfill reports %#v for blocks once the owed row was released, want the one block written", blocks)
	}
}
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889

func TestTheBackfillStatesNoMentionAVersionDeletedWhileItWaited(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	document := seedPreStoreDocument(t, database, "only")
	block := document.refKey + "#only"
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the block before its references exist: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'only', $2, 'issue', 'CORE-1', 'mentions', 1),
		       ($1::uuid, 'only', $2, 'issue', 'CORE-2', 'mentions', 1)
	`, document.artifactID, block); err != nil {
		t.Fatalf("write the block's two references: %v", err)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version write: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("the version write could not take the owner lock: %v", err)
	}
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"take the owed row", `select 1 from document_block_versions where artifact_id = $1 for no key update`, []any{document.artifactID}},
		{"delete the reference", `delete from block_refs where artifact_id = $1 and block_id = 'only' and to_id = 'CORE-1'`, []any{document.artifactID}},
	} {
		if _, err := holder.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("the version write could not %s: %v", statement.what, err)
		}
	}
	if err := graphstore.Write(ctx, holder, nil, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: block, Kind: graphstore.LinkMentions, ToKind: "issue", ToID: "CORE-1",
		At: time.Now(), Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent, Asserted: false,
	}}); err != nil {
		t.Fatalf("the version write could not retract the mention it dropped: %v", err)
	}

	pid, answered := startBackfill(t, database)
	if early, done := storetest.WaitForQueuedBehind(t, holder, pid, answered); done {
		t.Fatalf("the backfill answered (report %#v, err %v) without waiting on the version write's locks", early.report, early.err)
	}
	waited := lockstep.WaitingStatement(t, database, pid)
	t.Logf("the backfill waits behind the version write at: %s", waited)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the version write: %v", err)
	}
	report := awaitBackfill(t, answered)

	current, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, block, []string{"mentions"})
	if err != nil {
		t.Fatalf("read the block's current mentions: %v", err)
	}
	mentioned := make([]string, 0, len(current))
	for _, tuple := range current {
		mentioned = append(mentioned, tuple.ToKind+":"+tuple.ToID)
	}
	if !slices.Equal(mentioned, []string{"issue:CORE-2"}) {
		t.Errorf("the block's current mentions are %v, want issue:CORE-2 alone: the mention of issue:CORE-1, whose row a version write deleted while the backfill waited, reads as current with no row behind it",
			mentioned)
	}
	var nodeKind, nodeAddress *string
	if err := database.Pool.QueryRow(ctx, `
		select node_kind, node_address from block_refs
		where artifact_id = $1::uuid and block_id = 'only' and to_id = 'CORE-2'
	`, document.artifactID).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the kept reference back: %v", err)
	}
	if nodeKind == nil || *nodeKind != refs.BlockNodeKind || nodeAddress == nil || *nodeAddress != block {
		t.Errorf("the kept reference names (%v, %v), want (%s, %s)", nodeKind, nodeAddress, refs.BlockNodeKind, block)
	}
	if done := reportedKind(t, report, "block_ref"); done.Rows != 1 || done.Tuples != 1 || !done.Complete {
		t.Errorf("the backfill reports %#v for block references, want 1 row, 1 tuple and the cutover complete", done)
	}
	if !strings.HasPrefix(strings.ToLower(waited), lockstep.OwnerLockStatement) {
		t.Errorf("the backfill waited behind the version write at %q, want the document's owner lock (%q)", waited, lockstep.OwnerLockStatement)
	}
}

func TestABackfilledBatchWaitsForItsBusyIssueWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(ctx context.Context, database *store.Store) (KindBackfill, error)
	}{
		{"of blocks", func(ctx context.Context, database *store.Store) (KindBackfill, error) {
			return backfillBlocks(ctx, database, refs.BlockIndexMarkingRule)
		}},
		{"of comments", backfillComments},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			facts.LetRowsDiffer(t, database.Pool)
			seedPreStoreDocument(t, database, "kept")
			if _, err := database.Pool.Exec(context.Background(), `
				insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', 'Written before the store existed.')
			`); err != nil {
				t.Fatalf("write the comment: %v", err)
			}
			var done KindBackfill
			storetest.RequireWaitWithoutConnection(t, database, store.IssueOwner("CORE-1"), "the backfill "+row.name, func(ctx context.Context) (err error) {
				done, err = row.run(ctx, database)
				return err
			})
			if done.Rows != 1 || !done.Complete {
				t.Errorf("after the wait the backfill %s wrote %d rows and is complete: %t; want 1 and true", row.name, done.Rows, done.Complete)
			}
		})
	}
}
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37

func TestTheBackfillStatesNoMentionAVersionDeletedWhileItWaited(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	document := seedPreStoreDocument(t, database, "only")
	block := document.refKey + "#only"
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the block before its references exist: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'only', $2, 'issue', 'CORE-1', 'mentions', 1),
		       ($1::uuid, 'only', $2, 'issue', 'CORE-2', 'mentions', 1)
	`, document.artifactID, block); err != nil {
		t.Fatalf("write the block's two references: %v", err)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version write: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("the version write could not take the owner lock: %v", err)
	}
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"take the owed row", `select 1 from document_block_versions where artifact_id = $1 for no key update`, []any{document.artifactID}},
		{"delete the reference", `delete from block_refs where artifact_id = $1 and block_id = 'only' and to_id = 'CORE-1'`, []any{document.artifactID}},
	} {
		if _, err := holder.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("the version write could not %s: %v", statement.what, err)
		}
	}
	if err := graphstore.Write(ctx, holder, nil, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: block, Kind: graphstore.LinkMentions, ToKind: "issue", ToID: "CORE-1",
		At: time.Now(), Who: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent, Asserted: false,
	}}); err != nil {
		t.Fatalf("the version write could not retract the mention it dropped: %v", err)
	}

	pid, answered := startBackfill(t, database)
	if early, done := storetest.WaitForQueuedBehind(t, holder, pid, answered); done {
		t.Fatalf("the backfill answered (report %#v, err %v) without waiting on the version write's locks", early.report, early.err)
	}
	waited := lockstep.WaitingStatement(t, database, pid)
	t.Logf("the backfill waits behind the version write at: %s", waited)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the version write: %v", err)
	}
	report := awaitBackfill(t, answered)

	current, err := graphstore.CurrentOut(ctx, database.Pool, refs.BlockNodeKind, block, []string{"mentions"})
	if err != nil {
		t.Fatalf("read the block's current mentions: %v", err)
	}
	mentioned := make([]string, 0, len(current))
	for _, tuple := range current {
		mentioned = append(mentioned, tuple.ToKind+":"+tuple.ToID)
	}
	if !slices.Equal(mentioned, []string{"issue:CORE-2"}) {
		t.Errorf("the block's current mentions are %v, want issue:CORE-2 alone: the mention of issue:CORE-1, whose row a version write deleted while the backfill waited, reads as current with no row behind it",
			mentioned)
	}
	var nodeKind, nodeAddress *string
	if err := database.Pool.QueryRow(ctx, `
		select node_kind, node_address from block_refs
		where artifact_id = $1::uuid and block_id = 'only' and to_id = 'CORE-2'
	`, document.artifactID).Scan(&nodeKind, &nodeAddress); err != nil {
		t.Fatalf("read the kept reference back: %v", err)
	}
	if nodeKind == nil || *nodeKind != refs.BlockNodeKind || nodeAddress == nil || *nodeAddress != block {
		t.Errorf("the kept reference names (%v, %v), want (%s, %s)", nodeKind, nodeAddress, refs.BlockNodeKind, block)
	}
	if done := reportedKind(t, report, "block_ref"); done.Rows != 1 || done.Tuples != 1 || !done.Complete {
		t.Errorf("the backfill reports %#v for block references, want 1 row, 1 tuple and the cutover complete", done)
	}
	if !strings.HasPrefix(strings.ToLower(waited), lockstep.OwnerLockStatement) {
		t.Errorf("the backfill waited behind the version write at %q, want the document's owner lock (%q)", waited, lockstep.OwnerLockStatement)
	}
}
=======
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
