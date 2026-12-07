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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// orphanQueueIssue is the issue, of project ORPQ, the rows of the orphan queue write their
// documents on.
const orphanQueueIssue = "ORPQ-1"

// A delete from artifacts as the release before this one sends it, which states nothing, leaves
// the node this build wrote for the document live behind no row, and the trigger of migration
// 20261207024210 owes the orphan sweep its address: one row of document_nodes_owed, whether the
// removal appends its artifact.removed event or not. The sweep, run as the object pass runs it,
// reads that row, states the node gone and leaves the queue empty.
//
// Its control is the trigger's migration with no trigger: the removal then leaves the queue
// empty, so the sweep reads nothing and the node stays live behind no row.
func TestARemovalAsTheReleaseBeforeSendsItQueuesItsOrphanForTheSweep(t *testing.T) {
	for _, removal := range []struct {
		name  string
		event bool
	}{
		{name: "with its artifact.removed event", event: true},
		{name: "with no event", event: false},
	} {
		t.Run(removal.name, func(t *testing.T) {
			database := storetest.Open(t)
			ref := writeDocumentAndItsNode(t, database, "notes-md")
			if owed := owedOrphanAddresses(t, database); len(owed) != 0 {
				t.Fatalf("before any removal document_nodes_owed holds %q, want nothing: a create owes the sweep nothing", owed)
			}
			removeAsTheReleaseBeforeSendsIt(t, database, ref, removal.event)
			if owed := owedOrphanAddresses(t, database); !slices.Equal(owed, []string{ref}) {
				t.Errorf("after the removal document_nodes_owed holds %q, want one row, %s", owed, ref)
			}
			if swept := sweepAsThePassRunsIt(t, database); !slices.Equal(swept, []string{ref}) {
				t.Errorf("the sweep read %q as orphaned, want %s", swept, ref)
			}
			requireStatedGone(t, database, ref, "after the pass's sweep")
			if owed := owedOrphanAddresses(t, database); len(owed) != 0 {
				t.Errorf("after the pass's sweep document_nodes_owed holds %q, want nothing", owed)
			}
		})
	}
}

// An orphan that stands before the queue exists, left by a removal of the release before this one
// on a store migrated through the version before 20261207024210, which no trigger saw, is in the
// queue once 20261207024211 has run, and the sweep run as the object pass runs it states it gone.
// A document whose row stands and a node a removal of this build stated gone, beside it, are no
// orphans and are not queued.
//
// Its control is 20261207024211 enqueueing nothing: the queue is then empty, and the orphan stays
// live behind no row after the sweep.
func TestAnOrphanThatStoodBeforeTheQueueIsQueuedByTheQueuesSeed(t *testing.T) {
	ctx := context.Background()
	database := openBefore(t, orphanQueueVersion, "an orphan that stood before the orphan queue")
	kept := writeDocumentAndItsNode(t, database, "kept-md")
	orphan := writeDocumentAndItsNode(t, database, "orphan-md")
	removeAsTheReleaseBeforeSendsIt(t, database, orphan, true)
	gone := graphstore.ArtifactNode(orphanQueueIssue+"/gone-md", "ORPQ", "", model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC())
	gone.State = graphstore.StateGone
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{gone}, nil)
	}); err != nil {
		t.Fatalf("write the node of %s gone with no row, as this build's removal leaves it: %v", gone.ID, err)
	}
	if node, held, err := graphstore.ReadNode(ctx, database.Pool, graphstore.KindArtifact, orphan); err != nil || !held || node.State != graphstore.StateLive {
		t.Fatalf("before the queue's migrations the node of %s is %+v (held %t, %v), want it live behind no row", orphan, node, held, err)
	}

	if err := database.MigrateThrough(ctx, orphanQueueSeedVersion); err != nil {
		t.Fatalf("migrate through %d: %v", orphanQueueSeedVersion, err)
	}
	if owed := owedOrphanAddresses(t, database); !slices.Equal(owed, []string{orphan}) {
		t.Errorf("after %d document_nodes_owed holds %q, want the orphan that stood before it, %s, alone (not %s, whose row stands, nor %s, whose node is gone)",
			orphanQueueSeedVersion, owed, orphan, kept, gone.ID)
	}
	sweepAsThePassRunsIt(t, database)
	requireStatedGone(t, database, orphan, "after the pass's sweep")
	if node, held, err := graphstore.ReadNode(ctx, database.Pool, graphstore.KindArtifact, kept); err != nil || !held || node.State != graphstore.StateLive {
		t.Errorf("after the pass's sweep the node of %s, whose row stands, is %+v (held %t, %v), want it live", kept, node, held, err)
	}
	if owed := owedOrphanAddresses(t, database); len(owed) != 0 {
		t.Errorf("after the pass's sweep document_nodes_owed holds %q, want nothing", owed)
	}
}

