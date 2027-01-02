//go:build testhooks

package goingrun

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAClaimRaisesTheShapeOfARunThePreviousReleaseQueued claims runs saved at shape 1, which notes no
// sources, and at shape 2, which notes them. An Ask run and an Auto-review run with nothing stored go
// to their mode's shape, so a build that claims only its older shape takes neither once it waits again.
// A run with a step saved at shape 2 goes to its mode's shape too. A run with a step saved at shape 1
// keeps it, since nothing notes where that step came from.
func TestAClaimRaisesTheShapeOfARunThePreviousReleaseQueued(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), storetest.Open(t).Pool
	for _, tc := range []struct {
		name, mode string
		shape      int
		saved      bool
		want       int
	}{
		{"an Ask run with nothing stored at shape 1", ModeAsk, 1, false, AskShape},
		{"an Auto-review run with nothing stored at shape 1", ModeAutoReview, 1, false, AutoReviewShape},
		{"an Ask run with a step saved at shape 1", ModeAsk, 1, true, 1},
		{"an Ask run with nothing stored at shape 2", ModeAsk, 2, false, AskShape},
		{"an Auto-review run with a step saved at shape 2", ModeAutoReview, 2, true, AutoReviewShape},
	} {
		run := createTestRun(t, pool, "alice")
		execTest(t, pool, `update going_runs set shape = $2, mode = $3 where id = $1`, run.ID, tc.shape, tc.mode)
		if tc.saved {
			execTest(t, pool, `insert into going_run_steps (run_id, step, kind, body, note) values ($1, 1, 'model', '{}', 'Read')`, run.ID)
		}
		claimed := claimTestRun(t, pool, "head", run.ID)
		if err := ReleaseClaim(ctx, pool, run.ID, claimed.LeaseToken); err != nil {
			t.Fatal(err)
		}
		var shape int
		if err := pool.QueryRow(ctx, `select shape from going_runs where id = $1`, run.ID).Scan(&shape); err != nil {
			t.Fatal(err)
		}
		if claimed.Shape != tc.want || shape != tc.want {
			t.Errorf("%s: the claim answered shape %d and the queued run holds %d; want %d", tc.name, claimed.Shape, shape, tc.want)
		}
		if err := Stop(ctx, pool, run.ID, atSignIn("alice"), "the next case"); err != nil {
			t.Fatal(err)
		}
	}
}
