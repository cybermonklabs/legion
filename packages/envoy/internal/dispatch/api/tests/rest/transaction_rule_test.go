//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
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
	{name: "a delete", send: apitest.RemoveDocument},
}

// A delete of a document runs under the bound of one server
// transaction (serverTransactionBound), counted from before the issue's owner lock, with
// Postgres's own limits set before that lock. The call reaches Postgres through a proxy that
// refuses every cancel request (postgresProxy), so only those limits can end its transaction on
// the server.
//
// Lock: a second transaction holds the issue's owner lock past the bound. The call answers 503
// TRANSACTION_TIMEOUT within half a second after the bound of its transaction and writes nothing, and
// by then Postgres holds no session or lock of its backend, while the owner lock is still held.
//
// Late lock wait: the owner lock is let go lateLockWaitStart into the bound, and a second
// transaction holds the document's room lock past the bound, so the call's last wait starts late.
// The same answer, by the same time, and the backend gone by then too, so a later writer of the
// issue takes its owner lock: a limit counted from each wait, rather than from the transaction's
// start, would hold the backend there until lateLockWaitStart past the bound.
//
// Commit: the proxy passes the call's COMMIT to Postgres and drops Postgres's answer to it. The
// call answers 503 TRANSACTION_OUTCOME_UNKNOWN, the removal stands, and the call sent again makes
// no second change: one change and one event of the two calls. The case counts from the COMMIT, so it
// holds no limit on the time before it.
func TestDeleteAndRestoreMeetTheTransactionRule(t *testing.T) {
	// Not parallel: it holds each answer to a wall-clock bound, serverTransactionBound plus half a
	limit := core.ServerTransactionBoundForTest + 500*time.Millisecond
	for _, write := range transactionRuleWrites {
		t.Run(write.name+": lock", func(t *testing.T) {
			ctx := t.Context()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
			issue := apitest.CreateInteractionIssue(t, handler, "BOUND", "A write behind a held owner lock", "# Spec\n")
			document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := newPostgresProxy(t, deps.Store)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			started := time.Now()
			call := startTransactionRuleCall(func() *httptest.ResponseRecorder { return write.send(t, callHandler, document.ID) })
			if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, call.answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			begun := transactionStart(t, database, callPID)
			response, answeredAt := answerWithin(t, write.name+" while the issue's owner lock stayed held", begun, limit, call)
			took := answeredAt.Sub(started)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held owner lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			if took < core.ServerTransactionBoundForTest {
				t.Fatalf("%s answered 503 TRANSACTION_TIMEOUT after %s, before the bound of %s ran out",
					write.name, took, core.ServerTransactionBoundForTest)
			}
			requireBackendGoneBy(t, database, callPID, begun.Add(limit))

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
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
			issue := apitest.CreateInteractionIssue(t, handler, "BOUND", "A write whose last lock wait starts late", "# Spec\n")
			document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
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

			proxy := newPostgresProxy(t, deps.Store)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			started := time.Now()
			call := startTransactionRuleCall(func() *httptest.ResponseRecorder { return write.send(t, callHandler, document.ID) })
			if response, early := storetest.WaitForQueuedBehind(t, owner, callPID, call.answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			begun := transactionStart(t, database, callPID)
			testwait.Span(t, time.Until(begun.Add(lateLockWaitStart)), "the second lock wait starts late in the transaction's bound, which PostgreSQL counts in real time")
			select {
			default:
			case response := <-call.answered:
				t.Fatalf("%s answered while the issue's owner lock was held, before %s of its bound: status=%d body=%s",
					write.name, lateLockWaitStart, response.Code, response.Body.String())
			}
			if err := owner.Rollback(ctx); err != nil {
				t.Fatalf("let the issue's owner lock go: %v", err)
			}
			if response, early := storetest.WaitForQueuedBehind(t, room, callPID, call.answered); early {
				t.Fatalf("%s answered before it queued behind the document's room lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			response, answeredAt := answerWithin(t, write.name+" whose wait for the room lock began late", begun, limit, call)
			took := answeredAt.Sub(started)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held room lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			if took < core.ServerTransactionBoundForTest {
				t.Fatalf("%s answered 503 TRANSACTION_TIMEOUT after %s, before the bound of %s ran out",
					write.name, took, core.ServerTransactionBoundForTest)
			}
			requireBackendGoneBy(t, database, callPID, begun.Add(limit))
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
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
			issue := apitest.CreateInteractionIssue(t, handler, "BOUND", "A write whose commit answer is lost", "# Spec\n")
			document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			proxy := newPostgresProxy(t, deps.Store)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			proxy.dropNextCommitAnswerOf(callPID)
			call := startTransactionRuleCall(func() *httptest.ResponseRecorder { return write.send(t, callHandler, document.ID) })
			requireDropped(t, "the answer to the call's COMMIT", proxy.commitAnswerDropped, call.answered)
			response, _ := answerWithin(t, write.name+" whose COMMIT's answer the proxy drops", time.Now(), limit, call)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_OUTCOME_UNKNOWN" {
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
			if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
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

// A delete sent under an Idempotency-Key runs the keyed layer's step that marks the key committed
// inside its transaction, just before its COMMIT (MarkRequestKeyCommitted, store.WithBeforeCommit).
// The proxy passes that step's statement to Postgres and drops everything Postgres sends after it,
// so the bound ends the transaction while the step waits for its answer, and the COMMIT is never
// sent. The call answers 503 TRANSACTION_TIMEOUT, since nothing was written, not
// TRANSACTION_OUTCOME_UNKNOWN; once Postgres has ended the call's backend the document's rows are
// as they were, and the delete sent again under the same key removes the document.
func TestAKeyedDeleteStoppedInItsCommitStepAnswersTransactionTimeout(t *testing.T) {
	// Not parallel: it holds the answer to a wall-clock bound, serverTransactionBound plus half a
	limit := core.ServerTransactionBoundForTest + 500*time.Millisecond
	const key = "keyed-delete"
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "BOUND", "A keyed delete whose commit step the bound ends", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	proxy := newPostgresProxy(t, deps.Store)
	callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
	proxy.dropAnswersFromStatementOf(callPID, "update request_keys set committed_at")
	call := startTransactionRuleCall(func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, callHandler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil, "alice", key)
	})
	begun := writingTransactionStart(t, database, callPID, call.answered)
	requireDropped(t, "the answer to the call's commit step", proxy.statementAnswerDropped, call.answered)
	response, _ := answerWithin(t, "a keyed delete whose commit step's answer the proxy drops", begun, limit, call)
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("a keyed delete the bound stopped in its commit step, before its COMMIT: status=%d body=%s, want 503 TRANSACTION_TIMEOUT: "+
			"nothing was written", response.Code, response.Body.String())
	}
	requireBackendGoneBy(t, database, callPID, begun.Add(limit))
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
		t.Fatalf("a keyed delete that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v", before, after)
	}

	again := apitest.KeyedRequest(t, handler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil, "alice", key)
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

// The delete's last statement evicts another from a statement cache of one, so the store closes that
// one's preparation just before the COMMIT. The proxy drops everything Postgres sends
// after that close, so the bound ends the transaction while the close waits, and the COMMIT is never
// sent: 503 TRANSACTION_TIMEOUT at the bound, and nothing written.
func TestADeleteStoppedInTheCloseBeforeItsCommitAnswersTransactionTimeout(t *testing.T) {
	// Not parallel: it holds the answer to a wall-clock bound, half a second past serverTransactionBound
	limit := core.ServerTransactionBoundForTest + 500*time.Millisecond
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "BOUND", "A delete whose last close the bound ends", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	proxy := newPostgresProxy(t, deps.Store)
	callHandler, callPID := proxiedConnectionHandler(t, deps, proxy, func(config *pgxpool.Config) {
		config.ConnConfig.StatementCacheCapacity = 1
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, closeBeforeCommit{proxy})
	})
	started := time.Now()
	call := startTransactionRuleCall(func() *httptest.ResponseRecorder { return apitest.RemoveDocument(t, callHandler, document.ID) })
	begun := writingTransactionStart(t, database, callPID, call.answered)
	requireDropped(t, "the answer to the call's last close", proxy.closeAnswerDropped, call.answered)
	response, answeredAt := answerWithin(t, "a delete whose last close's answer the proxy drops", begun, limit, call)
	took := answeredAt.Sub(started)
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("a delete the bound stopped in the close before its COMMIT answered after %s: status=%d body=%s, want 503 TRANSACTION_TIMEOUT: "+
			"nothing was written", took, response.Code, response.Body.String())
	}
	if took < core.ServerTransactionBoundForTest {
		t.Fatalf("the delete answered 503 TRANSACTION_TIMEOUT after %s, before the bound of %s ran out", took, core.ServerTransactionBoundForTest)
	}
	requireBackendGoneBy(t, database, callPID, begun.Add(limit))
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
		t.Fatalf("a delete that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v", before, after)
	}
}

type closeBeforeCommit struct{ proxy *postgresProxy }

func (c closeBeforeCommit) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == store.ClearArguments && conn.PgConn().TxStatus() == 'T' {
		c.proxy.closeArmed.Store(conn.PgConn().PID())
	}
	return ctx
}

