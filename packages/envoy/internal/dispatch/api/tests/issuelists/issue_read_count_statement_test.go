//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func doubleCounts(baseline refs.CountStatement) refs.CountStatement {
	return func(statement, toKind string, excludeKinds []string, one bool) string {
		return `select to_id, (n * 2)::int from (` +
			baseline(statement, toKind, excludeKinds, one) + `) doubled(to_id, n)`
	}
}

// If this test fails because it is brittle, delete it.
func TestIssueReadAnswerUnchangedInEveryForm(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()

	apitest.CreateReferenceAPIProject(t, handler, "SEED")
	create := func(fields map[string]any) string {
		t.Helper()
		fields["project"] = "SEED"
		return apitest.CreateIssue(t, handler, fields, "alice").Key
	}
	issue := create(map[string]any{"title": "Counted by every arm of its backlinks"})
	create(map[string]any{"title": "Child of the counted issue", "parent": issue})
	blocked := create(map[string]any{"title": "Waits on the counted issue"})
	if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocked, map[string]any{
		"blocked_by": []string{issue},
	}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("block an issue on the counted one: status=%d body=%s", patched.Code, patched.Body.String())
	}
	issues := apitest.LinkSeedIssues{
		Project: "SEED", Issue: issue,
		Host:      create(map[string]any{"title": "Holds what cites the counted issue"}),
		CitedAsk:  apitest.CreateIssueAsk(t, handler, issue, "Is this ask cited?"),
		CitingAsk: apitest.CreateIssueAsk(t, handler, issue, "Does this ask cite the issue?"),
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	seed := apitest.WriteLinkSeed(t, tx, issues)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	cut := asof.CutAt(now)

	atMain := refstest.Main16d6d3e2Statement(t)
	twice := doubleCounts(atMain)
	read := func(reader model.Actor, target string, trees bool, rewrite refs.CountStatement) string {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, reader.ID)
		if trees {
			request.Header.Set(texttrees.Header, "1")
		}
		if rewrite != nil {
			request = request.WithContext(refs.WithCountStatement(request.Context(), rewrite))
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s (trees %v): status=%d body=%s", target, reader.ID, trees, response.Code, response.Body.String())
		}
		return response.Body.String()
	}

	for _, reader := range []model.Actor{seed.Author, seed.Reader} {
		for _, form := range []struct {
			name   string
			target string
			trees  bool
			live   bool
		}{
			{name: "a plain read", target: "/api/v1/issues/" + issue, live: true},
			{name: "a plain read with trees", target: "/api/v1/issues/" + issue, trees: true, live: true},
			{name: "a read at a past time", target: testserver.WithAsOf(t, "/api/v1/issues/"+issue, cut)},
			{name: "a read at a past time with trees", target: testserver.WithAsOf(t, "/api/v1/issues/"+issue, cut), trees: true},
		} {
			oracle := read(reader, form.target, form.trees, atMain)
			if got := read(reader, form.target, form.trees, nil); got != oracle {
				t.Errorf("%s as %s answered\n%s\nwhere main's statement at 16d6d3e2 answered\n%s", form.name, reader.ID, got, oracle)
			}
			control := read(reader, form.target, form.trees, twice)
			switch {
			case form.live && control == oracle:
				t.Errorf("%s as %s answered main's answer at 16d6d3e2 with counts doubled, so the comparison cannot tell a wrong count:\n%s",
					form.name, reader.ID, control)
			case !form.live && control != oracle:
				t.Errorf("%s as %s answered otherwise with counts doubled, though a read at a past time sends no count:\n%s\nwhere main's statement at 16d6d3e2 answered\n%s",
					form.name, reader.ID, control, oracle)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestIssueReadMatchesPreChangeCountForSeveralIssuesAndViewers(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	defer profileIssueRead(t, database)()
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "PARITY")
	apitest.SeedPeople(t, database, "carol")
	create := func(title string) string {
		t.Helper()
		return apitest.CreateIssue(t, handler, map[string]any{"project": "PARITY", "title": title}, "alice").Key
	}
	type viewer struct {
		name, login string
		shared      bool
	}
	viewers := []viewer{
		{name: "shared token", shared: true},
		{name: "person", login: "bob"},
		{name: "author", login: "alice"},
		{name: "unrelated person", login: "carol"},
	}
	var parityReads int
	defer func() {
		if !t.Failed() {
			if parityReads != 304 {
				t.Fatalf("compared %d issue read pairs, want 304", parityReads)
			}
			t.Logf("literal preparation matched %d HTTP response bodies", parityReads)
		}
	}()
	read := func(who viewer, target string, trees bool, rewrite refs.CountStatement) string {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, who.login)
		if who.shared {
			request.Header.Set("Authorization", "Bearer agent-token")
		}
		if trees {
			request.Header.Set(texttrees.Header, "1")
		}
		if rewrite != nil {
			request = request.WithContext(refs.WithCountStatement(request.Context(), rewrite))
		}
		stock := httptest.NewRecorder()
		handler.ServeHTTP(stock, request.WithContext(issues.WithIssueReadPlanningBaselineProbe(request.Context())))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if stock.Code != response.Code || stock.Body.String() != response.Body.String() {
			t.Fatalf("GET %s as %s: literal %d %s differs from prepared %d %s", target, who.name, stock.Code, stock.Body.String(), response.Code, response.Body.String())
		}
		parityReads++
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s (trees %v): status=%d body=%s", target, who.name, trees, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	count := func(body string) *int {
		t.Helper()
		var answer struct {
			Count *int `json:"referenced_by_count"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("decode issue count: %v: %s", err, body)
		}
		return answer.Count
	}
	type issueFixture struct {
		key    string
		seeded bool
	}
	var issues []issueFixture
	for _, name := range []string{"first", "second"} {
		key := create("Count parity for " + name + " issue")
		host := create("Sources for " + name + " issue")
		seedIssues := apitest.LinkSeedIssues{
			Project: "PARITY", Issue: key, Host: host,
			CitedAsk:  apitest.CreateIssueAsk(t, handler, key, "Cited ask for "+name+" issue?"),
			CitingAsk: apitest.CreateIssueAsk(t, handler, key, "Citing ask for "+name+" issue?"),
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s seed: %v", name, err)
		}
		apitest.WriteLinkSeed(t, tx, seedIssues)
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s seed: %v", name, err)
		}

		before := make(map[string]int, len(viewers))
		for _, who := range viewers {
			n := count(read(who, "/api/v1/issues/"+key, false, nil))
			if n == nil {
				t.Fatalf("%s issue's default count is null for %s", name, who.name)
			}
			before[who.name] = *n
		}
		if before["author"] != before["person"]+2 {
			t.Errorf("%s issue's count is %d for its author and %d for another person, want 2 more for the author: a private block and a private comment link to the issue",
				name, before["author"], before["person"])
		}
		var comment string
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body)
			values ($1, $2::jsonb, 'visibility count fixture') returning id::text
		`, host, apitest.LinkSeedAuthor).Scan(&comment); err != nil {
			t.Fatalf("create %s visibility comment: %v", name, err)
		}
		for position, block := range []struct{ id, visibility string }{
			{"project", "project"}, {"private", "author"}, {"absent", ""},
		} {
			node := "comment/" + comment + "#" + block.id
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
				values ($1::uuid, $2, $3, $4, 'paragraph', 'sha', 'excerpt', now(), 1, now())
			`, comment, block.id, node, position); err != nil {
				t.Fatalf("create %s block of %s issue: %v", block.id, name, err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind)
				values ($1::uuid, $2, $3, 'issue', $4, 'mentions')
			`, comment, block.id, node, key); err != nil {
				t.Fatalf("link %s block of %s issue: %v", block.id, name, err)
			}
			if block.visibility != "" {
				if _, err := database.Pool.Exec(ctx, `
					insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ('comment_block', $1, 'paragraph', $2, 'live', now(), $3::jsonb, 0)
				`, node, block.visibility, apitest.LinkSeedAuthor); err != nil {
					t.Fatalf("create %s block's node: %v", block.id, err)
				}
			}
		}
		for _, who := range viewers {
			n := count(read(who, "/api/v1/issues/"+key, false, nil))
			added := 2
			if who.login == "alice" {
				added = 3
			}
			if n == nil || *n != before[who.name]+added {
				t.Errorf("%s issue as %s: count after three links = %v, before = %d; want increase %d",
					name, who.name, n, before[who.name], added)
			}
		}
		issues = append(issues, issueFixture{key: key, seeded: true})
	}
	issues = append(issues, issueFixture{key: create("An issue without incoming links")})
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	cut := asof.CutAt(now)
	before := refstest.Main1c54deaeStatement(t)
	twice := doubleCounts(before)
	for _, issue := range issues {
		for _, who := range viewers {
			for _, noCount := range []bool{false, true} {
				for _, past := range []bool{false, true} {
					for _, trees := range []bool{false, true} {
						target := "/api/v1/issues/" + issue.key
						if noCount {
							target += "?referenced_by_count=none"
						}
						if past {
							target = testserver.WithAsOf(t, target, cut)
						}
						oracle := read(who, target, trees, before)
						got := read(who, target, trees, nil)
						if got != oracle {
							t.Errorf("GET %s as %s (trees %v): current answer\n%s\npre-change answer\n%s", target, who.name, trees, got, oracle)
						}
						if noCount && count(got) != nil {
							t.Errorf("GET %s as %s: no-count answer has a count: %s", target, who.name, got)
						}
						control := read(who, target, trees, twice)
						if issue.seeded && !past && control == oracle {
							t.Errorf("GET %s as %s (trees %v): doubled counts did not change the answer: %s", target, who.name, trees, control)
						}
						if past && control != oracle {
							t.Errorf("GET %s as %s (trees %v): past read changed under doubled counts", target, who.name, trees)
						}
					}
				}
			}
		}
	}
}

