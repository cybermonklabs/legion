package docs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/lockwaittest"
)

// deferredItems is a bullet list of more items than a write indexes in its own request: one
// block for the list and one for each item's paragraph, so it is deferredItems+1 blocks against
// the bound of deferBlockIndexBlocks.
const deferredItems = deferBlockIndexBlocks + 1

// deferredList's last item cites an issue, so the document leaves a refs row of its own: the
// rebuild below is held to writing those and marking work owed, which it can only be seen to
// do where there is a reference to rebuild.
func deferredList(items int) string {
	var body strings.Builder
	for item := 1; item < items; item++ {
		body.WriteString("- x\n")
	}
	body.WriteString("- The last item, which cites dispatch://CORE-2.\n")
	return body.String()
}

// writeDocumentThroughTheRequestPath writes one document the way a request writes it (api's
// storeArtifact): the document's node and then its row, dated with one time
// (graphstore.StatementTime), the text seeded in the writer's transaction, the version row, the
// version's references and blocks indexed from the rendering that transaction wrote, the version's
// event, and then what the node write and the block index stated, appended under that event.
func writeDocumentThroughTheRequestPath(t *testing.T, service *Service, database *store.Store, slug, markdown string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document write: %v", err)
	}
	defer tx.Rollback(ctx)
	alice := model.Actor{Kind: "user", ID: "alice"}
	refKey := graphstore.ArtifactRefKey("CORE-1", "CORE", "", slug)
	createdAt, err := graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, refKey)
	if err != nil {
		t.Fatalf("read the time of document %s: %v", slug, err)
	}
	documentNode := graphstore.PlanUncaused([]graphstore.Node{graphstore.ArtifactNode(refKey, "CORE", "", alice, createdAt)}, nil)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, documentNode)
		return nil
	}); err != nil {
		t.Fatalf("write the node of document %s: %v", slug, err)
	}
	var artifactID string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ('CORE-1', 'CORE', $1, $1 || '.md', 'doc', false, '{"kind":"user","id":"alice"}', $2)
		returning id::text
	`, slug, createdAt).Scan(&artifactID); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	stored, err := service.SeedText(joined, artifactID, markdown, alice)
	if err != nil {
		t.Fatalf("seed %s: %v", slug, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, stored.Markdown); err != nil {
		t.Fatalf("write version 1 of %s: %v", slug, err)
	}
	_, write, err := service.IndexDocumentReferences(joined, artifactID, 1, stored.Markdown)
	if err != nil {
		t.Fatalf("index the references of %s: %v", slug, err)
	}
	payload, err := json.Marshal(map[string]any{"artifact": map[string]any{"id": artifactID}})
	if err != nil {
		t.Fatalf("encode the created event's payload: %v", err)
	}
	event, err := documentEvent(ctx, tx, "artifact.created", payload)
	if err != nil {
		t.Fatalf("record the document's event: %v", err)
	}
	if err := causeInWritePhase(joined, tx, documentNode, event); err != nil {
		t.Fatalf("append what the document's node write stated: %v", err)
	}
	if err := causeInWritePhase(joined, tx, write, event); err != nil {
		t.Fatalf("append what the write's block index stated: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the document write: %v", err)
	}
	return artifactID
}

// causeInWritePhase queues the append of what written stated under event, the event that caused
// it, on the write phase of the ledger ctx joins tx to, after every write queued so far, as the
// routes queue it after their event (graphstore.QueueCaused). The node write it moves onto that
// event is queued there as well and runs only once the ledger commits, so an append run at once
// would run before the rows it settles exist. A transaction no ledger joins runs it at once
// (write).
func causeInWritePhase(ctx context.Context, tx pgx.Tx, written graphstore.Uncaused, event int64) error {
	return write(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, written, event)
		return nil
	})
}

// countRows is one count over the document's rows of a table keyed by artifact_id.
func countRows(t *testing.T, database *store.Store, table, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from `+table+` where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the rows of %s for %s: %v", table, artifactID, err)
	}
	return count
}

// countBlockNodes is how many nodes of the store belong to the document, by the ref_key every
// one of their addresses starts with.
func countBlockNodes(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_nodes n
		join artifacts a on a.id = $1::uuid
		where n.kind = $2 and n.id like a.ref_key || '#%'
	`, artifactID, refs.BlockNodeKind).Scan(&count); err != nil {
		t.Fatalf("count the block nodes of %s: %v", artifactID, err)
	}
	return count
}

