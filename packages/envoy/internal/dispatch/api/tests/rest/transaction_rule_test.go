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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type transactionRuleRows struct {
	Artifacts, Deletions, Updates, Events, Removals int
	DeleteCount, Marked, Restores                   int
}

type transactionRuleSnapshot struct {
	transactionRuleRows
	DeletionRows, UpdateRows, EventRows string
}

func readTransactionRuleRows(t *testing.T, database *store.Store, issueKey, artifactID string) transactionRuleSnapshot {
	t.Helper()
	var rows transactionRuleSnapshot
	if err := database.Pool.QueryRow(context.Background(), `
		with deletion as (select * from artifact_deletions where artifact_id = $2::uuid),
		     updates as (select * from doc_updates where artifact_id = $2::uuid),
		     history as (select * from events where issue_key = $1 or artifact_id = $2::uuid)
		select (select count(*)::int from artifacts where id = $2::uuid),
			(select count(*)::int from deletion),
			(select count(*)::int from updates),
			count(*)::int,
			count(*) filter (where type = 'artifact.removed' and payload->'artifact'->>'id' = $2::text)::int,
			coalesce((select delete_count from deletion), 0),
			(select count(*)::int from deletion where deleted_at is not null),
			count(*) filter (where type = 'artifact.restored' and payload->'artifact'->>'id' = $2::text)::int,
			coalesce((select to_jsonb(deletion)::text from deletion), 'null'),
			coalesce((select jsonb_agg(updates order by version)::text from updates), '[]'),
			coalesce(jsonb_agg(history order by id)::text, '[]')
		from history
	`, issueKey, artifactID).Scan(&rows.Artifacts, &rows.Deletions, &rows.Updates, &rows.Events, &rows.Removals,
		&rows.DeleteCount, &rows.Marked, &rows.Restores, &rows.DeletionRows, &rows.UpdateRows, &rows.EventRows); err != nil {
		t.Fatalf("read the rows of the document %s: %v", artifactID, err)
	}
	return rows
}

var transactionRuleWrites = []struct {
	name               string
	send               func(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder
	markWrite, restore bool
}{
	{name: "a permanent removal", send: apitest.RemoveDocument},
	{name: "a marked delete", markWrite: true, send: apitest.RemoveDocument},
	{name: "a restore", markWrite: true, restore: true,
		send: func(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/restores", nil, "alice")
		}},
}

func transactionRuleFixture(t *testing.T, markWrite, restore bool, title string) (http.Handler, *store.Store, core.Deps, string, model.Artifact) {
	t.Helper()
	options := testserver.TestServerOptions{Settle: apitest.PastTheRun}
	if markWrite {
		options.DocumentDeleteFile = apitest.DocumentDeleteOn(t)
	}
	handler, database, deps := testserver.NewTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, "BOUND", title, "# Spec\n")
	var document model.Artifact
	if markWrite {
		document = apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Draft notes.md", "# Notes\n\nWritten before the delete.\n").Artifact
		if document.Kind != "doc" || document.ID == issue.PrimaryArtifactID {
			t.Fatalf("the written fixture is not a secondary document: %+v", document)
		}
		var written bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select from doc_updates where artifact_id = $1 and content_changed)
		`, document.ID).Scan(&written); err != nil || !written {
			t.Fatalf("written fixture %s has no stored content update: %v", document.ID, err)
		}
	} else {
		document = apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	}
	if restore {
		apitest.RemovedDocument(t, handler, document.ID)
		requireDeletedBy(t, database, document.ID, "user", "alice")
	}
	return handler, database, deps, issue.Key, document
}

func requireDeletedBy(t *testing.T, database *store.Store, artifactID, kind, id string) {
	t.Helper()
	var at *time.Time
	var by []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select d.deleted_at, d.deleted_by from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1`, artifactID).Scan(&at, &by); err != nil {
		t.Fatalf("read the mark of %s: %v", artifactID, err)
	}
	deletedAt, deletedBy, err := model.DeletedPostMark(at, by)
	if err != nil {
		t.Fatalf("decode the mark of %s: %v", artifactID, err)
	}
	if deletedAt == nil || deletedBy == nil || deletedBy.Kind != kind || deletedBy.ID != id {
		t.Fatalf("the mark of %s is at %v by %+v, want it deleted by %s %s", artifactID, deletedAt, deletedBy, kind, id)
	}
}

