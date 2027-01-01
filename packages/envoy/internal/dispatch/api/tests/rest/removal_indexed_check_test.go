//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/sqlstate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARemovalBlockedByTheReadTableEndsAtItsTransactionBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	trace := &apitest.StatementTrace{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Tracer: trace})

	apitest.CreateTestProject(t, handler, "TEST")
	issue := apitest.TitleIssue(t, handler, "A document removed behind a held lock")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Removal notes")
	remove, pid := testserver.OneConnectionHandler(t, deps)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds user_document_reads: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table user_document_reads in share mode`); err != nil {
		t.Fatalf("lock user_document_reads: %v", err)
	}
	type answer struct {
		response *httptest.ResponseRecorder
		after    time.Duration
	}
	answered := make(chan answer, 1)
	sent := time.Now()
	go func() {
		request := httptest.NewRequest(http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		remove.ServeHTTP(response, request)
		answered <- answer{response: response, after: time.Since(sent)}
	}()
	if early, answeredBeforeWait := storetest.WaitForQueuedBehind(t, holder, pid, answered); answeredBeforeWait {
		t.Fatalf("the removal answered %d before it queued behind the holder: %s", early.response.Code, early.response.Body.String())
	}
	refused := testwait.Receive(t, "the removal to answer at its transaction bound while user_document_reads stands locked", answered)
	code, _ := testserver.RefusalOf(t, refused.response)
	if refused.response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("the removal answered %d after %.1f s while user_document_reads stood locked, want 503 TRANSACTION_TIMEOUT: %s",
			refused.response.Code, refused.after.Seconds(), refused.response.Body.String())
	}
	requireRemovalLockTimeoutRefusal(t, trace.Recorded(), pid)
	testwait.Until(t, "the timed-out removal to release its write lock on artifacts", func() (bool, bool) {
		var holdsWriteLock bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_locks
				where pid = $1 and locktype = 'relation' and relation = 'artifacts'::regclass
				  and mode = 'RowExclusiveLock' and granted)
		`, pid).Scan(&holdsWriteLock); err != nil {
			t.Fatalf("read the timed-out removal's write lock: %v", err)
		}
		return holdsWriteLock, !holdsWriteLock
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the transaction that holds user_document_reads: %v", err)
	}
	t.Logf("the removal behind the held lock answered %d after %.1f s: %s", refused.response.Code, refused.after.Seconds(), refused.response.Body.String())
	if !documentRowStands(t, ctx, database, document.ID) {
		t.Errorf("the removal refused with %d left the document's row gone, want it standing", refused.response.Code)
	}
	apitest.RemovedDocument(t, handler, document.ID)
	if documentRowStands(t, ctx, database, document.ID) {
		t.Errorf("the removal sent again answered 204 and left the document's row standing, want it gone")
	}
}

func TestARemovalInLineBehindAnotherProcessEndsAtItsTransactionBound(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateTestProject(t, handler, "TEST")
	issue := apitest.TitleIssue(t, handler, "A document removed while another process holds its issue")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Removal notes")
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, database), issue.Key)
	remove := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil, "alice", "removal")
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- remove() }()
	storetest.WaitForLockWaiters(t, hold.Tx, 1)
	refused := testwait.Receive(t, "the removal to answer at its transaction bound while another process holds its issue", answered)
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Errorf("the removal answered %d while another process held its issue, want 503 TRANSACTION_TIMEOUT: %s", refused.Code, refused.Body)
	}
	hold.Release()
	if !documentRowStands(t, context.Background(), database, document.ID) {
		t.Errorf("the removal refused with %d left the document's row gone, want it standing", refused.Code)
	}
	if again := remove(); again.Code != http.StatusNoContent || apitest.Replayed(again) {
		t.Errorf("the refused removal sent again under its key answered %d %s, want it to run again and remove the document", again.Code, again.Body)
	}
	if documentRowStands(t, context.Background(), database, document.ID) {
		t.Error("the removal sent again left the document's row standing, want it gone")
	}
}