// tableFingerprint is a table's rows as a reading that any write of one would change: how many
// there are and the transaction that last wrote each (xmin).
func tableFingerprint(t *testing.T, database *store.Store, table string) string {
	t.Helper()
	var fingerprint string
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*)::text || '|' || coalesce(string_agg(rows.xmin::text, ',' order by rows.xmin::text), '')
		 from `+table+` rows`).Scan(&fingerprint); err != nil {
		t.Fatalf("fingerprint %s: %v", table, err)
	}
	return fingerprint
}

// waitingStatement is the statement the one backend queued on a lock is running, which says
// where a pass is waiting. It is read through the holder's own connection, as every lock read
// of these tests is.
func waitingStatement(t *testing.T, holder pgx.Tx) string {
	t.Helper()
	var running string
	if err := holder.QueryRow(context.Background(), `
		select query from pg_stat_activity
		where datname = current_database() and `+lockwaittest.Waiting+` and pid <> pg_backend_pid()
		order by query_start limit 1
	`).Scan(&running); err != nil {
		t.Fatalf("read the statement a waiting pass is running: %v", err)
	}
	return running
}

// The two passes that write a block index are store writers: each writes the block's node, the
// tuples that node's rows are the projection of, and those rows themselves, in one transaction.
//
// The rule that tells a writer from a repair is the code-rule analyzer indexwriters
// (internal/lint/indexwriters): every pass of the source tree that writes a projected table or the
// store, by a statement of its own or through the store's writer, is named in its register
// (indexwriters.IndexPasses) with what it reads, and a pass the register does not name fails the
// vet step, named with the side of the projection it reads.
//
// A document of more blocks than a write indexes in its own request writes no block row at all,
// as it does today, and the block-index reconciliation then writes all three for it - proven by
// killing the tick's transaction and finding none of them. The tick takes the document's owner
// lock and then its owed row before it writes either, in that order. The item block pass writes
// no row of the store. The rebuild writes refs and marks work owed and writes no row of
// document_blocks, block_refs or comments.
func TestTheIndexPassesAreStoreWritersAndNoRepairExists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	document := writeDocumentThroughTheRequestPath(t, service, database, "heavy", deferredList(deferredItems))
	settle(t, database, document)

	// The request indexed its references and left its blocks owed, as it does today.
	if rows := countRows(t, database, "document_blocks", document); rows != 0 {
		t.Fatalf("the request wrote %d block rows, want none: the document is past the in-request bound", rows)
	}
	if stands := blockIndexAt(t, database, document); stands != nil {
		t.Fatalf("the request indexed the blocks at version %d, want them left owed", *stands)
	}
	if nodes := countBlockNodes(t, database, document); nodes != 0 {
		t.Fatalf("the request wrote %d block nodes, want none", nodes)
	}

	// Killing the tick's transaction leaves none of the three. The tick logs a document it
	// could not index and carries on, so what it answers is that it indexed none. The hook
	// records the document it killed, because a tick that never reached its write would leave
	// none of the three behind as well, and would prove nothing about the transaction.
	before := highestTuple(t, database)
	var killedDocuments []string
	service.afterBlockIndexWrite = func(artifactID string) error {
		killedDocuments = append(killedDocuments, artifactID)
		return errors.New("kill the tick's transaction")
	}
	killed, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
	if err != nil {
		t.Fatalf("the killed tick: %v", err)
	}
	service.afterBlockIndexWrite = nil
	if !slices.Equal(killedDocuments, []string{document}) {
		t.Fatalf("the kill hook fired for %v, want once for %s: a tick that never reached its write killed nothing",
			killedDocuments, document)
	}
	if killed.Documents != 0 {
		t.Fatalf("the killed tick indexed %d documents, want none", killed.Documents)
	}
	if rows := countRows(t, database, "document_blocks", document); rows != 0 {
		t.Errorf("the killed tick left %d block rows behind, want none", rows)
	}
	if nodes := countBlockNodes(t, database, document); nodes != 0 {
		t.Errorf("the killed tick left %d block nodes behind, want none", nodes)
	}
	if appended := tuplesSince(t, database, document, before); appended != 0 {
		t.Errorf("the killed tick left %d tuples behind, want none", appended)
	}

	// The tick that commits writes all three for that document in one transaction.
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 {
		t.Fatalf("the tick indexed %d documents, want the deferred one", tick.Documents)
	}
	blocks := countRows(t, database, "document_blocks", document)
	if blocks != deferredItems+1 {
		t.Fatalf("the tick wrote %d block rows of the %d-item list, want %d", blocks, deferredItems, deferredItems+1)
	}
	if nodes := countBlockNodes(t, database, document); nodes != blocks {
		t.Errorf("the tick wrote %d block nodes beside %d block rows, want one node a row", nodes, blocks)
	}
	if appended := tuplesSince(t, database, document, before); appended < blocks {
		t.Errorf("the tick appended %d tuples for %d blocks, want at least one a block", appended, blocks)
	}
	if parents := parentsNow(t, database, document); len(parents) != blocks {
		t.Errorf("the tick left %d blocks with a current parent, want all %d", len(parents), blocks)
	}

	requireTheTickLocksTheOwnerThenTheOwedRow(t, database, service)
	requireTheItemBlockPassWritesNoStoreRow(t, database, service)
	requireTheRebuildWritesRefsAndNoProjectedRow(t, database, document)
}

// requireTheTickLocksTheOwnerThenTheOwedRow holds each of the two locks the tick takes and reads
// where the tick stops: the document owner's advisory lock first, in its read phase, before it
// has read or written anything of the document's index (lockArtifactOwner), and the owed row
// next, which its write phase takes with the revision it writes (BlockIndexing's queueStand) and
// which it only reaches once the owner is free. The fence is decided under the owner, so a tick
// that could not take the owner leaves the document as it found it.
//
// Where the tick stops says which lock it waits for, not which it already holds, so each step
// also tries the other lock without waiting while the tick waits. Waiting at the owner, the tick
// must hold nothing yet, so the owed row is free to take; waiting at the owed row, it must hold
// the owner already, so the try is refused. A tick that took the two in the other order passes
// neither try.
func requireTheTickLocksTheOwnerThenTheOwedRow(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	ctx := context.Background()
	// Every document these steps create is issue CORE-1's.
	owner := store.IssueOwner("CORE-1")
	holdTheOwner := func(holder pgx.Tx, _ string) error { return store.LockOwner(ctx, holder, owner) }
	holdTheOwedRow := func(holder pgx.Tx, document string) error {
		_, err := holder.Exec(ctx, `select 1 from document_block_versions where artifact_id = $1 for no key update`, document)
		return err
	}
	tryTheOwedRow := func(probe pgx.Tx, document string) (bool, error) {
		_, err := probe.Exec(ctx, `select 1 from document_block_versions where artifact_id = $1 for no key update nowait`, document)
		var refused *pgconn.PgError
		if errors.As(err, &refused) && refused.Code == "55P03" {
			return false, nil
		}
		return err == nil, err
	}
	tryTheOwner := func(probe pgx.Tx, _ string) (bool, error) {
		taken, err := store.TryLockOwners(ctx, probe, owner)
		return len(taken) == 1, err
	}
	for _, step := range []struct {
		name, slug, wantStatement string
		hold                      func(holder pgx.Tx, document string) error
		// other is the lock the step does not hold, tried without waiting while the tick
		// waits, and otherHeld whether the tick must hold it by then.
		otherName string
		other     func(probe pgx.Tx, document string) (bool, error)
		otherHeld bool
	}{
		{
			name:          "the document owner's lock",
			slug:          "owner-locked",
			hold:          holdTheOwner,
			wantStatement: "as owner_lock",
			otherName:     "the document's owed row",
			other:         tryTheOwedRow,
			otherHeld:     false,
		},
		{
			name:          "the document's owed row",
			slug:          "owed-locked",
			hold:          holdTheOwedRow,
			wantStatement: "document_block_versions",
			otherName:     "the document owner's lock",
			other:         tryTheOwner,
			otherHeld:     true,
		},
	} {
		// A document of its own each step, since the tick indexes the one before it as soon as
		// that step lets it through, and an indexed document is owed nothing to wait for.
		document := createOwedDocument(t, database, service, "CORE-1", "", step.slug, "- one\n- two\n", "")
		settle(t, database, document)
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder of %s: %v", step.name, err)
		}
		// The holder is rolled back however the step ends: a wait below that fails the test leaves
		// the tick queued behind it otherwise. A rollback after the step's own is a no-op.
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		if err := step.hold(holder, document); err != nil {
			holder.Rollback(ctx)
			t.Fatalf("hold %s: %v", step.name, err)
		}
		ticked := make(chan struct{})
		go func() {
			if _, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{}); err != nil {
				t.Errorf("the tick waiting on %s: %v", step.name, err)
			}
			close(ticked)
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		if running := waitingStatement(t, holder); !strings.Contains(running, step.wantStatement) {
			t.Errorf("the tick waiting on %s is running %q, want the statement that takes it", step.name, running)
		}
		if rows := countRows(t, database, "document_blocks", document); rows != 0 {
			t.Errorf("the tick wrote %d block rows before it had taken %s, want none", rows, step.name)
		}
		requireTheOtherLock(t, database, document, step.name, step.otherName, step.other, step.otherHeld)
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release %s: %v", step.name, err)
		}
		<-ticked
		if rows := countRows(t, database, "document_blocks", document); rows == 0 {
			t.Errorf("the tick wrote no block row of %s once %s was free, so this step proves nothing",
				step.slug, step.name)
		}
	}
}

// requireTheOtherLock tries, on a transaction of its own and without waiting, the lock the step
// does not hold while the tick waits at the one it does. held says whether the tick must hold
// that lock by then: the try is refused exactly when it does. The try is rolled back at once, so
// a lock it took is never one the tick then waits for.
func requireTheOtherLock(t *testing.T, database *store.Store, document, waitingAt, otherName string,
	other func(probe pgx.Tx, document string) (bool, error), held bool) {
	t.Helper()
	ctx := context.Background()
	probe, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the try of %s: %v", otherName, err)
	}
	taken, tried := other(probe, document)
	if err := probe.Rollback(ctx); err != nil {
		t.Fatalf("end the try of %s: %v", otherName, err)
	}
	switch {
	case tried != nil:
		t.Fatalf("try %s while the tick waits at %s: %v", otherName, waitingAt, tried)
	case held && taken:
		t.Errorf("while the tick waited at %s, %s was free to take: the tick takes the owner's lock, then the owed row, so it holds %s by then",
			waitingAt, otherName, otherName)
	case !held && !taken:
		t.Errorf("while the tick waited at %s, %s was already held: the tick takes the owner's lock, then the owed row, so it holds nothing while it waits for the first",
			waitingAt, otherName)
	}
}

// requireTheItemBlockPassWritesNoStoreRow runs the item block pass (refs.IndexOwedItemBlocks,
// the tick's third batch) over a comment owed the index of its own blocks, and holds the pass to
// writing no row of graph_nodes and no row of graph_tuples: this child moves no body block of a
// comment, a message or an ask into the store. Every document is indexed first, so the tick
// that runs the pass has no document of its own to write, and a row of either table that moved
// is the pass's.
func requireTheItemBlockPassWritesNoStoreRow(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	ctx := context.Background()
	drainBlockIndex(t, service, "every document before the item block pass")
	// A comment of an older build: the row alone, which migration 0143's trigger leaves owed
	// a block index (comment_block_state.owed_at). Two paragraphs, one citing an issue, so the
	// pass has blocks and a block reference to write.
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', E'One.\n\nTwo cites dispatch://CORE-2.')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write the owed comment: %v", err)
	}
	nodes, tuples := tableFingerprint(t, database, "graph_nodes"), tableFingerprint(t, database, "graph_tuples")
	tick := reconcileBlockIndex(t, service, "")
	if tick.ItemBlocks != 1 || tick.Documents != 0 {
		t.Fatalf("the tick indexed the blocks of %d items and %d documents, want the owed comment's alone", tick.ItemBlocks, tick.Documents)
	}
	var blocks int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from comment_blocks where comment_id = $1::uuid`, comment).Scan(&blocks); err != nil {
		t.Fatalf("count the comment's blocks: %v", err)
	}
	if blocks != 2 {
		t.Fatalf("the item block pass wrote %d blocks of the two-paragraph comment, want 2: it ran over nothing", blocks)
	}
	// A fingerprint is the row count, then every row's xmin: the message prints the counts,
	// since a table of the store holds thousands of rows by now.
	rowsOf := func(fingerprint string) string { return strings.SplitN(fingerprint, "|", 2)[0] }
	if now := tableFingerprint(t, database, "graph_nodes"); now != nodes {
		t.Errorf("the item block pass wrote graph_nodes: it held %s rows and left %s, or rewrote one, want no row of the store written",
			rowsOf(nodes), rowsOf(now))
	}
	if now := tableFingerprint(t, database, "graph_tuples"); now != tuples {
		t.Errorf("the item block pass wrote graph_tuples: it held %s rows and left %s, or rewrote one, want no row of the store written",
			rowsOf(tuples), rowsOf(now))
	}
}

