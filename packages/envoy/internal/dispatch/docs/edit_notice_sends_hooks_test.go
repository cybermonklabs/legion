//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestEditNoticeSweepSendsNothingForANoticeMovedBehindItsClaim(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	document := createProjectDocument(t, service.store, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	ctx := context.Background()
	service.afterEditNoticeRead = func(artifactID string) {
		if _, err := service.store.Pool.Exec(ctx, `
			update document_edit_notices set to_version = to_version + 1 where artifact_id = $1
		`, artifactID); err != nil {
			t.Errorf("move the notice on behind the sweep: %v", err)
		}
	}
	var eventsBefore int
	if err := service.store.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&eventsBefore); err != nil {
		t.Fatalf("count events: %v", err)
	}
	published, unsubscribe := service.events.Subscribe()
	defer unsubscribe()

	sent, err := service.sendDueEditNotices(ctx)
	if err != nil || sent != 0 {
		t.Fatalf("sweep = %d sent, %v; want none sent and no failure", sent, err)
	}
	var eventsAfter, from, to int
	if err := service.store.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&eventsAfter); err != nil {
		t.Fatalf("count events: %v", err)
	}
	if eventsAfter != eventsBefore {
		t.Fatalf("events went from %d to %d, want the claim's refusal to roll its batch's append back", eventsBefore, eventsAfter)
	}
	if err := service.store.Pool.QueryRow(ctx, `
		select from_version, to_version from document_edit_notices where artifact_id = $1
	`, document).Scan(&from, &to); err != nil {
		t.Fatalf("read the moved notice: %v", err)
	}
	if from != 1 || to != 3 {
		t.Fatalf("notice = %d..%d, want the moved 1..3 left as it stands", from, to)
	}
	marker := model.Event{Type: "test.edit-notice-sweep-returned"}
	service.events.Publish(marker)
	if event := testwait.Receive(t, "the marker published once the sweep returned", published); event.Type != marker.Type {
		t.Fatalf("published %s for a notice the sweep did not claim", event.Type)
	}
}