func (closeBeforeCommit) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A delete whose wait for the document's room lock Postgres cancels, well before the bound and with
// the request still live, answers 503 TRANSACTION_TIMEOUT: a 57014 on a live context reads as the
// bound's (store.ReadCancellation). The delete closes its connection while its transaction still
// holds it, so by the bound plus 0.5 s Postgres holds no session or lock of the call's backend, pgx
// has finished closing the connection and dialed no cancel of its own to do it, and the document's
// rows are as they were. The test's pg_cancel_backend is the cancel, and the connection reports its
// 57014 to a mailbox of one, so the case fails where the bound, and not that cancel, ends the wait.
func TestRoomLockCancellationRetiresTheBoundedBackend(t *testing.T) {
	// Not parallel: it holds the answer to a wall-clock bound.
	testDeleteCancellationRetiresItsBackend(t, "room")
}

// The same as TestRoomLockCancellationRetiresTheBoundedBackend, where the cancel ends the delete's
// statement that deletes the document's stored updates, which waits for a lock on their table.
func TestDeleteStatementCancellationRetiresTheBoundedBackend(t *testing.T) {
	// Not parallel: it holds the answer to a wall-clock bound.
	testDeleteCancellationRetiresItsBackend(t, "stored updates")
}

type transactionRulePgError struct {
	pid     uint32
	code    string
	at      time.Time
	cleanup <-chan struct{}
}

