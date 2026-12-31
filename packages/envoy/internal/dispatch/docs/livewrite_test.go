package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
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
// that transaction. The connection closes with the COMMIT's answer unread, so nobody knows whether
// the edit is stored: the room fails, its browsers' sockets close, and it loads again from the
// database. Here pgx's cancel ends the COMMIT, so the document that loads lacks the edit. The other
// editor's write is stored, or is refused as the document service's fault and stored when it is sent
// again after the reload.
//
// Control: CommitStoredNothing that takes context.Canceled for a proof, and the room stands.
func TestACommitWhoseClientLeavesReloadsTheRoom(t *testing.T) {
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
	stay := func() error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Second.", With: "Stayed words."}}, model.Actor{Kind: "user", ID: "bob"}, nil)
		return err
	}
	stayed := make(chan error, 1)
	go func() { stayed <- stay() }()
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
	if err := request.Answer(t, "the edit whose client left at its commit"); !errors.Is(err, context.Canceled) || store.CommitStoredNothing(err) {
		t.Errorf("commit = %v, a proof that nothing is stored: %t, want context.Canceled and no proof", err, store.CommitStoredNothing(err))
	}
	if !roomFailed() {
		t.Error("the room stands after a COMMIT whose answer nobody read, want it failed")
	}
	aborttest.RequireBackendGone(t, service.store.Pool, committing)
	failure.disarm(t)
	failure.freeLock(t)

	refused := testwait.Receive(t, "the write behind the commit to answer", stayed)
	if refused != nil && !errors.Is(refused, ErrServiceUnavailable) {
		t.Fatalf("the write of the editor who stayed answered %v, want it stored or refused as %v", refused, ErrServiceUnavailable)
	}
	reloaded := map[bool]string{true: "First.\n\nSecond.\n", false: "First.\n\nStayed words.\n"}[refused != nil]
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != reloaded {
		t.Fatalf("the document that loads again = %q (%v), want %q: without the edit whose COMMIT was cancelled", got, err, reloaded)
	}
	if refused != nil {
		if err := stay(); err != nil {
			t.Fatalf("the refused write, sent again after the reload, answered %v, want it stored", err)
		}
	}
	const want = "First.\n\nStayed words.\n"
	if stored := storedMarkdown(t, service.store, artifactID); stored != want {
		t.Errorf("the store holds %q, want %q", stored, want)
	}
	testwait.Receive(t, "the browser's socket to close with its failed room", browser.Ended)
	if err := connectWriter(t, httpServer.URL, artifactID, "alice").AwaitText(t, peerMarkdown, want); err != nil {
		t.Fatal(err)
	}
}

