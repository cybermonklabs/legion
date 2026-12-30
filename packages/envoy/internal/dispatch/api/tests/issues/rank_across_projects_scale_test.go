//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	scalePlanIssues   = 221230
	scalePlanProjects = 24
	scalePlanPage     = 250
)

func testCrossRankScalePlan(t *testing.T) {
	started := time.Now()
	type phaseTime struct {
		name string
		wall time.Duration
	}
	var phases []phaseTime
	phase, phaseAt := "clone database and start server", started
	advance := func(next string) {
		now := time.Now()
		phases = append(phases, phaseTime{phase, now.Sub(phaseAt)})
		phase, phaseAt = next, now
	}
	t.Cleanup(func() {
		advance("")
		var sum time.Duration
		for _, phase := range phases {
			t.Logf("rank profile phase %q wall_ns=%d", phase.name, phase.wall.Nanoseconds())
			sum += phase.wall
		}
		total := phaseAt.Sub(started)
		t.Logf("rank profile total wall_ns=%d phase_sum_ns=%d unallocated_ns=%d", total.Nanoseconds(), sum.Nanoseconds(), (total - sum).Nanoseconds())
	})
	defer advance("server and database cleanup")
	trace := apitest.NewCrossRankTrace(nil)
	r := testserver.NewCrossRankRig(t, trace)
	advance("create the 24 projects")
	ctx := context.Background()
	projects := make([]string, scalePlanProjects)
	for i := range projects {
		projects[i] = "SC" + string(rune('A'+i))
		apitest.CreateTestProject(t, r.H, projects[i])
	}
	advance("begin fixture transaction")
	tx, err := r.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		advance("fixture transaction rollback on exit")
		tx.Rollback(ctx)
	}()
	fixturePhases := [...]string{"set fixture statement timeout", "set fixture trigger mode", "write 221230 issue rows", "write 221230 resolved rows"}
	for index, statement := range []string{
		`select set_config('statement_timeout', '0', true)`,
		`set local session_replication_role = replica`,
		`insert into issues (key, project_key, number, title, created_by, rank, created_at, route)
		select p.key || '-' || ((g - 1) / $2 + 1), p.key, (g - 1) / $2 + 1, 'Scale issue ' || g,
		       '{"kind":"user","id":"alice"}', lpad(((g * 7919) % 1000003)::text, 7, '0'),
		       timestamptz '2026-01-01' + g * interval '1 second',
		       case when g % 10 = 0 then 'role:infra' end
		from generate_series(1, $1::int) g
		join unnest($3::text[]) with ordinality as p(key, n) on p.n = (g - 1) % $2 + 1`,
		`insert into issue_resolved (issue_key, repo_too_deep) select key, false from issues`,
	} {
		advance(fixturePhases[index])
		args := []any{}
		if strings.Contains(statement, "$1") {
			args = []any{scalePlanIssues, scalePlanProjects, projects}
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed the scale fixture: %v", err)
		}
	}
	advance("commit fixture transaction")
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	advance("analyze issue table")
	if err := testdb.ExecSetupMaintenance(ctx, r.Db.Pool, `analyze issues`); err != nil {
		t.Fatal(err)
	}
	advance("prepare listing statements and rows")
	everyProject, oneProject := []string{"issues_rank_order", "issues_rank_list_order"}, []string{"issues_project_rank_order"}
	var v1Pages []string
	for _, texts := range []api.ListingTextsForTest{api.RankListingsV1ForTest, api.RankProjectListingsV1ForTest} {
		v1Pages = append(v1Pages, api.ListingTextPageForTest(api.ListingTextPairEveryForTest(api.ListingTextsNowForTest(&texts))), api.ListingTextPageForTest(api.ListingTextPairEveryForTest(api.ListingTextsRoutedForTest(&texts))))
	}
	for _, row := range []struct {
		target  string
		indexes []string
	}{
		{"/api/v1/issues?order=rank&limit=250", everyProject},
		{"/api/v1/issues?order=rank&project=" + projects[3] + "&limit=250", oneProject},
		{"/api/v2/issues?sort=rank&limit=250", everyProject},
		{"/api/v2/issues?sort=rank&project=" + projects[3] + "&limit=250", oneProject},
		{"/api/v1/issues?order=rank&route_status=unknown&limit=250", everyProject},
		{"/api/v2/issues?sort=rank&route_status=unknown&limit=250", everyProject},
	} {
		t.Run(strings.TrimPrefix(row.target, "/api/"), func(t *testing.T) {
			advance(row.target + " launch request")
			requestCtx, cancel := context.WithTimeout(ctx, time.Minute)
			defer func() {
				advance(row.target + " finish row")
				cancel()
				advance("between rows and test exit")
			}()
			if end, ok := testwait.GiveUpAt(t); ok {
				t.Logf("rank profile %q testwait budget before request: %s", row.target, time.Until(end))
			}
			answer := r.Send(requestCtx, row.target, http.MethodGet, row.target, nil)
			advance(row.target + " wait for HTTP reply or deadline")
			response := requireCrossRank(t, row.target, answer, http.StatusOK)
			advance(row.target + " decode reply and find page statement")
			if rows, _ := crossRankListed(t, response); len(rows) != scalePlanPage {
				t.Fatalf("%s listed %d rows, want a page of %d", row.target, len(rows), scalePlanPage)
			}
			var page *apitest.CrossRankStatement
			for _, statement := range trace.Of(row.target) {
				if slices.Contains(v1Pages, statement.SQL) || strings.Contains(statement.SQL, "page as materialized") {
					page = &statement
				}
			}
			if page == nil {
				t.Fatalf("%s sent no page statement", row.target)
			}
			within := "CTE page"
			if slices.Contains(v1Pages, page.SQL) {
				within = ""
			}
			advance(row.target + " read custom plan")
			custom := explaintest.AnalyzedPlanUnder(t, ctx, r.Db.Pool, page.SQL, nil, page.Args...)
			advance(row.target + " check custom plan")
			requireRankPagePlan(t, "the plan for the request's values", custom, row.indexes, within, true)
			advance(row.target + " read generic plan")
			generic := genericPlanOf(t, ctx, r, page.SQL)
			advance(row.target + " check generic plan")
			requireRankPagePlan(t, "the generic plan", generic, row.indexes, within, false)
		})
	}
}