func testDeleteCancellationRetiresItsBackend(t *testing.T, lock string) {
	t.Helper()
	ctx := t.Context()
	limit := core.ServerTransactionBoundForTest + 500*time.Millisecond
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "BOUND", "A delete whose "+lock+" lock wait is canceled", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the %s lock: %v", lock, err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	switch lock {
	case "room":
		err = docs.LockDocumentRoom(ctx, holder, document.ID)
	case "stored updates":
		_, err = holder.Exec(ctx, `lock table doc_updates in share mode`)
	default:
		t.Fatalf("no lock is named %q", lock)
	}
	if err != nil {
		t.Fatalf("hold the %s lock: %v", lock, err)
	}

	proxy := newPostgresProxy(t, deps.Store)
	databaseErrors := make(chan transactionRulePgError, 1)
	callHandler, callPID := proxiedConnectionHandler(t, deps, proxy, func(config *pgxpool.Config) {
		onError := config.ConnConfig.OnPgError
		config.ConnConfig.OnPgError = func(conn *pgconn.PgConn, err *pgconn.PgError) bool {
			select {
			case databaseErrors <- transactionRulePgError{conn.PID(), err.Code, time.Now(), conn.CleanupDone()}:
			default:
			}
			return onError == nil || onError(conn, err)
		}
	})
	call := startTransactionRuleCall(func() *httptest.ResponseRecorder { return apitest.RemoveDocument(t, callHandler, document.ID) })
	if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, call.answered); early {
		t.Fatalf("the delete answered before it queued behind the %s lock: status=%d body=%s", lock, response.Code, response.Body.String())
	}
	begun := transactionStart(t, database, callPID)
	var canceled bool
	if err := holder.QueryRow(ctx, `select pg_cancel_backend($1)`, callPID).Scan(&canceled); err != nil || !canceled {
		t.Fatalf("cancel the waiting backend %d: canceled=%v err=%v", callPID, canceled, err)
	}
	response, _ := answerWithin(t, "a delete whose wait for the "+lock+" lock was canceled", begun, limit, call)
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("a delete whose wait for the %s lock was canceled: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
			lock, response.Code, response.Body.String())
	}
	var got transactionRulePgError
	select {
	case got = <-databaseErrors:
	default:
		t.Fatalf("backend %d reported no error for the cancel of its wait for the %s lock", callPID, lock)
	}
	if got.pid != callPID || got.code != pgerrcode.QueryCanceled || !got.at.Before(begun.Add(core.ServerTransactionBoundForTest)) {
		t.Fatalf("backend %d reported SQLSTATE %s %s into its transaction, want backend %d to report %s before the bound of %s",
			got.pid, got.code, got.at.Sub(begun), callPID, pgerrcode.QueryCanceled, core.ServerTransactionBoundForTest)
	}
	requireBackendGoneBy(t, database, callPID, begun.Add(limit))
	testwait.Receive(t, "pgx to finish closing the canceled delete's connection", got.cleanup)
	if dials := proxy.cancelDials.Load(); dials != 0 {
		t.Fatalf("closing backend %d after the cancel of its wait for the %s lock dialed %d cancel connections, want none", callPID, lock, dials)
	}
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
		t.Fatalf("a delete whose wait for the %s lock was canceled changed the document's rows from %+v to %+v", lock, before, after)
	}
}