// A client leaves as PostgreSQL answers COMMIT to its edit, and an error follows that answer: the
// cancel that PostgreSQL raises as it logs the statement's duration, or a failure of its own. The edit
// is stored, so the room stands for the editor who stays, and the next version holds the words once
// with their author.
//
// Control: store.Commit that answers the error, and the room fails.
func TestAnErrorAfterAnEditsStoredCommitKeepsTheRoom(t *testing.T) {
	t.Parallel()
	for name, code := range map[string]string{"a cancel": pgerrcode.QueryCanceled, "want of memory": pgerrcode.OutOfMemory} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fault, answered, left := faultAfterCommit(code)
			database := storetest.Reopened(t, storetest.Open(t), fault.Configure)
			service, server := newTestServiceInstance(t, database)
			service.settle = time.Hour
			artifactID := createDocument(t, database, "First.")
			seedServiceText(t, service, artifactID, "First.\n")
			settleCurrentGeneration(t, service, artifactID)
			browser := connectWriter(t, server.URL, artifactID, "bob")
			if err := browser.AwaitText(t, peerMarkdown, "First.\n"); err != nil {
				t.Fatal(err)
			}
			roomFailed := watchRoomFailed(t, service, artifactID)
			alice := model.Actor{Kind: "user", ID: "alice"}
			head := storedHead(t, database, artifactID)

			fault.Arm(commitfaulttest.ErrorAfter, "insert into doc_updates")
			request := aborttest.Serve(t, func(ctx context.Context) error {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer tx.Rollback(context.Background())
				joined, ledger := service.Join(ctx, tx)
				defer ledger.Discard()
				if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "Stored words."}}, alice, nil); err != nil {
					return err
				}
				return ledger.Commit(ctx)
			})
			testwait.Receive(t, "PostgreSQL to answer the edit's COMMIT", answered)
			request.End()
			close(left)
			if err := request.Answer(t, "the edit whose client left at its commit's answer"); err != nil {
				t.Errorf("commit = %v, want nil: PostgreSQL answered COMMIT", err)
			}
			if roomFailed() {
				t.Error("an error after a stored COMMIT failed the shared room")
			}
			const want = "Stored words.\n"
			if err := browser.AwaitText(t, peerMarkdown, want); err != nil {
				t.Fatal(err)
			}
			settleCurrentGeneration(t, service, artifactID)
			if stored := storedHead(t, database, artifactID); stored != head+1 {
				t.Errorf("the stored history stands at %d, want %d: the edit once", stored, head+1)
			}
			if _, text, authors := latestDocumentVersion(t, database, artifactID); text != want || !reflect.DeepEqual(authors, []model.Actor{alice}) {
				t.Errorf("settled document = %q by %+v, want %q by the client who left", text, authors, want)
			}
			requireRoomAnswers(t, browser, "the stored edit of the client who left")
		})
	}
}