// requireTheRebuildWritesRefsAndNoProjectedRow holds refs.RebuildAll to what it is: a writer of
// refs that marks the work the block index owes. A row of document_blocks, block_refs or comments
// written by it would make it a repair of the projection, which is what this fails on.
//
// The refs it writes are read as its own: the request already wrote the document's refs, so a
// count after the rebuild would read those and pass a rebuild that wrote none. They are deleted
// first, and the rebuild must write the same references back from the document's text.
func requireTheRebuildWritesRefsAndNoProjectedRow(t *testing.T, database *store.Store, document string) {
	t.Helper()
	ctx := context.Background()
	written := documentRefs(t, database, document)
	if written == "" {
		t.Fatalf("the request wrote no refs row of %s, so the rebuild has nothing to be seen writing", document)
	}
	if _, err := database.Pool.Exec(ctx, `delete from refs where from_kind = 'artifact' and from_id = $1`, document); err != nil {
		t.Fatalf("delete the refs the request wrote of %s: %v", document, err)
	}
	projected := []string{"document_blocks", "block_refs", "comments"}
	before := map[string]string{}
	for _, table := range projected {
		before[table] = tableFingerprint(t, database, table)
	}
	report, err := refs.RebuildAll(ctx, database.Pool, testOrigins)
	if err != nil {
		t.Fatalf("rebuild every reference: %v", err)
	}
	if report.BlocksOwed == 0 {
		t.Errorf("the rebuild marked %d documents owed a block index, want the ones it holds", report.BlocksOwed)
	}
	if rebuilt := documentRefs(t, database, document); rebuilt != written {
		t.Errorf("the rebuild wrote the refs of %s as [%s], want the [%s] the request wrote and the test deleted before it ran",
			document, rebuilt, written)
	} else {
		t.Logf("the rebuild wrote the refs of %s back: [%s]", document, rebuilt)
	}
	if report.Edges == 0 {
		t.Errorf("the rebuild left %d references, want the ones it wrote", report.Edges)
	}
	for _, table := range projected {
		if now := tableFingerprint(t, database, table); now != before[table] {
			t.Errorf("the rebuild wrote %s: it read %s and left %s, want it to write refs and mark work owed alone",
				table, before[table], now)
		}
	}
}

// documentRefs is every refs row out of one document, by its far end, in one order.
func documentRefs(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(to_kind || ':' || to_id, ', ' order by to_kind, to_id), '')
		from refs where from_kind = 'artifact' and from_id = $1
	`, document).Scan(&held); err != nil {
		t.Fatalf("read the refs of %s: %v", document, err)
	}
	return held
}
