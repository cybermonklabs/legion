//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A renumbering move whose COMMIT wrote but whose answer from PostgreSQL never came does not tell
// its caller that nothing changed: before and after its 5 seconds end, it answers 500, as any write
// whose commit has no known outcome.
func TestARenumberingMoveWhoseCommitAnswerIsLostIsNotRefused(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "the connection fails inside the 5 seconds"
		if late {
			name = "the connection fails after the 5 seconds"
		}
		t.Run(name, func(t *testing.T) {
			h, db, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
			r := &apitest.CrossRankRig{T: t, H: h, Db: db, Projects: map[string]bool{}}
			a, b, moved := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("PP", "z", 3)
			before := r.Snapshot()
			proxy := newPostgresProxy(t, deps.Store)
			handler, pid := proxiedConnectionHandler(t, deps, proxy)
			proxy.dropNextCommitAnswerOf(pid)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b), "alice").WithContext(ctx)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, request)
				answer <- w
			}()
			testwait.Receive(t, "the proxy to drop the answer to the move's COMMIT", proxy.commitAnswerDropped)
			testwait.Until(t, "the move whose answer was lost to be stored", func() (struct{}, bool) {
				return struct{}{}, r.Snapshot().Cursor > before.Cursor
			})
			if late {
				timer := time.NewTimer(issuekit.RenumberRetryWindow + 200*time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
				case early := <-answer:
					t.Fatalf("the move answered before its connection failed: %d %s", early.Code, early.Body)
				}
			}
			proxy.mu.Lock()
			for _, conn := range proxy.open {
				_ = conn.Close()
			}
			proxy.mu.Unlock()
			got := testwait.Receive(t, "the move with no answer to its COMMIT to answer", answer)
			after := r.Snapshot()
			code, _ := testserver.RefusalOf(t, got)
			if ctx.Err() != nil {
				t.Fatal("the request's context ended, so the answer is not one a waiting caller reads")
			}
			if slices.Equal(before.Cards, after.Cards) || after.Cursor != before.Cursor+2 {
				t.Fatalf("the move did not store its change and its two events: cards %v -> %v, events %d -> %d",
					before.Cards, after.Cards, before.Cursor, after.Cursor)
			}
			if got.Code != http.StatusInternalServerError {
				t.Fatalf("the move committed and its answer was lost: HTTP %d %s, want 500", got.Code, code)
			}
		})
	}
}

// The lock_timeout that a renumbering move sets before its commit holds for that transaction alone:
// the next transaction on the same connection reads the connection's own lock_timeout.
func TestARenumberingMovesCommitLockTimeoutEndsWithItsTransaction(t *testing.T) {
	for _, commit := range []bool{true, false} {
		name := "after a rollback"
		if commit {
			name = "after a commit"
		}
		t.Run(name, func(t *testing.T) {
			_, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
			ctx := context.Background()
			conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			var before, during, after string
			if err := conn.QueryRow(ctx, `show lock_timeout`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := issuekit.RenumberingCommitForTest(ctx, clock.Real(), tx); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&during); err != nil {
				t.Fatal(err)
			}
			if during == before {
				t.Fatalf("the commit's lock_timeout stayed %s", during)
			}
			if commit {
				err = tx.Commit(ctx)
			} else {
				err = tx.Rollback(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			next, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Rollback(ctx)
			if err := next.QueryRow(ctx, `show lock_timeout`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("lock_timeout %s before, %s in the move, %s in the next transaction", before, during, after)
			}
		})
	}
}