// A room writer's own transaction (roomTx) reads the tag of its COMMIT itself.
//
// Control: roomTx.Commit that answers the error before it reads the tag.
func TestARoomWritersStoredCommitAnswersNoError(t *testing.T) {
	t.Parallel()
	fault, _, left := faultAfterCommit(pgerrcode.QueryCanceled)
	close(left)
	database := storetest.Reopened(t, storetest.Open(t), fault.Configure)
	artifactID := createDocument(t, database, "First.")
	if err := NewPgVersioned(database).withRoomTx(context.Background(), artifactID, true, database.Pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update artifacts set name = 'Stored.md' where id = $1`, artifactID); err != nil {
			return err
		}
		fault.Arm(commitfaulttest.ErrorAfter, "")
		return tx.Commit(ctx)
	}); err != nil {
		t.Errorf("the room writer's commit = %v, want nil: PostgreSQL answered COMMIT", err)
	}
	var name string
	if err := database.Pool.QueryRow(context.Background(), `select name from artifacts where id = $1`, artifactID).Scan(&name); err != nil || name != "Stored.md" {
		t.Errorf("the document is named %q (%v), want the stored write", name, err)
	}
}

func faultAfterCommit(code string) (fault *commitfaulttest.Fault, answered, left chan struct{}) {
	fault, answered, left = commitfaulttest.New(), make(chan struct{}), make(chan struct{})
	fault.AfterCommit = func() {
		close(answered)
		<-left
	}
	fault.Then = &pgproto3.ErrorResponse{Severity: "ERROR", SeverityUnlocalized: "ERROR", Code: code, Message: "an error after the tag COMMIT"}
	return fault, answered, left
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

// A settlement stores a browser's update whose own append still waits. PostgreSQL refuses its COMMIT,
// so nothing of it is stored: the room stands and the settlement asks for another try. The append then
// stores the words, once, and the next settlement writes their version with their author.
//
// Control: CommitStoredNothing without PostgreSQL's ERROR as a proof in commitSettlement, and the
// room fails.
func TestASettlementWhoseCommitPostgresRefusesKeepsTheBrowserUpdateOwed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, code string
		refuse     func(*testing.T, *commitFailure)
	}{
		{"a deferred trigger raises", pgerrcode.RaiseException, func(t *testing.T, failure *commitFailure) { failure.failTheWaitingCommit(t) }},
		{"a cancel arrives while the COMMIT runs", pgerrcode.QueryCanceled, func(t *testing.T, failure *commitFailure) {
			if _, err := failure.database.Pool.Exec(context.Background(), `select pg_cancel_backend($1)`, failure.awaitWaitingCommit(t)); err != nil {
				t.Fatalf("cancel the waiting commit: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "First.")
			appends := &heldStore{VersionedStore: NewPgVersioned(database), room: artifactID, entered: make(chan struct{}), release: make(chan struct{})}
			defer appends.let()
			service := newShutdownTestService(t, database, appends)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "First.\n")
			settleCurrentGeneration(t, service, artifactID)
			waitForLandedAppends(t, service, artifactID)
			appends.armed.Store(true)
			alice := model.Actor{Kind: "user", ID: "alice"}
			editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, "Browser words.\n"))
			testwait.Receive(t, "the browser's append to wait before persistence", appends.entered)
			cursor := residentCursor(t, service, artifactID)
			head := storedHead(t, database, artifactID)

			failure := armCommitFailure(t, database, artifactID)
			state := service.lockState(artifactID)
			generation := state.roomGeneration
			service.unlockState(artifactID, state)
			settled := make(chan settleOutcome, 1)
			go func() { settled <- service.settleRoomWithin(context.Background(), artifactID, generation, false) }()
			row.refuse(t, failure)
			outcome := testwait.Receive(t, "the settlement to answer", settled)
			failure.freeLock(t)
			failure.disarm(t)

			if !store.ReadSQLState(outcome.err).Is(row.code) || outcome.next != settleRetry {
				t.Errorf("the settlement ended as %d (%v), want another try after SQLSTATE %s", outcome.next, outcome.err, row.code)
			}
			state = service.lockState(artifactID)
			failed := state.failed
			service.unlockState(artifactID, state)
			if failed != nil {
				t.Fatalf("the refused COMMIT failed the browser's room: %v", failed)
			}
			if stored := storedHead(t, database, artifactID); stored != head || len(inFlightVersions(cursor)) != 0 {
				t.Errorf("after the refused COMMIT the stored history stands at %d, want %d, with versions in flight %v, want none", stored, head, inFlightVersions(cursor))
			}
			appends.let()
			waitForLandedAppends(t, service, artifactID)
			if owed := pendingAuthorRows(t, database, artifactID); !reflect.DeepEqual(owed, []model.Actor{alice}) {
				t.Errorf("pending authors = %+v, want the browser still owed", owed)
			}
			settleCurrentGeneration(t, service, artifactID)
			if stored := storedHead(t, database, artifactID); stored != head+1 {
				t.Errorf("the stored history stands at %d, want %d: the browser's update once", stored, head+1)
			}
			_, text, authors := latestDocumentVersion(t, database, artifactID)
			if text != "First.\n\nBrowser words.\n" || !reflect.DeepEqual(authors, []model.Actor{alice}) {
				t.Errorf("settled document = %q by %+v, want the browser's words once and its credit", text, authors)
			}
		})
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

func prepareClose(ctx context.Context, service *Service, ledger *Ledger) ([]asks.Ask, error) {
	if err := service.PrepareIssueClose(ctx, "DOC-1", nil); err != nil {
		return nil, err
	}
	rows, err := ledger.tx.Query(ctx, issueDocumentIDs, "DOC-1")
	if err != nil {
		return nil, err
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var moved []asks.Ask
	for _, document := range documents {
		moved = slices.AppendSeq(moved, maps.Values(ledger.Asks.Blocks(document)))
	}
	return moved, nil
}

func TestJoinedClosePreparationRollsBackWithoutPublishing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)
	author := model.Actor{Kind: "user", ID: "pending-author"}
	editAsBrowserPeer(t, service, artifactID, 1, author,
		appendBlockWithCraftedID(t, ":::ask{urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n", "bad\x00id"))
	waitForLandedAppends(t, service, artifactID)
	before := liveTree(t, service, artifactID)
	version := latestVersionNumber(t, service, artifactID)
	event := latestEventID(t, service.store)
	tx, ledger := joinProbe(t, service)
	ctx := ledger.ReadContext(context.Background())
	projected, err := prepareClose(ctx, service, ledger)
	if err != nil {
		t.Fatalf("prepare pending document work: %v", err)
	}
	if len(projected) != 1 || projected[0].Question != "Ship it?" || !projected[0].Author.SameAs(author) {
		t.Fatalf("projected asks = %+v, want the original author's pending ask", projected)
	}
	if assigned := transactionHasWriteID(t, tx); assigned {
		t.Fatal("close preparation assigned a write transaction id")
	}
	if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) || asksOn(t, service, artifactID) != 0 || latestVersionNumber(t, service, artifactID) != version || latestEventID(t, service.store) != event {
		t.Fatal("close preparation changed the live document, asks, versions or events before commit")
	}
	refused := errors.New("refuse after close preparation")
	if err := ledger.Queue(func(*store.WriteBatch) error { return refused }); err != nil {
		t.Fatalf("queue a late refusal: %v", err)
	}
	if err := ledger.Commit(context.Background()); !errors.Is(err, refused) {
		t.Fatalf("commit = %v, want the late refusal", err)
	}
	if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) || asksOn(t, service, artifactID) != 0 || latestVersionNumber(t, service, artifactID) != version || latestEventID(t, service.store) != event {
		t.Fatal("rollback left close-generated document, ask, version or event changes")
	}
}

func TestJoinedClosePreparationRefusesARoomThatFailedUnderItsFork(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)
	editAsBrowserPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "pending-author"}, replaceRun("Context.", "Context, edited."))
	waitForLandedAppends(t, service, artifactID)
	evict := make(chan struct{})
	service.beforeFailedEviction = func(string) { <-evict }
	testcleanup.Add(t, func() { close(evict) })
	service.afterForkRead = onFirst(artifactID, func() { service.failRoom(artifactID, errors.New("the settlement's commit failed")) })
	_, ledger := joinProbe(t, service)
	err := service.PrepareIssueClose(ledger.ReadContext(context.Background()), "DOC-1", nil)
	if !errors.Is(err, ErrServiceUnavailable) {
		t.Errorf("prepare from a failed room's fork = %v, want %v", err, ErrServiceUnavailable)
	}
	var deferrable *ClosePreparationError
	if errors.As(err, &deferrable) {
		t.Errorf("prepare = %v, which a retry would leave out of the close; want a refusal it repeats", err)
	}
	if markdown, version, prepared := ledger.PreparedDocumentMarkdown(artifactID); prepared {
		t.Errorf("the close holds version %d of a text that no transaction stored:\n%s", version, markdown)
	}
}

func TestJoinedClosePreparationIndexesAnUnchangedPendingAskWithoutAVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#pending-close urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n")
	snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "seed"})
	version := latestVersionNumber(t, service, artifactID)
	_, _, beforeAuthors := latestDocumentVersion(t, service.store, artifactID)
	_, ledger := joinProbe(t, service)
	projected, err := prepareClose(ledger.ReadContext(context.Background()), service, ledger)
	if err != nil {
		t.Fatalf("prepare the pending ask: %v", err)
	}
	if len(projected) != 1 || !projected[0].Author.SameAs(model.Actor{Kind: "user", ID: "seed"}) {
		t.Fatalf("projected asks = %+v, want the seeder's pending ask", projected)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit preparation: %v", err)
	}
	after, _, authors := latestDocumentVersion(t, service.store, artifactID)
	if after != version || !reflect.DeepEqual(authors, beforeAuthors) {
		t.Fatalf("preparation changed version %d to %d or authors %+v to %+v", version, after, beforeAuthors, authors)
	}
	requireNoRecordedAskAuthors(t, service.store, artifactID)
	if rows := askRowsOn(t, service, artifactID); len(rows) != 1 || rows[0].ID != projected[0].ID {
		t.Fatalf("committed asks = %+v, want projected ask %s", rows, projected[0].ID)
	}
}

func transactionHasWriteID(t *testing.T, tx pgx.Tx) bool {
	t.Helper()
	var assigned bool
	if err := tx.QueryRow(context.Background(), `select pg_current_xact_id_if_assigned() is not null`).Scan(&assigned); err != nil {
		t.Fatalf("read the preparation transaction's id: %v", err)
	}
	return assigned
}

func TestJoinedClosePreparationReturnsChangedAndRetractedAsks(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#kept urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\n:::ask{#gone urgency=\"med\" multiple=\"false\"}\nKeep this?\n:::\n")
	settleCurrentGeneration(t, service, artifactID)
	kept := blockAskOn(t, service, artifactID, "kept")
	gone := blockAskOn(t, service, artifactID, "gone")
	author := model.Actor{Kind: "user", ID: "pending-author"}
	editAsBrowserPeer(t, service, artifactID, 1, author, func(tree *pmdoc.Node) *pmdoc.Node {
		tree = replaceRun("Ship it?", "Ship it tomorrow?")(tree)
		return removeBlockWithID("gone")(tree)
	})
	waitForLandedAppends(t, service, artifactID)
	_, ledger := joinProbe(t, service)
	projected, err := prepareClose(ledger.ReadContext(context.Background()), service, ledger)
	if err != nil {
		t.Fatalf("prepare rewording and retraction: %v", err)
	}
	rows := asksByID(projected)
	if row, found := rows[kept.ID]; !found || row.Question != "Ship it tomorrow?" || row.BlockArtifactID == nil || *row.BlockArtifactID != artifactID || !row.Author.SameAs(kept.Author) {
		t.Fatalf("projected rewording = %+v, want the complete changed original row", rows[kept.ID])
	}
	if row, found := rows[gone.ID]; !found || !settlementRetracted(row) || row.BlockArtifactID == nil || *row.BlockArtifactID != artifactID {
		t.Fatalf("projected removed ask = %+v, want its complete retracted row", rows[gone.ID])
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit rewording and retraction: %v", err)
	}
	if rows := askRowsOn(t, service, artifactID); len(rows) != 2 {
		t.Fatalf("stored asks = %+v, want the existing two identities", rows)
	}
}

func TestJoinedClosePreparationMatchesPendingSiblingDocuments(t *testing.T) {
	t.Parallel()
	service, first := newTestService(t)
	service.settle = time.Hour
	second := createIssueDocument(t, service.store, 1, "# Sibling")
	const pending = ":::ask{#same-pending urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"
	seedServiceText(t, service, first, pending)
	seedServiceText(t, service, second, pending)
	_, ledger := joinProbe(t, service)
	projected, err := prepareClose(ledger.ReadContext(context.Background()), service, ledger)
	if err != nil {
		t.Fatalf("prepare pending sibling documents: %v", err)
	}
	if len(projected) != 1 || projected[0].BlockArtifactID == nil {
		t.Fatalf("projected asks = %+v, want one shared pending ask", projected)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit pending sibling documents: %v", err)
	}
	if count := asksOn(t, service, first) + asksOn(t, service, second); count != 1 {
		t.Fatalf("the sibling documents opened %d asks, want one", count)
	}
	copied := second
	if *projected[0].BlockArtifactID == second {
		copied = first
	}
	blocks := liveTree(t, service, copied)
	found := false
	pmdoc.Walk(blocks, func(node *pmdoc.Node) bool {
		if node.ID() == "same-pending" {
			id, _ := pmdoc.AskOf(node).CopiedFrom()
			found = id == projected[0].ID
		}
		return true
	})
	if !found {
		t.Fatalf("the sibling copy does not name the shared ask %s", projected[0].ID)
	}
}

func TestJoinedClosePreparationDefersOnlyTheExactFailedSnapshot(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n")
	corruptStoredHistory(t, service.store, artifactID)
	prepare := func(deferred []CloseSnapshot) error {
		if err := service.awaitRoomRecovery(context.Background(), artifactID); err != nil {
			t.Fatalf("wait until the failed room is cleared: %v", err)
		}
		tx, ledger := joinProbe(t, service)
		err := service.PrepareIssueClose(ledger.ReadContext(context.Background()), "DOC-1", deferred)
		_ = tx.Rollback(context.Background())
		ledger.Discard()
		return err
	}
	err := prepare(nil)
	var failed *ClosePreparationError
	if !errors.As(err, &failed) || failed.Snapshot.DocumentID() != artifactID || !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("prepare corrupted history = %v, want a typed failure for this document snapshot", err)
	}
	token := failed.Snapshot
	if err := prepare([]CloseSnapshot{token}); err != nil {
		t.Fatalf("defer the unchanged failed snapshot: %v", err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `update doc_updates set update = decode('deadbeefff', 'hex') where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("change the failed history in place: %v", err)
	}
	err = prepare([]CloseSnapshot{token})
	failed = nil
	if !errors.As(err, &failed) || failed.Snapshot == token {
		t.Fatalf("prepare changed corrupted history = %v, want a new failure snapshot", err)
	}
}

