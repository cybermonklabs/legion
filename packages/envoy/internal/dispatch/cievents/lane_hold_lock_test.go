package cievents

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Both writers of a head's holds, a backfill's HoldHead and the intake's hold when a status
// replaces one made before the activation, take the head's hold lock before they write either
// hold table, so they write the two tables in one order and cannot deadlock on each other's rows.
// While another transaction holds the lock of H, each writer waits for it, and writes once it is
// released.
//
// Mutant (fails): a writer that writes its rows before it takes the head's lock (it returns while
// the lock is held).
func TestBothHoldWritersTakeTheHeadsLockFirst(t *testing.T) {
	pool, _ := bareTestPool(t)
	activateBackfilled(t, pool, 1, "first", 1)
	activated := latestActivation(t, pool)
	sha := headSHA(95)
	statusAt(t, pool, sha, "ci/x", 950, activated.Add(-time.Hour), 2)
	replacing := statusAnswer(t, sha, "ci/x", []testStatus{{sha: sha, context: "ci/x", state: "failure", id: 951, created: activated.Add(time.Hour)}},
		1, time.Now(), 3)
	waitsForTheLock := func(what string, write func(ctx context.Context) error) {
		t.Helper()
		holder, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext('ci_lane_head_holds'), hashtext(lower($1) || '@' || $2))`,
			testRepo, sha); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- write(context.Background()) }()
		returned := false
		var writeErr error
		testwait.Until(t, what+" to wait for the head's hold lock, or to return", func() (string, bool) {
			select {
			case writeErr = <-done:
				returned = true
				return "returned", true
			default:
			}
			var waiting int
			err := pool.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting)
			return fmt.Sprintf("waiting=%d, err=%v", waiting, err), err == nil && waiting > 0
		})
		if returned {
			t.Errorf("%s wrote while another transaction held the head's hold lock (%v), want it to wait for the lock first", what, writeErr)
		}
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !returned {
			if err := testwait.Receive(t, what+" to write once the lock is released", done); err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
	}
	waitsForTheLock("HoldHead", func(ctx context.Context) error {
		return HoldHead(ctx, pool, HeadHold{Activation: 1, Repo: testRepo, SHA: sha, Kind: contracts.GithubCheckRun,
			Cause: "backfill:reading:lock", StreamEpoch: testEpoch, StreamSeq: 5})
	})
	waitsForTheLock("the intake's hold of a replaced status", func(ctx context.Context) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := testHandlers[replacing.Kind].Apply(ctx, tx, replacing); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if !headHeld(t, pool, sha) {
		t.Errorf("after both writers H reads %v, want it held", reasonsAt(t, pool, sha))
	}
}
