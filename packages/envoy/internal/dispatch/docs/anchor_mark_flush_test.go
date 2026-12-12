package docs

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A comment anchored to a mark the document already holds (api/anchors.go, resolveAnchor's
// mark_id branch, and comment_create.go behind it) writes nothing into the document's tree. In
// one transaction it verifies the mark, joins the document's write, pins the version its anchor
// names and writes the comment's margin record - VerifyMark, JoinWrite, SnapshotVersion,
// ProjectMark, in that order.
//
// The join is after VerifyMark because that call waits for a mark whose append may still be in
// flight and re-reads the document on each of the room's updates (marks.go): a write joined
// before it would have the first of those reads take and freeze the fork under the document's
// advisory lock (readFork, headUnderDocumentLock), and the wait would re-read one frozen tree
// while holding the lock the awaited append waits on.
//
// The join is before SnapshotVersion because that is the first call that takes the lock, and
// the join is what has every other process store its room of the document (flushOtherRooms):
// with the version's capture first, the transaction's first join - the margin record's own -
// asks for that flush while holding the lock every other process's append waits on, so the
// flush is skipped and the other process's room is never stored (roomQueries.ask). That order
// is driven here too (joinAfterTheVersion), so this file fails if production's ever goes back
// to it.
//
// The tests run with a second envoy-dispatch process on the same database (processPair), open
// issue and closed, and hold the other process's append at a gate, so the flush is answered only
// once that append is durable.

// joinPoint is where a mark_id anchor's transaction joins the document's live write.
type joinPoint int

const (
	// joinBeforeTheVersion is production's order: the join between VerifyMark and
	// SnapshotVersion (api/anchors.go, resolveAnchor's mark_id branch).
	joinBeforeTheVersion joinPoint = iota
	// joinAfterTheVersion is the order without that call, the one the lock order refuses: the
	// version's capture takes the advisory lock with no write joined, and the transaction's
	// first join is the margin record's own, made under it.
	joinAfterTheVersion
)

// anchorToAMark is what a mark_id anchor runs in the request's one transaction (api/anchors.go,
// resolveAnchor's mark_id branch; comment_create.go, the margin record after the comment's row):
// the mark, the document's live write where join says, the version the anchor pins, and the
// comment's margin record, all under WithCommentMarks.
func anchorToAMark(ctx context.Context, service *Service, artifactID, markID string, actor model.Actor, join joinPoint) (Anchored, VersionResult, error) {
	var anchored Anchored
	var snapshot VersionResult
	err := joinedWriteOn(ctx, service, func(ctx context.Context) (err error) {
		ctx = WithCommentMarks(ctx)
		if anchored, err = service.VerifyMark(ctx, artifactID, MarkComment, markID); err != nil {
			return err
		}
		if join == joinBeforeTheVersion {
			if err := service.JoinWrite(ctx, artifactID); err != nil {
				return err
			}
		}
		if snapshot, err = service.SnapshotVersion(ctx, artifactID, actor); err != nil {
			return err
		}
		return service.ProjectMark(ctx, artifactID, markID, MarkRecord{
			Kind:      "comment",
			By:        ActorRef(actor),
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
			Text:      "About this.",
		}, actor)
	})
	return anchored, snapshot, err
}

// skippedFlush is what roomQueries.ask logs for a flush asked while the asking transaction holds
// the document's advisory lock - the mistake in this package's lock order the anchor's join
// keeps the mark_id branch out of.
const skippedFlush = "the flush is skipped"

// markedPair is the pair the tests below anchor on: the lost-edit document with a comment mark on
// its first paragraph, written while no other room held the document, both processes' room sync
// running, and task B's room resident and holding that mark. Task A holds no room. Both processes
// write their lines to logger and run on pairClock, nil for the real clock
// (newSeededProcessPairOnClock). Each process's listener hub runs on a held clock that nothing
// moves (runRoomSyncOnClock, clocktest.Held), so its idle wait, its ping bound, its LISTEN bound
// and its backoff never fire: a correct run needs none of them, and a LISTEN that Postgres never
// answers fails by name at the shared give-up.
func markedPair(t *testing.T, markID string, logger *slog.Logger, pairClock clock.Clock) processPair {
	t.Helper()
	pair := newSeededProcessPairOnClock(t, lostEditDocument, logger, pairClock)
	if _, err := commentAnchor(pair.taskA, pair.artifactID, markID, "Alpha", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the mark the later comment anchors to: %v", err)
	}
	pair.runRoomSyncOnClock(t, clocktest.Held())
	if err := pair.taskB.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
	return pair
}

// rereadMark verifies markID on task A again on ctx, under WithCommentMarks, in its own joined
// write.
func rereadMark(ctx context.Context, pair processPair, markID string) error {
	return joinedWriteOn(ctx, pair.taskA, func(ctx context.Context) error {
		_, err := pair.taskA.VerifyMark(WithCommentMarks(ctx), pair.artifactID, MarkComment, markID)
		return err
	})
}

// On an open issue the anchor waits for the other process's room: its join asks for the flush
// before it takes any lock of the document's, so task B's held append is durable before the
// version is captured, and the version the anchor pins holds both the mark and task B's text.
// The anchor runs on a goroutine of its own, and task B's append is let go only once task B is
// seen answering the anchor's flush by waiting for it (answeringAFlush, room_query_test.go): an
// anchor that never waits for the other process's room returns while the append is still held.
//
// Both processes run on a fake clock nothing moves: bob's connection on task B (heldEditOnB)
// crosses the awareness relay's sends, whose bound runs on that clock (relayClock), and every
// call that waits for task B's answers on it - the anchor, and the re-read of its mark - runs on
// the shared wait's context (testwait.Context), so a call task B never answers ends at the shared
// give-up, fails by name and returns its connection to the pool.
func TestAMarkAnchorFlushesTheOtherProcessesRoomBeforeTheDocumentsLock(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	pair := markedPair(t, "c1", logger, clocktest.New(time.Now()))
	bob := model.Actor{Kind: "user", ID: "bob"}
	pair.heldEditOnB(t, 1, bob, replaceRun("Bravo paragraph.", "Bravo paragraph, by bob."))
	if stored := storedMarkdown(t, pair.database, pair.artifactID); strings.Contains(stored, "by bob") {
		t.Fatalf("the store holds bob's edit %q while its append is held, so nothing here is tested", stored)
	}

	// The anchor records, as it returns, whether the append had been let go by then.
	type anchorResult struct {
		anchored     Anchored
		snapshot     VersionResult
		err          error
		afterRelease bool
	}
	var released atomic.Bool
	result := make(chan anchorResult, 1)
	ctx := testwait.Context(t)
	go func() {
		anchored, snapshot, err := anchorToAMark(ctx, pair.taskA, pair.artifactID, "c1", model.Actor{Kind: "user", ID: "carol"}, joinBeforeTheVersion)
		result <- anchorResult{anchored: anchored, snapshot: snapshot, err: err, afterRelease: released.Load()}
	}()
	awaitAnsweringAFlush(t, pair, "the anchor", result)
	released.Store(true)
	pair.gateB.release()
	returned := testwait.Receive(t, "the anchor to return once task B's held append was let go", result)
	anchored, snapshot, err := returned.anchored, returned.snapshot, returned.err

	if err != nil {
		t.Fatalf("a comment anchored to a mark the document already holds: %v", err)
	}
	if strings.Contains(logs.String(), skippedFlush) {
		t.Fatalf("the anchor asked for a flush while holding the document's advisory lock: %s", logs.String())
	}
	if !returned.afterRelease {
		t.Fatal("the anchor returned before task B's held append was let go: it never waited for the other process's room")
	}
	if stored := storedMarkdown(t, pair.database, pair.artifactID); !strings.Contains(stored, "by bob") {
		t.Fatalf("the store reads %q once the anchor's flush was answered, without bob's edit", stored)
	}
	if anchored.Quote != "Alpha" {
		t.Fatalf("the verified mark anchored = %#v, want the quote it marks", anchored)
	}
	if snapshot.Version.Number == 0 {
		t.Fatalf("the anchor pinned version %#v, want the version holding its mark", snapshot.Version)
	}
	markdown := versionMarkdown(t, pair.database, pair.artifactID, snapshot.Version.Number)
	if !strings.Contains(markdown, "Alpha") || !strings.Contains(markdown, "by bob") {
		t.Fatalf("the pinned version reads %q, want the text the mark is in and the other process's edit the flush stored", markdown)
	}
	var reread error
	testwait.Returns(t, "the re-read of the mark the pinned version names to return", func() { reread = rereadMark(ctx, pair, "c1") })
	if reread != nil {
		t.Fatalf("the mark the pinned version names, read again: %v", reread)
	}
}

// A closed issue takes the same comment (WithCommentMarks), and the same order holds: its version
// is taken from the stored document (closedIssueCommentAnchor), which stores none of the room's
// updates, but the write it joins still asks the other process for its room's flush - and asks it
// before the lock, not under it.
func TestAMarkAnchorOnAClosedIssueAsksItsFlushBeforeTheDocumentsLock(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	pair := markedPair(t, "c1", logger, clocktest.Held())
	closeIssueAgo(t, pair.database, "DOC-1", closeMargin+30*time.Second)
	ctx := testwait.Context(t)

	anchored, snapshot, err := anchorToAMark(ctx, pair.taskA, pair.artifactID, "c1", model.Actor{Kind: "user", ID: "carol"}, joinBeforeTheVersion)

	if err != nil {
		t.Fatalf("a comment anchored to a mark already in the closed issue's document: %v", err)
	}
	if strings.Contains(logs.String(), skippedFlush) {
		t.Fatalf("the closed issue's anchor asked for a flush while holding the document's advisory lock: %s", logs.String())
	}
	if anchored.Quote != "Alpha" {
		t.Fatalf("the verified mark anchored = %#v, want the quote it marks", anchored)
	}
	if snapshot.Version.Number == 0 {
		t.Fatalf("the anchor pinned version %#v, want the version holding its mark", snapshot.Version)
	}
	if markdown := versionMarkdown(t, pair.database, pair.artifactID, snapshot.Version.Number); !strings.Contains(markdown, "Alpha") {
		t.Fatalf("the pinned version reads %q, want the stored document the mark is in", markdown)
	}
	if err := rereadMark(ctx, pair, "c1"); err != nil {
		t.Fatalf("the mark the pinned version names, read again: %v", err)
	}
}

// The order production must not go back to: with no join between the mark and the version, the
// version's capture takes the document's advisory lock and the margin record's own join asks the
// other process for its room's flush under it, which is skipped. The comment is still written -
// the request answers as it always did - and the other process's room is left unstored, which is
// what the ERROR says. This is the test above's control: it fails if asking a flush under the
// lock ever stops being a mistake, and the two together pin the order.
func TestAMarkAnchorThatJoinsItsWriteOnlyAfterTheVersionSkipsTheFlush(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	pair := markedPair(t, "c1", logger, nil)

	anchored, snapshot, err := anchorToAMark(testwait.Context(t), pair.taskA, pair.artifactID, "c1", model.Actor{Kind: "user", ID: "carol"}, joinAfterTheVersion)

	if err != nil {
		t.Fatalf("a comment anchored without joining the document's write first: %v", err)
	}
	if !strings.Contains(logs.String(), skippedFlush) {
		t.Fatalf("the anchor's flush was asked for under no lock: %s", logs.String())
	}
	if anchored.Quote != "Alpha" || snapshot.Version.Number == 0 {
		t.Fatalf("the anchor = %#v at version %#v, want the comment written whatever the flush did", anchored, snapshot.Version)
	}
}