func TestJoinedClosePreparationRequiresAJoinedLedger(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	if err := service.PrepareIssueClose(context.Background(), "DOC-1", nil); !errors.Is(err, errUnjoined) {
		t.Fatalf("prepare outside the owner's ledger = %v, want errUnjoined", err)
	}
}

func TestJoinedClosePreparationConsumesAskAuthorsOnlyWhenCommitLands(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)
	author := model.Actor{Kind: "user", ID: "pending-author"}
	editAsBrowserPeer(t, service, artifactID, 1, author,
		appendBlocks(t, ":::ask{#commit-credit urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n"))
	waitForLandedAppends(t, service, artifactID)
	state := service.lockState(artifactID)
	source, held := state.askAuthors["commit-credit"]
	service.unlockState(artifactID, state)
	if !held || !source.SameAs(author) {
		t.Fatalf("the pending block's in-memory author = %+v, %t, want its typist", source, held)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin preparation: %v", err)
	}
	defer tx.Rollback(ctx)
	var beforeHeld, afterHeld bool
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := service.PrepareIssueClose(joined, "DOC-1", nil); err != nil {
		t.Fatalf("prepare the pending ask: %v", err)
	}
	state.mu.Lock()
	_, beforeHeld = state.askAuthors["commit-credit"]
	state.mu.Unlock()
	if !beforeHeld {
		t.Fatal("preparation consumed the ask's author before commit")
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit preparation: %v", err)
	}
	state.mu.Lock()
	_, afterHeld = state.askAuthors["commit-credit"]
	state.mu.Unlock()
	if afterHeld {
		t.Fatal("committed preparation left the indexed ask's author pending")
	}
	if ask := blockAskOn(t, service, artifactID, "commit-credit"); !ask.Author.SameAs(author) {
		t.Fatalf("the indexed ask credits %+v, want %+v", ask.Author, author)
	}
}

