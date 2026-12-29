//go:build testhooks

package embedqueue

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // its first row shortens coverageStatementTimeout (ShortenCoverageBoundForTest), a package variable that every coverage report reads.
func TestARoundThatCannotReadTheReportWritesOneErrorAndNoCounts(t *testing.T) {
	for _, row := range []struct {
		name   string
		broken func(t *testing.T, database *store.Store) *store.Store
		wait   bool
		error  string
	}{
		{name: "its statement runs past its bound", error: ErrCoverageTimedOut.Error(), broken: func(t *testing.T, database *store.Store) *store.Store {
			t.Cleanup(ShortenCoverageBoundForTest(50 * time.Millisecond))
			hold, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the transaction that holds search_coverage_counts: %v", err)
			}
			t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
			mustExec(t, hold, `lock table search_coverage_counts in access exclusive mode`)
			return database
		}},
		{name: "its counts are behind", error: ErrCoverageFoldBehind.Error(), broken: func(t *testing.T, database *store.Store) *store.Store {
			topUpDeltas(t, database, coverageDeltaBound+1)
			return database
		}},
		{name: "its database refuses the connection", error: "connection refused", broken: func(t *testing.T, database *store.Store) *store.Store {
			closed, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatalf("take a port: %v", err)
			}
			port := closed.Addr().(*net.TCPAddr).Port
			if err := closed.Close(); err != nil {
				t.Fatalf("close the port: %v", err)
			}
			return storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MinConns, config.MinIdleConns = 0, 0
				config.ConnConfig.Host, config.ConnConfig.Port, config.ConnConfig.Fallbacks = "127.0.0.1", uint16(port), nil
			})
		}},
		{name: "no connection comes free", wait: true, error: context.DeadlineExceeded.Error(), broken: func(t *testing.T, database *store.Store) *store.Store {
			single := storetest.SingleConnection(t, database)
			held, err := single.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatalf("hold the worker's one connection: %v", err)
			}
			t.Cleanup(held.Release)
			return single
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssue(t, database, "QUILLHID", "QUILLHID-1", "Marrowglass")
			broken := row.broken(t, database)
			ticks := clocktest.New(reportStart)
			worker := startReport(t, ticks, database, broken, "")
			if row.wait {
				ticks.AwaitArmedAt(t, "the round's bound", reportStart.Add(reportTimeout))
				ticks.Advance(reportTimeout)
			}
			ticks.AwaitArmedAt(t, "the round after the failed one", reportStart.Add(ReportInterval))

			logged := worker.logs.String()
			lines := worker.logs.Lines(`msg="dispatch embedqueue: `)
			if strings.Count(lines, "\n") != 1 || linesFound(refusedRule, lines) != 1 || !strings.Contains(lines, row.error) {
				t.Errorf("the failed round wrote\n%s\nwant one error that says %q", lines, row.error)
			}
			for _, unwanted := range []string{"items=", "lacking=", "failed=", "QUILLHID", "Marrowglass"} {
				if strings.Contains(logged, unwanted) {
					t.Errorf("the log of a failed round holds %q:\n%s", unwanted, logged)
				}
			}
		})
	}
}
