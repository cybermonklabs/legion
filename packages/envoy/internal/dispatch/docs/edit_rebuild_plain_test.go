//go:build !race

// This file holds the rebuild of an edit past the decode cap, which the race build does not
// compile. The rebuild runs only past maxUpdateItems, a constant 1 << 20 items, so the history
// these tests build cannot be smaller. The edit rebuild's refusals in the edit's own words stay
// under the detector in edit_rebuild_refusal_test.go, and the shared rebuild's concurrent paths in
// the parallel tests of upload_rebuild_test.go. docs_edit_rebuild_test, a plain build
// (BUILD.bazel), runs them at full size.

package docs

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	editKept   = "Kept paragraph."
	editBefore = "Editable paragraph."
	editAfter  = "Revised paragraph."
)

// An edit past the decode cap rebuilds only after every process can say no room is held. The
// rebuild keeps the edit, the retained paragraph's identity, the open comment's anchor and margin
// record, and every saved version. The replaced history's client is retired.
//
//nolint:paralleltest // it holds a history of a million items.
func TestAnEditPastTheDecodeCapRebuildsTheDocument(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	appendEditHistory(t, service, artifactID)

	ctx := context.Background()
	const commentID = "00000000-0000-4000-8000-000000000031"
	const comment = "Anchored comment"
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, editKept, nil); err != nil {
		t.Fatalf("mark the comment's anchor: %v", err)
	}
	anchor, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: commentID, Version: 1, Quote: editKept})
	if err != nil {
		t.Fatalf("encode the comment's anchor: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', $2, $3)
	`, commentID, comment, anchor); err != nil {
		t.Fatalf("create the anchored comment: %v", err)
	}
	if err := joinedProjectMark(service, artifactID, commentID, MarkRecord{Kind: "comment", By: "user:alice", Text: comment}, alice); err != nil {
		t.Fatalf("write the comment's margin record: %v", err)
	}
	before, err := service.storedTree(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	keptID := before.Children[0].Attrs.BlockID
	if _, held := keptID.Get(); !held {
		t.Fatal("the kept paragraph has no block id before the edit")
	}
	before = nil
	precondition := liveDocumentToken(t, service, artifactID)
	history := historyCountOf(t, service, artifactID)
	saved := savedVersionsOf(t, service, artifactID)

	leave := silentMember(t, service)
	_, err = applyEditPastDecodeCap(service, artifactID, precondition)
	leave()
	rebuildRefused(t, service, artifactID, "the edit beside a process that does not answer", err, roomUnanswered, editAfterAnswer, history)

	edit, err := applyEditPastDecodeCap(service, artifactID, precondition)
	if err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("edit past the decode cap: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}
	requireRebuiltEditHistory(t, service, artifactID, history, false, []crdt.ClientID{docstest.CapHistoryClient}, saved)

	loaded := loadDocument(t, NewPgVersioned(service.store), artifactID)
	after, err := treeOf(loaded.Doc)
	if err != nil {
		t.Fatalf("read the rebuilt tree: %v", err)
	}
	text, err := pmdoc.Render(after)
	if err != nil || !strings.Contains(text, editAfter) || strings.Contains(text, editBefore) {
		t.Fatalf("the rebuilt document does not hold the replacement of %q with %q: %v", editBefore, editAfter, err)
	}
	if id := after.Children[0].Attrs.BlockID; id != keptID {
		t.Fatalf("the kept paragraph's block id is %v after the rebuild, want %v", id, keptID)
	}
	if !holdsMark(after.Children[0], MarkComment, commentID) {
		t.Fatal("the kept paragraph holds no anchor mark of the open comment")
	}
	record, ok := loaded.Doc.GetMap(marksMapName).Get(commentID)
	if fields, isMap := record.(map[string]any); !ok || !isMap || fields["text"] != comment {
		t.Fatalf("the rebuilt margin holds %#v for the comment, want its record", record)
	}
	if stored := loadCommentAnchor(t, service, commentID); stored.Orphaned || stored.MarkID != commentID || stored.Quote != editKept {
		t.Fatalf("the comment's anchor is %+v after the rebuild, want its mark over %q", stored, editKept)
	}
}

// A rebuild is refused wherever a room may be open and while another rebuild holds the document.
// Each refusal leaves the history unchanged. Once the last room is evicted, the same edit rebuilds.
//
//nolint:paralleltest // it holds a history of a million items.
func TestAnEditsRebuildRefusesWhereARoomMayBeOpen(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	appendEditHistory(t, service, artifactID)
	history := historyCountOf(t, service, artifactID)
	saved := savedVersionsOf(t, service, artifactID)
	refused := func(name, cause, next string) {
		t.Helper()
		_, err := applyEditPastDecodeCap(service, artifactID, nil)
		rebuildRefused(t, service, artifactID, name, err, cause, next, history)
	}

	gone := registerProcess(t, service.store, service.buildCommit)
	refused("a live process that is no member", roomUnanswered, editAfterAnswer)
	gone()
	gone = registerProcess(t, service.store, service.buildCommit+"-next")
	refused("a live process of another build", roomOtherBuild, editAfterDeploy)
	gone()
	leave := silentMember(t, service)
	refused("a member this process cannot hear", roomUnanswered, editAfterAnswer)
	leave()

	// A rebuild that starts before the fork read refuses the read itself. Start it after the
	// read to reach the edit rebuild's refusal instead.
	service.afterForkRead = onFirst(artifactID, func() { service.rebuilding.Store(artifactID, struct{}{}) })
	refused("another rebuild of the document", roomRebuilding, readThenEdit)
	service.rebuilding.Delete(artifactID)

	// A room can start loading here after the cold read. It holds the room even before it can
	// hand out the document.
	var let func()
	var loaded <-chan error
	service.afterForkRead = onFirst(artifactID, func() { let, loaded = holdRoomLoad(t, service, artifactID) })
	refused("a room loading here after the cold read", roomOpenHere, closeThenEdit)
	service.afterForkRead = nil
	let()
	if err := testwait.Receive(t, "the room's load to return once its hook was let go", loaded); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	if err := service.Evict(t.Context(), artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}

	edit, err := applyEditPastDecodeCap(service, artifactID, nil)
	if err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("edit with no room held: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}
	requireRebuiltEditHistory(t, service, artifactID, history, false, []crdt.ClientID{docstest.CapHistoryClient}, saved)
}

// The other process answers that a room still loading counts as held.
//
//nolint:paralleltest // it holds a history of a million items.
func TestAnEditsRebuildIsRefusedByARoomLoadingInAnotherProcess(t *testing.T) {
	pair := newSeededProcessPair(t, "Seed paragraph.\n")
	appendEditHistory(t, pair.taskA, pair.artifactID)
	pair.runRoomSync(t)
	history := historyCountOf(t, pair.taskA, pair.artifactID)

	let, loaded := holdRoomLoad(t, pair.taskB, pair.artifactID)
	_, err := applyEditPastDecodeCap(pair.taskA, pair.artifactID, nil)
	rebuildRefused(t, pair.taskA, pair.artifactID, "a room loading in another process", err, roomOpenElsewhere, closeThenEdit, history)
	let()
	if err := testwait.Receive(t, "task B's load to return once its hook was let go", loaded); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
}

// A process that hears other members waits for every answer. Silence past the wait refuses the
// edit because another process may hold its room.
//
//nolint:paralleltest // it holds a history of a million items.
func TestAnEditsRebuildIsRefusedByAMemberSilentPastTheWait(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	appendEditHistory(t, service, artifactID)
	runRoomSync(t, newRoomSync(service))
	history := historyCountOf(t, service, artifactID)
	silentMember(t, service)

	// The wait is timed from the moment the rebuild's own query arms its timer: the first room
	// query after the edit's read of the document is the rebuild's (holdRoomForRebuild). The
	// write's flush of other processes' rooms as it joins the document waits for the silent member
	// too, but before the read, and the edit's work on its million-item fork runs between the read
	// and the rebuild's query.
	var mu sync.Mutex
	var read bool
	var armed time.Time
	service.afterForkRead = onFirst(artifactID, func() {
		mu.Lock()
		defer mu.Unlock()
		read = true
	})
	service.roomQueries.waitEach = func() time.Duration {
		mu.Lock()
		defer mu.Unlock()
		if read && armed.IsZero() {
			armed = time.Now()
		}
		return roomQueryWait
	}
	_, err := applyEditPastDecodeCap(service, artifactID, nil)
	answered := time.Now()
	rebuildRefused(t, service, artifactID, "a member silent past the wait", err, roomUnanswered, editAfterAnswer, history)
	mu.Lock()
	defer mu.Unlock()
	if armed.IsZero() {
		t.Fatal("no room query was asked after the edit read the document, want the rebuild's query of the silent member")
	}
	if waited := answered.Sub(armed); waited < roomQueryWait {
		t.Fatalf("the rebuild answered %v after its query of the other processes started, want it to wait %v for the silent member's answer", waited, roomQueryWait)
	}
}

// An edit its route prepared (WithPrepared) asks the other processes whether they hold its room
// before its transaction begins: while it waits out a member that does not answer, no transaction
// holds the document's lock, which every other process's append of the document waits on. Its
// rebuild is then refused, as a member silent past the wait refuses it. Once that member has gone,
// the same prepared edit rebuilds the document.
func TestAPreparedEditsRebuildAsksTheOtherProcessesOutsideItsTransaction(t *testing.T) {
	// Not parallel: it holds a history of a million items.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.roomQueries.wait = roomQueryWait
	appendEditHistory(t, service, artifactID)
	runRoomSync(t, newRoomSync(service))
	history := historyCountOf(t, service, artifactID)
	leave := silentMember(t, service)
	asked := watchRoomQueries(t, service, artifactID)

	_, err := preparedEditPastDecodeCap(service, artifactID)
	rebuildRefused(t, service, artifactID, "a prepared edit beside a member silent past the wait", err, roomUnanswered, editAfterAnswer, history)
	requireAskedWithNoLockHeld(t, "the prepared edit", asked())

	leave()
	edit, err := preparedEditPastDecodeCap(service, artifactID)
	if err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("a prepared edit past the decode cap once every process answers: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}
	requireRebuiltEditHistory(t, service, artifactID, history, true, nil, nil)
}

// requireAskedWithNoLockHeld fails t unless the readings of watchRoomQueries hold one or more
// readings and none found a transaction holding the document's lock: what sent the queries (what)
// asked the other processes outside its transaction.
func requireAskedWithNoLockHeld(t *testing.T, what string, readings []bool) {
	t.Helper()
	if len(readings) == 0 {
		t.Fatalf("%s sent the other processes no query of whether they hold its room", what)
	}
	for _, held := range readings {
		if held {
			t.Fatalf("a transaction held the document's lock while %s waited for the other processes' answers (readings %v): it asked them inside its transaction", what, readings)
		}
	}
}

// applyEditPastDecodeCap applies, in one joined write, the edit every case here makes: it replaces
// the editable paragraph with more paragraphs than one earlier version of the history wrote, so
// the document's live state passes the decode cap whatever part of its margin the history left.
func applyEditPastDecodeCap(service *Service, artifactID string, precondition *model.EditPrecondition) (EditOutcome, error) {
	var outcome EditOutcome
	err := joinedWrite(service, func(ctx context.Context) (err error) {
		outcome, err = service.ApplyOps(ctx, artifactID, editPastDecodeCap(), model.Actor{Kind: "user", ID: "alice"}, precondition)
		return err
	})
	return outcome, err
}

// preparedEditPastDecodeCap is applyEditPastDecodeCap with the document prepared before the
// write's transaction begins (WithPrepared), as the edit route prepares it.
func preparedEditPastDecodeCap(service *Service, artifactID string) (EditOutcome, error) {
	var outcome EditOutcome
	err := service.WithPrepared(context.Background(), []string{artifactID}, func(ctx context.Context) error {
		return preparedWrite(ctx, service, func(ctx context.Context) (err error) {
			outcome, err = service.ApplyOps(ctx, artifactID, editPastDecodeCap(), model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
	})
	return outcome, err
}

func editPastDecodeCap() []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: editBefore, With: editAfter + "\n\n" + strings.Repeat("z\n\n", 8192)}}
}

// documentLockHeldStatement reads whether a backend other than the reader's holds room $1's
// advisory lock (lockDocumentRoom), read as roomQueryMembersStatement reads it.
const documentLockHeldStatement = `
	select exists (
		select 1 from pg_locks
		where locktype = 'advisory' and granted and objsubid = 1 and pid <> pg_backend_pid()
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = ((hashtext($1)::bigint >> 32) & 4294967295)::oid
		  and objid = (hashtext($1)::bigint & 4294967295)::oid)`

// watchRoomQueries listens on a connection of its own for the queries service sends the other
// processes of whether they hold room (roomQueryHolds), and at each one reads twice whether a
// transaction holds the room's lock: at once, and again half of roomQueryWait later, while the
// sender still waits for an answer that does not come. The func it returns stops it and answers
// every reading, in order.
func watchRoomQueries(t *testing.T, service *Service, room string) func() []bool {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := service.store.Pool.Dedicated(ctx, "dispatch-test-room-query-witness")
	if err != nil {
		cancel()
		t.Fatalf("connect the room query witness: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, "listen "+documentQueryChannel); err != nil {
		cancel()
		t.Fatalf("listen for room queries: %v", err)
	}
	ended := make(chan []bool, 1)
	go func() {
		var readings []bool
		defer func() { ended <- readings }()
		for {
			notification, err := conn.WaitForNotification(ctx)
			if err != nil {
				return
			}
			var query roomQuery
			if json.Unmarshal([]byte(notification.Payload), &query) != nil || query.Room != room || query.Kind != roomQueryHolds {
				continue
			}
			for reading := range 2 {
				if reading > 0 {
					timer := time.NewTimer(roomQueryWait / 2)
					select {
					case <-timer.C:
					case <-ctx.Done():
						timer.Stop()
						return
					}
				}
				var held bool
				if err := conn.QueryRow(ctx, documentLockHeldStatement, room).Scan(&held); err != nil {
					return
				}
				readings = append(readings, held)
			}
		}
	}()
	var once sync.Once
	var readings []bool
	stop := func() []bool {
		once.Do(func() {
			cancel()
			readings = testwait.Receive(t, "the room query witness to stop", ended)
		})
		return readings
	}
	testcleanup.Add(t, func() { stop() })
	return stop
}

// requireRebuiltEditHistory fails unless an edit rebuilt artifactID: ahead of it where its route
// prepared it (requireRebuiltAhead) and in its own transaction otherwise
// (requireRebuiltInItsTransaction), with every client of replaced retired and, where saved is
// given, the saved versions as they were.
func requireRebuiltEditHistory(t *testing.T, service *Service, artifactID string, history historyCount, prepared bool,
	replaced []crdt.ClientID, saved map[int]string) {
	t.Helper()
	if prepared {
		requireRebuiltAhead(t, service, artifactID, history, "the edit")
	} else {
		requireRebuiltInItsTransaction(t, service, artifactID, history, "the edit")
	}
	retired, err := readRetiredClients(t.Context(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's retired clients: %v", err)
	}
	for _, client := range replaced {
		if _, listed := retired[client]; !listed {
			t.Fatalf("the document's retired clients are %v, want every client of the replaced history %v", retired, replaced)
		}
	}
	if now := savedVersionsOf(t, service, artifactID); saved != nil && !maps.Equal(now, saved) {
		t.Fatalf("the rebuild left the saved versions %v, want them as they were, %v", now, saved)
	}
}

// An edit past the decode cap, as its route prepares it, supersedes the history it replaces and
// deletes none of it in a transaction: once the edit has committed, every replaced row stands
// below the document's floor, and the document's load and a replay of its stored rows read the
// rebuilt seed and the edit alone. The deleter then deletes the superseded rows in batches, each
// its own transaction. A batch that does not commit deletes nothing, and the next pass deletes the
// rest, but never the seed or a row a later edit appended. Readers see the rebuilt document
// between each of those steps.
func TestAnEditsRebuildLeavesTheReplacedHistoryToBatchesAfterItsCommit(t *testing.T) {
	// Not parallel: it holds a history of a million items.
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.holdSupersededDeletes = true
	service.supersededBatchBytes = 1
	ctx := context.Background()
	resume := service.compactions.pause(ctx)
	defer resume()
	appendEditHistory(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	const commentID = "00000000-0000-4000-8000-000000000032"
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: commentID, By: alice}, editKept, nil); err != nil {
		t.Fatalf("mark the comment's anchor: %v", err)
	}
	replaced := historyRowsWhere(t, service, `artifact_id = $1`, artifactID)
	if replaced.rows < 2 {
		t.Fatalf("the history before the edit is %+v, want two rows or more, so the deleter takes it in more than one batch", replaced)
	}
	history := historyCountOf(t, service, artifactID)

	if edit, err := preparedEditPastDecodeCap(service, artifactID); err != nil || !edit.Changed {
		t.Fatalf("edit past the decode cap: changed %t, error %v; want the edit applied", edit.Changed, err)
	}
	requireRebuiltEditHistory(t, service, artifactID, history, true, nil, nil)
	seed := history.head + 1
	if superseded := historyRowsWhere(t, service, `artifact_id = $1 and version < $2`, artifactID, seed); superseded != replaced {
		t.Fatalf("after the edit committed, %+v stands below the floor, want the replaced history's %+v: the edit deleted the history it replaced inside its transaction", superseded, replaced)
	}
	requireReadsTheRebuiltDocument(t, service, artifactID, "between the edit's commit and the deletion", seed, seed+1)
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: editKept, With: "Kept again."}}, alice, nil)
		return err
	}); err != nil {
		t.Fatalf("edit the rebuilt document: %v", err)
	}
	requireReadsTheRebuiltDocument(t, service, artifactID, "beside a later edit's row", seed, seed+1, seed+2)

	pool, err := service.store.Pool.Compaction()
	if err != nil {
		t.Fatalf("take the compaction pool: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the batch that does not commit: %v", err)
	}
	var rows, bytes int64
	if err := tx.QueryRow(ctx, deleteSupersededBatchStatement, artifactID, seed, int64(1), supersededHistoryBatchRows).Scan(&rows, &bytes); err != nil || rows != 1 {
		t.Fatalf("a batch of one byte's bound deleted %d rows (%v), want one row", rows, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the batch that does not commit: %v", err)
	}
	if superseded := historyRowsWhere(t, service, `artifact_id = $1 and version < $2`, artifactID, seed); superseded != replaced {
		t.Fatalf("after a batch that did not commit, %+v stands below the floor, want all of %+v", superseded, replaced)
	}
	if rows, bytes, err = deleteSupersededBatch(ctx, pool, artifactID, seed, 1); err != nil || rows != 1 {
		t.Fatalf("one batch of one byte's bound deleted %d rows (%v), want one row, which passes the bound alone", rows, err)
	}
	requireReadsTheRebuiltDocument(t, service, artifactID, "between two batches of the deletion", seed, seed+1, seed+2)
	left, leftBytes, err := service.deleteSupersededHistory(ctx)
	if err != nil || left != replaced.rows-1 || leftBytes+bytes != replaced.bytes {
		t.Fatalf("the resumed deletion deleted %d rows of %d bytes (%v), want the %d rows of %d bytes the first batch left", left, leftBytes, err, replaced.rows-1, replaced.bytes-bytes)
	}
	if superseded := historyRowsWhere(t, service, `artifact_id = $1 and version < $2`, artifactID, seed); superseded.rows != 0 {
		t.Fatalf("after the resumed deletion %+v stands below the floor, want none", superseded)
	}
	if after := historyRowsWhere(t, service, `artifact_id = $1`, artifactID); after.rows != 3 {
		t.Fatalf("after the deletion the document stores %+v, want the seed, the edit's row and the later edit's row alone", after)
	}
	requireReadsTheRebuiltDocument(t, service, artifactID, "after the deletion", seed, seed+1, seed+2)
}

// rebuildAheadBound is how long TestARebuildAheadFinishesWhileAWriterAppendsThroughout lets the
// rebuild ahead of a write run beside a writer that never pauses: far more than the load, encode
// and commit of its document take alone, so only a rebuild that the writer's appends hold off,
// or that a moved head refuses, passes it.
const rebuildAheadBound = 10 * time.Second

// A rebuild ahead of a write (rebuildAhead) holds the document's room lock at session level from
// its read of the stored history through its transaction's commit, so a writer that appends
// without a pause the whole time waits at its own hold of that lock, moves no head between the
// rebuild's read and its write, and the rebuild commits within its bound; the writer's appends go
// on above the floor once it has. No append racing the rebuild is lost: each one stands in the
// rebuilt document, in the seed where it landed before the rebuild's read and above the floor
// where it landed after its commit, and none takes the seed's version.
func TestARebuildAheadFinishesWhileAWriterAppendsThroughout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.holdSupersededDeletes = true
	versioned := NewPgVersioned(service.store)
	tree, err := pmdoc.Parse(strings.Repeat("A paragraph the rebuild loads, decodes and encodes again.\n\n", 2000))
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	document := crdt.New(forkOptions(crdt.NewClientID())...)
	fragment := document.GetXmlFragment(fragmentName)
	if err := document.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, fragment, tree)
	}); err != nil {
		t.Fatalf("write the document: %v", err)
	}
	if _, err := versioned.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(document, nil)); err != nil {
		t.Fatalf("store the document: %v", err)
	}
	var appended atomic.Int64
	var versions []persistence.Version
	stop := make(chan struct{})
	written := make(chan error, 1)
	go func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				written <- nil
				return
			default:
			}
			// A fresh client each time, under a margin key of its own, which a seed carries, so each
			// append depends on no item the seed leaves out.
			writer := crdt.New(forkOptions(crdt.NewClientID())...)
			margin := writer.GetMap(marksMapName)
			writer.Transact(func(txn *crdt.Transaction) { margin.Set(txn, "liveness-"+strconv.Itoa(i), "x") })
			version, err := versioned.AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(writer, nil))
			if err != nil {
				written <- err
				return
			}
			versions = append(versions, version)
			appended.Add(1)
		}
	}()
	testwait.Until(t, "the writer to append", func() (int64, bool) {
		n := appended.Load()
		return n, n >= 5
	})
	before := appended.Load()
	began := time.Now()
	// Bounded, so a rebuild that waits for a lock or a connection its own process holds fails
	// below with the wait's error rather than stalling the test binary until its timeout.
	bounded, cancel := context.WithTimeout(ctx, rebuildAheadBound)
	cause, rebuilt, err := service.rebuildAhead(bounded, artifactID)
	cancel()
	held := time.Since(began)
	testwait.Until(t, "the writer to append after the rebuild", func() (int64, bool) {
		n := appended.Load()
		return n, n >= before+5
	})
	close(stop)
	if err != nil || cause != "" || rebuilt == nil || held > rebuildAheadBound {
		t.Fatalf("the rebuild ahead beside a writer appending throughout answered cause %q, report %+v and error %v after %s, want it committed within %s", cause, rebuilt, err, held, rebuildAheadBound)
	}
	if err := <-written; err != nil {
		t.Fatalf("the writer's append failed: %v", err)
	}
	t.Logf("the rebuild ahead held the room lock for %s while the writer appended %d rows in all", held, appended.Load())
	if after := historyCountOf(t, service, artifactID); after.head <= rebuilt.Head || after.rows < 2 {
		t.Fatalf("after the rebuild the history read above its floor is %+v, want the seed at %d and the writer's later appends after it", after, rebuilt.Head)
	}
	margin := loadDocument(t, versioned, artifactID).Doc.GetMap(marksMapName)
	for i, version := range versions {
		if _, held := margin.Get("liveness-" + strconv.Itoa(i)); !held || int64(version) == rebuilt.Head {
			t.Fatalf("the writer's append %d stored at version %d is held %t by the rebuilt document, whose seed stands at %d: want every append racing the rebuild held, in the seed or above the floor", i, version, held, rebuilt.Head)
		}
	}
}

// requireReadsTheRebuiltDocument fails t unless the document's load holds the edit that rebuilt it
// and none of the text it replaced, at the last of versions, and a replay of its stored rows reads
// versions alone, in order.
func requireReadsTheRebuiltDocument(t *testing.T, service *Service, artifactID, when string, versions ...int64) {
	t.Helper()
	loaded := loadDocument(t, NewPgVersioned(service.store), artifactID)
	if text := docMarkdown(loaded.Doc); !strings.Contains(text, editAfter) || strings.Contains(text, editBefore) || loaded.Stamp.Version != versions[len(versions)-1] {
		t.Fatalf("%s the document loads at version %d holding %q %t and %q %t, want version %d with the edit and without the replaced text", when, loaded.Stamp.Version, editAfter, strings.Contains(text, editAfter), editBefore, strings.Contains(text, editBefore), versions[len(versions)-1])
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the replay: %v", err)
	}
	defer tx.Rollback(ctx)
	var replayed []int64
	if err := replayStoredRange(ctx, tx, artifactID, 0, versions[len(versions)-1], nil, func(version int64, _, _ []byte) error {
		replayed = append(replayed, version)
		return nil
	}); err != nil {
		t.Fatalf("%s replay the document's stored rows: %v", when, err)
	}
	if !slices.Equal(replayed, versions) {
		t.Fatalf("%s a replay of the document's stored rows reads versions %v, want %v alone", when, replayed, versions)
	}
}

// Cache only the encoded update so the four serial tests do not build the million-item history
// four times or keep the writer's decoded document alive between tests.
var editHistory struct {
	once   sync.Once
	stored []byte
}

func appendEditHistory(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editHistory.once.Do(func() {
		editHistory.stored = docstest.HistoryBelowDecodeCap(t, editKept+"\n\n"+editBefore, maxUpdateItems)
	})
	if editHistory.stored == nil {
		t.Fatal("building the shared edit history failed")
	}
	appendUpdates(t, NewPgVersioned(service.store), artifactID, editHistory.stored)
}
