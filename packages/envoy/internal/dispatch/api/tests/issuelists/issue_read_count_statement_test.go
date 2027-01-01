//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: preparedScopeTracer{}})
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
	var present, historical int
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
		baselineCtx := issues.WithIssueReadPlanningBaselineProbe(request.Context())
		stock := new(preparedScope)
		baseline := httptest.NewRecorder()
		handler.ServeHTTP(baseline, preparedRequest(request, baselineCtx, stock))
		candidate := new(preparedScope)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, preparedRequest(request, request.Context(), candidate))
		if baseline.Code != response.Code || baseline.Body.String() != response.Body.String() {
			t.Fatalf("GET %s as %s (trees %t): prepared response %d\n%s\n literal response %d\n%s",
				target, who.name, trees, response.Code, response.Body.String(), baseline.Code, baseline.Body.String())
		}
		var cut asof.Cut
		wantSettings, wantStatements := 0, 0
		if raw := request.URL.Query().Get("as_of"); raw != "" {
			var err error
			cut, err = asof.ParseCut(raw)
			if err != nil {
				t.Fatal(err)
			}
			historical++
			wantSettings, wantStatements = 1, 1
		} else {
			present++
		}
		if len(stock.cuts) != 0 || len(stock.prepared) != 0 || len(candidate.cuts) != wantSettings || len(candidate.prepared) != wantStatements {
			t.Fatalf("GET %s: cut settings/prepared statements stock=%d/%d candidate=%d/%d, want 0/0 and %d/%d",
				target, len(stock.cuts), len(stock.prepared), len(candidate.cuts), len(candidate.prepared), wantSettings, wantStatements)
		}
		if wantSettings != 0 {
			if got := candidate.cuts[0]; got != cut.String() {
				t.Fatalf("GET %s: setting used %q, want %q", target, got, cut.String())
			}
			for _, send := range candidate.prepared {
				if !strings.Contains(strings.Join(strings.Fields(send.sql), " "), "where c.key = r.root and c.parent_key = $1") {
					t.Fatalf("GET %s: prepared the wrong historical statement", target)
				}
				if send.conn != candidate.conn || send.status != 'T' || send.mode != pgx.QueryExecModeCacheStatement {
					t.Fatalf("GET %s: statement did not run prepared in the cut's transaction (same backend=%t status=%c mode=%s)",
						target, send.conn == candidate.conn, send.status, send.mode)
				}
			}
		}
		wantSQL := preparedSQL(stock, cut, false)
		gotSQL := preparedSQL(candidate, cut, wantSettings != 0)
		if !slices.ContainsFunc(wantSQL, func(sql string) bool { return strings.Contains(sql, "select i.key, i.project_key, i.number, i.title") }) ||
			!slices.Equal(gotSQL, wantSQL) {
			t.Fatalf("GET %s: first issue batch SQL differs after substituting the cut (%d positions versus %d), first difference: %s",
				target, len(gotSQL), len(wantSQL), firstPreparedSQLDifference(wantSQL, gotSQL))
		}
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
	if present != 160 || historical != 144 {
		t.Fatalf("prepared comparison saw %d present and %d historical issue GETs", present, historical)
	}
	t.Logf("prepared comparison matched %d present and %d historical issue GETs byte for byte, with identical present first-batch SQL and one prepared child statement on the historical transaction per GET", present, historical)
}

const preparedProbeExpr = `current_setting('dispatch.prepared_cut')::timestamptz`

type preparedScopeKey struct{}

type preparedScope struct {
	trace    apitest.RequestTrace
	conn     *pgx.Conn
	cuts     []string
	prepared []preparedSend
}

type preparedSend struct {
	sql    string
	conn   *pgx.Conn
	status byte
	mode   pgx.QueryExecMode
}

func preparedRequest(req *http.Request, ctx context.Context, sample *preparedScope) *http.Request {
	ctx = context.WithValue(ctx, preparedScopeKey{}, sample)
	return req.WithContext(context.WithValue(ctx, issues.IssueReadFirstBatchTraceKey{}, func(batchCtx context.Context) context.Context {
		return context.WithValue(batchCtx, apitest.RequestTraceKey{}, &sample.trace)
	}))
}

func firstPreparedSQLDifference(want, got []string) string {
	for i := range min(len(want), len(got)) {
		if want[i] != got[i] {
			return fmt.Sprintf("position %d: literal %q, prepared %q", i, want[i], got[i])
		}
	}
	if len(want) > len(got) {
		return fmt.Sprintf("literal arm alone: %q", want[len(got):])
	}
	return fmt.Sprintf("prepared arm alone: %q", got[len(want):])
}

func preparedSQL(sample *preparedScope, cut asof.Cut, usesSetting bool) []string {
	var result []string
	for _, stmt := range sample.trace.Read() {
		if usesSetting && stmt.Conn == sample.conn && stmt.Sql == store.LocalSettingSQL {
			continue
		}
		result = append(result, strings.ReplaceAll(stmt.Sql, preparedProbeExpr, cut.Literal()))
	}
	return result
}

type preparedScopeTracer struct{ apitest.RequestTracer }

func (trace preparedScopeTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if sample, ok := ctx.Value(preparedScopeKey{}).(*preparedScope); ok {
		if data.SQL == store.LocalSettingSQL && len(data.Args) == 3 && data.Args[1] == "dispatch.prepared_cut" {
			cut, _ := data.Args[2].(string)
			sample.cuts = append(sample.cuts, cut)
			sample.conn = conn
		}
		if strings.Contains(data.SQL, preparedProbeExpr) {
			var mode pgx.QueryExecMode
			if len(data.Args) > 0 {
				mode, _ = data.Args[0].(pgx.QueryExecMode)
			}
			sample.prepared = append(sample.prepared, preparedSend{sql: data.SQL, conn: conn, status: conn.PgConn().TxStatus(), mode: mode})
		}
	}
	return trace.RequestTracer.TraceQueryStart(ctx, conn, data)
}