const expectedTransactionBound = 5 * time.Second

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
	limit := expectedTransactionBound + 500*time.Millisecond
	for _, write := range transactionRuleWrites {
		t.Run(write.name+": lock", func(t *testing.T) {
			ctx := t.Context()
			_, database, deps, issueKey, document := transactionRuleFixture(t, write.markWrite, write.restore, "A write behind a held owner lock")
			before := readTransactionRuleRows(t, database, issueKey, document.ID)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issueKey)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := apitest.NewPostgresProxy(t, deps.Store)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			begun := transactionStart(t, database, callPID)
			by := begun.Add(limit)
			answer, inTime := testwait.Within(answered, time.Until(by))
			if !inTime {
				if err := holder.Rollback(ctx); err != nil {
					t.Errorf("let the issue's owner lock go: %v", err)
				}
				if late, ok := testwait.Within(answered, limit); ok {
					t.Fatalf("%s: the answer comes before the bound: got status=%d body=%s after %s, only once the owner lock was released",
						write.name, late.Code, late.Body.String(), late.at.Sub(started))
				}
				t.Fatalf("%s: the answer comes before the bound: no answer within %s while the owner lock stayed held",
					write.name, limit)
			}
			response := requireTransactionRuleAnswerBy(t, write.name+" behind the owner lock", started, by, answer)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held owner lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			requireBackendGoneBy(t, database, callPID, by)
			testwait.Span(t, time.Until(by), "the owner lock must stay held through the deadline")
			if after := readTransactionRuleRows(t, database, issueKey, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("the issue's owner lock did not stay held through the deadline: %v", err)
			}
		})

		t.Run(write.name+": late lock wait", func(t *testing.T) {
			ctx := t.Context()
			handler, database, deps, issueKey, document := transactionRuleFixture(t, write.markWrite, write.restore, "A write whose last lock wait starts late")
			before := readTransactionRuleRows(t, database, issueKey, document.ID)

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
			if err := store.LockOwner(ctx, owner, store.IssueOwner(issueKey)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			proxy := apitest.NewPostgresProxy(t, deps.Store)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			proxy.KeepBackend(callPID)
			_, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			if response, early := storetest.WaitForQueuedBehind(t, owner, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			begun := transactionStart(t, database, callPID)
			by := begun.Add(limit)
			testwait.Span(t, time.Until(begun.Add(lateLockWaitStart)), "the second lock wait starts late in the transaction's bound, which PostgreSQL counts in real time")
			select {
			default:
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
			requireBackendGoneBy(t, database, callPID, by)
			response := answerWithin(t, write.name+" whose wait for the room lock began late", begun, limit, answered)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held room lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			testwait.Span(t, time.Until(by), "the room lock must stay held beyond the whole-transaction observation window")
			if after := readTransactionRuleRows(t, database, issueKey, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
			requireLaterIssueWrite(t, handler, issueKey)
			if err := room.Rollback(ctx); err != nil {
				t.Fatalf("the document's room lock did not stay held through the later issue write: %v", err)
			}
		})

		t.Run(write.name+": commit", func(t *testing.T) {
			handler, database, deps, issueKey, document := transactionRuleFixture(t, write.markWrite, write.restore, "A write whose commit answer is lost")
			before := readTransactionRuleRows(t, database, issueKey, document.ID)

			proxy := apitest.NewPostgresProxy(t, deps.Store)
			callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
			proxy.DropNextCommitAnswerOf(callPID)
			_, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
				return write.send(t, callHandler, document.ID)
			})
			requireDropped(t, "the answer to the call's COMMIT", proxy.CommitAnswerDropped(), answered)
			dropped := time.Now()
			answer, inTime := testwait.Within(answered, limit)
			if !inTime {
				t.Fatalf("%s whose COMMIT's answer the proxy drops gave no answer within %s of the drop, the bound of one server transaction plus 0.5 s: the answer comes before the bound",
					write.name, limit)
			}
			response := answer.ResponseRecorder
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_OUTCOME_UNKNOWN" {
				t.Fatalf("%s whose COMMIT reached Postgres and whose answer was lost: status=%d body=%s, want 503 TRANSACTION_OUTCOME_UNKNOWN: "+
					"the answer says that the outcome is unknown", write.name, response.Code, response.Body.String())
			}
			written := before.transactionRuleRows
			written.Events++
			switch {
			case write.restore:
				written.Marked = 0
				written.Restores++
			case write.markWrite:
				written.Deletions, written.DeleteCount, written.Marked = 1, 1, 1
				written.Removals++
			default:
				written.Artifacts, written.Updates = 0, 0
				written.Removals++
			}
			requireBackendGoneBy(t, database, callPID, dropped.Add(limit))
			committed := readTransactionRuleRows(t, database, issueKey, document.ID)
			if committed.transactionRuleRows != written {
				t.Fatalf("%s whose COMMIT answer was lost left document rows %+v, want %+v", write.name, committed.transactionRuleRows, written)
			}
			if write.markWrite && committed.UpdateRows != before.UpdateRows {
				t.Fatalf("%s whose COMMIT answer was lost changed doc_updates from %s to %s",
					write.name, before.UpdateRows, committed.UpdateRows)
			}

			again := write.send(t, handler, document.ID)
			switch {
			case write.restore:
				if again.Code != http.StatusOK {
					t.Fatalf("retry of a committed restore: status=%d body=%s, want 200", again.Code, again.Body.String())
				}
			case write.markWrite:
				if again.Code != http.StatusNoContent {
					t.Fatalf("retry of a committed marked delete: status=%d body=%s, want 204", again.Code, again.Body.String())
				}
			default:
				if code, _ := testserver.RefusalOf(t, again); again.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
					t.Fatalf("retry of a committed permanent removal: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", again.Code, again.Body.String())
				}
			}
			if after := readTransactionRuleRows(t, database, issueKey, document.ID); after != committed {
				t.Fatalf("%s changed rows on its second send: after its first send: %+v; after its second send: %+v",
					write.name, committed, after)
			}
		})
	}
}