type parkedRoomClose struct {
	docs.API
	reached, let chan struct{}
}

func (p *parkedRoomClose) Evict(ctx context.Context, artifactID string) error {
	close(p.reached)
	<-p.let
	return p.API.Evict(ctx, artifactID)
}

func TestTheNextWriterWaitsUntilARemovedDocumentsRoomIsClosed(t *testing.T) {
	t.Parallel()
	rooms := &parkedRoomClose{reached: make(chan struct{}), let: make(chan struct{})}
	letClose := sync.OnceFunc(func() { close(rooms.let) })
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: time.Hour})
		apitest.ShutDownAtEnd(t, service)
		rooms.API = service
		return rooms
	})
	testcleanup.Add(t, letClose)
	apitest.CreateTestProject(t, handler, "TEST")
	issue := apitest.TitleIssue(t, handler, "A document removed while its room is open")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Removal notes")
	send := func(method, path string, body any) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- apitest.DispatchRequest(t, handler, method, path, body, "alice") }()
		return answered
	}
	removed := send(http.MethodDelete, "/api/v1/artifacts/"+document.ID, nil)
	testwait.Receive(t, "the removal to commit and to close the document's room", rooms.reached)
	commented := send(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "after the removal"})
	if response, early := storetest.AwaitWriterInMemory(t, database, "the comment behind the removal", commented); early {
		t.Fatalf("the comment answered %d before the removed document's room was closed: %s", response.Code, response.Body)
	}
	if used := database.Pool.Stat().AcquiredConns(); used != 0 {
		t.Errorf("%d connections are in use while the room closes, want none", used)
	}
	letClose()
	if response := testwait.Receive(t, "the removal to answer", removed); response.Code != http.StatusNoContent {
		t.Errorf("the removal answered %d: %s", response.Code, response.Body)
	}
	if response := testwait.Receive(t, "the comment to answer", commented); response.Code != http.StatusCreated {
		t.Errorf("the comment answered %d: %s", response.Code, response.Body)
	}
}

func documentRowStands(t *testing.T, ctx context.Context, database *store.Store, artifactID string) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from artifacts where id = $1)`, artifactID).Scan(&stands); err != nil {
		t.Fatalf("read whether the document's row stands: %v", err)
	}
	return stands
}

func requireRemovalLockTimeoutRefusal(t *testing.T, events []apitest.StatementTraceEvent, pid uint32) {
	t.Helper()
	const bound = `select set_config('transaction_timeout', $1, true), set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)`
	const deleteArtifact = `delete from artifacts where id = $1`
	bounded, refusals := false, 0
	for _, event := range events {
		if event.Pid != pid || !event.Ended {
			continue
		}
		switch {
		case removalTransactionBegins(event.Sql):
			bounded = false
		case event.Sql == bound:
			bounded = event.Err == nil
		case event.Sql == deleteArtifact:
			state := store.ReadSQLState(event.Err)
			if !bounded || !(errors.Is(event.Err, context.DeadlineExceeded) ||
				state.Is(sqlstate.TransactionTimeout) || state.Is(pgerrcode.QueryCanceled) || state.Is(pgerrcode.LockNotAvailable)) {
				t.Fatalf("the removal's DELETE did not stop at the transaction bound (bound set: %t): %v", bounded, event.Err)
			}
			refusals++
		}
	}
	if refusals != 1 {
		t.Fatalf("the removal's backend %d ran %d artifact DELETEs that stopped at the bound, want 1; statements: %v", pid, refusals, events)
	}
}

func removalTransactionBegins(sql string) bool {
	normalized := strings.ToLower(strings.TrimSpace(sql))
	return normalized == "begin" || strings.HasPrefix(normalized, "begin ") || strings.HasPrefix(normalized, "start transaction")
}
