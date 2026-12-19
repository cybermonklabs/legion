package docs

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A room's batch holds the document's advisory lock in its own transaction, which Postgres gives
// back at the commit, so the next holder of that lock takes it while the batch is still recording
// what it stored. The batch holds two things across that window: the room's state, from before
// the commit until it has marked its run stored, and the run's versions, in flight on the room's
// cursor until the commit has answered (appendRoomTx). The tests here hold that window open and
// drive the writers that meet it.

// heldBatchWindow holds one batch of a room in the two moments a test of a commit's window needs:
//
//   - measured, once that batch has read its run off the room's queue and before it takes the
//     room's state (beforeFlushMeasure): it holds the document's advisory lock and nothing of the
//     room, so a test can make another edit in the room and start a writer that queues on that
//     lock, as a writer of production does;
//   - committed, once that batch has committed and before its run lands on the room's cursor
//     (afterAppendCommit): it holds the room's state and its run stands in flight, so the writer
//     that took the document's lock at the commit waits there (roomCursor.resolved).
//
// Each hook holds the first batch of the room alone, so what the room stores afterwards runs
// through. Both releases are registered as cleanups, before the service's own, which cannot shut
// down while an append is held in either.
type heldBatchWindow struct {
	measured  chan struct{}
	committed chan persistence.Version

	releaseMeasure func()
	releaseCommit  func()
}

func holdBatchWindow(t *testing.T, service *Service, room string) *heldBatchWindow {
	t.Helper()
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which holds no window around a batch's commit", service.persistence)
	}
	held := &heldBatchWindow{measured: make(chan struct{}), committed: make(chan persistence.Version, 8)}
	measure, commit := make(chan struct{}), make(chan struct{})
	var closedMeasure, closedCommit sync.Once
	held.releaseMeasure = func() { closedMeasure.Do(func() { close(measure) }) }
	held.releaseCommit = func() { closedCommit.Do(func() { close(commit) }) }
	testcleanup.Add(t, held.releaseMeasure)
	testcleanup.Add(t, held.releaseCommit)
	var atMeasure, atCommit sync.Once
	service.beforeFlushMeasure = func(name string) {
		first := false
		if name == room {
			atMeasure.Do(func() { first = true })
		}
		if !first {
			return
		}
		close(held.measured)
		<-measure
	}
	appends.afterAppendCommit = func(name string, version persistence.Version) {
		first := false
		if name == room {
			atCommit.Do(func() { first = true })
		}
		if !first {
			return
		}
		held.committed <- version
		<-commit
	}
	return held
}

// residentCursor is the cursor of the instance resident for room, which the tests here read for
// the versions a batch has in flight and the callers waiting for them.
func residentCursor(t *testing.T, service *Service, room string) *roomCursor {
	t.Helper()
	live := service.srv.GetDoc(room)
	if live == nil {
		t.Fatal("no room is resident")
	}
	cursor := service.cursorOf(live)
	if cursor == nil {
		t.Fatal("the resident room lists no cursor")
	}
	return cursor
}

// waitForResolutionWaiters returns once want callers wait for the in-flight versions of room's
// cursor to land or drop (roomCursor.resolved), and fails at once with the waiting call's result
// if it returns first: such a call never met the window. Its one bound is the test binary's
// deadline less testwait's margin (testwait.Until).
func waitForResolutionWaiters(t *testing.T, service *Service, room string, want int, returned <-chan error) {
	t.Helper()
	cursor := residentCursor(t, service, room)
	testwait.Until(t, fmt.Sprintf("%d caller(s) to wait for the room's in-flight versions", want), func() (int, bool) {
		select {
		case err := <-returned:
			t.Fatalf("the operation returned (%v) before it waited for the room's in-flight versions", err)
		default:
		}
		waiting := cursor.resolutionWaiters()
		return waiting, waiting >= want
	})
}