const lateLockWaitStart = 1500 * time.Millisecond

func requireBackendGoneBy(t *testing.T, database *store.Store, pid uint32, by time.Time) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("Postgres to hold no session or lock of the call's backend %d", pid), func() (string, bool) {
		read := time.Now()
		var open, locks bool
		if err := database.Pool.QueryRow(context.Background(), `
			select exists (select from pg_stat_activity where pid = $1),
				exists (select from pg_locks where pid = $1)`, pid,
		).Scan(&open, &locks); err != nil {
			t.Fatalf("read whether the call's backend %d is open: %v", pid, err)
		}
		received := time.Now()
		if (open || locks) && read.After(by) {
			t.Fatalf("the call's session is gone by the bound plus 0.5 s: no, backend %d still had a session (%v) or locks (%v) in a read begun %s past it, which took %s, so Postgres did not end its transaction at the bound",
				pid, open, locks, read.Sub(by).Round(time.Millisecond), received.Sub(read).Round(time.Millisecond))
		}
		if !open && !locks && received.After(by) {
			t.Fatalf("the call's session is gone by the bound plus 0.5 s: unproved for backend %d, since the first read that found no session and no lock began %s from that deadline and returned %s after it",
				pid, read.Sub(by).Round(time.Millisecond), received.Sub(by).Round(time.Millisecond))
		}
		return fmt.Sprintf("session=%v locks=%v", open, locks), !open && !locks
	})
}