// The keyed write waits for a database statement before it sends COMMIT, so losing that statement's answer is not an unknown commit.
func TestAKeyedDeleteStoppedInItsCommitStepAnswersTransactionTimeout(t *testing.T) {
	limit := expectedTransactionBound + 500*time.Millisecond
	const key = "keyed-delete"
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "BOUND", "A keyed delete whose commit step the bound ends", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	proxy := apitest.NewPostgresProxy(t, deps.Store)
	callHandler, callPID := proxiedConnectionHandler(t, deps, proxy)
	proxy.DropAnswersFromStatementOf(callPID, "update request_keys set committed_at")
	_, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, callHandler, http.MethodDelete, "/api/v2/artifacts/"+document.ID, nil, "alice", key)
	})
	begun := writingTransactionStart(t, database, callPID, answered)
	requireDropped(t, "the answer to the call's commit step", proxy.StatementAnswerDropped(), answered)
	response := answerWithin(t, "a keyed delete whose commit step's answer the proxy drops", begun, limit, answered)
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
	removed := before.transactionRuleRows
	removed.Artifacts, removed.Updates = 0, 0
	removed.Events++
	removed.Removals++
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after.transactionRuleRows != removed {
		t.Fatalf("the keyed delete and its second send left the document's rows %+v, from %+v: want one change and one event, %+v",
			after.transactionRuleRows, before.transactionRuleRows, removed)
	}
}

