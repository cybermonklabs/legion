package api

// Temporary experiment, not for commit: several backends read one cold table at the same moment,
// each under EXPLAIN (ANALYZE, BUFFERS); each scan pins every page once, so each should count
// relpages blocks. Logs how often a scan counts fewer, with and without io_combine_limit = 1.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZForwardedUndercount(t *testing.T) {
	ctx := t.Context()
	opened := storetest.Open(t)
	config := opened.Pool.Config().Copy()
	config.MaxConns = 16
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	database := struct{ Pool *pgxpool.Pool }{pool}
	for _, statement := range []string{
		"create extension if not exists pg_buffercache",
		"create table zz_cold as select g, repeat('y', 500) as pad from generate_series(1, 20000) g",
		"vacuum (analyze, freeze) zz_cold",
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var pages int64
	if err := database.Pool.QueryRow(ctx, "select pg_relation_size('zz_cold') / 8192").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	backends, trials := 8, 20
	if n, err := strconv.Atoi(os.Getenv("ZZ_TRIALS")); err == nil {
		trials = n
	}
	for _, setting := range []string{"", "set local io_combine_limit = 1"} {
		short, scans := 0, 0
		var shortBy []int64
		for range trials {
			if _, err := database.Pool.Exec(ctx, "select pg_buffercache_evict_relation('zz_cold')"); err != nil {
				t.Fatal(err)
			}
			holder, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, "select pg_advisory_lock(4242)"); err != nil {
				t.Fatal(err)
			}
			counts := make([]int64, backends)
			var ready, done sync.WaitGroup
			for at := range backends {
				ready.Add(1)
				done.Add(1)
				go func() {
					defer done.Done()
					connection, err := database.Pool.Acquire(context.WithoutCancel(ctx))
					if err != nil {
						panic(err)
					}
					defer connection.Release()
					message := "begin; set local max_parallel_workers_per_gather = 0; "
					if setting != "" {
						message += setting + "; "
					}
					message += "select pg_advisory_xact_lock_shared(4242); explain (analyze, buffers, timing off, format json) select count(*) from zz_cold; commit"
					ready.Done()
					results, err := connection.Conn().PgConn().Exec(ctx, message).ReadAll()
					if err != nil {
						panic(err)
					}
					var plan []struct {
						Plan struct {
							Plans []struct {
								NodeType string  `json:"Node Type"`
								Hit      float64 `json:"Shared Hit Blocks"`
								Read     float64 `json:"Shared Read Blocks"`
							} `json:"Plans"`
						} `json:"Plan"`
					}
					explained := results[len(results)-2]
					if err := json.Unmarshal(explained.Rows[0][0], &plan); err != nil {
						panic(err)
					}
					scan := plan[0].Plan.Plans[0]
					counts[at] = int64(scan.Hit + scan.Read)
				}()
			}
			ready.Wait()
			for {
				var waiting int
				if err := holder.QueryRow(ctx, "select count(*) from pg_locks where locktype = 'advisory' and objid = 4242 and not granted").Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting == backends {
					break
				}
			}
			if _, err := holder.Exec(ctx, "select pg_advisory_unlock(4242)"); err != nil {
				t.Fatal(err)
			}
			done.Wait()
			holder.Release()
			for _, count := range counts {
				scans++
				if count != pages {
					short++
					shortBy = append(shortBy, pages-count)
				}
			}
		}
		t.Logf("ZZ setting=%q pages=%d scans=%d short=%d short_by=%v", setting, pages, scans, short, shortBy)
		fmt.Fprintln(os.Stderr)
	}
}
