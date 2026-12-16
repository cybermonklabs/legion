package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// transactionRuleRows is what a delete or a restore of the document could have written, read
// from the database: the document's row, its row of artifact_deletions, its stored appends
// (doc_updates) and the events of its issue and of the document.
type transactionRuleRows struct {
	Artifacts, Deletions, Updates, Events int
}

func readTransactionRuleRows(t *testing.T, database *store.Store, issueKey, artifactID string) transactionRuleRows {
	t.Helper()
	var rows transactionRuleRows
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*)::int from artifacts where id = $2::uuid),
			(select count(*)::int from artifact_deletions where artifact_id = $2::uuid),
			(select count(*)::int from doc_updates where artifact_id = $2::uuid),
			(select count(*)::int from events where issue_key = $1 or artifact_id = $2::uuid)
	`, issueKey, artifactID).Scan(&rows.Artifacts, &rows.Deletions, &rows.Updates, &rows.Events); err != nil {
		t.Fatalf("read the rows of the document %s: %v", artifactID, err)
	}
	return rows
}

// R10 of dispatch://INFRA-9179/spec: a delete and a restore of a document each run under the
// bound of one server transaction (serverTransactionBound), counted from before the issue's owner
// lock, so one that waits on that lock past the bound is rolled back on the server and answered
// 503 TRANSACTION_TIMEOUT, within the bound plus half a second, having written nothing. Each
// request runs on a backend of its own, which the test watches queue behind the lock it holds and
// then leave that queue while the lock is still held. Without the bound the request waits for the
// lock, and the case fails on its answer's time.
func TestDeleteAndRestoreMeetTheTransactionRule(t *testing.T) {
	// Not parallel: it holds each answer to a wall-clock bound, serverTransactionBound plus half a
	// second, which the package's parallel tests can make a loaded machine miss.
	for _, write := range []struct {
		name string
		send func(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder
	}{
		{name: "a delete", send: removeDocument},
		{name: "a restore", send: func(t *testing.T, handler http.Handler, artifactID string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/restores", nil, "alice")
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			ctx := t.Context()
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "BOUND", "A write behind a held owner lock", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Draft notes")
			before := readTransactionRuleRows(t, database, issue.Key, document.ID)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
			}
			defer holder.Rollback(context.Background())
			if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
				t.Fatalf("hold the issue's owner lock: %v", err)
			}

			callHandler, callPID := oneConnectionHandler(t, deps)
			started := time.Now()
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- write.send(t, callHandler, document.ID) }()
			if response, early := storetest.WaitForQueuedBehind(t, holder, callPID, answered); early {
				t.Fatalf("%s answered before it queued behind the issue's owner lock: status=%d body=%s",
					write.name, response.Code, response.Body.String())
			}
			limit := serverTransactionBound + 500*time.Millisecond
			deadline := time.NewTimer(time.Until(started.Add(limit)))
			defer deadline.Stop()
			var response *httptest.ResponseRecorder
			select {
			case response = <-answered:
			case <-deadline.C:
				t.Fatalf("%s gave no answer within %s of its start, the bound of one server transaction plus 0.5 s, "+
					"while the issue's owner lock stayed held: the answer comes before the bound", write.name, limit)
			}
			took := time.Since(started)
			refusal := decodeBody[refusedWrite](t, response)
			if response.Code != http.StatusServiceUnavailable || refusal.Code != "TRANSACTION_TIMEOUT" {
				t.Fatalf("%s behind the held owner lock: status=%d body=%s, want 503 TRANSACTION_TIMEOUT",
					write.name, response.Code, response.Body.String())
			}
			if took < serverTransactionBound {
				t.Fatalf("%s answered 503 TRANSACTION_TIMEOUT after %s, before the bound of %s ran out",
					write.name, took, serverTransactionBound)
			}
			// The transaction ended on the server, not only in this process: the request's backend
			// no longer waits for the lock, which the test still holds.
			testwait.Until(t, "the request's backend to leave the queue behind the issue's owner lock while it is still held (its lock waits)",
				func() (string, bool) {
					queued, err := storetest.QueuedBehind(ctx, holder, callPID)
					if err != nil {
						t.Fatalf("read whether the request's backend %d still waits: %v", callPID, err)
					}
					waits, err := storetest.LockWaitsOf(ctx, holder, callPID)
					if err != nil {
						t.Fatalf("read the lock waits of the request's backend %d: %v", callPID, err)
					}
					return waits, !queued
				})

			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("let the issue's owner lock go: %v", err)
			}
			if after := readTransactionRuleRows(t, database, issue.Key, document.ID); after != before {
				t.Fatalf("%s that answered 503 TRANSACTION_TIMEOUT changed the document's rows from %+v to %+v",
					write.name, before, after)
			}
		})
	}
}

// A failure is answered 503 TRANSACTION_TIMEOUT only where the request's own transaction bound
// (boundedTransaction) ended it: a statement ended at a bound, by the context's deadline or by
// Postgres's query_canceled, under a context whose cause is that bound. A deadline of another's,
// and an error of the request's own once the bound has passed, keep the 500 every failed statement
// answers.
func TestOnlyTheBoundOfABoundedTransactionAnswersTransactionTimeout(t *testing.T) {
	t.Parallel()
	past := time.Now().Add(-time.Second)
	bound, endBound := context.WithDeadlineCause(context.Background(), past, errTransactionPastBound)
	defer endBound()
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
		{"a statement Postgres cancelled once the bound ended", bound, &pgconn.PgError{Code: "57014"},
			http.StatusServiceUnavailable, "TRANSACTION_TIMEOUT"},
		{"a deadline of another's", other, fmt.Errorf("lock the issue's owner: %w", context.DeadlineExceeded),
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