func requireRankPagePlan(t *testing.T, subject string, plan json.RawMessage, indexes []string, pageWithin string, analyzed bool) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	sorts := func(node explaintest.Node) bool { return node.Type == "Sort" || node.Type == "Incremental Sort" }
	var scans []string
	ordered := false
	for at, node := range nodes {
		if node.Relation != "issues" || node.Index == "" {
			continue
		}
		sorted, within := false, node.SubplanName
		for cur := nodes[at].Parent; cur >= 0 && within == ""; cur = nodes[cur].Parent {
			if sorts(nodes[cur]) {
				sorted = true
			}
			within = nodes[cur].SubplanName
		}
		scans = append(scans, node.Index+" in "+within)
		ordered = ordered || (slices.Contains(indexes, node.Index) && within == pageWithin && !sorted)
	}
	if !ordered {
		t.Errorf("%s reads the page through no unsorted scan of %v (its index scans of issues: %v):\n%s",
			subject, indexes, scans, explaintest.Outline(t, plan))
	}
	if !analyzed {
		return
	}
	for at, node := range nodes {
		if !sorts(node) {
			continue
		}
		input := 0.0
		for _, child := range nodes {
			if child.Parent == at && child.SubplanName == "" {
				input += child.Rows * max(child.Loops, 1)
			}
		}
		if input > scalePlanPage {
			t.Errorf("%s takes %.0f rows into %s, more than a page of %d:\n%s", subject, input, node, scalePlanPage, explaintest.Outline(t, plan))
		}
	}
}

func genericPlanOf(t *testing.T, ctx context.Context, r *apitest.CrossRankRig, statement string) json.RawMessage {
	t.Helper()
	connection, err := r.Db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	results, err := connection.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+statement).ReadAll()
	if err != nil {
		t.Fatalf("explain the generic plan: %v", err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("explain the generic plan answered %d results", len(results))
	}
	return explaintest.OnePlan(t, results[0].Rows[0][0])
}

