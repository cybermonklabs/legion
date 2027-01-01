//go:build testhooks

package embedqueue

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/kepttriggers"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // its first row shortens coverageStatementTimeout (ShortenCoverageBoundForTest), a package variable that every coverage report reads.
func TestARoundThatCannotReadTheReportWritesOneErrorAndNoCounts(t *testing.T) {
	for _, row := range []struct {
		name   string
		broken func(t *testing.T, database *store.Store) *store.Store
		wait   bool
		says   string
	}{
		{name: "its statement runs past its bound", says: `"cause":` + strconv.Quote(ErrCoverageTimedOut.Error()) + `,"sqlstate":"` + pgerrcode.QueryCanceled + `"`, broken: func(t *testing.T, database *store.Store) *store.Store {
			t.Cleanup(ShortenCoverageBoundForTest(50 * time.Millisecond))
			hold, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the transaction that holds search_coverage_deltas: %v", err)
			}
			t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
			mustExec(t, hold, `lock table search_coverage_deltas in access exclusive mode`)
			return database
		}},
		{name: "its counts are behind", says: `"cause":` + strconv.Quote(ErrCoverageFoldBehind.Error()), broken: func(t *testing.T, database *store.Store) *store.Store {
			topUpDeltas(t, database, coverageDeltaBound+1)
			return database
		}},
		{name: "no recount has ended, and a fold wrote the row of a counted kind", says: `"cause":"no recount of the counts has ended yet"`, broken: func(t *testing.T, database *store.Store) *store.Store {
			mustExec(t, database.Pool, `truncate search_coverage_counts, search_coverage_deltas`)
			seedComponentsArchitecture(t, database.Pool, "QUILLHID", 905)
			insertComponent(t, database.Pool, "QUILLHID", "vault", 905)
			foldCounts(t, database)
			return database
		}},
		{name: "the search upkeep has not filled its counts", says: `"cause":` + strconv.Quote(ErrCoverageNotFilled.Error()), broken: func(t *testing.T, database *store.Store) *store.Store {
			mustExec(t, database.Pool, kepttriggers.DropSQL)
			return database
		}},
		{name: "its database refuses the connection", says: `"cause":"no connection to the database"`, broken: func(t *testing.T, database *store.Store) *store.Store {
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
		{name: "no connection comes free", wait: true, says: `"cause":"no answer in time"`, broken: func(t *testing.T, database *store.Store) *store.Store {
			stalled, release := holdOnlyConnection(t, database)
			t.Cleanup(release)
			return stalled
		}},
		{name: "its database refuses the read in words that quote a key", says: `"cause":"the database refused the read","sqlstate":"` + pgerrcode.InvalidTextRepresentation + `"`, broken: func(t *testing.T, database *store.Store) *store.Store {
			mustExec(t, database.Pool, `alter table search_coverage_deltas rename to kept_search_coverage_deltas`)
			mustExec(t, database.Pool, `
				create function refused_search_coverage_deltas() returns setof kept_search_coverage_deltas language plpgsql as $$
				begin
					raise exception 'invalid input syntax for type uuid: "QUILLHID-1"' using errcode = 'invalid_text_representation',
						detail = 'The row of QUILLDETAIL-1 holds it.', hint = 'Look at QUILLHINT-1.';
				end $$`)
			mustExec(t, database.Pool, `create view search_coverage_deltas as select * from refused_search_coverage_deltas()`)
			return database
		}},
		{name: "it fails for a reason without a name", says: `"cause":"other","types":["*fmt.wrapError",`, broken: func(t *testing.T, database *store.Store) *store.Store {
			closed := storetest.Reopened(t, database, func(*pgxpool.Config) {})
			closed.Pool.Close()
			return closed
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			seedIssue(t, database, "QUILLHID", "QUILLHID-1", "Marrowglass")
			recountCounts(t, database)
			broken := row.broken(t, database)
			ticks := clocktest.New(reportStart)
			worker := startReport(t, ticks, database, broken)
			if row.wait {
				ticks.AwaitArmedAt(t, "the round's bound", reportStart.Add(reportTimeout))
				ticks.Advance(reportTimeout)
			}
			ticks.AwaitArmedAt(t, "the round after the failed one", reportStart.Add(ReportInterval))

			logged := worker.logs.String()
			lines := worker.logs.Lines(`"message":"dispatch embedqueue: `)
			if strings.Count(lines, "\n") != 1 || linesFound(refusedRule, lines) != 1 || !strings.Contains(lines, row.says) {
				t.Errorf("the failed round wrote\n%s\nwant one error that says %s", lines, row.says)
			}
			for _, unwanted := range []string{`"items":`, `"lacking":`, `"failed":`, `"error":`, "QUILL", "Marrowglass"} {
				if strings.Contains(logged, unwanted) {
					t.Errorf("the log of a failed round holds %q:\n%s", unwanted, logged)
				}
			}
		})
	}
}
