//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASettlementHoldingTheRoomLockFailsFastOnItsFailedRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := lockOrderServiceFor(t, database)
	service.afterSettleLock = func(room string) {
		service.failRoom(room, errors.New("injected room failure"))
	}
	settled := make(chan struct{})
	go func() {
		service.settleRoom(artifactID, 0)
		close(settled)
	}()
	testwait.Receive(t, "a settlement holding the document's lock to return without waiting for its failed room's recovery", settled)
	awaitRecovered(t, service, artifactID)

	service.afterSettleLock = nil
	settleCurrentGeneration(t, service, artifactID)
	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load settled document: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode settled document: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read settled document: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs != 0 {
		t.Fatalf("the reloaded room's settlement left %d unstamped blocks", repairs)
	}
}

//nolint:paralleltest // it reads every goroutine's stack in the process (goroutinetest.Traces, in publishWaitsForALoadingRoom) for a publish parked on a loading room, where another test's publish would count as its own.
func TestAPublishRefusedByAFailedRoomLeavesTheReplacementAlone(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	persist := &failRoomDuringLoadStore{
		VersionedStore: NewPgVersioned(database),
		room:           artifactID,
		failed:         make(chan struct{}),
	}
	service := New(Deps{
		Store: database, Persistence: persist, Events: events.NewBroker(), Settle: time.Hour,
		Clock: clocktest.TimeoutsAtGiveUp(t, clock.Real()),
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(testwait.Context(t))
	})
	persist.service.Store(service)
	seedServiceText(t, service, artifactID, "before")
	alice := model.Actor{Kind: "user", ID: "alice"}

	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin write transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ReplaceText(joined, artifactID, "after", alice, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("joined write: %v", err)
	}
	if err := ledger.writes.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	persist.loading, persist.hold = make(chan struct{}), make(chan struct{})
	var released sync.Once
	release := func() { released.Do(func() { close(persist.hold) }) }
	testcleanup.Add(t, release)
	persist.armed.Store(true)
	go func() { _ = service.warmLiveDocument(context.Background(), artifactID) }()
	<-persist.loading
	refused := make(chan struct{})
	service.afterPublishRefused = func(room string) {
		awaitRecovered(t, service, room)
		close(refused)
	}
	published := make(chan struct{})
	go func() {
		defer close(published)
		ledger.publish()
	}()
	waitFor(t, recoveryBound, "the publish to reach the loading room", publishWaitsForALoadingRoom)
	release()
	testwait.Receive(t, "the publish's refusal by the room whose load failed", refused)
	<-published

	if service.roomFailed(artifactID) {
		t.Fatal("the refused publish failed the room that replaced the one it was refused by")
	}
	retry, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin retry transaction: %v", err)
	}
	defer retry.Rollback(ctx)
	retryJoined, retryLedger := service.Join(ctx, retry)
	defer retryLedger.Discard()
	if _, err := service.ReplaceText(retryJoined, artifactID, "later", alice, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("joined write after the refused publish: %v", err)
	}
	if err := retryLedger.Commit(ctx); err != nil {
		t.Fatalf("commit the retry: %v", err)
	}
	requireText(t, service, artifactID, "later\n")
}

func TestAClosingRoomRefusesAWriteToADocumentOverTheCapAsTooLarge(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load live document: %v", err)
	}
	closing := make(chan struct{})
	release := sync.OnceFunc(func() { close(closing) })
	testcleanup.Add(t, release)
	service.beforeFailedEviction = func(string) { <-closing }
	cause := fmt.Errorf("loading room %q: %w", artifactID, ErrDocumentTooLarge)
	service.failRoom(artifactID, cause)

	if refused := refuseInTransaction(t, service, artifactID); refused != cause {
		t.Errorf("a transaction's operation was refused with %v, want the room's cause alone, %v", refused, cause)
	}
	refused := service.awaitRoomRecovery(WithoutRecoveryWait(context.Background()), artifactID)
	if code, _ := RefusalCode(refused); code != apicode.DocServiceUnavailable {
		t.Errorf("a read that goes on without the document was refused with %v, want the code %v", refused, apicode.DocServiceUnavailable)
	}
	release()
	awaitRecovered(t, service, artifactID)
}