// The delete's last statement evicts another from a statement cache of one, so the store closes that
// one's preparation just before the COMMIT. The proxy drops everything Postgres sends
// after that close, so the bound ends the transaction while the close waits, and the COMMIT is never
// sent: 503 TRANSACTION_TIMEOUT at the bound, and nothing written.
func TestADeleteStoppedInTheCloseBeforeItsCommitAnswersTransactionTimeout(t *testing.T) {
	// Not parallel: it holds the answer to a wall-clock bound, half a second past serverTransactionBound
	limit := expectedTransactionBound + 500*time.Millisecond
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "BOUND", "A delete whose last close the bound ends", "# Spec\n")
	document := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	before := readTransactionRuleRows(t, database, issue.Key, document.ID)

	proxy := apitest.NewPostgresProxy(t, deps.Store)
	callHandler, callPID := proxiedConnectionHandler(t, deps, proxy, func(config *pgxpool.Config) {
		config.ConnConfig.StatementCacheCapacity = 1
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, closeBeforeCommit{proxy})
	})
	started, answered := startTransactionRuleCall(func() *httptest.ResponseRecorder {
		return apitest.RemoveDocument(t, callHandler, document.ID)
	})
	begun := writingTransactionStart(t, database, callPID, answered)
	requireDropped(t, "the answer to the call's last close", proxy.CloseAnswerDropped(), answered)
	response := answerWithin(t, "a delete whose last close's answer the proxy drops", begun, limit, answered)
	took := time.Since(started)
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "TRANSACTION_TIMEOUT" {
		t.Fatalf("a delete the bound stopped in the close before its COMMIT answered after %s: status=%d body=%s, want 503 TRANSACTION_TIMEOUT: "+
			"nothing was written", took, response.Code, response.Body.String())
	}
	if took < expectedTransactionBound {
		t.Fatalf("the delete answered 503 TRANSACTION_TIMEOUT after %s, before the bound of %s ran out", took, expectedTransactionBound)
	}
	requireBackendGoneBy(t, database, callPID, begun.Add(limit))
	if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
		t.Fatalf("a delete that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v", before, after)
	}
}

type closeBeforeCommit struct{ proxy *apitest.PostgresProxy }

func (c closeBeforeCommit) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == store.ClearArguments && conn.PgConn().TxStatus() == 'T' {
		c.proxy.DropAnswersAfterCloseOf(conn.PgConn().PID())
	}
	return ctx
}

func (closeBeforeCommit) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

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

func requireDropped(t *testing.T, what string, dropped <-chan struct{}, answered <-chan transactionRuleAnswer) {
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
func writingTransactionStart(t *testing.T, database *store.Store, pid uint32, answered <-chan transactionRuleAnswer) time.Time {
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

func requireLaterIssueWrite(t *testing.T, handler http.Handler, issueKey string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments",
		map[string]any{"body": "The later issue write took its owner lock."}, "alice").WithContext(ctx)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("a later write to %s could not take the issue's owner lock: status=%d body=%s",
			issueKey, response.Code, response.Body.String())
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
		answered <- transactionRuleAnswer{send(), time.Now()}
	}()
	return started, answered
}

func answerWithin(t *testing.T, what string, started time.Time, limit time.Duration, answered <-chan transactionRuleAnswer) *httptest.ResponseRecorder {
	t.Helper()
	answer, err := awaitTransactionRuleAnswer(started, limit, answered)
	if err != nil {
		t.Fatalf("%s: the answer comes before the bound: %v", what, err)
	}
	return requireTransactionRuleAnswerBy(t, what, started, started.Add(limit), answer)
}