// storedUpdateRows is how many rows of the document's history hold the update stored at version,
// which is one unless a second transaction stored the same bytes again.
func storedUpdateRows(t *testing.T, service *Service, artifactID string, version persistence.Version) int {
	t.Helper()
	ctx := context.Background()
	var update []byte
	if err := service.store.Pool.QueryRow(ctx,
		`select update from doc_updates where artifact_id = $1 and version = $2`, artifactID, int64(version)).Scan(&update); err != nil {
		t.Fatalf("read the update stored at version %d: %v", version, err)
	}
	var rows int
	if err := service.store.Pool.QueryRow(ctx,
		`select count(*) from doc_updates where artifact_id = $1 and update = $2`, artifactID, update).Scan(&rows); err != nil {
		t.Fatalf("count the rows holding the update stored at version %d: %v", version, err)
	}
	return rows
}

// inflightCredits is how many of the room's credits are still in flight, none once every append
// that took one has landed it.
func inflightCredits(t *testing.T, service *Service, room string) int {
	t.Helper()
	state := service.lockExistingState(room)
	if state == nil {
		return 0
	}
	defer service.unlockState(room, state)
	return len(state.inflight)
}

// A joined write takes the document's advisory lock the instant a room batch's commit drops it,
// which is while that batch is still recording what it stored. It waits there for the batch's
// versions to land, so it reads the room as standing at the head the commit wrote and forks the
// room rather than the stored document; then it waits for the room's state in its own flush, so
// it finds the batch's update marked stored and stores none of it again. Before the batch held
// either, the write read a cursor one version behind the head it read under the lock and forked
// the store, and its flush stored the batch's update a second time.
func TestAJoinedWriteRightAfterARoomBatchsCommitStoresEachUpdateOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	window := holdBatchWindow(t, service, artifactID)

	// The browser's keystroke. Its batch stops where the test holds it: under the document's
	// advisory lock, with its run read and the room's state free.
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"},
		appendBlocks(t, "Bob's paragraph.\n"))
	testwait.Receive(t, "the browser's batch to read its run", window.measured)

	// The write opens its live write while the room's state is free and queues on the document's
	// lock the batch holds, so it is that lock's next holder when the batch commits.
	var cold bool
	written := make(chan error, 1)
	go func() {
		written <- joinedWrite(service, func(ctx context.Context) error {
			if err := service.ProjectMark(ctx, artifactID, "mark-after-the-batch", MarkRecord{
				Kind: "comment", By: "user:carol", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
			}, model.Actor{Kind: "user", ID: "carol"}); err != nil {
				return err
			}
			write := joinedLiveWrite(ctx, artifactID)
			if write == nil {
				return fmt.Errorf("the transaction holds no live write of the document")
			}
			cold = write.cold
			return nil
		})
	}()
	waitForLockWait(t, context.Background(), service.store, "%pg_advisory_xact_lock%", written)
	window.releaseMeasure()
	stored := testwait.Receive(t, "the browser's batch to commit", window.committed)
	waitForResolutionWaiters(t, service, artifactID, 1, written)
	window.releaseCommit()

	if err := testwait.Receive(t, "the write right after the batch's commit to return", written); err != nil {
		t.Fatalf("a mark projected right after the batch's commit: %v", err)
	}
	if cold {
		t.Error("the write forked the stored document while its room held every update the store did")
	}
	if rows := storedUpdateRows(t, service, artifactID, stored); rows != 1 {
		t.Errorf("the browser's update is stored in %d rows, want 1: the write stored it again", rows)
	}
	waitForLandedAppends(t, service, artifactID)
	if credits := inflightCredits(t, service, artifactID); credits != 0 {
		t.Errorf("%d credit(s) are still in flight once the batch and the write landed, want none", credits)
	}
	if markdown := storedMarkdown(t, service.store, artifactID); !strings.Contains(markdown, "Bob's paragraph.") {
		t.Errorf("the stored document = %q, want it to hold the browser's paragraph", markdown)
	}
	if checked := assertStoredOrder(t, service, artifactID); checked.UpdatesChecked == 0 {
		t.Fatal("the check compared no update, so a clean result means nothing")
	}
	// The room stands at the head it and the write wrote, so its browsers keep writing.
	requireRoomStillWrites(t, service, artifactID, 2)
}

