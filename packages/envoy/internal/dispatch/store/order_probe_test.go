//go:build testhooks

package store

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestProbeTheOrderOfWritesAndSteps(t *testing.T) {
	for _, processes := range []int{1, 2} {
		for _, loads := range []bool{false, true} {
			t.Run(fmt.Sprintf("processes=%d/edit-loads=%t", processes, loads), func(t *testing.T) {
				database, issue := openTestStore(t), turnIssues(1)[0]
				limits := defaultTurnLimits
				limits.GiveWay = 500 * time.Millisecond
				api := newTurnProcess(t, database, "probe-api", limits)
				worker := api
				if processes == 2 {
					worker = newTurnProcess(t, database, "probe-worker", limits)
				}
				began := time.Now()
				var mu sync.Mutex
				var events []string
				note := func(what string) {
					mu.Lock()
					defer mu.Unlock()
					events = append(events, fmt.Sprintf("%5dms %s", time.Since(began).Milliseconds(), what))
				}
				var all sync.WaitGroup
				write := func(after time.Duration, what string, begin func(ctx context.Context) (pgx.Tx, error)) {
					all.Go(func() {
						time.Sleep(after)
						note(what + " asks")
						ctx := turnRequestContext(t)
						tx, err := begin(ctx)
						if err != nil {
							t.Errorf("%s: %v", what, err)
							return
						}
						note(what + " GOES")
						time.Sleep(20 * time.Millisecond)
						if err := tx.Commit(ctx); err != nil {
							t.Errorf("%s: %v", what, err)
						}
					})
				}
				write(300*time.Millisecond, "edit", func(ctx context.Context) (pgx.Tx, error) {
					if !loads {
						return api.pool.BeginInTurn(ctx, lockEach(issue))
					}
					return api.pool.BeginInTurnLoading(ctx, TurnLoad{Owner: issue, Key: "doc", Load: func(context.Context) error {
						note("edit loads")
						time.Sleep(150 * time.Millisecond)
						return nil
					}}, lockEach(issue))
				})
				for n := range 4 {
					write(time.Duration(400+20*n)*time.Millisecond, fmt.Sprintf("comment %d", n+1), func(ctx context.Context) (pgx.Tx, error) {
						return api.pool.BeginInTurn(ctx, lockEach(issue))
					})
				}
				pass := WithBackgroundPass(turnBackground(t))
				for n := range 6 {
					if err := worker.pool.InBackground(pass, BackgroundStep{
						Name: "block-index", Subject: "large", Opening: lockAtMost([]Owner{issue}),
						Work: func(context.Context, pgx.Tx) error {
							note(fmt.Sprintf("STEP %d goes", n+1))
							time.Sleep(time.Second)
							note(fmt.Sprintf("STEP %d ends", n+1))
							return nil
						},
					}); err != nil {
						t.Fatal(err)
					}
				}
				all.Wait()
				t.Log("\n" + strings.Join(events, "\n"))
			})
		}
	}
}
