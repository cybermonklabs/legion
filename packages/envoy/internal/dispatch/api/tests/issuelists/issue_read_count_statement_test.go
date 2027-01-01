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
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, storetest.Open(t), sent, storetest.SentStoreWithMaxConns(1))
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: pool})
	var present, historical, stockTrips, candidateTrips int
	var stockElapsed, candidateElapsed time.Duration
	var wrongExchanges int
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
		response := httptest.NewRecorder()
		past := request.URL.Query().Get("as_of") != ""
		read := func(ctx context.Context, recorder *httptest.ResponseRecorder) (int, []string, time.Duration) {
			before := sent.RoundTripCount()
			start := time.Now()
			handler.ServeHTTP(recorder, request.WithContext(ctx))
			elapsed := time.Since(start)
			if recorder.Code != http.StatusOK {
				t.Fatalf("GET %s as %s failed: %d %s", target, who.name, recorder.Code, recorder.Body.String())
			}
			if !past {
				return 0, nil, elapsed
			}
			trips, statements := issueReadWireTransaction(t, sent.RoundTripsSince(before))
			return trips, statements, elapsed
		}
		before, want, stockTime := read(issues.WithIssueReadWireStock(request.Context()), stock)
		after, got, candidateTime := read(request.Context(), response)
		if response.Body.String() != stock.Body.String() || !slices.Equal(got, want) {
			t.Fatalf("GET %s as %s: first-batch SQL or response bytes differ", target, who.name)
		}
		if past {
			historical++
			stockTrips += before
			candidateTrips += after
			stockElapsed += stockTime
			candidateElapsed += candidateTime
			if before <= 1 || after != 1 {
				wrongExchanges++
			}
		} else {
			present++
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
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("wire recorder missed protocol messages: %v", blind)
	}
	if present != 160 || historical != 144 {
		t.Fatalf("compared %d present and %d historical reads", present, historical)
	}
	t.Logf("wire comparison matched %d present and %d historical issue GETs byte for byte and every historical first-batch SQL statement; stock/candidate exchanges %d/%d, aggregate historical clocks %s/%s",
		present, historical, stockTrips, candidateTrips, stockElapsed, candidateElapsed)
	if wrongExchanges != 0 {
		t.Errorf("historical issue first batch did not move from several exchanges to one on %d of %d reads", wrongExchanges, historical)
	}
}

func issueReadWireTransaction(t *testing.T, trips []storetest.RoundTrip) (int, []string) {
	t.Helper()
	const deadline = "set local statement_timeout = 140000"
	index := -1
	for i, trip := range trips {
		for _, stmt := range trip.Statements {
			if strings.TrimSpace(stmt.SQL) == deadline {
				if index != -1 {
					t.Fatalf("historical read sent its first-batch deadline twice")
				}
				index = i
			}
		}
	}
	if index < 1 {
		t.Fatalf("could not find the historical issue transaction among %d protocol exchanges", len(trips))
	}
	conn := trips[index].Connection
	command := func(trip storetest.RoundTrip, sql string) bool {
		return len(trip.Statements) == 1 && trip.Statements[0].SQL == sql
	}
	begin := -1
	for i := index - 1; i >= 0; i-- {
		if trips[i].Connection == conn {
			if !command(trips[i], "begin read only") {
				t.Fatalf("historical first batch does not start just after BEGIN READ ONLY")
			}
			begin = i
			break
		}
	}
	if begin == -1 {
		t.Fatal("no read-only transaction on the historical batch connection")
	}
	var statements []string
	exchanges := 0
	for _, trip := range trips[begin+1:] {
		if trip.Connection != conn {
			continue
		}
		if command(trip, "rollback") {
			if len(statements) < 2 || strings.TrimSpace(statements[0]) != deadline || !slices.ContainsFunc(statements, func(sql string) bool {
				return strings.Contains(sql, "select i.key, i.project_key, i.number, i.title")
			}) {
				t.Fatalf("historical transaction omitted issue row or its deadline (%d executed statements)", len(statements))
			}
			return exchanges, statements
		}
		exchanges++
		if len(trip.Refused) != 0 {
			t.Fatalf("historical transaction had a protocol refusal: %v", trip.Refused[0].Code)
		}
		for _, stmt := range trip.Statements {
			if stmt.Failed {
				t.Fatalf("historical transaction had an execution failure: %s", stmt.Code)
			}
			statements = append(statements, stmt.SQL)
		}
	}
	t.Fatal("historical first-batch connection never rolled back its read-only transaction")
	return 0, nil
}

func TestIssueReadOneTripHonorsTheHistoricalDeadline(t *testing.T) {
	t.Parallel()
	sent := new(storetest.SentStatements)
	pool := storetest.SentStore(t, storetest.Open(t), sent, storetest.SentStoreWithMaxConns(1))
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: pool})
	apitest.CreateReferenceAPIProject(t, handler, "WIRE")
	issue := apitest.CreateIssue(t, handler, map[string]any{"project": "WIRE", "title": "Historical batch deadline"}, "alice")
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), "select now()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	target := testserver.WithAsOf(t, "/api/v1/issues/"+issue.Key, asof.CutAt(now))
	var stockStatus int
	var stockCode string
	for _, stock := range []bool{true, false} {
		req := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "alice")
		ctx := issues.WithIssueReadWireTimeout(req.Context())
		if stock {
			ctx = issues.WithIssueReadWireStock(ctx)
		}
		before := sent.RoundTripCount()
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req.WithContext(ctx))
		var problem struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &problem); err != nil || resp.Code < 400 || problem.Code == "" {
			t.Fatalf("stock=%t: expected a labeled issue-read error, got %d %s", stock, resp.Code, resp.Body.String())
		}
		if stock {
			stockStatus, stockCode = resp.Code, problem.Code
		} else if resp.Code != stockStatus || problem.Code != stockCode {
			t.Fatalf("single exchange answered %d %s, stock answered %d %s", resp.Code, problem.Code, stockStatus, stockCode)
		}
		var timeout, later int
		for _, trip := range sent.RoundTripsSince(before) {
			for _, stmt := range trip.Statements {
				switch stmt.SQL {
				case "select pg_sleep(1) /* historical issue deadline probe */":
					if !stmt.Failed || stmt.Code != "57014" {
						t.Fatalf("stock=%t: sleep answered SQLSTATE %q, want timeout 57014", stock, stmt.Code)
					}
					timeout++
				case "select 99 /* after historical issue deadline probe */":
					later++
				}
			}
		}
		if timeout != 1 || later != 0 {
			t.Fatalf("stock=%t: sleep timeouts=%d later executions=%d, want 1/0", stock, timeout, later)
		}
		t.Logf("historical deadline held: stock=%t HTTP=%d code=%s SQLSTATE=57014 later=%d", stock, resp.Code, problem.Code, later)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("wire recorder missed protocol messages: %v", blind)
	}
	if healthy := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); healthy.Code != http.StatusOK {
		t.Fatalf("the read after a canceled statement answered %d %s", healthy.Code, healthy.Body.String())
	}
}