// heldCatchUpRead is a Queryer that holds the first read made through it - a catch-up's read of
// the stored rows past the room's cursor (readCatchUp), made once the catch-up has taken the
// cursor's committed run - until release is called.
type heldCatchUpRead struct {
	store.Queryer
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	closed  sync.Once
}

func (q *heldCatchUpRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.once.Do(func() {
		close(q.entered)
		<-q.release
	})
	return q.Queryer.Query(ctx, sql, args...)
}

func (q *heldCatchUpRead) releaseRead() {
	q.closed.Do(func() { close(q.release) })
}

// A catch-up of a room reads the committed run of its cursor, which names no version a writer
// has in flight, so between a live write's commit and its publish the catch-up applies the
// write's own stored row rather than skipping it. Applied, that row leaves the publish nothing
// to record: ygo calls no update observer for an update the room already holds, so the publish
// cancels the suppression slot it queued and broadcasts nothing, and the room's next browser
// update is stored. A publish that left its slot queued would hold the room's persistence worker
// at that update for good.
func TestACatchUpThatAppliesALiveWritesRowBeforeItsPublishLeavesTheRoomWriting(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	// The write parks at its publish through a test hook (ArmLiveWritePause), as the fork-read
	// cases hold one (newForkReadsRoom); a hook nothing arms changes nothing.
	service.hooks = newTestHooks()
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("no room is resident")
	}

	// The catch-up has taken the cursor's committed run and holds at its read of the store.
	read := &heldCatchUpRead{Queryer: service.store.Pool, entered: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(t, read.releaseRead)
	var outcome catchUpOutcome
	caught := make(chan error, 1)
	go func() {
		var err error
		outcome, err = service.catchUpRoom(context.Background(), read, artifactID, live)
		caught <- err
	}()
	testwait.Receive(t, "the catch-up to take the room's committed run", read.entered)

	// The write commits, which lands its version on the room's cursor, and parks before its
	// publish applies it to the room.
	if err := service.ArmLiveWritePause(artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause after the write's commit: %v", err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{
			{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
		}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
		written <- err
	}()
	if err := service.AwaitLiveWriteParked(testwait.Context(t), artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("wait for the write to park at its publish: %v", err)
	}

	// The catch-up reads the store the write committed into, and its snapshot of the cursor
	// names neither that row nor the version it stands at, so it applies it.
	read.releaseRead()
	if err := testwait.Receive(t, "the catch-up to apply the stored rows it read", caught); err != nil {
		t.Fatalf("catch the room up between the write's commit and its publish: %v", err)
	}
	if outcome != catchUpApplied {
		t.Fatalf("the catch-up answered %v, want catchUpApplied: it skipped the write's row, so nothing here is tested", outcome)
	}
	if markdown := liveMarkdownOf(t, service, artifactID); !strings.Contains(markdown, "Agent's paragraph.") {
		t.Fatalf("the room = %q after the catch-up, want it to hold the write's paragraph", markdown)
	}

	if released, err := service.ReleaseLiveWritePause(artifactID, PauseAfterCommit); err != nil || !released {
		t.Fatalf("release the write's publish = %v, %v; want it released", released, err)
	}
	if err := testwait.Receive(t, "the write to publish", written); err != nil {
		t.Fatalf("the write whose row the catch-up applied: %v", err)
	}

	state := service.lockState(artifactID)
	queued := service.suppressionQueued(artifactID)
	failed := state.failed
	service.unlockState(artifactID, state)
	if queued {
		t.Error("the publish left a suppression slot queued for a room that already held its update")
	}
	if failed != nil {
		t.Errorf("the room failed under the publish: %v", failed)
	}
	// The room keeps writing: its next browser update reaches the store.
	requireRoomStillWrites(t, service, artifactID, 1)
	if rows := storedUpdateRows(t, service, artifactID, persistence.Version(storedHead(t, service.store, artifactID))); rows != 1 {
		t.Errorf("the room's latest update is stored in %d rows, want 1", rows)
	}
}
