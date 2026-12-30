package upkeep_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestZZProbeLocks(t *testing.T) {
	for _, c := range []struct {
		mode string
		runs time.Duration
	}{{"locked-few", 300 * time.Second}, {"batch-locked-few", 300 * time.Second}, {"raw-few", 120 * time.Second}, {"batch-raw-few", 120 * time.Second}, {"api-few", 120 * time.Second}} {
		mode := c.mode
		t.Run(mode, func(t *testing.T) {
			f := openFixture(t, false)
			few, batches := strings.HasSuffix(mode, "-few"), strings.HasPrefix(mode, "batch-")
			mode := strings.TrimSuffix(strings.TrimPrefix(mode, "batch-"), "-few")
			if few {
				exec(t, f.Pool, `create or replace function public.search_upkeep_slot(p_kind text, p_owner text) returns int
					language sql immutable strict parallel safe return pg_catalog.hashtext(p_kind || ':' || p_owner) & 3`)
			}
			f.api(t)
			var issues []model.Issue
			for i := range 12 {
				issues = append(issues, f.create(t, fmt.Sprintf("Issue %d", i), "First text of the document."))
			}
			w, _ := f.worker(t)
			if few {
				w.ReconcileBatchSize(3)
				w.MarkBatchSize(3)
			}
			if batches {
				must(t, w.Activate(t.Context()))
			}
			ctx, cancel := context.WithCancel(t.Context())
			type ran struct {
				rounds int
				failed map[string]int
			}
			done := make(chan ran)
			go func() {
				r := ran{failed: map[string]int{}}
				for ctx.Err() == nil {
					if batches {
						progressed, err := w.Batch(ctx)
						if err != nil && ctx.Err() == nil {
							r.failed[fmt.Sprintf("batch %.200s", err)]++
						}
						if progressed {
							r.rounds++
						}
						continue
					}
					if err := w.Activate(ctx); err != nil && ctx.Err() == nil {
						r.failed[fmt.Sprintf("activate %.200s", err)]++
					} else if err == nil {
						r.rounds++
					}
					if err := w.GateOff(ctx); err != nil && ctx.Err() == nil {
						r.failed["gate off "+err.Error()]++
					}
					if _, err := f.Pool.Exec(ctx, `update search_upkeep_state set marking = false, activated_at = null, older_seen_at = null where id`); err != nil && ctx.Err() == nil {
						r.failed["reset "+err.Error()]++
					}
				}
				done <- r
			}()
			failed, writes, slowest := map[string]int{}, 0, time.Duration(0)
			until := time.Now().Add(c.runs)
			for i := 0; time.Now().Before(until); i++ {
				issue := issues[i%len(issues)]
				if mode != "raw" {
					time.Sleep(time.Duration(10+i*37%90) * time.Millisecond)
				}
				at := time.Now()
				writes++
				if mode == "api" {
					var res int
					var body string
					if i%2 == 0 {
						rec := <-f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": fmt.Sprintf("Title %d", i)})
						res, body = rec.Code, rec.Body.String()
					} else {
						rec := <-f.asyncRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{"ops": []map[string]string{
							{"op": "replace", "find": "text of the document", "with": fmt.Sprintf("%d text of the document", i)}}})
						res, body = rec.Code, rec.Body.String()
					}
					if res >= 300 {
						failed[fmt.Sprintf("%d %.160s", res, body)]++
					}
				} else {
					err := pgx.BeginFunc(t.Context(), f.Pool, func(tx pgx.Tx) error {
						other := issues[(i*5+1)%len(issues)]
						if mode == "locked" {
							if err := store.LockOwners(t.Context(), tx, store.IssueOwner(issue.Key), store.IssueOwner(other.Key)); err != nil {
								return err
							}
						}
						if few && i%3 == 0 {
							for _, key := range []string{issue.Key, other.Key} {
								if _, err := tx.Exec(t.Context(), `update issues set title = $2 where key = $1`, key, fmt.Sprintf("Both %d", i)); err != nil {
									return err
								}
							}
							return nil
						}
						if i%2 == 0 {
							_, err := tx.Exec(t.Context(), `update issues set title = $2 where key = $1`, issue.Key, fmt.Sprintf("Title %d", i))
							return err
						}
						_, err := tx.Exec(t.Context(), `insert into artifact_versions (artifact_id, number, markdown, authors)
							select $1::uuid, max(number) + 1, $2, '[]' from artifact_versions where artifact_id = $1::uuid`, issue.PrimaryArtifactID, fmt.Sprintf("Spec %d", i))
						return err
					})
					if err != nil {
						failed[fmt.Sprintf("%.120s", err.Error())]++
					}
				}
				slowest = max(slowest, time.Since(at))
			}
			cancel()
			r := <-done
			if r.rounds < 10 {
				t.Errorf("only %d rounds of the worker ran", r.rounds)
			}
			exec(t, f.Pool, `select pg_stat_force_next_flush()`)
			time.Sleep(time.Second)
			t.Logf("RESULT %s: %d writes, failed %v, slowest %s; %d switch-ons, failed %v; server deadlocks %d", t.Name(), writes, failed, slowest, r.rounds, r.failed,
				number(t, f, `select deadlocks from pg_stat_database where datname = current_database()`))
		})
	}
}