// If this test fails because it is brittle, delete it.
func TestARoomFailureIsLoggedWithItsCauseClassAlone(t *testing.T) {
	t.Parallel()
	const marker = "synthetic-document-text synthetic-credential-token-5f2a"
	logs, logger := testLogger(slog.LevelWarn)
	service, _ := newTestServiceTo(t, logger)
	for _, row := range []struct {
		name, class string
		cause       error
	}{
		{"an error the classifier cannot identify", "unclassified", errors.New("a cause quoting " + marker)},
		{"a known server fault", "document_unloadable", fmt.Errorf("%w: %s", ErrDocumentUnloadable, marker)},
		{"a recovered panic", "panic", fmt.Errorf("%w: %s", errLoadPanic, marker)},
		{"a database answer", "postgres sqlstate=" + pgerrcode.QueryCanceled, fmt.Errorf("read the document: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout: " + marker})},
		{"a bare 57014, as an operator's cancel or a statement's bound ends a load", "postgres sqlstate=" + pgerrcode.QueryCanceled, fmt.Errorf("read %s: %w", marker, &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"})},
		{"a 57014 marked with context.Canceled, as a docs reader returns a client's close", "canceled", errors.Join(context.Canceled, &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request"})},
		{"a document refusal", `"document is outside the Proof schema"`, fmt.Errorf("%w: %s", ErrDocSchema, marker)},
		{"a store that did not hold the room's edits within the delivery limit", "store_late", fmt.Errorf("%w: %s", errStoreLate, marker)},
		{"a store that will never hold an edit the room took", "store_dropped", fmt.Errorf("%w: %s", errStoreDropped, marker)},
	} {
		t.Run(row.name, func(t *testing.T) {
			artifactID := createDocument(t, service.store, "# First")
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load live document: %v", err)
			}
			read := make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(read) }) }
			testcleanup.Add(t, release)
			service.beforeFailedEviction = func(string) { <-read }
			before := logs.Len()
			service.failRoom(artifactID, row.cause)
			written := logs.String()[before:]
			want := fmt.Sprintf(`level=WARN msg="dispatch: a document room failed" room=%s error=%s`, artifactID, row.class)
			if failures := loggedLines(written, `msg="dispatch: a document room failed"`); !slices.Equal(failures, []string{want}) {
				t.Fatalf("the room's failure logged\n%s\nwant, after its time, the one line\n%s", strings.Join(failures, "\n"), want)
			}
			refused := refuseInTransaction(t, service, artifactID)
			if !errors.Is(refused, row.cause) || !errors.Is(refused, ErrServiceUnavailable) {
				t.Fatalf("a transaction's operation on the failed room was refused with %v, want an ErrServiceUnavailable wrapping its cause", refused)
			}
			written = logs.String()[before:]
			wantRefusal := fmt.Sprintf(`level=WARN msg="dispatch: refuse a transaction's operation on a failed document room" room=%s error=%s`, artifactID, row.class)
			if refusals := loggedLines(written, `msg="dispatch: refuse a transaction's operation on a failed document room"`); !slices.Equal(refusals, []string{wantRefusal}) {
				t.Fatalf("the refused operation logged\n%s\nwant, after its time, the one line\n%s", strings.Join(refusals, "\n"), wantRefusal)
			}
			if strings.Contains(written, marker) {
				t.Fatalf("the room's failure logged the text its cause quotes:\n%s", written)
			}
			state := service.lockExistingState(artifactID)
			if state == nil {
				release()
				t.Fatal("the failed room's record is gone while its eviction waits")
			}
			failed, refusal := state.failed, state.failureLocked()
			service.unlockState(artifactID, state)
			release()
			if failed != row.cause {
				t.Fatalf("the failed room holds the cause %v, want the one it failed with, %v", failed, row.cause)
			}
			if !errors.Is(refusal, row.cause) || !errors.Is(refusal, ErrServiceUnavailable) {
				t.Fatalf("the failed room refuses with %v, want an ErrServiceUnavailable wrapping its cause", refusal)
			}
			if class := roomFailureClass(refusal); class != "room_failed" {
				t.Fatalf("the failed room's refusal is classed %q, want room_failed, whatever its cause's class", class)
			}
			awaitRecovered(t, service, artifactID)
		})
	}
}
