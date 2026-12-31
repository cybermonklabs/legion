//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
		return apitest.CreateAdvancingIssue(t, handler, fields, "alice").Key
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
		return apitest.CreateAdvancingIssue(t, handler, map[string]any{"project": "PARITY", "title": title}, "alice").Key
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
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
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
	target := testserver.WithAsOf(t, "/api/v1/issues/"+issues[0].key, cut)
	want := read(viewers[2], target, true, nil)
	profilePastIssueRead(t, database, target, viewers[2].login, want)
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

func profilePastIssueRead(t *testing.T, database *store.Store, target, login, want string) {
	t.Helper()
	plans := &explainedStatements{}
	explaining, backend := explainingConnectionWithTracer(t, database, plans, apitest.RequestTracer{},
		"set client_min_messages = notice",
		"set auto_explain.sample_rate = 1",
		"set auto_explain.log_nested_statements = off",
		"set auto_explain.log_timing = on",
		"set auto_explain.log_verbose = on",
		"set auto_explain.log_settings = on",
		"set auto_explain.log_parameter_max_length = 0")
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: explaining, DocsTestOptions: apitest.DocsTestOptions{LeavesOwedSettlements: true},
	})
	plans.Take(t)
	trace := &apitest.RequestTrace{}
	var seven int
	ctx := context.WithValue(t.Context(), apitest.RequestTraceKey{}, trace)
	if err := explaining.Pool.QueryRow(ctx, "select 7 as issue_read_profile_control").Scan(&seven); err != nil || seven != 7 {
		t.Fatalf("profile control answered %d: %v", seven, err)
	}
	control := plans.Take(t)
	if got := trace.Read(); len(got) != 1 || len(control) != 1 || got[0].Sql != control[0].text || control[0].backend != backend {
		t.Fatalf("profile control: %d traced statements, %d plans, want one exact statement and plan on backend %d", len(got), len(control), backend)
	}
	t.Logf("profile control: one exact statement and one analyzed plan on backend %d", backend)
	where := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if where == "" {
		t.Fatal("profile output directory is missing")
	}
	for _, name := range []string{"first", "second", "third"} {
		trace := &apitest.RequestTrace{}
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
		request.Header.Set(texttrees.Header, "1")
		request = request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace))
		answer := httptest.NewRecorder()
		started := time.Now()
		handler.ServeHTTP(answer, request)
		elapsed := time.Since(started)
		if answer.Code != http.StatusOK || answer.Body.String() != want {
			t.Fatalf("profile %s: status %d or body differs from the ordinary read:\n%s\nwant\n%s", name, answer.Code, answer.Body.String(), want)
		}
		statements := trace.Read()
		seen := plans.Take(t)
		if len(statements) == 0 || len(seen) == 0 {
			t.Fatalf("profile %s: %d traced statements, %d plans; require both", name, len(statements), len(seen))
		}
		type capture struct {
			SQL      string
			Utility  bool
			Backend  uint32
			Millis   float64
			Plan     json.RawMessage
			Settings json.RawMessage
		}
		wantSQL := make(map[string]bool, len(statements))
		traceSQL := make([]string, 0, len(statements))
		for _, statement := range statements {
			traceSQL = append(traceSQL, statement.Sql)
			wantSQL[strings.TrimSpace(statement.Sql)] = true
		}
		matched := make([]explainedStatement, 0, len(seen))
		raw := make([]capture, 0, len(seen))
		for _, plan := range seen {
			if wantSQL[strings.TrimSpace(plan.text)] {
				matched = append(matched, plan)
			}
			raw = append(raw, capture{SQL: plan.text, Backend: plan.backend, Millis: plan.millis, Plan: plan.plan, Settings: plan.settings})
		}
		rawCapture := struct {
			Trace   []string
			Notices []capture
		}{traceSQL, raw}
		rawPayload, err := json.Marshal(rawCapture)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(where, "past-issue-raw-"+name+".json"), rawPayload, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("profile %s: %d plan notices matched request statement text, %d other notices", name, len(matched), len(seen)-len(matched))
		seen = matched
		out := make([]capture, 0, len(statements))
		pos := 0
		for _, statement := range statements {
			item := capture{SQL: statement.Sql, Backend: statement.Conn.PgConn().PID()}
			if item.Backend != backend {
				t.Fatalf("profile %s: statement uses backend %d, want %d", name, item.Backend, backend)
			}
			if pos < len(seen) && strings.TrimSpace(item.SQL) == strings.TrimSpace(seen[pos].text) {
				plan := seen[pos]
				if plan.backend != item.Backend {
					t.Fatalf("profile %s: statement from backend %d received a plan from %d", name, item.Backend, plan.backend)
				}
				item.Plan, item.Settings, item.Millis = plan.plan, plan.settings, plan.millis
				pos++
			} else {
				words := strings.Fields(strings.ToUpper(item.SQL))
				if len(words) == 0 {
					t.Fatalf("profile %s: query trace has an empty statement", name)
				}
				switch strings.TrimRight(words[0], ";") {
				case "BEGIN", "COMMIT", "ROLLBACK", "SET", "RESET", "SHOW", "SAVEPOINT", "RELEASE":
					item.Utility = true
				default:
					next := "none"
					if pos < len(seen) {
						next = seen[pos].text
					}
					t.Fatalf("profile %s: statement %.400q has no plan at position %d, next plan %.400q", name, item.SQL, pos, next)
				}
			}
			out = append(out, item)
		}
		if pos != len(seen) {
			t.Fatalf("profile %s: used %d plans, captured %d", name, pos, len(seen))
		}
		entry := struct {
			Name      string
			BodySize  int
			ElapsedMS float64
			SQL       []capture
		}{name, len(want), float64(elapsed) / float64(time.Millisecond), out}
		payload, err := json.Marshal(entry)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(where, fmt.Sprintf("past-issue-read-%s.json", name)), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("profile %s: %d statements, %d analyzing plans, %d matching body bytes, %s", name, len(out), pos, len(want), elapsed)
	}
}
