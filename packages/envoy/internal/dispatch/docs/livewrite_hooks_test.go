//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

// A client leaves as PostgreSQL answers COMMIT to its edit, and an error follows that answer: the
// cancel that PostgreSQL raises as it logs the statement's duration, or a failure of its own. The edit
// is stored, so the room stands for the editor who stays, and the next version holds the words once
// with their author.
//
// Control: a Commit of the pool's transaction that answers the error, and the room fails.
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
		editAsPeer(t, service, artifactID, removeBlockWithID("first-close"))
		editAsPeer(t, service, artifactID,
			appendBlocks(t, ":::ask{#first-close urgency=\"med\" multiple=\"false\"}\nFirst question anew?\n:::\n\n:::ask{#later-close urgency=\"med\" multiple=\"false\"}\nLater question?\n:::\n"))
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
	if strings.Contains(markdown, "Later question?") || strings.Contains(markdown, "First question anew?") || slices.ContainsFunc(authors, later.SameAs) {
		t.Fatalf("the captured version includes the later edit or its credit: %q %+v", markdown, authors)
	}
	settleCurrentGeneration(t, service, artifactID)
	if ask := blockAskOn(t, service, artifactID, "later-close"); !ask.Author.SameAs(later) {
		t.Fatalf("the later question credits %+v, want %+v", ask.Author, later)
	}
}