// The release before this one makes a document again at an address the queue owes, whose node
// stands live, and then removes it: the removal owes the address again (the trigger's `do
// update`), and holds the queue row while its transaction stays open. The sweep's read, run
// meanwhile, reads the address as no orphan, since the row made again stands in its snapshot, and
// its delete of the queue row waits for the removal; once the removal commits, the delete finds the
// row owed again, at a later enqueued_at, and leaves it. So the queue still holds the address, and
// the next sweep states the node gone.
//
// Its control is the trigger's `do nothing` with the read's delete matching no enqueued_at: the
// read then deletes the row the removal left owing, without waiting for it, the queue loses the
// address, and the node stays live behind no row.
func TestTheOrphanSweepLosesNoAddressARemovalOwesAgainWhileItReads(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	ref := writeDocumentAndItsNode(t, database, "notes-md")
	removeAsTheReleaseBeforeSendsIt(t, database, ref, true)
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ORPQ-1', 'ORPQ', 'notes-md', 'Made again', 'doc', '{"kind":"user","id":"alice"}')
	`); err != nil {
		t.Fatalf("make the document %s again as the release before uploads it: %v", ref, err)
	}
	if owed := owedOrphanAddresses(t, database); !slices.Equal(owed, []string{ref}) {
		t.Fatalf("before the second removal document_nodes_owed holds %q, want %s, which the first removal owed", owed, ref)
	}

	removal := &lockstep.Hold{Name: "a removal of " + ref + " as the release before sends it, still open"}
	lockstep.Begin(t, database, removal)
	if _, err := removal.Tx.Exec(ctx, `select 1 from issues where key = $1 for no key update`, orphanQueueIssue); err != nil {
		t.Fatalf("lock the issue's row as the removal does: %v", err)
	}
	if _, err := removal.Tx.Exec(ctx, `delete from artifacts where ref_key = $1`, ref); err != nil {
		t.Fatalf("delete the row made again: %v", err)
	}

	sweeper := storetest.SingleConnection(t, database)
	var pid uint32
	if err := sweeper.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the sweep's backend: %v", err)
	}
	type sweepRead struct {
		orphaned []string
		err      error
	}
	read := make(chan sweepRead, 1)
	go func() {
		orphaned, err := OrphanedDocumentNodes(ctx, sweeper.Pool, orphanPlanLimit)
		read <- sweepRead{orphaned, err}
	}()
	answer, early := storetest.WaitForQueuedBehind(t, removal.Tx, pid, read)
	if early {
		t.Logf("the sweep's read answered %q (%v) without waiting on %s", answer.orphaned, answer.err, removal.Name)
	} else {
		t.Logf("the sweep's read waits behind %s at %q", removal.Name, lockstep.WaitingStatement(t, database, pid))
	}
	if err := removal.Tx.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
	removal.Release()
	if !early {
		answer = testwait.Receive(t, "the sweep's read once the removal committed", read)
	}
	if answer.err != nil {
		t.Fatalf("read the orphaned document nodes: %v", answer.err)
	}
	if owed := owedOrphanAddresses(t, database); !slices.Equal(owed, []string{ref}) {
		t.Errorf("after the read and the removal document_nodes_owed holds %q, want %s, which the removal owed again while the read ran", owed, ref)
	}
	sweepAsThePassRunsIt(t, database)
	requireStatedGone(t, database, ref, "after the next sweep")
}

// The two migrations of the orphan queue: the table with its trigger on artifacts, and the seed of
// the orphans that stand before it.
const (
	orphanQueueVersion     = 20261207024210
	orphanQueueSeedVersion = 20261207024211
)

// writeDocumentAndItsNode writes project ORPQ and issue ORPQ-1 with its node where the store holds
// neither yet, and a document of the issue at ORPQ-1/<slug> with its node, as this build's create
// writes them: the node, then the row at its address. It answers the document's address.
func writeDocumentAndItsNode(t *testing.T, database *store.Store, slug string) string {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	ref := orphanQueueIssue + "/" + slug
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('ORPQ', 'Orphan queue', 'alice') on conflict do nothing
		`); err != nil {
			return err
		}
		var issued bool
		if err := tx.QueryRow(ctx, `
			with issued as (
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('ORPQ-1', 'ORPQ', 1, 'One', '{"kind":"user","id":"alice"}', 'U') on conflict do nothing
				returning key
			)
			select exists (select 1 from issued)
		`).Scan(&issued); err != nil {
			return err
		}
		var nodes []graphstore.Node
		if issued {
			nodes = append(nodes, graphstore.IssueNode(orphanQueueIssue, "ORPQ", alice, time.Now().UTC()))
		}
		nodes = append(nodes, graphstore.ArtifactNode(ref, "ORPQ", "", alice, time.Now().UTC()))
		if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('ORPQ-1', 'ORPQ', $1, $1, 'doc', '{"kind":"user","id":"alice"}')
		`, slug)
		return err
	}); err != nil {
		t.Fatalf("write the document %s with its node: %v", ref, err)
	}
	return ref
}

// removeAsTheReleaseBeforeSendsIt removes the document at ref as the release before this one
// removes it (docs' removeAsThePreviousRelease, api's removeAsTheReleaseBefore): the issue's row
// first, then the document's row goes, with an artifact.removed event naming it where event is
// set, and nothing states its node gone.
func removeAsTheReleaseBeforeSendsIt(t *testing.T, database *store.Store, ref string, event bool) {
	t.Helper()
	ctx := context.Background()
	issue, _, _ := strings.Cut(ref, "/")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select 1 from issues where key = $1 for no key update`, issue); err != nil {
			return err
		}
		var artifact []byte
		if err := tx.QueryRow(ctx, `
			delete from artifacts where ref_key = $1
			returning jsonb_build_object('id', id::text, 'issue_key', issue_key, 'slug', slug, 'ref_key', ref_key)
		`, ref).Scan(&artifact); err != nil {
			return err
		}
		if !event {
			return nil
		}
		_, err := tx.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $1::text, coalesce(max(seq), 0) + 1, 'artifact.removed', '{"kind":"user","id":"alice"}',
			       jsonb_build_object('artifact', $2::jsonb), false
			from events where issue_key = $1::text
		`, issue, artifact)
		return err
	}); err != nil {
		t.Fatalf("remove %s as the release before does: %v", ref, err)
	}
}

// owedOrphanAddresses is every address document_nodes_owed holds, in address order.
func owedOrphanAddresses(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select ref_key from document_nodes_owed order by ref_key`)
	if err != nil {
		t.Fatalf("read document_nodes_owed: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read document_nodes_owed: %v", err)
	}
	return owed
}