// profileIssueRead records the complete top-level statement counters for the
// fixture database across the original case. Other parallel cases use other databases.
func profileIssueRead(t *testing.T, database *store.Store) func() {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create extension if not exists pg_stat_statements`); err != nil {
		t.Fatalf("create statement statistics extension: %v", err)
	}
	where := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if where == "" {
		t.Fatal("statement statistics output directory is missing")
	}
	var controlled int
	if err := database.Pool.QueryRow(ctx, `select 7492 as issue_read_profile_control from pg_sleep(0.05)`).Scan(&controlled); err != nil || controlled != 7492 {
		t.Fatalf("statement statistics control returned %d, error=%v", controlled, err)
	}
	var calls, plans int64
	var plan, exec float64
	if err := database.Pool.QueryRow(ctx, `
		select calls, plans, total_plan_time, total_exec_time
		from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database())
		  and toplevel and query like 'select % as issue_read_profile_control from pg_sleep(%)'
	`).Scan(&calls, &plans, &plan, &exec); err != nil || calls != 1 || plans != 1 || plan <= 0 || exec < 45 {
		t.Fatalf("statement statistics control: calls=%d plans=%d planning=%.3fms execution=%.3fms error=%v", calls, plans, plan, exec, err)
	}
	t.Logf("issue read profile control: calls=%d plans=%d planning=%.3fms execution=%.3fms", calls, plans, plan, exec)
	snapshotIssueReadStats(t, database, filepath.Join(where, "issue-read-stats-before.json"))
	return func() {
		snapshotIssueReadStats(t, database, filepath.Join(where, "issue-read-stats-after.json"))
	}
}

func snapshotIssueReadStats(t *testing.T, database *store.Store, path string) {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(t.Context(), `
		select json_build_object('dealloc', (select dealloc from pg_stat_statements_info),
		    'statements', json_agg(s order by s.queryid))
		from (
		    select queryid::text, sum(calls)::bigint as calls, sum(plans)::bigint as plans,
		           sum(total_plan_time)::float8 as plan_ms, sum(total_exec_time)::float8 as exec_ms,
		           sum(shared_blks_hit)::bigint as hits, sum(shared_blks_read)::bigint as reads,
		           min(query) as query
		    from pg_stat_statements
		    where dbid = (select oid from pg_database where datname = current_database()) and toplevel
		    group by queryid
		) s
	`).Scan(&raw); err != nil {
		t.Fatalf("capture statement statistics: %v", err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatalf("write statement statistics: %v", err)
	}
}

func TestIssueReadReusesPlansAtExactLiteralCuts(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "WIDE")
	key := apitest.CreateIssue(t, handler, map[string]any{"project": "WIDE", "title": "Historical plan in a populated issue"}, "alice").Key
	target := "/api/v1/issues/" + key
	addChildAndAsk := func(i int) string {
		t.Helper()
		child := apitest.CreateIssue(t, handler, map[string]any{"project": "WIDE", "parent": key, "title": fmt.Sprintf("Wide fixture child %d", i)}, "alice")
		apitest.CreateIssueAsk(t, handler, key, fmt.Sprintf("Wide fixture open ask %d?", i))
		return child.Key
	}
	addComment := func(i int) {
		t.Helper()
		apitest.CreateThreadComment(t, handler, key, map[string]any{"body": fmt.Sprintf("Wide fixture comment %d.", i)}, "alice")
	}
	getCut := func() asof.Cut {
		t.Helper()
		var now time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return asof.CutAt(now)
	}
	earlyChild := addChildAndAsk(0)
	addComment(0)
	nearCreation := getCut()
	const edits, comments, children = 64, 96, 20
	updateTitle := func(key string, revision int) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"title": fmt.Sprintf("Wide fixture %s revision %d", key, revision)}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("write %s revision %d: status=%d body=%s", key, revision, response.Code, response.Body.String())
		}
	}
	for i := 1; i <= edits; i++ {
		updateTitle(key, i)
		updateTitle(earlyChild, i)
	}
	for i := 1; i < comments; i++ {
		addComment(i)
	}
	for i := 1; i < children; i++ {
		addChildAndAsk(i)
	}
	current := getCut()
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `analyze issues, issue_links, asks, comments, events`); err != nil {
		t.Fatal(err)
	}
	for i, cut := range []asof.Cut{nearCreation, current} {
		var eventCount, commentCount, childEvents int
		if err := database.Pool.QueryRow(t.Context(), `select
			(select count(*) from events where issue_key = $1 and created_at <= $2),
			(select count(*) from comments where issue_key = $1 and created_at <= $2),
			(select count(*) from events where issue_key = $3 and created_at <= $2 and type in ('issue.created','issue.updated','issue.closed'))`,
			key, cut.Time(), earlyChild).Scan(&eventCount, &commentCount, &childEvents); err != nil {
			t.Fatal(err)
		}
		if i == 0 && (eventCount == 0 || eventCount >= edits || commentCount != 1) || i == 1 && (eventCount < edits+comments || commentCount != comments) {
			t.Fatalf("cut %d fixture has events=%d comments=%d", i, eventCount, commentCount)
		}
		t.Logf("wide fixture cut %d at %s: %d events, %d comments", i, cut, eventCount, commentCount)
		wantChildEvents := []int{1, edits + 1}[i]
		if childEvents != wantChildEvents {
			t.Fatalf("cut %d: edited child %s had %d state events, want %d", i, earlyChild, childEvents, wantChildEvents)
		}
		t.Logf("wide edited child cut %d: %d state events", i, childEvents)
	}

	read := func(handler http.Handler, cut asof.Cut, stock bool, trace *apitest.RequestTrace) (string, time.Duration) {
		t.Helper()
		req := apitest.NewDispatchRequest(t, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		req.Header.Set(texttrees.Header, "1")
		ctx := req.Context()
		if stock {
			ctx = issues.WithIssueReadPlanningBaselineProbe(ctx)
		}
		if trace != nil {
			ctx = context.WithValue(ctx, apitest.RequestTraceKey{}, trace)
		}
		response := httptest.NewRecorder()
		start := time.Now()
		handler.ServeHTTP(response, req.WithContext(ctx))
		elapsed := time.Since(start)
		if response.Code != http.StatusOK {
			t.Fatalf("GET at %s literal=%t: status=%d body=%s", cut, stock, response.Code, response.Body.String())
		}
		return response.Body.String(), elapsed
	}
	backend := func(db *store.Store, cut asof.Cut) (int, int) {
		t.Helper()
		var pid, plans int
		if err := db.Pool.QueryRow(t.Context(), `select pg_backend_pid(), count(*) from pg_prepared_statements where strpos(statement, $1) > 0`, cut.Literal()).Scan(&pid, &plans); err != nil || pid == 0 {
			t.Fatalf("read prepared counts: backend=%d plans=%d error=%v", pid, plans, err)
		}
		return pid, plans
	}
	fresh := func(tracer pgx.QueryTracer) (*store.Store, http.Handler) {
		t.Helper()
		db := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			if tracer != nil {
				config.ConnConfig.Tracer = tracer
			}
		})
		server, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
			Store: db, DocsTestOptions: apitest.DocsTestOptions{LeavesOwedSettlements: true},
		})
		return db, server
	}
	var coldBody string
	var coldBackends []int
	for i, stock := range []bool{true, false, false, true, true, false} {
		db, server := fresh(nil)
		pid, plans := backend(db, current)
		if plans != 0 || slices.Contains(coldBackends, pid) {
			t.Fatalf("cold arm %d already had a cut plan or reused backend %d", i+1, pid)
		}
		coldBackends = append(coldBackends, pid)
		body, elapsed := read(server, current, stock, nil)
		if i == 0 {
			coldBody = body
		} else if body != coldBody {
			t.Fatalf("cold arm %d changed the issue response", i+1)
		}
		after, plans := backend(db, current)
		if after != pid || (stock && plans != 0) || (!stock && plans < 3) {
			t.Fatalf("cold arm %d: stock=%t backend %d→%d, %d prepared cut statements", i+1, stock, pid, after, plans)
		}
		t.Logf("cold route arm %d: literal=%t backend=%d elapsed=%s bytes=%d", i+1, stock, pid, elapsed, len(body))
	}

	args := new(storetest.StatementArgsRecorder)
	db, server := fresh(probeArgsTracer{args: args})
	cuts := []asof.Cut{nearCreation, current}
	want := make([]string, len(cuts))
	for i, cut := range cuts {
		want[i], _ = read(server, cut, true, nil)
		var body struct {
			CommentCount int               `json:"comment_count"`
			OpenAsks     []json.RawMessage `json:"open_asks"`
			Children     []json.RawMessage `json:"children"`
		}
		wantComments, wantChildren := []int{1, comments}[i], []int{1, children}[i]
		if err := json.Unmarshal([]byte(want[i]), &body); err != nil || body.CommentCount != wantComments ||
			len(body.Children) != wantChildren || len(body.OpenAsks) != wantChildren {
			t.Fatalf("literal cut %d answered %d comments, %d children, %d asks, decode error %v",
				i, body.CommentCount, len(body.Children), len(body.OpenAsks), err)
		}
	}
	if want[0] == want[1] || want[1] != coldBody {
		t.Fatal("the warm fixture must answer two different cuts and match the cold current-cut answer")
	}
	pid, plans := backend(db, current)
	if plans != 0 {
		t.Fatalf("literal warmups left %d prepared cut statements", plans)
	}
	for i := range 14 {
		index := i % len(cuts)
		body, _ := read(server, cuts[index], false, new(apitest.RequestTrace))
		if body != want[index] {
			t.Fatalf("warm route request %d changed the issue response", i+1)
		}
	}
	conn, err := db.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if int(conn.Conn().PgConn().PID()) != pid {
		t.Fatalf("replay backend %d differs from the routed backend %d", conn.Conn().PgConn().PID(), pid)
	}
	inspectWidePreparedIssuePlans(t, conn.Conn(), args, cuts)
}

func inspectWidePreparedIssuePlans(t *testing.T, conn *pgx.Conn, captured *storetest.StatementArgsRecorder, cuts []asof.Cut) {
	t.Helper()
	ctx := t.Context()
	rows, err := conn.Query(ctx, `select name, statement from pg_prepared_statements where left(name, 10) = 'stmtcache_'`)
	if err != nil {
		t.Fatal(err)
	}
	type plan struct{ name, sql string }
	plans, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p plan, err error) {
		err = row.Scan(&p.name, &p.sql)
		return p, err
	})
	if err != nil || len(plans) < 6 {
		t.Fatalf("routed prepared statements: %d, error %v", len(plans), err)
	}
	markers := []struct{ name, match string }{
		{"issue row", "left join projects repo_default"},
		{"visible asks", "where a.issue_key = $1 and a.state = $2"},
		{"child issues", "where c.key = r.root and c.parent_key = $1"},
	}
	for i, cut := range cuts {
		for _, stmt := range markers {
			index := slices.IndexFunc(plans, func(p plan) bool {
				return strings.Contains(p.sql, cut.Literal()) && strings.Contains(strings.Join(strings.Fields(p.sql), " "), stmt.match)
			})
			if index < 0 {
				t.Fatalf("routed plan %s at cut %d is missing", stmt.name, i)
			}
			p := plans[index]
			var args []any
			for _, call := range captured.Matching(p.sql) {
				if call.SQL == p.sql {
					args = call.Args
					break
				}
			}
			if len(args) > 0 {
				if _, mode := args[0].(pgx.QueryExecMode); mode {
					args = args[1:]
				}
			}
			if len(args) == 0 {
				t.Fatalf("captured no arguments for %s", stmt.name)
			}
			// Describe this text in an unnamed statement to encode EXECUTE's SQL parameters.
			description, err := conn.Prepare(ctx, "", p.sql)
			if err != nil || len(description.ParamOIDs) != len(args) {
				t.Fatalf("describe %s with %d captured arguments: %v", stmt.name, len(args), err)
			}
			parameters := make([]string, len(args))
			explainArgs := []any{pgx.QueryExecModeSimpleProtocol}
			for i, arg := range args {
				parameters[i] = fmt.Sprintf("$%d", i+1)
				text, err := conn.TypeMap().Encode(description.ParamOIDs[i], pgx.TextFormatCode, arg, nil)
				if err != nil {
					t.Fatalf("encode %s argument %d: %v", stmt.name, i+1, err)
				}
				var value any
				if text != nil {
					value = string(text)
				}
				explainArgs = append(explainArgs, value)
			}
			const explain = "explain (analyze, buffers, verbose, format json) "
			preparedSQL := explain + "execute " + pgx.Identifier{p.name}.Sanitize() + "(" + strings.Join(parameters, ", ") + ")"
			func() {
				tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				uses := func() (int, int) {
					var generic, custom int
					var mode string
					if err := tx.QueryRow(ctx, `select generic_plans, custom_plans, current_setting('plan_cache_mode') from pg_prepared_statements where name = $1`, p.name).Scan(&generic, &custom, &mode); err != nil || mode != "auto" {
						t.Fatalf("routed plan %s: mode=%q generic=%d custom=%d error=%v", stmt.name, mode, generic, custom, err)
					}
					return generic, custom
				}
				literal := p.sql
				before, custom := uses()
				if before == 0 {
					t.Fatalf("cold or custom-only plan %s at cut %d", stmt.name, i)
				}
				var literalJSON, preparedJSON []byte
				if err := tx.QueryRow(ctx, explain+literal, append([]any{pgx.QueryExecModeCacheDescribe}, args...)...).Scan(&literalJSON); err != nil {
					t.Fatalf("explain literal %s at cut %d: %v", stmt.name, i, err)
				}
				if err := tx.QueryRow(ctx, preparedSQL, explainArgs...).Scan(&preparedJSON); err != nil {
					t.Fatalf("explain kept %s at cut %d: %v", stmt.name, i, err)
				}
				after, customAfter := uses()
				if after != before+1 || customAfter != custom {
					t.Fatalf("explain %s at cut %d did not reuse its plan: generic %d→%d custom %d→%d", stmt.name, i, before, after, custom, customAfter)
				}
				base, kept := issueProbeExplainTiming(t, literalJSON), issueProbeExplainTiming(t, preparedJSON)
				baseBlocks, keptBlocks := base.Plan.SharedHits+base.Plan.SharedReads, kept.Plan.SharedHits+kept.Plan.SharedReads
				for arm, data := range map[string][]byte{"literal": literalJSON, "prepared": preparedJSON} {
					file := fmt.Sprintf("wide-cut-%d-%s-%s.json", i, strings.ReplaceAll(stmt.name, " ", "-"), arm)
					if err := os.WriteFile(filepath.Join(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), file), data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				t.Logf("wide kept plan %s cut=%d backend=%d name=%s generic=%d→%d custom=%d blocks=%d/%d planning_ms=%.3f/%.3f execution_ms=%.3f/%.3f",
					stmt.name, i, conn.PgConn().PID(), p.name, before, after, custom, baseBlocks, keptBlocks, *base.Planning, *kept.Planning, *base.Execution, *kept.Execution)
				if keptBlocks > baseBlocks {
					t.Errorf("kept %s at cut %d touches %d buffers, literal touches %d", stmt.name, i, keptBlocks, baseBlocks)
				}
			}()
		}
	}
}

func TestIssueReadKeepsPresentPlansAfterDistinctLiteralCuts(t *testing.T) {
	t.Parallel()
	fixture, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, fixture, "CHURN")
	key := apitest.CreateIssue(t, fixture, map[string]any{"project": "CHURN", "title": "Prepared plan churn fixture"}, "alice").Key
	ctx := t.Context()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	for _, baseline := range []bool{true, false} {
		captured := new(storetest.StatementArgsRecorder)
		db := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			config.ConnConfig.Tracer = probeArgsTracer{args: captured}
		})
		server, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: db})
		read := func(cut *asof.Cut) string {
			t.Helper()
			target := "/api/v1/issues/" + key
			if cut != nil {
				target = testserver.WithAsOf(t, target, *cut)
			}
			req := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
			base := req.Context()
			if baseline {
				base = issues.WithIssueReadPlanningBaselineProbe(base)
			}
			answer := httptest.NewRecorder()
			server.ServeHTTP(answer, req.WithContext(context.WithValue(base, apitest.RequestTraceKey{}, new(apitest.RequestTrace))))
			if answer.Code != http.StatusOK {
				t.Fatalf("stock=%t GET %s: status %d, body %s", baseline, target, answer.Code, answer.Body.String())
			}
			return answer.Body.String()
		}
		prepared := func() (int, map[string]string) {
			t.Helper()
			rows, err := db.Pool.Query(ctx, `select pg_backend_pid(), name, statement from pg_prepared_statements where left(name, 10) = 'stmtcache_' and statement not like '%from pg_prepared_statements%'`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var pid int
			seen := make(map[string]string)
			for rows.Next() {
				var name, sql string
				if err := rows.Scan(&pid, &name, &sql); err != nil {
					t.Fatal(err)
				}
				seen[name] = sql
			}
			if err := rows.Err(); err != nil || pid == 0 || len(seen) == 0 {
				t.Fatalf("no prepared statement inventory: %d, %v", pid, err)
			}
			return pid, seen
		}
		body := read(nil)
		if read(nil) != body {
			t.Fatal("present warmup changed the response")
		}
		pid, warm := prepared()
		present := make(map[string]bool)
		seenIssueRow := false
		for name, sql := range warm {
			if slices.ContainsFunc(captured.Matching(sql), func(call storetest.RecordedStatement) bool { return call.SQL == sql }) {
				present[name] = true
				seenIssueRow = seenIssueRow || strings.Contains(sql, "left join projects repo_default")
			}
		}
		if len(present) < 5 || !seenIssueRow {
			t.Fatalf("observed %d exact present preparations, issue row=%t", len(present), seenIssueRow)
		}
		const distinct = 80
		cuts := make(map[string]bool)
		for i := range distinct {
			cut := asof.CutAt(now.Add(time.Duration(i+1) * time.Microsecond))
			cuts[cut.Literal()] = true
			read(&cut)
		}
		if len(cuts) != distinct {
			t.Fatalf("generated %d distinct historical literals, want %d", len(cuts), distinct)
		}
		afterPID, after := prepared()
		if afterPID != pid {
			t.Fatalf("prepared inventory changed backend %d→%d", pid, afterPID)
		}
		var retained, historical int
		for name, sql := range after {
			if present[name] {
				retained++
			}
			for literal := range cuts {
				if strings.Contains(sql, literal) {
					historical++
					break
				}
			}
		}
		if (baseline && historical != 0) || (!baseline && historical < distinct) {
			t.Fatalf("stock=%t: %d distinct cuts left %d cut preparations", baseline, distinct, historical)
		}
		if read(nil) != body {
			t.Fatal("present response changed after historical churn")
		}
		t.Logf("literal cut churn: stock=%t cuts=%d backend=%d present=%d retained=%d history=%d inventory=%d", baseline, distinct, pid, len(present), retained, historical, len(after))
		if baseline && retained != len(present) {
			t.Fatalf("stock churn discarded %d of %d present preparations", len(present)-retained, len(present))
		}
	}
}

type probeArgsTracer struct {
	apitest.RequestTracer
	args *storetest.StatementArgsRecorder
}

func (t probeArgsTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.RequestTraceKey{}) != nil {
		t.args.TraceQueryStart(ctx, conn, data)
	}
	return t.RequestTracer.TraceQueryStart(ctx, conn, data)
}

type issueProbePlanTiming struct {
	Planning  *float64 `json:"Planning Time"`
	Execution *float64 `json:"Execution Time"`
	Plan      struct {
		Loops       int64 `json:"Actual Loops"`
		SharedHits  int64 `json:"Shared Hit Blocks"`
		SharedReads int64 `json:"Shared Read Blocks"`
	} `json:"Plan"`
}

func issueProbeExplainTiming(t *testing.T, explained []byte) issueProbePlanTiming {
	t.Helper()
	var plans []issueProbePlanTiming
	if err := json.Unmarshal(explained, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("expected one JSON plan, got %d plans, error %v", len(plans), err)
	}
	result := plans[0]
	if result.Planning == nil || result.Execution == nil || *result.Execution <= 0 || result.Plan.Loops == 0 {
		t.Fatalf("EXPLAIN produced no measured execution: %s", explained)
	}
	return result
}

func (t probeArgsTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if ctx.Value(apitest.RequestTraceKey{}) != nil {
		t.args.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: data.SQL, Args: data.Args})
	}
	t.RequestTracer.TraceBatchQuery(ctx, conn, data)
}
