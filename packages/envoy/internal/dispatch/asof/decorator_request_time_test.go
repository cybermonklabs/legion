package asof_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A pipeline at a cut prepares each statement Bind changes before its batch (asof.Pipeline), and
// the prepare is that statement's time on the request's line. The test holds issues in access
// exclusive mode, so the prepare of a read of issues waits behind it. Where the prepare answers,
// the test lets the hold go once the prepare has waited held for it, by Postgres's record of when
// the wait began (pg_locks.waitstart), so db_ms is at least held however fast the machine is, and
// the calls are the begin, the statement, which the batch counts, and the rollback. Where a
// statement_timeout of timeout ends the prepare, the hold outlasts it and the batch is never sent,
// so the prepare is its statement's call: db_ms is at least timeout, and the calls are the begin,
// the setting, the prepare and the rollback.
func TestARequestsLineCountsThePrepareOfAPipelineAtACut(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	const held, timeout = 50 * time.Millisecond, 200 * time.Millisecond
	for _, row := range []struct {
		name    string
		setting string
		ends    bool
		dbMS    time.Duration
		calls   int64
	}{
		{name: "a prepare that answered", dbMS: held, calls: 3},
		{name: "a prepare its statement_timeout ended", setting: store.StatementTimeoutSetting(timeout), ends: true, dbMS: timeout, calls: 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin the transaction that holds issues: %v", err)
			}
			letGo := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
			t.Cleanup(letGo)
			if _, err := holder.Exec(context.Background(), "lock table issues in access exclusive mode"); err != nil {
				t.Fatalf("hold issues: %v", err)
			}
			logged := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
			served := make(chan struct{})
			go func() {
				defer close(served)
				accesslog.Handler("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
					atCut := asof.WithCut(r.Context(), asof.CutAt(time.Now()))
					tx, err := database.Pool.Begin(atCut)
					if err != nil {
						t.Errorf("begin at the cut: %v", err)
						return
					}
					defer func() { _ = tx.Rollback(atCut) }()
					if row.setting != "" {
						if _, err := tx.Exec(atCut, row.setting); err != nil {
							t.Errorf("set the statement's timeout: %v", err)
							return
						}
					}
					var count int
					batch := &pgx.Batch{}
					batch.Queue(`select count(*) from issues`).QueryRow(func(row pgx.Row) error { return row.Scan(&count) })
					err = asof.Pipeline(atCut, tx, batch)
					if ended := store.ReadSQLState(err).Is(pgerrcode.QueryCanceled); ended != row.ends || (!row.ends && err != nil) {
						t.Errorf("Pipeline = %v, want its statement_timeout's 57014: %t", err, row.ends)
					}
				}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
			}()
			if !row.ends {
				testwait.Until(t, fmt.Sprintf("the prepare of the read of issues to wait %s behind the hold, or the request to end", held), func() (struct{}, bool) {
					select {
					case <-served:
						return struct{}{}, true
					default:
					}
					var waited bool
					if err := database.Pool.QueryRow(context.Background(), `select exists(select from pg_stat_activity a
						join pg_locks l on l.pid = a.pid and not l.granted
						where a.datname = current_database() and a.pid <> pg_backend_pid() and a.query ilike 'with issues as %'
						  and clock_timestamp() - l.waitstart >= make_interval(secs => $1))`, held.Seconds()).Scan(&waited); err != nil {
						t.Fatalf("read how long the prepare has waited: %v", err)
					}
					return struct{}{}, waited
				})
				letGo()
			}
			testwait.Receive(t, "the request to be served", served)
			letGo()

			lines := accesslogtest.Lines(logged.String())
			if len(lines) != 1 {
				t.Fatalf("want one access-log line, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			read := accesslogtest.Timings(t, lines[0])
			if dbMS := read[0]; dbMS < row.dbMS.Milliseconds() {
				t.Errorf("db_ms = %d, want at least the %d ms the prepare waited behind the hold on issues", dbMS, row.dbMS.Milliseconds())
			}
			if dbCalls := read[1]; dbCalls != row.calls {
				t.Errorf("db_calls = %d, want %d", dbCalls, row.calls)
			}
		})
	}
}