func awaitTransactionRuleAnswer(from time.Time, limit time.Duration, answered <-chan transactionRuleAnswer) (transactionRuleAnswer, error) {
	by := from.Add(limit)
	answer, ok := testwait.Within(answered, time.Until(by))
	if !ok {
		return answer, fmt.Errorf("no answer within %s of the call's start", limit)
	}
	if answer.at.After(by) {
		return answer, fmt.Errorf("answered %s after its start, past %s, the bound of one server transaction plus 0.5 s",
			answer.at.Sub(from).Round(time.Millisecond), limit)
	}
	return answer, nil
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
			answered := make(chan transactionRuleAnswer, 1)
			sent := httptest.NewRecorder()
			if row.answered {
				answered <- transactionRuleAnswer{sent, from.Add(row.elapsed)}
			}
			// The deadline has passed and the answer waits, so a select alone could take either.
			answer, err := awaitTransactionRuleAnswer(from, limit, answered)
			if (err == nil) != row.inTime || row.answered && answer.ResponseRecorder != sent {
				t.Fatalf("an answer made %s after its start, with a limit of %s: response %p, err %v; want response %p, in time %t",
					row.elapsed, limit, answer.ResponseRecorder, err, sent, row.inTime)
			}
		})
	}
}

func requireTransactionRuleAnswerBy(t *testing.T, what string, started, by time.Time, answer transactionRuleAnswer) *httptest.ResponseRecorder {
	t.Helper()
	if answer.at.After(by) {
		t.Fatalf("%s: the answer comes before the bound: got status=%d body=%s after %s, want within %s",
			what, answer.Code, answer.Body.String(), answer.at.Sub(started), by.Sub(started))
	}
	if elapsed := answer.at.Sub(started); elapsed < expectedTransactionBound {
		t.Fatalf("%s answered in %s, before the %s transaction bound ended", what, elapsed, expectedTransactionBound)
	}
	return answer.ResponseRecorder
}

func proxiedConnectionHandler(t *testing.T, deps core.Deps, proxy *apitest.PostgresProxy, configure ...func(*pgxpool.Config)) (http.Handler, uint32) {
	t.Helper()
	config := deps.Store.Pool.Config()
	config.ConnConfig.TLSConfig = nil
	config.ConnConfig.Fallbacks = nil
	config.ConnConfig.DialFunc = proxy.Dial
	for _, fn := range configure {
		fn(config)
	}
	_, handler, pid := testserver.OneConnectionServerOn(t, deps, config)
	return handler, pid()
}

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
		{"a COMMIT whose answer the bound cut off", bound, documents.BoundedCommitErrorForTest(bound, fmt.Errorf("commit: %w", context.DeadlineExceeded)),
			http.StatusServiceUnavailable, "TRANSACTION_OUTCOME_UNKNOWN"},
		{"a COMMIT the bound ended before it was sent", bound, documents.BoundedCommitErrorForTest(bound, unsentStatement{context.DeadlineExceeded}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT rolled back before send at the bound", bound,
			documents.BoundedCommitErrorForTest(bound, &store.CommitNotSentError{Err: context.DeadlineExceeded}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a commit step the bound ended before the COMMIT was sent", bound,
			documents.BoundedCommitErrorForTest(bound, &store.BeforeCommitError{Err: fmt.Errorf("mark an idempotency key committed: %w", context.DeadlineExceeded)}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres refused at its statement_timeout", underWay, documents.BoundedCommitErrorForTest(underWay, &pgconn.PgError{Code: pgerrcode.QueryCanceled}),
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a COMMIT Postgres ended at its transaction_timeout", underWay, documents.BoundedCommitErrorForTest(underWay, &pgconn.PgError{Code: store.TransactionTimeout, Severity: "FATAL"}),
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
		api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, request, row.err)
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

type unsentStatement struct{ err error }

func (e unsentStatement) Error() string { return "not sent: " + e.err.Error() }

func (e unsentStatement) Unwrap() error { return e.err }

func (e unsentStatement) SafeToRetry() bool { return true }
