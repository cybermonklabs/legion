//go:build testhooks

package closes_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestCloseReadsAsIs(t *testing.T) {
	t.Parallel()
	const closesUntilAPlanIsKept, spread, ceiling = 7, 50, 300
	orders := map[string]int{"FEW": 20, "MANY": 5_000}
	routes := []closeRoute{patchRoute, stateRoute}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	closing := map[string][]string{}
	for project, size := range orders {
		closing[project] = apitest.CreateListedIssues(t, handler, project, len(routes)*closesUntilAPlanIsKept)
		apitest.SeedExec(t, database, "the order of "+project, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			select $1 || '-' || n, $1, n, 'In the order', 'todo', '{"kind":"user","id":"alice"}', 'm' || lpad(n::text, 5, '0')
			  from generate_series(1001, 1000 + $2::int) n`, project, size)
		apitest.SeedExec(t, database, "the issues to close", `update issues set status = 'in_progress' where key = any($1)`, closing[project])
	}
	apitest.SeedExec(t, database, "the tables' statistics", `analyze issues, issue_links, events`)
	single := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["jit"] = "off"
	})
	closer, _ := otherProcess(t, single, docs.Deps{Settle: time.Hour})
	for at, route := range routes {
		t.Run([]string{"PATCH", "PUT state"}[at], func(t *testing.T) {
			read := map[string]int64{}
			for project := range orders {
				for _, issue := range closing[project][at*closesUntilAPlanIsKept:][:closesUntilAPlanIsKept] {
					before := apitest.TableRowsRead(t, single, "issues")
					apitest.RequireTaken(t, "close "+issue, route.send(t, closer, issue, "done"), http.StatusOK)
					after := apitest.TableRowsRead(t, single, "issues")
					t.Logf("CLOSE %s %s read %d", t.Name(), issue, after-before)
					read[project] = max(read[project], after-before)
				}
			}
			if few, many := read["FEW"], read["MANY"]; few <= 0 || many <= 0 || max(few, many) > ceiling || max(few, many)-min(few, many) > spread {
				t.Errorf("a close read up to %d rows of issues with %d in the order and up to %d with %d, want each above zero and at most %d, and the two at most %d apart",
					few, orders["FEW"], many, orders["MANY"], ceiling, spread)
			}
		})
	}
}

func TestCloseReadsSeedersEnded(t *testing.T) {
	t.Parallel()
	const closesUntilAPlanIsKept, spread, ceiling = 7, 50, 300
	orders := map[string]int{"FEW": 20, "MANY": 5_000}
	routes := []closeRoute{patchRoute, stateRoute}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	closing := map[string][]string{}
	for project, size := range orders {
		closing[project] = apitest.CreateListedIssues(t, handler, project, len(routes)*closesUntilAPlanIsKept)
		apitest.SeedExec(t, database, "the order of "+project, `
			insert into issues (key, project_key, number, title, status, created_by, rank)
			select $1 || '-' || n, $1, n, 'In the order', 'todo', '{"kind":"user","id":"alice"}', 'm' || lpad(n::text, 5, '0')
			  from generate_series(1001, 1000 + $2::int) n`, project, size)
		apitest.SeedExec(t, database, "the issues to close", `update issues set status = 'in_progress' where key = any($1)`, closing[project])
	}
	apitest.SeedExec(t, database, "the tables' statistics", `analyze issues, issue_links, events`)
	apitest.SeedExec(t, database, "the end of the other connections", `
		select pg_terminate_backend(pid, 5000) from pg_stat_activity
		 where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid()`)
	apitest.SeedExec(t, database, "the reads of this connection", `select pg_stat_force_next_flush()`)
	single := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["jit"] = "off"
	})
	closer, _ := otherProcess(t, single, docs.Deps{Settle: time.Hour})
	for at, route := range routes {
		t.Run([]string{"PATCH", "PUT state"}[at], func(t *testing.T) {
			read := map[string]int64{}
			for project := range orders {
				for _, issue := range closing[project][at*closesUntilAPlanIsKept:][:closesUntilAPlanIsKept] {
					before := apitest.TableRowsRead(t, single, "issues")
					apitest.RequireTaken(t, "close "+issue, route.send(t, closer, issue, "done"), http.StatusOK)
					after := apitest.TableRowsRead(t, single, "issues")
					t.Logf("CLOSE %s %s read %d", t.Name(), issue, after-before)
					read[project] = max(read[project], after-before)
				}
			}
			if few, many := read["FEW"], read["MANY"]; few <= 0 || many <= 0 || max(few, many) > ceiling || max(few, many)-min(few, many) > spread {
				t.Errorf("a close read up to %d rows of issues with %d in the order and up to %d with %d, want each above zero and at most %d, and the two at most %d apart",
					few, orders["FEW"], many, orders["MANY"], ceiling, spread)
			}
		})
	}
}

func TestAnArchitectsCloseStagesTheOrdersThatItMoves(t *testing.T) {
	t.Parallel()
	rig := deliveredWorkRig(t)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	blocker := rig.Issue(t, nil, root, "testing")
	apitest.SetBoardRank(t, rig.Database, blocker, "m")
	waiter := apitest.RankOrderIssues(t, rig.Handler, rig.Database, "SIDE", "a")[0]
	apitest.PatchRankOrderIssue(t, rig.Handler, waiter, map[string]any{"status": "in_progress", "needs_add": []string{blocker}})
	deliver(t, rig, blocker, 70)

	comment := map[string]any{"comment": "The work is on main."}
	accepted := verifiedCloseBody(t, rig, blocker, comment)
	for _, write := range []struct {
		name   string
		send   func()
		staged []string
	}{
		{"a refused close", func() {
			testserver.WantCloseRefused(t, sendClose(t, architect, root, verifiedCloseBody(t, rig, root, comment)), apicode.CloseChildOpen)
		}, nil},
		{"the close", func() {
			testserver.WantClosed(t, sendClose(t, architect, blocker, accepted), core.CloseOutcomeClosedForTest)
		}, []string{apitest.BrokerTestProject, "SIDE"}},
		{"the repeated close", func() {
			testserver.WantClosed(t, sendClose(t, architect, blocker, accepted), core.CloseOutcomeClosedForTest)
		}, nil},
	} {
		apitest.SeedExec(t, rig.Database, "forget the orders staged so far", `delete from delivery_rank_order_wakes`)
		write.send()
		var staged []string
		var withTheComment int
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select array_agg(w.project_key order by w.project_key), count(*) filter (where w.writer = c.xmin::text::bigint)
			  from delivery_rank_order_wakes w left join comments c on c.issue_key = $1`, blocker).Scan(&staged, &withTheComment); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(staged, write.staged) || withTheComment != len(staged) {
			t.Errorf("%s staged the orders of %v, %d of them in the transaction of its comment, want all of %v", write.name, staged, withTheComment, write.staged)
		}
	}
}
