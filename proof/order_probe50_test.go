//go:build testhooks

package store

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The pass has used up its time to give way before its first batch. Each round: batch 1 works until
// four writes of the other process wait, and the count is of the writes that go after batch 2.
func TestProbeHowManyWaitingWritesGoAfterTheNextBatch(t *testing.T) {
	for _, processes := range []int{2} {
		for _, length := range []time.Duration{5 * time.Millisecond, 20 * time.Millisecond, 100 * time.Millisecond} {
			t.Run(fmt.Sprintf("processes=%d/write=%s", processes, length), func(t *testing.T) {
				database, issue := openTestStore(t), turnIssues(1)[0]
				api := newTurnProcess(t, database, "probe-api", defaultTurnLimits)
				worker := api
				if processes == 2 {
					worker = newTurnProcess(t, database, "probe-worker", defaultTurnLimits)
				}
				after, rounds := map[int]int{}, 200
				for range rounds {
					pass := WithBackgroundPass(turnBackground(t))
					backgroundPassOf(pass).gaveWay.Store(int64(defaultTurnLimits.GiveWay))
					var all sync.WaitGroup
					var mu sync.Mutex
					done, left := 0, 0
					step := func(work func()) {
						if err := worker.pool.InBackground(pass, BackgroundStep{
							Name: "block-index", Subject: "large", Opening: lockAtMost([]Owner{issue}),
							Work: func(context.Context, pgx.Tx) error { work(); return nil },
						}); err != nil {
							t.Fatal(err)
						}
					}
					step(func() {
						for range 4 {
							all.Go(func() {
								ctx := turnRequestContext(t)
								tx, err := api.pool.BeginInTurn(ctx, lockEach(issue))
								if err != nil {
									t.Error(err)
									return
								}
								time.Sleep(length)
								mu.Lock()
								done++
								mu.Unlock()
								if err := tx.Commit(ctx); err != nil {
									t.Error(err)
								}
							})
						}
						time.Sleep(60 * time.Millisecond)
					})
					step(func() {
						mu.Lock()
						left = 4 - done
						mu.Unlock()
					})
					all.Wait()
					after[left]++
				}
				t.Logf("RESULT of %d rounds, writes that went after batch 2: 0 in %d, 1 in %d, 2 in %d, 3 in %d, 4 in %d", rounds, after[0], after[1], after[2], after[3], after[4])
			})
		}
	}
}