func TestJoinedClosePreparationKeepsALaterBrowserEditOutsideItsSnapshot(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)
	first := model.Actor{Kind: "user", ID: "first-author"}
	later := model.Actor{Kind: "user", ID: "later-author"}
	editAsBrowserPeer(t, service, artifactID, 1, first,
		appendBlocks(t, ":::ask{#first-close urgency=\"med\" multiple=\"false\"}\nFirst question?\n:::\n"))
	waitForLandedAppends(t, service, artifactID)
	inserted := false
	service.afterForkRead = func(room string) {
		if room != artifactID || inserted {
			return
		}
		inserted = true
		service.addConnection(artifactID, 2, later)
		editAsPeer(t, service, artifactID,
			appendBlocks(t, ":::ask{#later-close urgency=\"med\" multiple=\"false\"}\nLater question?\n:::\n"))
		service.removeConnection(artifactID, 2)
	}
	_, ledger := joinProbe(t, service)
	projected, err := prepareClose(ledger.ReadContext(context.Background()), service, ledger)
	service.afterForkRead = nil
	if err != nil {
		t.Fatalf("prepare while a later edit reaches the room: %v", err)
	}
	if !inserted || len(projected) != 1 || projected[0].Question != "First question?" || !projected[0].Author.SameAs(first) {
		t.Fatalf("projected snapshot = %+v (later edit inserted %t), want the first author's question alone", projected, inserted)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit the captured snapshot: %v", err)
	}
	_, markdown, authors := latestDocumentVersion(t, service.store, artifactID)
	if strings.Contains(markdown, "Later question?") || slices.ContainsFunc(authors, later.SameAs) {
		t.Fatalf("the captured version includes the later edit or its credit: %q %+v", markdown, authors)
	}
	settleCurrentGeneration(t, service, artifactID)
	if ask := blockAskOn(t, service, artifactID, "later-close"); !ask.Author.SameAs(later) {
		t.Fatalf("the later question credits %+v, want %+v", ask.Author, later)
	}
}

