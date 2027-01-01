//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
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
	var compared int
	defer func() {
		if !t.Failed() {
			if compared != 304 {
				t.Fatalf("compared %d issue read pairs, want 304", compared)
			}
			t.Logf("literal preparation matched %d HTTP response bodies", compared)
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
			t.Fatalf("GET %s as %s: stock %d %s differs from retained %d %s", target, who.name, stock.Code, stock.Body.String(), response.Code, response.Body.String())
		}
		compared++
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

func TestIssueReadKeepsPresentPlansAndReusesARepeatedCut(t *testing.T) {
	t.Parallel()
	fixture, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, fixture, "CHURN")
	key := apitest.CreateIssue(t, fixture, map[string]any{"project": "CHURN", "title": "Prepared plan churn fixture"}, "alice").Key
	ctx := t.Context()
	var now time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	var stockHot string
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
			rows, err := db.Pool.Query(ctx, `select pg_backend_pid(), name, statement from pg_prepared_statements where (left(name, 10) = 'stmtcache_' or left(name, 22) = 'dispatch_literal_read_') and statement not like '%from pg_prepared_statements%'`)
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
		if historical != 0 || retained != len(present) {
			t.Fatalf("stock=%t: %d distinct cuts left %d cut preparations and %d/%d present preparations", baseline, distinct, historical, retained, len(present))
		}
		if read(nil) != body {
			t.Fatal("present response changed after historical churn")
		}
		t.Logf("literal cut churn: stock=%t cuts=%d backend=%d present=%d retained=%d history=%d inventory=%d", baseline, distinct, pid, len(present), retained, historical, len(after))
		hot := asof.CutAt(now.Add(time.Duration(distinct) * time.Microsecond))
		want := read(&hot)
		if baseline {
			stockHot = want
		} else if want != stockHot {
			t.Fatal("stock and bounded literal plan answers differ")
		}
		for range 8 {
			if read(&hot) != want {
				t.Fatal("a repeated literal-cut request changed its response")
			}
		}
		var hotPID, count, generic int
		if err := db.Pool.QueryRow(ctx, `select pg_backend_pid(), count(*)::int, coalesce(sum(generic_plans), 0)::int
			from pg_prepared_statements where left(name, 22) = 'dispatch_literal_read_' and strpos(statement, $1) > 0`, hot.Literal()).Scan(&hotPID, &count, &generic); err != nil {
			t.Fatal(err)
		}
		if hotPID != pid || baseline && (count != 0 || generic != 0) || !baseline && (count < 3 || count > 32 || generic == 0) {
			t.Fatalf("stock=%t repeated cut: backend %d→%d, statements=%d generic uses=%d", baseline, pid, hotPID, count, generic)
		}
		t.Logf("bounded literal hot cut: stock=%t backend=%d statements=%d generic=%d", baseline, hotPID, count, generic)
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

func (t probeArgsTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if ctx.Value(apitest.RequestTraceKey{}) != nil {
		t.args.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: data.SQL, Args: data.Args})
	}
	t.RequestTracer.TraceBatchQuery(ctx, conn, data)
}