func testCrossRankKeyCollation(t *testing.T) {
	ctx := context.Background()
	database := deploymentCollationStore(t)
	var lettersFirst bool
	if err := database.Pool.QueryRow(ctx, `select 'AB1-1'::text < 'AB-2'::text`).Scan(&lettersFirst); err != nil {
		t.Fatal(err)
	}
	if !lettersFirst {
		t.Fatal("the database's collation does not put AB1-1 before AB-2, so it is not the order this subtest turns on")
	}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Store: database})
	r := &apitest.CrossRankRig{T: t, H: handler, Db: database, Projects: map[string]bool{}}
	var keys []string
	for n := 1; n <= 12; n++ {
		rank, ordinal := "zz", 50+n
		if n == 2 || n == 11 || n == 12 {
			rank, ordinal = "M", 1
		}
		keys = append(keys, r.Issue("AB", rank, ordinal))
	}
	other := r.Issue("AB1", "M", 1)
	tied := []string{"AB-11", "AB-12", "AB-2", "AB1-1"}
	if !slices.Contains(keys, "AB-11") || other != "AB1-1" {
		t.Fatalf("fixture keys %v and %s, want AB-1 to AB-12 and AB1-1", keys, other)
	}
	moved := r.Issue("MV", "zzz", 90)
	ofTied := func(rows []string, want []string) []string {
		var out []string
		for _, key := range rows {
			if slices.Contains(want, key) {
				out = append(out, key)
			}
		}
		return out
	}
	for _, row := range []struct {
		target string
		want   []string
	}{
		{"/api/v1/issues?order=rank", tied},
		{"/api/v1/issues?order=rank&project=AB", tied[:3]},
		{"/api/v2/issues?sort=rank", tied},
		{"/api/v2/issues?sort=rank&project=AB", tied[:3]},
	} {
		if got := ofTied(crossRankRowKeys(crossRankPages(t, r.H, row.target)), row.want); !slices.Equal(got, row.want) {
			t.Errorf("%s lists the tied keys %v, want byte order %v", row.target, got, row.want)
		}
	}
	rows, err := r.Db.Pool.Query(ctx, `select key from issues where key = any($1) order by key`, tied)
	if err != nil {
		t.Fatal(err)
	}
	var databaseOrder []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		databaseOrder = append(databaseOrder, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	tiedWithoutMoved := []string{"AB-11", "AB-12", "AB-2", "AB1-1"}
	if got := ofTied(crossRankRowKeys(crossRankPages(t, r.H, "/api/v1/issues")), tiedWithoutMoved); !slices.Equal(got, databaseOrder) {
		t.Errorf("the default order lists the tied keys %v, want the database's own order %v", got, databaseOrder)
	}
	status := crossRankRowKeys(crossRankPages(t, r.H, "/api/v2/issues?sort=status"))
	reverse := crossRankRowKeys(crossRankPages(t, r.H, "/api/v2/issues?sort=-status"))
	slices.Reverse(reverse)
	if !slices.Equal(status, reverse) {
		t.Errorf("sort=-status is not the reverse of sort=status:\n%v\n%v", reverse, status)
	}
	r.Move(moved, "AB-2", "AB1-1")
	withMoved := []string{"AB-11", "AB-12", "AB-2", moved, "AB1-1"}
	if got := ofTied(crossRankRowKeys(crossRankPages(t, r.H, "/api/v1/issues?order=rank")), withMoved); !slices.Equal(got, withMoved) {
		t.Errorf("after the move the order rank lists %v, want %v", got, withMoved)
	}
}

func deploymentCollationStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	adminURL := os.Getenv(storetest.DatabaseURLEnv)
	if override := os.Getenv(os.Getenv(storetest.DatabaseURLFromEnv)); override != "" {
		adminURL = override
	}
	if adminURL == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL must name the test server")
	}
	adminURL = testdb.WithConnectDeadline(t, adminURL)
	server, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal("the admin URL of the Postgres server does not parse")
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		t.Fatalf("connect to the test server on %s: %v", server.Host, err)
	}
	defer admin.Close(ctx)
	var deploymentLocale bool
	if err := admin.QueryRow(ctx, `
		select pg_encoding_to_char(encoding) = 'UTF8' and datlocprovider = 'c'
		   and datcollate in ('en_US.UTF8', 'en_US.utf8', 'en_US.UTF-8')
		   and datctype in ('en_US.UTF8', 'en_US.utf8', 'en_US.UTF-8')
		from pg_database where datname = 'template1'`).Scan(&deploymentLocale); err != nil {
		t.Fatalf("read the template database's locale: %v", err)
	}
	if deploymentLocale {
		return storetest.Open(t)
	}
	name, err := testdb.NewDatabaseName("dispatch_en_us")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "create database "+pgx.Identifier{name}.Sanitize()+
		" template template0 strategy file_copy encoding 'UTF8' lc_collate 'en_US.UTF8' lc_ctype 'en_US.UTF8'"); err != nil {
		t.Fatalf("make a database of production's collation en_US.UTF8 on %s: %v", server.Host, err)
	}
	testcleanup.Add(t, func() {
		dropCtx, cancel := testdb.DropContext(t)
		defer cancel()
		drop, err := pgx.Connect(dropCtx, adminURL)
		if err != nil {
			t.Errorf("connect to drop %s: %v", name, err)
			return
		}
		defer drop.Close(dropCtx)
		if err := testdb.Drop(dropCtx, drop, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatalf("turn JIT off in %s: %v", name, err)
	}
	database, err := store.Open(ctx, testdb.DatabaseURL(*server, name))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	storetest.WithTestDeadline(t, database)
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the en_US database's pool to come back, so the pool closes", database.Pool.Close)
	})
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate %s: %v", name, err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes of %s: %v", name, err)
	}
	return database
}