func TestJoinedClosePreparationKeepsTheAskAuthorFromAnotherProcess(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	author := model.Actor{Kind: "user", ID: "original-typist"}
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, author,
		appendBlocks(t, ":::ask{#other-process-close urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	makeAliceTheLatestEditSource(t, pair.taskA, pair.artifactID)
	_, ledger := joinProbe(t, pair.taskB)
	projected, err := prepareClose(ledger.ReadContext(context.Background()), pair.taskB, ledger)
	if err != nil {
		t.Fatalf("prepare another process's pending edits: %v", err)
	}
	if len(projected) != 1 || !projected[0].Author.SameAs(author) {
		t.Fatalf("projected asks = %+v, want the original typist rather than the latest editor", projected)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit preparation on the second process: %v", err)
	}
	if ask := blockAskOn(t, pair.taskB, pair.artifactID, "other-process-close"); !ask.Author.SameAs(author) {
		t.Fatalf("committed ask author = %+v, want %+v", ask.Author, author)
	}
}

func TestJoinedClosePreparationCreditsARepeatedIDBeforeWithdrawal(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n\n"+regionBlock)
	settleCurrentGeneration(t, service, artifactID)
	original := blockAskOn(t, service, artifactID, "region")
	author := model.Actor{Kind: "user", ID: "pasting-author"}
	editAsBrowserPeer(t, service, artifactID, 1, author, appendBlocks(t, regionBlock))
	waitForLandedAppends(t, service, artifactID)
	_, ledger := joinProbe(t, service)
	ctx := ledger.ReadContext(context.Background())
	projected, err := prepareClose(ctx, service, ledger)
	if err != nil {
		t.Fatalf("prepare the repeated ask id: %v", err)
	}
	if len(projected) != 1 || projected[0].ID == original.ID || projected[0].BlockID == nil || *projected[0].BlockID == "region" || !projected[0].Author.SameAs(author) {
		t.Fatalf("projected repeated block = %+v, want a freshly identified ask credited to its paster", projected)
	}
	closer := model.Actor{Kind: "user", ID: "closer"}
	shown := []asks.Ask{original, projected[0]}
	for index := range shown {
		shown[index].State = "resolved"
	}
	if err := service.WriteIssueAskStates(ctx, "DOC-1", shown, closer, false); err != nil {
		t.Fatalf("prepare both block withdrawals: %v", err)
	}
	for _, ask := range []asks.Ask{original, projected[0]} {
		withdrawn := asks.NowWithdrawn(asks.Resolution(model.AskResolutionWithdrawn, "Issue closed.", closer, time.Now()))
		if _, err := settleAsk(ctx, ledger.tx, service.events, artifactID, ask.ID, withdrawn); err != nil {
			t.Fatalf("queue a block withdrawal: %v", err)
		}
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit both withdrawals: %v", err)
	}
	asks := askRowsOn(t, service, artifactID)
	if len(asks) != 2 {
		t.Fatalf("stored asks = %+v, want the original and the pasted block", asks)
	}
	for _, ask := range asks {
		if !closeWithdrawn(ask) || ask.Author.SameAs(closer) {
			t.Fatalf("stored ask = %+v, want a withdrawal retaining its original author", ask)
		}
	}
}

func TestJoinedClosePreparationRollsBackAfterReadBackFails(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Context.\n")
	settleCurrentGeneration(t, service, artifactID)
	author := model.Actor{Kind: "user", ID: "pending-author"}
	editAsBrowserPeer(t, service, artifactID, 1, author,
		appendBlockWithCraftedID(t, ":::ask{urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n", "bad\x00id"))
	waitForLandedAppends(t, service, artifactID)
	before := liveTree(t, service, artifactID)
	version := latestVersionNumber(t, service, artifactID)
	event := latestEventID(t, service.store)
	_, ledger := joinProbe(t, service)
	projected, err := prepareClose(ledger.ReadContext(context.Background()), service, ledger)
	if err != nil {
		t.Fatalf("prepare pending document work: %v", err)
	}
	refused := errors.New("read-back failed")
	if err := ledger.CommitReading(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from asks where id = $1`, projected[0].ID).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("read-back saw %d pending ask rows, want one after the batch", count)
		}
		return refused
	}); !errors.Is(err, refused) {
		t.Fatalf("commit = %v, want the read-back failure", err)
	}
	if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) || asksOn(t, service, artifactID) != 0 || latestVersionNumber(t, service, artifactID) != version || latestEventID(t, service.store) != event {
		t.Fatal("read-back failure left close-generated document, ask, version or event changes")
	}
}

func TestJoinedClosePreparationExposesItsProjectedDocumentWithoutAVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#projected-close urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n")
	snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "seed"})
	version := latestVersionNumber(t, service, artifactID)
	_, ledger := joinProbe(t, service)
	if _, _, prepared := ledger.PreparedDocumentMarkdown(artifactID); prepared {
		t.Fatal("the ledger reports an untouched document as prepared")
	}
	if err := service.PrepareIssueClose(ledger.ReadContext(context.Background()), "DOC-1", nil); err != nil {
		t.Fatalf("prepare the pending ask: %v", err)
	}
	markdown, number, prepared := ledger.PreparedDocumentMarkdown(artifactID)
	if !prepared || number != version || !strings.Contains(markdown, "Ship it?") {
		t.Fatalf("prepared rendering = %q, version %d, prepared %t; want current version %d with its question", markdown, number, prepared, version)
	}
	ledger.Discard()
	if _, _, prepared := ledger.PreparedDocumentMarkdown(artifactID); prepared {
		t.Fatal("a discarded ledger still exposes its projected document")
	}
}

func TestJoinedClosePreparationPreservesRendererEquivalentApproval(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, looseList)
	settleCurrentGeneration(t, service, artifactID)
	approved := respellLatestVersion(t, service.store, artifactID, respelledLooseList, pmdoc.RendererVersion-1)
	approveStoredVersion(t, service.store, artifactID, approved, "alice")
	typeAndUndo(t, service, artifactID)
	_, ledger := joinProbe(t, service)
	if err := service.PrepareIssueClose(ledger.ReadContext(context.Background()), "DOC-1", nil); err != nil {
		t.Fatalf("prepare the renderer-equivalent document: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit renderer-equivalent preparation: %v", err)
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != approved {
		t.Fatalf("preparation wrote version %d past approved version %d for equivalent content", latest, approved)
	}
	if stored := latestVersionMarkdown(t, service, artifactID); stored != respelledLooseList {
		t.Fatalf("preparation rewrote equivalent stored bytes %q", stored)
	}
	requireApprovedAt(t, service, artifactID, approved)
}
