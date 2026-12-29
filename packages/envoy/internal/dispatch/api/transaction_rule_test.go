package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type transactionRuleRows struct {
	Artifacts, Deletions, Updates, Events, Removals int
}

func readTransactionRuleRows(t *testing.T, database *store.Store, issueKey, artifactID string) transactionRuleRows {
	t.Helper()
	var rows transactionRuleRows
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*)::int from artifacts where id = $2::uuid),
			(select count(*)::int from artifact_deletions where artifact_id = $2::uuid),
			(select count(*)::int from doc_updates where artifact_id = $2::uuid),
			(select count(*)::int from events where issue_key = $1 or artifact_id = $2::uuid),
			(select count(*)::int from events
				where issue_key = $1 and type = 'artifact.removed' and payload->'artifact'->>'id' = $2::text)
	`, issueKey, artifactID).Scan(&rows.Artifacts, &rows.Deletions, &rows.Updates, &rows.Events, &rows.Removals); err != nil {
		t.Fatalf("read the rows of the document %s: %v", artifactID, err)
	}
	return rows
}

var transactionRuleWrites = []struct {
	name string
	send func(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder
}{
	{name: "a delete", send: removeDocument},
}

const expectedTransactionBound = 5 * time.Second

// A delete of a document runs under the bound of one server
// transaction (serverTransactionBound), counted from before the issue's owner lock, with
// Postgres's own limits set before that lock. The call reaches Postgres through a proxy that
// refuses every cancel request (postgresProxy), so only those limits can end its transaction on
// the server.
//
// Lock: a second transaction holds the issue's owner lock past the bound. The call answers 503
// TRANSACTION_TIMEOUT within the bound plus half a second and writes nothing, and by then Postgres
// holds no session or lock of its backend, while the owner lock is still held.
//
// Late lock wait: the owner lock is let go 3 s into the bound (lateLockWaitStart), and a second
// transaction holds the document's room lock past the bound, so the call's last wait starts late.
// The same answer, by the same time, and the backend gone by then too, so a later writer of the
// issue takes its owner lock: a limit counted from each wait, rather than from the transaction's
// start, would hold the backend there until 3 s past the bound.
//
// Commit: the proxy passes the call's COMMIT to Postgres and drops Postgres's answer to it. The
// call answers 503 TRANSACTION_OUTCOME_UNKNOWN, the removal stands, and the call sent again makes
// no second change: one change and one event of the two calls.
func TestDeleteAndRestoreMeetTheTransactionRule(t *testing.T) {
	// Not parallel: each answer has a wall-clock bound.
	limit := expectedTransactionBound + 500*time.Millisecond
	for _, write := range transactionRuleWrites {
		t.Run(write.name+": lock", func(t *testing.T) {
			ctx := t.Context()
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "BOUND", "A write behind a held owner lock", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			backendGone := observeBackendRetirement(t, database, callPID, started.Add(limit))
			if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			response := answerWithin(t, write.name+" while the issue's owner lock stayed held", started, expectedTransactionBound, limit, answered)
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held owner lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			backendGone()

			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the issue's owner lock go: %v", err)
			}
			if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
		})

		t.Run(write.name+": late lock wait", func(t *testing.T) {
			ctx := t.Context()
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "BOUND", "A write whose last lock wait starts late", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			room, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the document's room lock: %v", err)
			}
			defer func() { _ = room.Rollback(context.Background()) }()
			if err := docs.LockDocumentRoom(ctx, room, document.ID); err != nil {
				t.Fatalf("hold the document's room lock: %v", err)
			}
			owner, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
			}
			defer func() { _ = owner.Rollback(context.Background()) }()
			if err := store.LockOwner(ctx, owner, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			if response, early := storetest.WaitForQueuedBehind(t, owner, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			late := time.NewTimer(time.Until(started.Add(lateLockWaitStart)))
			defer late.Stop()
			select {
			case <-late.C:
			case response := <-answered:
				t.Fatalf("%s answered while the issue's owner lock was held, before %s of its bound: status=%d body=%s",
					write.name, lateLockWaitStart, response.Code, response.Body.String())
			}
			if err := owner.Rollback(ctx); err != nil {
				t.Fatalf("let the issue's owner lock go: %v", err)
			}
			if response, early := storetest.WaitForQueuedBehind(t, room, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the document's room lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			backendGone := observeBackendRetirement(t, database, callPID, started.Add(limit))
			response := answerWithin(t, write.name+" whose wait for the room lock began late", started, expectedTransactionBound, limit, answered)
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held room lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			backendGone()
			requireOwnerLockFree(t, database, issue.Key)

			if err := room.Rollback(ctx); err != nil {
				t.Fatalf("let the document's room lock go: %v", err)
			}
			if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
		})

		t.Run(write.name+": commit", func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "BOUND", "A write whose commit answer is lost", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			proxy := newPostgresProxy(t, deps)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			proxy.dropNextCommitAnswerOf(callPID)
			started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			response := answerWithin(t, write.name+" whose COMMIT's answer the proxy drops", started, expectedTransactionBound, limit, answered)
			select {
			case <-proxy.commitAnswerDropped:
			default:
				t.Fatalf("%s answered status=%d body=%s, and the proxy dropped the answer to no COMMIT of its backend %d, so the case proves nothing",
					write.name, response.Code, response.Body.String(), callPID)
			}
			if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_OUTCOME_UNKNOWN" {
				t.Fatalf("%s whose COMMIT reached Postgres and whose answer was lost: status=%d body=%s, want 503 TRANSACTION_OUTCOME_UNKNOWN: "+
					"the answer says that the outcome is unknown", write.name, response.Code, response.Body.String())
			}
			removed := before
			removed.Artifacts, removed.Updates = 0, 0
			removed.Events++
			removed.Removals++
			testwait.Eventually(t, fmt.Sprintf("the removal whose COMMIT's answer was lost to stand: the document's rows %+v", removed), func() bool {
				return readTransactionRuleRows(t, database, issue.Key, document.ID) == removed
			})

			again := write.send(t, handler, document.ID)
			if code, _ := refusalOf(t, again); again.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
				t.Fatalf("%s sent again after 503 TRANSACTION_OUTCOME_UNKNOWN: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND for the document that went",
					write.name, again.Code, again.Body.String())
			}
			if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != removed {
				t.Fatalf("%s and its second send left the document's rows %+v, from %+v: want one change and one event of the two calls, %+v",
					write.name, after, before, removed)
			}
		})
	}
}

func TestOwnerLockCancellationRetiresTheBoundedBackend(t *testing.T) {
	// Not parallel: the answer and database cleanup have wall-clock bounds.
	testLockCancellationRetiresTheBoundedBackend(t, "owner")
}

func TestRoomLockCancellationRetiresTheBoundedBackend(t *testing.T) {
	// Not parallel: the answer and database cleanup have wall-clock bounds.
	testLockCancellationRetiresTheBoundedBackend(t, "room")
}

func testLockCancellationRetiresTheBoundedBackend(t *testing.T, lock string) {
	t.Helper()
	ctx := t.Context()
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "BOUND", "A canceled "+lock+" lock wait", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if lock == "room" {
		err = docs.LockDocumentRoom(ctx, holder, document.ID)
	} else {
		err = store.LockOwner(ctx, holder, store.IssueOwner(issue.Key))
	}
	if err != nil {
		t.Fatalf("hold the %s lock: %v", lock, err)
	}

	proxy := newPostgresProxy(t, deps)
	server, callHandler, callPID := proxiedConnectionServer(t, deps, proxy)
	conn, err := server.deps.Store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pgConn := conn.Conn().PgConn()
	cleanupDone := pgConn.CleanupDone()
	pid := pgConn.PID()
	conn.Release()
	if pid != callPID {
		t.Fatalf("cleanup signal belongs to backend %d, want %d", pid, callPID)
	}
	started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
		return removeDocument(t, callHandler, document.ID)
	})
	if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, answered); early {
		t.Fatalf("delete answered before it queued: %d %s", response.Code, response.Body.String())
	}
	const limit = expectedTransactionBound + 500*time.Millisecond
	backendGone := observeBackendRetirement(t, database, callPID, started.Add(limit))
	var canceled bool
	if err := holder.QueryRow(ctx, `select pg_cancel_backend($1)`, callPID).Scan(&canceled); err != nil || !canceled {
		t.Fatalf("control did not cancel the exact waiting backend %d: canceled=%v err=%v", callPID, canceled, err)
	}
	response := answerWithin(t, "delete canceled while waiting on the "+lock+" lock", started, 0, limit, answered)
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("canceled delete: status=%d body=%s, want 503 TRANSACTION_TIMEOUT", response.Code, response.Body.String())
	}
	backendGone()
	testwait.Receive(t, "the canceled transaction's PostgreSQL connection cleanup", cleanupDone)
	if count := proxy.cancelDials.Load(); count != 0 {
		t.Fatalf("closing backend %d after its %s-lock cancellation dialed %d additional PostgreSQL cancel connections", callPID, lock, count)
	}
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
		t.Fatalf("canceled delete changed the document's rows from %+v to %+v", before, after)
	}
}

// A delete sent under an Idempotency-Key runs the keyed layer's step that marks the key committed
// inside its transaction, just before its COMMIT (markRequestKeyCommitted, store.WithBeforeCommit).
// The proxy passes that step's statement to Postgres and drops everything Postgres sends after it,
// so the bound ends the transaction while the step waits for its answer, and the COMMIT is never
// sent. The call answers 503 TRANSACTION_TIMEOUT, since nothing was written, not
// TRANSACTION_OUTCOME_UNKNOWN; once Postgres has ended the call's backend the document's rows are
// as they were, and the delete sent again under the same key removes the document.
func TestAKeyedDeleteStoppedInItsCommitStepAnswersTransactionTimeout(t *testing.T) {
	// Not parallel: the answer and database cleanup have wall-clock bounds.
	const limit = expectedTransactionBound + 500*time.Millisecond
	const key = "keyed-delete"
	handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
	issue := createInteractionIssue(t, handler, "BOUND", "A keyed delete whose commit step the bound ends", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	proxy := newPostgresProxy(t, deps)
	callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
	proxy.dropAnswersFromStatementOf(callPID, "update request_keys set committed_at")
	started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
		return keyedRequest(t, callHandler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil, "alice", key)
	})
	backendGone := observeBackendRetirement(t, database, callPID, started.Add(limit))
	response := answerWithin(t, "a keyed delete whose commit step's answer the proxy drops", started, expectedTransactionBound, limit, answered)
	select {
	case <-proxy.statementAnswerDropped:
	default:
		t.Fatalf("the keyed delete answered status=%d body=%s, and the proxy dropped the answer to no commit step of its backend %d, so the case proves nothing",
			response.Code, response.Body.String(), callPID)
	}
	if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("a keyed delete the bound stopped in its commit step, before its COMMIT: status=%d body=%s, want 503 TRANSACTION_TIMEOUT: "+
			"nothing was written", response.Code, response.Body.String())
	}
	backendGone()
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
		t.Fatalf("a keyed delete that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v", before, after)
	}

	again := keyedRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil, "alice", key)
	if again.Code != http.StatusNoContent {
		t.Fatalf("the keyed delete sent again under the same key after 503 TRANSACTION_TIMEOUT: status=%d body=%s, want 204",
			again.Code, again.Body.String())
	}
	removed := before
	removed.Artifacts, removed.Updates = 0, 0
	removed.Events++
	removed.Removals++
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != removed {
		t.Fatalf("the keyed delete and its second send left the document's rows %+v, from %+v: want one change and one event, %+v",
			after, before, removed)
	}
}

const lateLockWaitStart = 3 * time.Second

// The observation runs alongside the request. Its own timestamps bound the proof even if
// the test goroutine receives the HTTP answer or the observation result late.
func observeBackendRetirement(t *testing.T, database *store.Store, pid uint32, by time.Time) func() {
	t.Helper()
	ctx := t.Context()
	started := make(chan struct{})
	observed := make(chan error, 1)
	go func() {
		observed <- waitForBackendRetirement(ctx, database, pid, by, started)
	}()
	testwait.Receive(t, "the first PostgreSQL backend sample", started)
	return func() {
		t.Helper()
		if err := testwait.Receive(t, "the PostgreSQL backend observation", observed); err != nil {
			t.Fatal(err)
		}
	}
}

func waitForBackendRetirement(ctx context.Context, database *store.Store, pid uint32, by time.Time, started chan<- struct{}) error {
	const pace = 10 * time.Millisecond
	ticker := time.NewTicker(pace)
	defer ticker.Stop()
	for first := true; ; first = false {
		read := time.Now()
		var open, locks bool
		err := database.Pool.QueryRow(ctx, `
			select exists (select from pg_stat_activity where pid = $1),
				exists (select from pg_locks where pid = $1)`, pid,
		).Scan(&open, &locks)
		if first {
			close(started)
		}
		if err != nil {
			return fmt.Errorf("read whether the call's backend %d is open: %w", pid, err)
		}
		received := time.Now()
		if !open && !locks {
			if received.After(by) {
				return fmt.Errorf("the call's session is gone by the bound plus 0.5 s: unproved for backend %d. The first clean read started %s relative to the deadline and arrived %s after it",
					pid, read.Sub(by).Round(time.Millisecond), received.Sub(by).Round(time.Millisecond))
			}
			return nil
		}
		if !read.Before(by) {
			return fmt.Errorf("the call's session is gone by the bound plus 0.5 s: backend %d still had session=%v locks=%v in a read started %s past the deadline and took %s",
				pid, open, locks, read.Sub(by).Round(time.Millisecond), received.Sub(read).Round(time.Millisecond))
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func requireOwnerLockFree(t *testing.T, database *store.Store, issueKey string) {
	t.Helper()
	ctx := context.Background()
	later, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a later writer of %s: %v", issueKey, err)
	}
	defer func() { _ = later.Rollback(ctx) }()
	if _, err := later.Exec(ctx, `set local lock_timeout = '200ms'`); err != nil {
		t.Fatalf("bound the later writer's lock wait: %v", err)
	}
	if err := store.LockOwner(ctx, later, store.IssueOwner(issueKey)); err != nil {
		t.Fatalf("a later writer of %s could not take the issue's owner lock within 200 ms: %v", issueKey, err)
	}
}

func TestTransactionRuleAnswerUsesProducerTimeWhenTimerAndAnswerAreReady(t *testing.T) {
	const limit = 5500 * time.Millisecond
	started := time.Now().Add(-time.Minute)
	for _, row := range []struct {
		name             string
		elapsed, minimum time.Duration
		inTime           bool
	}{
		{"expiry before five seconds", 4999 * time.Millisecond, 5 * time.Second, false},
		{"expiry at five seconds", 5 * time.Second, 5 * time.Second, true},
		{"early cancellation", time.Second, 0, true},
		{"answer at the cutoff", 5500 * time.Millisecond, 5 * time.Second, true},
		{"answer after the cutoff", 5501 * time.Millisecond, 5 * time.Second, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			answered := make(chan transactionRuleAnswer, 1)
			answered <- transactionRuleAnswer{response, started.Add(row.elapsed)}
			answer, err := awaitTransactionRuleAnswer(started, row.minimum, limit, answered)
			if answer.ResponseRecorder != response || (err == nil) != row.inTime {
				t.Fatalf("a ready response completed at %s: got response=%p err=%v, want response=%p accepted=%v",
					row.elapsed, answer.ResponseRecorder, err, response, row.inTime)
			}
		})
	}
}

type transactionRuleAnswer struct {
	*httptest.ResponseRecorder
	at time.Time
}

func startTransactionRuleCall(send func() *httptest.ResponseRecorder) (time.Time, <-chan transactionRuleAnswer) {
	started := time.Now()
	answered := make(chan transactionRuleAnswer, 1)
	go func() {
		response := send()
		answered <- transactionRuleAnswer{response, time.Now()}
	}()
	return started, answered
}

func answerWithin(t *testing.T, what string, started time.Time, minimum, limit time.Duration, answered <-chan transactionRuleAnswer) *httptest.ResponseRecorder {
	t.Helper()
	answer, err := awaitTransactionRuleAnswer(started, minimum, limit, answered)
	if err != nil {
		if answer.ResponseRecorder != nil {
			t.Fatalf("%s: %v (status=%d body=%s)", what, err, answer.Code, answer.Body.String())
		}
		t.Fatalf("%s: %v", what, err)
	}
	return answer.ResponseRecorder
}

func awaitTransactionRuleAnswer(started time.Time, minimum, limit time.Duration, answered <-chan transactionRuleAnswer) (transactionRuleAnswer, error) {
	by := started.Add(limit)
	answer, ok := testwait.Within(answered, time.Until(by))
	if !ok {
		return answer, fmt.Errorf("the answer comes before the bound: no answer within %s of the call's start", limit)
	}
	if answer.at.After(by) {
		return answer, fmt.Errorf("the answer comes before the bound: answered after %s, want within %s", answer.at.Sub(started), limit)
	}
	if elapsed := answer.at.Sub(started); elapsed < minimum {
		return answer, fmt.Errorf("answered after %s, before the %s transaction bound ran out", elapsed, minimum)
	}
	return answer, nil
}

func proxiedConnectionHandler(t *testing.T, deps Deps, proxy *postgresProxy) (http.Handler, uint32) {
	t.Helper()
	_, handler, pid := proxiedConnectionServer(t, deps, proxy)
	return handler, pid
}

func proxiedConnectionServer(t *testing.T, deps Deps, proxy *postgresProxy) (*server, http.Handler, uint32) {
	t.Helper()
	config := deps.Store.Pool.Config()
	config.ConnConfig.TLSConfig = nil
	config.ConnConfig.Fallbacks = nil
	config.ConnConfig.DialFunc = proxy.dial
	return oneConnectionServerOn(t, deps, config)
}

const (
	postgresCancelRequestCode = 80877102
	postgresProtocolMajor3    = 3
)

type postgresProxy struct {
	listener               net.Listener
	network, address       string
	armed                  atomic.Uint32
	commitAnswerDropped    chan struct{}
	statementArmed         atomic.Uint32
	statementText          []byte
	statementAnswerDropped chan struct{}
	cancelDials            atomic.Uint32
	mu                     sync.Mutex
	open                   []net.Conn
	served                 sync.WaitGroup
}

func newPostgresProxy(t *testing.T, deps Deps) *postgresProxy {
	t.Helper()
	config := deps.Store.Pool.Config().ConnConfig
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy to Postgres: %v", err)
	}
	proxy := &postgresProxy{listener: listener, commitAnswerDropped: make(chan struct{}), statementAnswerDropped: make(chan struct{})}
	proxy.network, proxy.address = pgconn.NetworkAddress(config.Host, config.Port)
	proxy.served.Go(proxy.accept)
	testcleanup.Add(t, func() {
		_ = listener.Close()
		proxy.mu.Lock()
		for _, conn := range proxy.open {
			_ = conn.Close()
		}
		proxy.mu.Unlock()
		testwait.Returns(t, "every connection of the proxy to Postgres to end", proxy.served.Wait)
	})
	return proxy
}

func (p *postgresProxy) dial(ctx context.Context, _, address string) (net.Conn, error) {
	// pgx dials the established socket's peer for a cancel request. Ordinary
	// connections ask for PostgreSQL's configured address before this redirect.
	if address == p.listener.Addr().String() {
		p.cancelDials.Add(1)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", p.listener.Addr().String())
}

func (p *postgresProxy) dropNextCommitAnswerOf(pid uint32) { p.armed.Store(pid) }

func (p *postgresProxy) dropAnswersFromStatementOf(pid uint32, text string) {
	p.statementText = []byte(text)
	p.statementArmed.Store(pid)
}

func (p *postgresProxy) accept() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.track(client)
		p.served.Go(func() { p.serve(client) })
	}
}

func (p *postgresProxy) track(conn net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = append(p.open, conn)
}

func (p *postgresProxy) serve(client net.Conn) {
	defer func() { _ = client.Close() }()
	reader := bufio.NewReader(client)
	startup, err := readStartupPacket(reader)
	if err != nil || len(startup) < 8 {
		return
	}
	code := binary.BigEndian.Uint32(startup[4:8])
	if code == postgresCancelRequestCode || code>>16 != postgresProtocolMajor3 {
		return
	}
	upstream, err := net.Dial(p.network, p.address)
	if err != nil {
		return
	}
	p.track(upstream)
	defer func() { _ = upstream.Close() }()
	if _, err := upstream.Write(startup); err != nil {
		return
	}
	var pid atomic.Uint32
	var dropping atomic.Bool
	p.served.Go(func() {
		defer func() { _ = client.Close() }()
		p.answer(upstream, client, &pid, &dropping)
	})
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		backend := pid.Load()
		if message[0] == 'Q' && isCommitQuery(message[5:]) {
			if backend != 0 && p.armed.CompareAndSwap(backend, 0) {
				dropping.Store(true)
				close(p.commitAnswerDropped)
			}
		}
		if (message[0] == 'Q' || message[0] == 'P') && backend != 0 && p.statementArmed.Load() == backend &&
			bytes.Contains(message[5:], p.statementText) && p.statementArmed.CompareAndSwap(backend, 0) {
			dropping.Store(true)
			close(p.statementAnswerDropped)
		}
		if _, err := upstream.Write(message); err != nil {
			return
		}
	}
}

func (p *postgresProxy) answer(upstream, client net.Conn, pid *atomic.Uint32, dropping *atomic.Bool) {
	reader := bufio.NewReader(upstream)
	for pid.Load() == 0 {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if message[0] == 'K' && len(message) >= 9 {
			pid.Store(binary.BigEndian.Uint32(message[5:9]))
		}
		if _, err := client.Write(message); err != nil {
			return
		}
	}
	buffer := make([]byte, 32<<10)
	for {
		n, err := reader.Read(buffer)
		if n > 0 && !dropping.Load() {
			if _, err := client.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func readStartupPacket(reader *bufio.Reader) ([]byte, error) {
	var length [4]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 4 {
		return nil, fmt.Errorf("a startup packet of %d bytes", size)
	}
	packet := make([]byte, size)
	copy(packet, length[:])
	_, err := io.ReadFull(reader, packet[4:])
	return packet, err
}

func readTypedMessage(reader *bufio.Reader) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size < 4 {
		return nil, fmt.Errorf("a message of %d bytes", size)
	}
	message := make([]byte, 1+size)
	copy(message, header[:])
	_, err := io.ReadFull(reader, message[5:])
	return message, err
}

func isCommitQuery(body []byte) bool {
	return bytes.EqualFold(bytes.TrimSpace(bytes.TrimRight(body, "\x00")), []byte("commit"))
}

// A failure is answered 503 only where the request's own transaction bound (boundedTransaction)
// ended it. TRANSACTION_TIMEOUT is a statement the bound stopped before its COMMIT: by the
// context's deadline, by Postgres's own limits the bound set (query_canceled for statement_timeout,
// lock_not_available for lock_timeout, and transaction_timeout's FATAL, 25P04, at a statement or
// at the COMMIT), or a COMMIT the bound ended before it was sent, the end of a commit step that ran
// before it (store.BeforeCommitError) among them. TRANSACTION_OUTCOME_UNKNOWN is a COMMIT that was
// sent and whose answer the bound cut off (commitUnderBound). A deadline of another's, a limit of a
// request with no bound, and an error of the request's own once the bound has passed, keep the 500
// every failed statement answers.
func TestOnlyTheBoundOfABoundedTransactionAnswersTransactionTimeout(t *testing.T) {
	t.Parallel()
	past := time.Now().Add(-time.Second)
	ended, endBound := context.WithDeadlineCause(context.Background(), past, errTransactionPastBound)
	defer endBound()
	bound := context.WithValue(ended, transactionBoundKey{}, struct{}{})
	running, endRunning := context.WithTimeoutCause(context.Background(), time.Hour, errTransactionPastBound)
	defer endRunning()
	underWay := context.WithValue(running, transactionBoundKey{}, struct{}{})
	other, endOther := context.WithDeadline(context.Background(), past)
	defer endOther()
	commit := func(ctx context.Context, err error) error {
		return commitUnderBound(ctx, committerFunc(func(context.Context) error { return err }))
	}
	for _, row := range []struct {
		name   string
		ctx    context.Context
		err    error
		status int
		code   string
	}{
		{"the bound's deadline", bound, fmt.Errorf("lock the issue's owner: %w", context.DeadlineExceeded),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"Postgres's statement_timeout under the bound", underWay, &pgconn.PgError{Code: "57014"},
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"Postgres's lock_timeout under the bound", underWay, fmt.Errorf("lock document room: %w", &pgconn.PgError{Code: "55P03"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"Postgres's transaction_timeout under the bound", underWay, fmt.Errorf("lock document room: %w", &pgconn.PgError{Code: "25P04", Severity: "FATAL"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT whose answer the bound cut off", bound, commit(bound, fmt.Errorf("commit: %w", context.DeadlineExceeded)),
			http.StatusServiceUnavailable, "TRANSACTION_OUTCOME_UNKNOWN"},
		{"a COMMIT the bound ended before it was sent", bound, commit(bound, unsentStatement{context.DeadlineExceeded}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a commit step the bound ended before the COMMIT was sent", bound,
			commit(bound, &store.BeforeCommitError{Err: fmt.Errorf("mark an idempotency key committed: %w", context.DeadlineExceeded)}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres refused at its statement_timeout", underWay, commit(underWay, &pgconn.PgError{Code: "57014"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres ended at its transaction_timeout", underWay, commit(underWay, &pgconn.PgError{Code: "25P04", Severity: "FATAL"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a deadline of another's", other, fmt.Errorf("lock the issue's owner: %w", context.DeadlineExceeded),
			http.StatusInternalServerError, "INTERNAL"},
		{"a lock_timeout of a request with no bound", other, &pgconn.PgError{Code: "55P03"},
			http.StatusInternalServerError, "INTERNAL"},
		{"an error of its own once the bound ended", bound, errors.New("remove the document: connection reset"),
			http.StatusInternalServerError, "INTERNAL"},
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(row.ctx, http.MethodDelete, "/api/v1/artifacts/a", nil)
		(&server{}).writeHandlerError(response, request, row.err)
		if refusal := decodeBody[refusedWrite](t, response); response.Code != row.status || refusal.Code != row.code {
			t.Errorf("%s: status=%d body=%s, want %d %s", row.name, response.Code, response.Body.String(), row.status, row.code)
		}
	}
}

// A context that keeps the bound's mark and has lost its deadline, as context.WithoutCancel of a
// boundedTransaction context has, sets no limits: there is no bound left to set, and the time left
// until no deadline would give every statement a limit of 1 ms. It returns before it sends a
// statement, so the transaction is never read.
func TestABoundsMarkWithNoDeadlineSetsNoLimits(t *testing.T) {
	t.Parallel()
	bounded, cancel := boundedTransaction(context.Background())
	defer cancel()
	if err := limitToTransactionBound(context.WithoutCancel(bounded), nil); err != nil {
		t.Fatalf("limits under a context with the bound's mark and no deadline: %v, want none set", err)
	}
}

type committerFunc func(context.Context) error

func (commit committerFunc) Commit(ctx context.Context) error { return commit(ctx) }

type unsentStatement struct{ err error }

func (e unsentStatement) Error() string     { return "not sent: " + e.err.Error() }
func (e unsentStatement) Unwrap() error     { return e.err }
func (e unsentStatement) SafeToRetry() bool { return true }