func TestAnEditNoticeComparesBeforeItTakesTheLock(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	document := createIssueDocument(t, service.store, 2, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	ctx := context.Background()
	compared := make(chan struct{})
	service.afterEditNoticeRead = func(artifactID string) {
		defer close(compared)
		if _, err := service.store.Pool.Exec(ctx, `
			update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2
		`, artifactID, "Written after the comparison.\n"); err != nil {
			t.Errorf("rewrite the version that the sweep compared: %v", err)
		}
	}
	release := storetest.HoldInTurn(t, service.store, store.IssueOwner("DOC-2"))
	type sweepResult struct {
		sent int
		err  error
	}
	swept, returned := make(chan sweepResult, 1), make(chan struct{})
	go func() {
		defer close(returned)
		sent, err := service.sendDueEditNotices(ctx)
		swept <- sweepResult{sent, err}
	}()
	testcleanup.Add(t, func() {
		testwait.Receive(t, "the sweep to return once the owner's lock is free", returned)
	})

	if early, answered := storetest.AwaitWriterInMemory(t, service.store, "the sweep", swept); answered {
		t.Fatalf("the sweep = %d sent, %v while a write held the owner's lock; want it to wait for that lock before it sends", early.sent, early.err)
	}
	select {
	case <-compared:
	default:
		t.Fatal("the sweep waits for the owner's lock and has not compared the two versions yet")
	}
	release()
	if result := testwait.Receive(t, "the sweep to finish once the owner's lock is free", swept); result.err != nil || result.sent != 1 {
		t.Fatalf("sweep = %d sent, %v; want 1 sent", result.sent, result.err)
	}
	edits := humanEdits(t, service.store, document)
	if len(edits) != 1 || !strings.Contains(edits[0].payload.Diff, "+Second.") {
		t.Fatalf("edit notices = %+v, want one whose diff was made before the lock and holds the text of that moment", edits)
	}
}

func writeUnderTheOwnersFreeLock(t *testing.T, database *store.Store, owner store.Owner, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write of %s: %v", owner.Key, err)
	}
	defer tx.Rollback(ctx)
	taken, err := store.TryLockOwners(ctx, tx, owner)
	if err != nil {
		t.Fatalf("take the lock of %s: %v", owner.Key, err)
	}
	if len(taken) == 0 {
		t.Fatalf("the sweep holds the lock of %s right after its read, want it free until the two versions are compared", owner.Key)
	}
	if err := write(ctx, tx); err != nil {
		t.Fatalf("write %s: %v", owner.Key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write of %s: %v", owner.Key, err)
	}
}

func TestAnEditNoticeWhoseVersionsMovedAfterItsReadIsNotSent(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	document := createIssueDocument(t, service.store, 2, "First.")
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	bob := model.Actor{Kind: "user", ID: "bob@example.com"}
	addPersonsVersion(t, service.store, document, 2, "Second.\n", alice)
	service.afterEditNoticeRead = func(artifactID string) {
		service.afterEditNoticeRead = nil
		writeUnderTheOwnersFreeLock(t, service.store, store.IssueOwner("DOC-2"), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
				insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 3, $2, '[]')
			`, artifactID, "Second.\n\nThird.\n"); err != nil {
				return err
			}
			return service.recordEditNotice(ctx, tx, artifactID, 3, []model.Actor{bob}, &bob)
		})
		// Due again before the claim, so only its version numbers tell the moved notice from the one read.
		makeEditNoticeDue(t, service.store, artifactID)
	}

	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 0 {
		t.Fatalf("the sweep whose notice moved after its read = %d sent, %v; want none sent and no failure", sent, err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 0 {
		t.Fatalf("edit notices = %+v, want none for a pair of versions that moved", edits)
	}
	row, open := readEditNotice(t, service, document)
	if !open || row.from != 1 || row.to != 3 || row.lastEditor != bob {
		t.Fatalf("notice open=%t from %d to %d last %+v, want the moved notice from 1 to 3, by bob, left as it stands", open, row.from, row.to, row.lastEditor)
	}

	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 1 {
		t.Fatalf("the next sweep = %d sent, %v; want 1 sent", sent, err)
	}
	edits := humanEdits(t, service.store, document)
	if len(edits) != 1 {
		t.Fatalf("edit notices = %d, want 1", len(edits))
	}
	payload := edits[0].payload
	slices.Sort(payload.Editors)
	if payload.FromVersion != 1 || payload.ToVersion != 3 || !slices.Equal(payload.Editors, []string{alice.ID, bob.ID}) || !edits[0].actor.SameAs(bob) {
		t.Fatalf("the notice covers %d..%d by %v, last %+v; want 1..3 by alice and bob, bob last", payload.FromVersion, payload.ToVersion, payload.Editors, edits[0].actor)
	}
	if !strings.Contains(payload.Diff, "+Second.") || !strings.Contains(payload.Diff, "+Third.") {
		t.Fatalf("the notice's diff does not hold both edits:\n%s", payload.Diff)
	}
}

func TestAnEditNoticeWhoseIssueClosedAfterItsReadIsDropped(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	document := createIssueDocument(t, service.store, 2, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	service.afterEditNoticeRead = func(string) {
		writeUnderTheOwnersFreeLock(t, service.store, store.IssueOwner("DOC-2"), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update issues set closed_at = now() where key = 'DOC-2'`)
			return err
		})
	}

	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 0 {
		t.Fatalf("the sweep whose issue closed after its read = %d sent, %v; want none sent", sent, err)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 0 {
		t.Fatalf("edit notices = %+v, want none on a closed issue", edits)
	}
	if rows := editNoticeRows(t, service.store, document, false); rows != 0 {
		t.Fatalf("notice rows left = %d, want the closed issue's notice gone", rows)
	}
}