// The proxy drops before the call can answer, so an answer without a drop means that the case
// proves nothing.
func requireDropped(t *testing.T, what string, dropped <-chan struct{}, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, "the proxy dropped "+what, "the call", answered, func() (struct{}, bool) {
		select {
		case <-dropped:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
}

// writingTransactionStart waits for the call's transaction that writes. A read before it has a
// transaction of its own, which holds no transaction ID. The claim of a request key commits with its
// one statement, so it never stands idle in its transaction.
func writingTransactionStart(t *testing.T, database *store.Store, pid uint32, answered <-chan *httptest.ResponseRecorder) time.Time {
	t.Helper()
	open := testwait.UntilBeforeAnswer(t, "Postgres listed the call's transaction with a write", "the call", answered, func() (*time.Duration, bool) {
		var open *time.Duration
		if err := database.Pool.QueryRow(context.Background(),
			`select max(clock_timestamp() - xact_start) from pg_stat_activity where pid = $1 and backend_xid is not null and state = 'idle in transaction'`, pid,
		).Scan(&open); err != nil {
			t.Fatalf("read when the call's backend %d began its transaction: %v", pid, err)
		}
		return open, open != nil
	})
	return time.Now().Add(-*open)
}

func transactionStart(t *testing.T, database *store.Store, pid uint32) time.Time {
	t.Helper()
	var open time.Duration
	if err := database.Pool.QueryRow(context.Background(),
		`select clock_timestamp() - xact_start from pg_stat_activity where pid = $1`, pid,
	).Scan(&open); err != nil {
		t.Fatalf("read when the call's backend %d began its transaction: %v", pid, err)
	}
	return time.Now().Add(-open)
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

// transactionRuleCall is one call of a case and the time at which it answered. The time is taken
// where the answer is made, so a late answer still reads late when it and the deadline are both
// ready.
type transactionRuleCall struct {
	answered <-chan *httptest.ResponseRecorder
	at       time.Time
}

func startTransactionRuleCall(send func() *httptest.ResponseRecorder) *transactionRuleCall {
	answered := make(chan *httptest.ResponseRecorder, 1)
	call := &transactionRuleCall{answered: answered}
	go func() {
		response := send()
		call.at = time.Now()
		answered <- response
	}()
	return call
}

func answerWithin(t *testing.T, what string, from time.Time, limit time.Duration, call *transactionRuleCall) (*httptest.ResponseRecorder, time.Time) {
	t.Helper()
	response, err := awaitTransactionRuleAnswer(from, limit, call)
	if err != nil {
		t.Fatalf("%s %v", what, err)
	}
	return response, call.at
}

func awaitTransactionRuleAnswer(from time.Time, limit time.Duration, call *transactionRuleCall) (*httptest.ResponseRecorder, error) {
	by := from.Add(limit)
	deadline := time.NewTimer(time.Until(by))
	defer deadline.Stop()
	var response *httptest.ResponseRecorder
	select {
	case response = <-call.answered:
	case <-deadline.C:
		select {
		case response = <-call.answered:
		default:
			return nil, fmt.Errorf("gave no answer within %s, the bound of one server transaction plus 0.5 s: the answer comes before the bound", limit)
		}
	}
	if call.at.After(by) {
		return response, fmt.Errorf("answered %s after its start, past %s, the bound of one server transaction plus 0.5 s: the answer comes before the bound",
			call.at.Sub(from).Round(time.Millisecond), limit)
	}
	return response, nil
}

func TestATransactionRuleAnswerReadsLateByTheTimeItWasMade(t *testing.T) {
	t.Parallel()
	const limit = 5500 * time.Millisecond
	from := time.Now().Add(-time.Minute)
	for _, row := range []struct {
		name     string
		elapsed  time.Duration
		answered bool
		inTime   bool
	}{
		{"an early answer", time.Second, true, true},
		{"an answer at the cutoff", limit, true, true},
		{"an answer past the cutoff", limit + time.Millisecond, true, false},
		{"no answer", 0, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answered := make(chan *httptest.ResponseRecorder, 1)
			sent := httptest.NewRecorder()
			if row.answered {
				answered <- sent
			}
			// The deadline has passed and the answer waits, so a select alone could take either.
			response, err := awaitTransactionRuleAnswer(from, limit, &transactionRuleCall{answered: answered, at: from.Add(row.elapsed)})
			if (err == nil) != row.inTime || row.answered && response != sent {
				t.Fatalf("an answer made %s after its start, with a limit of %s: response %p, err %v; want response %p, in time %t",
					row.elapsed, limit, response, err, sent, row.inTime)
			}
		})
	}
}

func proxiedConnectionHandler(t *testing.T, deps core.Deps, proxy *postgresProxy, configure ...func(*pgxpool.Config)) (http.Handler, uint32) {
	t.Helper()
	config := deps.Store.Pool.Config()
	config.ConnConfig.TLSConfig = nil
	config.ConnConfig.Fallbacks = nil
	config.ConnConfig.DialFunc = proxy.dial
	for _, fn := range configure {
		fn(config)
	}
	_, handler, pid := testserver.OneConnectionServerOn(t, deps, config)
	return handler, pid()
}

// A failure is answered 503 only where the request's own transaction bound (BoundedTransaction or
// core.WithTransactionBound) ended it. TRANSACTION_TIMEOUT is a statement the bound stopped before its COMMIT: by the
// context's deadline, by Postgres's own limits the bound set (query_canceled for statement_timeout,
// read before the bound's deadline or after it, lock_not_available for lock_timeout, and
// transaction_timeout's FATAL, 25P04, at a statement or at the COMMIT), or a COMMIT the bound
// ended before it was sent, the end of a commit step that ran before it (store.BeforeCommitError)
// among them. TRANSACTION_OUTCOME_UNKNOWN is a COMMIT that was sent and whose answer the bound cut
// off (commitUnderBound). A deadline of another's, a limit of a request with no bound, and an error
// of the request's own once the bound has passed, keep the 500 every failed statement answers.
func TestOnlyTheBoundOfABoundedTransactionAnswersTransactionTimeout(t *testing.T) {
	t.Parallel()
	past := time.Now().Add(-time.Second)
	ended, endBound := context.WithDeadlineCause(context.Background(), past, core.ErrTransactionPastBoundForTest)
	defer endBound()
	bound := context.WithValue(ended, core.TransactionBoundKeyForTest{}, struct{}{})
	running, endRunning := context.WithTimeoutCause(context.Background(), time.Hour, core.ErrTransactionPastBoundForTest)
	defer endRunning()
	underWay := context.WithValue(running, core.TransactionBoundKeyForTest{}, struct{}{})
	left, leave := context.WithCancel(underWay)
	leave()
	other, endOther := context.WithDeadline(context.Background(), past)
	defer endOther()
	commit := func(ctx context.Context, err error) error {
		return documents.CommitUnderBoundForTest(ctx, committerFunc(func(context.Context) error { return err }))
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
		{"Postgres's statement_timeout under the bound", underWay, &pgconn.PgError{Code: pgerrcode.QueryCanceled},
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"Postgres's statement_timeout read once the bound's deadline passed", bound, &pgconn.PgError{Code: pgerrcode.QueryCanceled},
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a statement Postgres cancelled under the bound once the client left", left, &pgconn.PgError{Code: pgerrcode.QueryCanceled},
			http.StatusInternalServerError, "INTERNAL"},
		{"Postgres's lock_timeout under the bound", underWay, fmt.Errorf("lock document room: %w", &pgconn.PgError{Code: pgerrcode.LockNotAvailable}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"Postgres's transaction_timeout under the bound", underWay, fmt.Errorf("lock document room: %w", &pgconn.PgError{Code: store.TransactionTimeout, Severity: "FATAL"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT whose answer the bound cut off", bound, commit(bound, fmt.Errorf("commit: %w", context.DeadlineExceeded)),
			http.StatusServiceUnavailable, "TRANSACTION_OUTCOME_UNKNOWN"},
		{"a COMMIT the bound ended before it was sent", bound, commit(bound, unsentStatement{context.DeadlineExceeded}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT rolled back before send at the bound", bound,
			commit(bound, &store.CommitNotSentError{Err: context.DeadlineExceeded}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a commit step the bound ended before the COMMIT was sent", bound,
			commit(bound, &store.BeforeCommitError{Err: fmt.Errorf("mark an idempotency key committed: %w", context.DeadlineExceeded)}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres refused at its statement_timeout", underWay, commit(underWay, &pgconn.PgError{Code: pgerrcode.QueryCanceled}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres ended at its transaction_timeout", underWay, commit(underWay, &pgconn.PgError{Code: store.TransactionTimeout, Severity: "FATAL"}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a deadline of another's", other, fmt.Errorf("lock the issue's owner: %w", context.DeadlineExceeded),
			http.StatusInternalServerError, "INTERNAL"},
		{"a lock_timeout of a request with no bound", other, &pgconn.PgError{Code: pgerrcode.LockNotAvailable},
			http.StatusInternalServerError, "INTERNAL"},
		{"an error of its own once the bound ended", bound, errors.New("remove the document: connection reset"),
			http.StatusInternalServerError, "INTERNAL"},
	} {
		response := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(row.ctx, http.MethodDelete, "/api/v1/artifacts/a", nil)
		api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, request, core.AtTransactionBound(row.ctx, row.err))
		if refusal := apitest.DecodeBody[apitest.RefusedWrite](t, response); response.Code != row.status || refusal.Code != row.code {
			t.Errorf("%s: status=%d body=%s, want %d %s", row.name, response.Code, response.Body.String(), row.status, row.code)
		}
	}
}

func TestAClientEndedBeforeCommitLeavesNoUnknownOutcome(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `create table unsent_commit_probe (id int)`); err != nil {
		t.Fatalf("create the probe table: %v", err)
	}
	written, resume := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	request := aborttest.Serve(t, func(ctx context.Context) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.Background())
		if _, err := tx.Exec(ctx, `insert into unsent_commit_probe values (1)`); err != nil {
			return err
		}
		close(written)
		<-resume
		return documentkit.CommitMarkingUnknown(ctx, tx)
	})
	testwait.Receive(t, "the request's final write to finish before COMMIT", written)
	request.End()
	close(resume)
	err := request.Answer(t, "the request whose client ended before COMMIT")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("commit = %v, want the original cancellation", err)
	}
	var unknown *documentkit.CommitUnknownErrorForTest
	if errors.As(err, &unknown) {
		t.Fatalf("the API marked a rolled-back COMMIT that was never sent as unknown: %v", err)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from unsent_commit_probe`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("probe rows = %d (%v), want none after the rollback", rows, err)
	}
}

// A context that keeps the bound's mark and has lost its deadline, as context.WithoutCancel of a
// BoundedTransaction context has, sets no limits: there is no bound left to set, and the time left
// until no deadline would give every statement a limit of 1 ms. It returns before it sends a
// statement, so the transaction is never read.
func TestABoundsMarkWithNoDeadlineSetsNoLimits(t *testing.T) {
	t.Parallel()
	bounded, cancel := api.BoundedTransactionForTest(context.Background())
	defer cancel()
	if err := core.LimitToTransactionBoundForTest(context.WithoutCancel(bounded), nil); err != nil {
		t.Fatalf("limits under a context with the bound's mark and no deadline: %v, want none set", err)
	}
}

func TestATransactionBegunUnderABoundHasPostgresLimits(t *testing.T) {
	t.Parallel()
	server := &core.Server{Deps: core.Deps{Store: storetest.Open(t)}}
	bounded, cancel := core.BoundedTransaction(testwait.Context(t))
	defer cancel()
	tx, err := server.Begin(bounded)
	if err != nil {
		t.Fatalf("begin under the bound: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, setting := range []string{"transaction_timeout", "statement_timeout", "lock_timeout"} {
		var limited bool
		if err := tx.QueryRow(bounded, `select current_setting($1)::interval between interval '1 ms' and $2::bigint * interval '1 ms'`,
			setting, core.ServerTransactionBoundForTest.Milliseconds()).Scan(&limited); err != nil {
			t.Fatalf("read %s: %v", setting, err)
		}
		if !limited {
			t.Errorf("the transaction has no %s within its bound of %s", setting, core.ServerTransactionBoundForTest)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheBoundOfAWriteCountsItsTransactionAndNotItsWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	server := &core.Server{Deps: core.Deps{Store: storetest.Open(t)}}
	lock := func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner("BOUND-1"))
	}
	first, err := server.BeginInTurn(ctx, lock)
	if err != nil {
		t.Fatalf("open the write that the other one waits for: %v", err)
	}
	defer func() { _ = first.Rollback(context.Background()) }()
	marked, bound := core.WithTransactionBound(ctx)
	var limits []string
	type opened struct {
		tx  pgx.Tx
		err error
	}
	answered := make(chan opened, 1)
	go func() {
		tx, err := server.BeginInTurn(marked, func(ctx context.Context, tx pgx.Tx) error {
			var limit string
			if err := tx.QueryRow(ctx, `show transaction_timeout`).Scan(&limit); err != nil {
				return err
			}
			limits = append(limits, limit)
			return lock(ctx, tx)
		})
		answered <- opened{tx, err}
	}()
	testwait.Eventually(t, "the bounded write to wait with no connection", func() bool {
		return server.Deps.Store.Pool.WritersInMemoryForTest() == 1
	})
	released := time.Now()
	if err := first.Rollback(ctx); err != nil {
		t.Fatalf("end the write that the other one waits for: %v", err)
	}
	second := testwait.Receive(t, "the bounded write to get its turn", answered)
	if second.err != nil {
		t.Fatalf("open the bounded write: %v", second.err)
	}
	defer func() { _ = second.tx.Rollback(context.Background()) }()
	within, cancel := bound.Within(ctx)
	defer cancel()
	if ends, _ := within.Deadline(); ends.Before(released.Add(core.ServerTransactionBoundForTest)) {
		t.Errorf("the bounded write's transaction ends %s after the wait, want the whole bound of %s", ends.Sub(released), core.ServerTransactionBoundForTest)
	}
	if want := core.ServerTransactionBoundForTest.String(); len(limits) < 2 || slices.ContainsFunc(limits, func(limit string) bool { return limit != want }) {
		t.Errorf("the transactions of the bounded write have the transaction_timeout %v, want %s in each of the two or more", limits, want)
	}
}

type committerFunc func(context.Context) error

func (commit committerFunc) Commit(ctx context.Context) error { return commit(ctx) }

type unsentStatement struct{ err error }

func (e unsentStatement) Error() string     { return "not sent: " + e.err.Error() }
func (e unsentStatement) Unwrap() error     { return e.err }
func (e unsentStatement) SafeToRetry() bool { return true }