// sweepAsThePassRunsIt runs the orphan sweep as the block-index tick's object pass runs it (docs'
// writeObjectNodesAnotherBuildWrote): one read of the orphans among at most orphanPlanLimit queued
// addresses (OrphanedDocumentNodes), then StateOrphanedGone on each address it answers, a node the
// call leaves logged with its reason. It answers the addresses the read answered.
func sweepAsThePassRunsIt(t *testing.T, database *store.Store) []string {
	t.Helper()
	ctx := context.Background()
	orphaned, err := OrphanedDocumentNodes(ctx, database.Pool, orphanPlanLimit)
	if err != nil {
		t.Fatalf("read the orphaned document nodes: %v", err)
	}
	for _, ref := range orphaned {
		switch err := StateOrphanedGone(ctx, database, ref); {
		case errors.Is(err, ErrNotOrphaned):
			t.Logf("the sweep left %s: %v", ref, err)
		case err != nil:
			t.Fatalf("state the orphaned node of %s gone: %v", ref, err)
		}
	}
	return orphaned
}

// requireStatedGone fails the test unless the store holds the document node at ref gone.
func requireStatedGone(t *testing.T, database *store.Store, ref, when string) {
	t.Helper()
	node, held, err := graphstore.ReadNode(context.Background(), database.Pool, graphstore.KindArtifact, ref)
	switch {
	case err != nil:
		t.Fatalf("read the node of %s: %v", ref, err)
	case !held:
		t.Errorf("%s the store holds no node of %s, want it gone", when, ref)
	case node.State != graphstore.StateGone:
		t.Errorf("%s the node of %s is %s behind no row, want it gone; document_nodes_owed holds %q",
			when, ref, node.State, owedOrphanAddresses(t, database))
	}
}