func TestAnEditNoticeThatHoldsItsIssueTooLongEndsAndGoesWithTheNextPass(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	document := createProjectDocument(t, service.store, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	usual := service.store.Pool.TurnLimits()
	short := usual
	short.Hold = 100 * time.Millisecond
	service.store.Pool.SetTurnLimitsForTest(short)
	exec := func(statement string) {
		t.Helper()
		if _, err := service.store.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create function claim_slowly() returns trigger language plpgsql as $$ begin perform pg_sleep(1); return old; end $$`)
	exec(`create trigger claim_slowly before delete on document_edit_notices for each row execute function claim_slowly()`)
	if sent, err := service.sendDueEditNotices(t.Context()); err != nil || sent != 0 {
		t.Fatalf("the pass whose notice held its issue for too long = %d sent, %v; want none sent and no failure", sent, err)
	}
	service.store.Pool.SetTurnLimitsForTest(usual)
	exec(`drop trigger claim_slowly on document_edit_notices`)
	if sent, err := service.sendDueEditNotices(t.Context()); err != nil || sent != 1 {
		t.Fatalf("the next pass = %d sent, %v; want the notice", sent, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestEditNoticeSweepSkipsDeletedArtifact(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, _ := newTestServiceTo(t, logger)
	gone := createIssueDocument(t, service.store, 5, "Gone.")
	kept := createIssueDocument(t, service.store, 6, "Kept.")
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	addPersonsVersion(t, service.store, gone, 2, "Gone, edited.\n", alice)
	addPersonsVersion(t, service.store, kept, 2, "Kept, edited.\n", alice)
	if _, err := service.store.Pool.Exec(context.Background(), `
		update document_edit_notices set due_at = due_at - interval '1 minute' where artifact_id = $1
	`, gone); err != nil {
		t.Fatalf("make the deleted document's notice the first due: %v", err)
	}
	var read []string
	service.afterEditNoticeIDs = func(ids []string) {
		read = slices.Clone(ids)
		ctx := context.Background()
		for _, table := range []string{"doc_snapshots", "doc_updates", "doc_checkpoints", "artifact_versions", "events"} {
			if _, err := service.store.Pool.Exec(ctx, "delete from "+table+" where artifact_id = $1", gone); err != nil {
				t.Errorf("delete %s of the document: %v", table, err)
			}
		}
		if _, err := service.store.Pool.Exec(ctx, `delete from artifacts where id = $1`, gone); err != nil {
			t.Errorf("delete the document: %v", err)
		}
	}
	sent, err := service.sendDueEditNotices(context.Background())
	if err != nil || sent != 1 {
		t.Fatalf("sweep = %d sent, %v; want the kept document's notice sent:\n%s", sent, err, logs.String())
	}
	if !slices.Equal(read, []string{gone, kept}) {
		t.Fatalf("the sweep read the due ids %v, want the deleted document's first, then the kept one's", read)
	}
	if edits := humanEdits(t, service.store, kept); len(edits) != 1 {
		t.Fatalf("the kept document's edit notices = %d, want 1", len(edits))
	}
	if edits := humanEdits(t, service.store, gone); len(edits) != 0 {
		t.Fatalf("the deleted document's edit notices = %d, want none", len(edits))
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("the sweep logged an error for a deleted document:\n%s", logs.String())
	}
}

func TestEditNoticeAVersionFromTheStoreNamesNoEditInFlightInTheRoom(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	pair.leaveTaskABehind(t, 1, bob, "Bob's paragraph.\n")
	if person := storedLastPerson(t, pair.taskA, pair.artifactID); person == nil || *person != bob {
		t.Fatalf("the stored latest person sender after bob's edit = %+v, want bob", person)
	}
	if row, open := readEditNotice(t, pair.taskA, pair.artifactID); open {
		t.Fatalf("a window names %+v before any version over bob's edit, want none", row.lastEditor)
	}

	room := pair.taskA.srv.GetDoc(pair.artifactID)
	peer, update := peerEdit(t, room, appendBlocks(t, "Alice's paragraph.\n"))
	pair.taskA.addConnection(pair.artifactID, 2, alice)
	release := holdObserver(t, pair.taskA, pair.artifactID, &pair.taskA.afterCreditUpdate, func() error {
		return crdt.ApplyUpdateV1(room, update, "peer")
	})
	version := commitNamedVersion(t, pair.taskA, pair.artifactID, model.Actor{Kind: "session", ID: "versioner-a"})
	release()
	pair.taskA.removeConnection(pair.artifactID, 2)
	if slices.Contains(version.Authors, alice) || !slices.Contains(version.Authors, bob) {
		t.Fatalf("the version named while alice's edit was in flight lists %+v, want bob and no alice", version.Authors)
	}
	row, open := readEditNotice(t, pair.taskA, pair.artifactID)
	if !open {
		t.Fatal("the version over bob's stored edit opened no window naming anyone, want one naming bob")
	}
	if row.lastEditor != bob {
		t.Fatalf("last editor = %+v, want bob, whose edit the version holds, not alice, whose edit was in flight", row.lastEditor)
	}
	resendUntilStored(t, pair.taskA, pair.artifactID, 2, alice, peer)
}
