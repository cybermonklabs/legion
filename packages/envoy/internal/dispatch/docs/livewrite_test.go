package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSettlementBetweenCommitAndPublishWaitsForTheWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	paused := make(chan struct{})
	resume := make(chan struct{})
	var pausedOnce atomic.Bool
	service.afterSettleWarm = func(room string) {
		if room == artifactID && pausedOnce.CompareAndSwap(false, true) {
			close(paused)
			<-resume
		}
	}
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(artifactID, generation)
	}()
	testcleanup.Add(t, func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
		<-settled
	})
	select {
	case <-paused:
	case <-settled:
		t.Fatal("the settlement returned without reaching its warm hook")
	case <-testwait.Context(t).Done():
		t.Fatal("the settlement never reached its warm hook by the test's give-up")
	}

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock document owner: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, alice, nil); err != nil {
		t.Fatalf("apply joined edit: %v", err)
	}
	if _, err := service.SnapshotVersion(joined, artifactID, alice); err != nil {
		t.Fatalf("snapshot joined edit: %v", err)
	}
	editLiveTree(t, service, artifactID, appendBlocks(t, "typed"))
	if err := ledger.writes.Commit(ctx); err != nil {
		t.Fatalf("commit edit transaction: %v", err)
	}
	close(resume)
	testwait.Receive(t, "the paused settlement to finish", settled)
	ledger.publish()
	settleCurrentGeneration(t, service, artifactID)

	var markdown string
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read latest version: %v", err)
	}
	if markdown != "after\n\ntyped\n" {
		t.Fatalf("latest version = %q, want the committed edit and the browser's paragraph", markdown)
	}
}

var errCommitAnswerLost = errors.New("commit outcome unknown")

type lostCommitAnswerTx struct {
	pgx.Tx
	answer   error
	atCommit chan struct{}
	send     chan struct{}
}

func (tx lostCommitAnswerTx) Commit(ctx context.Context) error {
	if tx.atCommit != nil {
		close(tx.atCommit)
		<-tx.send
	}
	if err := tx.Tx.Commit(ctx); err != nil {
		return err
	}
	if tx.answer != nil {
		return tx.answer
	}
	return errCommitAnswerLost
}

func TestFailedLiveWritesReloadTheDurableDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	failed := make(chan struct{})
	service.beforeFailedEviction = func(room string) {
		if room == artifactID {
			close(failed)
		}
	}
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, lostCommitAnswerTx{Tx: tx})
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("apply joined edit: %v", err)
	}
	if err := ledger.Commit(ctx); !errors.Is(err, errCommitAnswerLost) {
		t.Fatalf("commit = %v, want its lost answer", err)
	}
	testwait.Receive(t, "the write's room to fail, since the commit may have landed", failed)
	if got, err := service.Text(ctx, artifactID); err != nil || got != "after\n" {
		t.Fatalf("document after failing its live write = %q (%v), want the committed text", got, err)
	}
}

func TestACanceledLostCommitAnswerStillReloadsTheDurableDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	failed := make(chan struct{})
	service.beforeFailedEviction = func(room string) {
		if room == artifactID {
			close(failed)
		}
	}
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, lostCommitAnswerTx{Tx: tx, answer: context.Canceled})
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "committed"}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("apply joined edit: %v", err)
	}
	if err := ledger.Commit(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("commit = %v, want the canceled answer of the sent COMMIT", err)
	}
	testwait.Receive(t, "the room to fail for a sent COMMIT whose answer was canceled", failed)
	if got, err := service.Text(ctx, artifactID); err != nil || got != "committed\n" {
		t.Fatalf("reloaded document = %q (%v), want the committed text", got, err)
	}
}

