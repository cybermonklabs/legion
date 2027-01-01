//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestACloseReadsNoOrder(t *testing.T) {
	t.Parallel()
	const spread = 50
	orders := map[string]int{"FEW": 20, "MANY": 600}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	closing := map[string][]string{}
	for project, size := range orders {
		closing[project] = apitest.CreateListedIssues(t, handler, project, 2)
		apitest.SeedExec(t, database, "the order of "+project, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			select $1 || '-' || n, $1, n, 'In the order', 'todo', '{"kind":"user","id":"alice"}', 'm' || lpad(n::text, 4, '0')
			  from generate_series(1001, 1000 + $2::int) n`, project, size)
		apitest.SeedExec(t, database, "the issues to close", `update issues set status = 'in_progress' where key = any($1)`, closing[project])
	}
	apitest.SeedExec(t, database, "the tables' statistics", `analyze issues, issue_links, events`)
	single := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
		config.ConnConfig.RuntimeParams["jit"] = "off"
	})
	closer, _ := otherProcess(t, single, docs.Deps{Settle: time.Hour})
	for at, route := range []closeRoute{patchRoute, stateRoute} {
		t.Run([]string{"PATCH", "PUT state"}[at], func(t *testing.T) {
			read := map[string]int64{}
			for project := range orders {
				before := issueRowsRead(t, single)
				apitest.RequireTaken(t, "close "+closing[project][at], route.send(t, closer, closing[project][at], "done"), http.StatusOK)
				read[project] = issueRowsRead(t, single) - before
			}
			if few, many := read["FEW"], read["MANY"]; few <= 0 || many <= 0 || max(few, many)-min(few, many) > spread {
				t.Errorf("a close read %d rows of issues with %d in the order and %d with %d, want both above zero and at most %d apart",
					few, orders["FEW"], many, orders["MANY"], spread)
			}
		})
	}
}

func issueRowsRead(t *testing.T, single *store.Store) int64 {
	t.Helper()
	apitest.SeedExec(t, single, "flush the connection's statistics", `select pg_stat_force_next_flush()`)
	var rows int64
	if err := single.Pool.QueryRow(t.Context(), `
		select seq_tup_read + coalesce(idx_tup_fetch, 0) from pg_stat_user_tables where relname = 'issues'
	`).Scan(&rows); err != nil {
		t.Fatal(fmt.Errorf("read the statistics of issues: %w", err))
	}
	return rows
}