// A client leaves while PostgreSQL runs its edit's COMMIT, and another editor's write waits behind
// that transaction. The server's cancel ends the COMMIT with an ERROR, so nothing of the edit is
// stored: the room stands, and the write that waited is stored in it.
//
// Control: CommitStoredNothing without PostgreSQL's ERROR, and the room fails.
func TestACommitCanceledAsItsClientLeavesKeepsTheRoomAndTheWriteBehindIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	browser := connectWriter(t, httpServer.URL, artifactID, "alice")
	if err := browser.AwaitText(t, peerMarkdown, "First.\n\nSecond.\n"); err != nil {
		t.Fatal(err)
	}
	roomFailed := watchRoomFailed(t, service, artifactID)
	failure := armCommitFailure(t, service.store, artifactID)

	request := aborttest.Serve(t, func(ctx context.Context) error {
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "Canceled words."}}, model.Actor{Kind: "user", ID: "leaver"}, nil); err != nil {
			return err
		}
		return ledger.Commit(ctx)
	})
	committing := failure.awaitWaitingCommit(t)
	stayed := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Stayed words."}}, model.Actor{Kind: "user", ID: "bob"}, nil)
		stayed <- err
	}()
	testwait.Until(t, "the other editor's write to wait behind the commit", func() (int, bool) {
		var waiting int
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity where datname = current_database() and $1 = any(pg_blocking_pids(pid))
		`, committing).Scan(&waiting); err != nil {
			t.Fatalf("read the writes behind the commit: %v", err)
		}
		return waiting, waiting != 0
	})
	request.End()
	if err := request.Answer(t, "the edit whose client left at its commit"); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("commit = %v, want PostgreSQL's answer to the server's cancel", err)
	}
	failure.disarm(t)
	failure.freeLock(t)
	if err := testwait.Receive(t, "the write behind the commit to answer", stayed); err != nil {
		t.Errorf("the write of the editor who stayed answered %v, want it stored", err)
	}
	if roomFailed() {
		t.Error("a COMMIT that PostgreSQL refused failed the shared room")
	}
	const want = "First.\n\nStayed words.\n"
	if err := browser.AwaitText(t, peerMarkdown, want); err != nil {
		t.Fatal(err)
	}
	requireRoomAnswers(t, browser, "the edit of the editor who stayed")
	if stored := storedMarkdown(t, service.store, artifactID); stored != want {
		t.Errorf("the store holds %q, want %q", stored, want)
	}
}

func TestAnUnsentLiveCommitKeepsOtherEditorsPendingUpdates(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"client ended", "before-commit step failed"} {
		t.Run(stop, func(t *testing.T) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "First.")
			appends := &heldStore{VersionedStore: NewPgVersioned(database), room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
			defer appends.let()
			service := newShutdownTestService(t, database, appends)
			seedServiceText(t, service, artifactID, "First.\n")
			settleCurrentGeneration(t, service, artifactID)
			waitForLandedAppends(t, service, artifactID)
			httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
			testcleanup.Add(t, httpServer.Close)
			browser := connectWriter(t, httpServer.URL, artifactID, "alice")
			if err := browser.AwaitText(t, peerMarkdown, "First.\n"); err != nil {
				t.Fatal(err)
			}
			appends.armed.Store(true)
			editAsBrowser(t, service, artifactID, browser, "First.\n\nBrowser words.\n")
			testwait.Receive(t, "the browser's append to wait before persistence", appends.entered)
			cursor := service.cursorOf(service.srv.GetDoc(artifactID))
			held := cursor.heldThrough()
			lastBatch := make(chan struct{})
			resume := make(chan struct{})
			defer func() {
				select {
				case <-resume:
				default:
					close(resume)
				}
			}()
			stepFailure := errors.New("the commit step refused the write")
			canceled := model.Actor{Kind: "session", ID: "canceled-writer"}
			var write *liveWrite
			var flush *RoomFlush
			request := aborttest.Serve(t, func(ctx context.Context) error {
				if stop == "before-commit step failed" {
					ctx = store.WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { return stepFailure })
				}
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer tx.Rollback(context.Background())
				joined, ledger := service.Join(ctx, tx)
				defer ledger.Discard()
				if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "Canceled words."}}, canceled, nil); err != nil {
					return err
				}
				if _, err := service.SnapshotVersion(joined, artifactID, canceled); err != nil {
					return err
				}
				return ledger.CommitReading(ctx, func(context.Context, pgx.Tx) error {
					write, flush = ledger.live[artifactID], ledger.flushFor(artifactID)
					close(lastBatch)
					<-resume
					return nil
				})
			})
			testwait.Receive(t, "the live writer's final batch to finish before COMMIT", lastBatch)
			if stop == "client ended" {
				request.End()
			}
			close(resume)
			want := stepFailure
			if stop == "client ended" {
				want = context.Canceled
			}
			if err := request.Answer(t, "the stopped live write"); !errors.Is(err, want) {
				t.Fatalf("commit = %v, want the original stop error %v", err, want)
			}
			state := service.lockState(artifactID)
			failed, writer := state.failed, state.liveWriter
			service.unlockState(artifactID, state)
			if failed != nil {
				t.Fatalf("a COMMIT that was never sent failed the shared room: %v", failed)
			}
			if writer != nil || write == nil || !write.finished || write.fork != nil {
				t.Fatal("the stopped live write kept its private fork or room reservation")
			}
			if heldAfter := cursor.heldThrough(); heldAfter != held || len(inFlightVersions(cursor)) != 0 {
				t.Fatalf("the rolled-back commit left the cursor at %d with in-flight versions %v, want %d and none", heldAfter, inFlightVersions(cursor), held)
			}
			if flush == nil || len(flush.classes) == 0 {
				t.Fatal("the stopped write flushed no pending browser update")
			}
			for _, class := range flush.classes {
				if class.stored.Load() {
					t.Fatal("the rolled-back browser update was marked stored")
				}
				if credit := class.credit; credit != nil {
					credit.state.mu.Lock()
					consumed, landed := credit.record.consumed, credit.done
					credit.state.mu.Unlock()
					if consumed || landed {
						t.Fatalf("the browser's credit was consumed=%t landed=%t by a rolled-back commit", consumed, landed)
					}
				}
			}
			select {
			case <-browser.Ended:
				t.Fatal("the stopped writer closed the other browser's socket")
			default:
			}
			if got, err := service.Text(context.Background(), artifactID); err != nil || got != "First.\n\nBrowser words.\n" {
				t.Fatalf("live text after rollback = %q (%v), want the browser's pending text and no canceled edit", got, err)
			}
			survivor := model.Actor{Kind: "user", ID: "bob"}
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "Survivor words."}}, survivor, nil); err != nil {
				t.Fatalf("the live second editor's write: %v", err)
			}
			appends.let()
			waitForLandedAppends(t, service, artifactID)
			const wantText = "Survivor words.\n\nBrowser words.\n"
			if err := browser.AwaitText(t, peerMarkdown, wantText); err != nil {
				t.Fatal(err)
			}
			requireRoomAnswers(t, browser, "the second editor's committed write")
			if got, err := renderTree(persistedProofTree(t, database, artifactID)); err != nil || got != wantText {
				t.Fatalf("durable text = %q (%v), want the browser and acknowledged survivor edits", got, err)
			}
			alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
			if owed := pendingAuthorRows(t, database, artifactID); !reflect.DeepEqual(owed, []model.Actor{alice, survivor}) {
				t.Fatalf("pending authors = %+v, want the browser and survivor alone", owed)
			}
			settleCurrentGeneration(t, service, artifactID)
			if _, got, authors := latestDocumentVersion(t, database, artifactID); got != wantText || !reflect.DeepEqual(authors, []model.Actor{alice, survivor}) {
				t.Fatalf("settled version = %q by %+v, want both surviving edits and their authors", got, authors)
			}
		})
	}
}

func TestAnUnsentSettlementCommitKeepsTheBrowserUpdateOwed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "First.")
	appends := &heldStore{VersionedStore: NewPgVersioned(database), room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
	defer appends.let()
	service := newShutdownTestService(t, database, appends)
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	waitForLandedAppends(t, service, artifactID)
	appends.armed.Store(true)
	alice := model.Actor{Kind: "user", ID: "alice"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, "Browser words.\n"))
	testwait.Receive(t, "the browser's append to wait before persistence", appends.entered)
	live := service.srv.GetDoc(artifactID)
	cursor := service.cursorOf(live)
	held := cursor.heldThrough()
	_, point, _, err := service.treePoint(artifactID, live)
	if err != nil {
		t.Fatalf("read the browser update's settlement point: %v", err)
	}
	stepFailure := errors.New("the settlement commit step refused the write")
	ctx := store.WithBeforeCommit(context.Background(), func(context.Context, pgx.Tx) error { return stepFailure })
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the settlement: %v", err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := ledger.flushThrough(joined, tx, artifactID, point); err != nil {
		t.Fatalf("flush the browser update in the settlement: %v", err)
	}
	if err := ledger.writes.Send(joined); err != nil {
		t.Fatalf("send the settlement's final batch: %v", err)
	}
	flush := ledger.flushFor(artifactID)
	if flush == nil || len(flush.versions) == 0 {
		t.Fatal("the settlement flushed no pending browser update")
	}
	state := service.lockState(artifactID)
	capture := captureAuthors(state, nil, nil, nil, nil, everyCredit)
	service.unlockState(artifactID, state)
	advanced, err := service.commitSettlement(joined, tx, ledger, artifactID, capture, nil)
	if !errors.Is(err, stepFailure) || advanced {
		t.Fatalf("settlement commit = advanced %t, error %v, want no committed advance and the step's error", advanced, err)
	}
	state.mu.Lock()
	failed := state.failed
	service.unlockState(artifactID, state)
	if failed != nil {
		t.Fatalf("the unsent settlement COMMIT failed the browser's room: %v", failed)
	}
	if cursor.heldThrough() != held || len(inFlightVersions(cursor)) != 0 {
		t.Fatalf("the unsent settlement advanced or kept in-flight versions: held %d, in-flight %v", cursor.heldThrough(), inFlightVersions(cursor))
	}
	for _, class := range flush.classes {
		if class.stored.Load() {
			t.Fatal("the unsent settlement marked the browser update stored")
		}
	}
	state.mu.Lock()
	for _, record := range capture.inflight {
		if record.consumed {
			t.Error("the unsent settlement consumed the browser's credit")
		}
	}
	service.unlockState(artifactID, state)
	appends.let()
	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthorRows(t, database, artifactID); !reflect.DeepEqual(owed, []model.Actor{alice}) {
		t.Fatalf("pending authors = %+v, want the browser still owed", owed)
	}
	settleCurrentGeneration(t, service, artifactID)
	if _, text, authors := latestDocumentVersion(t, database, artifactID); text != "First.\n\nBrowser words.\n" || !reflect.DeepEqual(authors, []model.Actor{alice}) {
		t.Fatalf("settled document = %q by %+v, want the browser's text and credit", text, authors)
	}
}

func TestARolledBackWriteIsNoAuthorOfTheNextVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	rolledBack := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	if _, err := service.ReplaceText(joined, artifactID, "rolled back", rolledBack, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("replace text in the transaction: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back edit transaction: %v", err)
	}
	ledger.Discard()

	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "after", alice); err != nil {
		t.Fatalf("replace text: %v", err)
	}
	version := waitForDocumentVersion(t, service.store, artifactID, 2)
	if !reflect.DeepEqual(version.Authors, []model.Actor{alice}) {
		t.Fatalf("version 2 authors = %#v, want only %v", version.Authors, alice)
	}
	var eventActor model.Actor
	if err := service.store.Pool.QueryRow(ctx, `
		select actor from events where issue_key = 'DOC-1' and type = 'artifact.version' order by seq desc limit 1
	`).Scan(&eventActor); err != nil {
		t.Fatalf("read version event: %v", err)
	}
	if eventActor != alice {
		t.Fatalf("version event actor = %v, want %v", eventActor, alice)
	}
}

func TestAJoinedWritesVersionNamesItsWriterNotAConnectedBrowser(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	browser := model.Actor{Kind: "user", ID: "alice"}
	connectionID := service.nextConnection.Add(1)
	service.addConnection(artifactID, connectionID, browser)

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
		t.Fatalf("lock document owner: %v", err)
	}
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	writer := model.Actor{Kind: "user", ID: "bob"}
	if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "during"}}, writer, nil); err != nil {
		t.Fatalf("apply joined edit: %v", err)
	}
	snapshot, err := service.SnapshotVersion(joined, artifactID, writer)
	if err != nil {
		t.Fatalf("snapshot joined edit: %v", err)
	}
	if err := ledger.writes.Commit(ctx); err != nil {
		t.Fatalf("commit edit transaction: %v", err)
	}
	ledger.publish()
	if want := []model.Actor{writer}; !reflect.DeepEqual(snapshot.Version.Authors, want) {
		t.Fatalf("joined edit's version authors = %#v, want only the writer %v (browser %v only watched)", snapshot.Version.Authors, want, browser)
	}

	service.removeConnection(artifactID, connectionID)
	later := model.Actor{Kind: "user", ID: "carol"}
	if _, err := joinedReplaceText(service, artifactID, "after", later); err != nil {
		t.Fatalf("replace text: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	version := waitForDocumentVersion(t, service.store, artifactID, 3)
	if !reflect.DeepEqual(version.Authors, []model.Actor{later}) {
		t.Fatalf("version 3 authors = %#v, want only %v", version.Authors, later)
	}
}

func TestAWriteAfterItsTransactionStoredTheRoomsLingeringUpdateForksTheRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	appends := &heldStore{VersionedStore: NewPgVersioned(database), room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(t, appends.let)
	service := newShutdownTestService(t, database, appends)
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	waitForLandedAppends(t, service, artifactID)

	appends.armed.Store(true)
	editAsPeer(t, service, artifactID, appendBlocks(t, "Browser words.\n"))
	testwait.Receive(t, "the browser's update to reach the room's persistence", appends.entered)

	alice := model.Actor{Kind: "user", ID: "alice"}
	const markID = "00000000-0000-4000-8000-000000000605"
	held := storedHead(t, database, artifactID)
	cursor := service.cursorOf(service.srv.GetDoc(artifactID))
	if cursor == nil || cursor.heldThrough() != held {
		t.Fatalf("the room's cursor does not stand at the stored head %d before the snapshot", held)
	}
	err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.SnapshotVersion(ctx, artifactID, alice); err != nil {
			return fmt.Errorf("snapshot the document: %w", err)
		}
		tx, _ := txFromContext(ctx)
		stored, err := transactionHistoryHead(ctx, tx, artifactID)
		if err != nil {
			return fmt.Errorf("read the transaction's head: %w", err)
		}
		if stored.head <= held {
			return fmt.Errorf("the snapshot stored nothing of the room's held update: the transaction's head is %d, the stored head was %d", stored.head, held)
		}
		if through := cursor.heldThrough(); through != held {
			return fmt.Errorf("the room's cursor stands at %d inside the transaction, want %d: the snapshot's versions are not committed", through, held)
		}
		if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: alice}, "Browser words.", nil); err != nil {
			return fmt.Errorf("mark the browser's words after the snapshot stored them: %w", err)
		}
		return nil
	})
	appends.let()
	if err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, service, artifactID)
	tree, err := service.storedTree(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if _, err := readAnchored(tree, MarkComment, markID); err != nil {
		t.Fatalf("the stored document does not hold the comment's mark on the browser's words: %v", err)
	}
}
