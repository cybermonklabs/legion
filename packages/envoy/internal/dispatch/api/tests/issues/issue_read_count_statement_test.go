//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	profilePastIssueClient(t, database, cut, target, viewers[2].login, want)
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

func profilePastIssueClient(t *testing.T, database *store.Store, cut asof.Cut, target, login, want string) {
	t.Helper()
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, apitest.RequestTracer{}, issueClientTracer{})
	})
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store: traced, DocsTestOptions: apitest.DocsTestOptions{LeavesOwedSettlements: true},
	})
	where := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if where == "" {
		t.Fatal("client profile output directory is missing")
	}
	controlIssueClientTiming(t, traced, cut, where)

	for _, name := range []string{"first", "second", "third"} {
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
		request.Header.Set(texttrees.Header, "1")
		answer := httptest.NewRecorder()
		trace := &issueClientTimeline{zero: time.Now()}
		ctx, statements := trace.requestContext(request.Context())
		handler.ServeHTTP(answer, request.WithContext(ctx))
		elapsed := time.Since(trace.zero)
		spans := trace.read()
		saveIssueClientCapture(t, where, name, elapsed, answer.Body.Len(), spans)
		if answer.Code != http.StatusOK || answer.Body.String() != want {
			t.Fatalf("client profile %s: status %d or body differs from the ordinary read:\n%s\nwant\n%s", name, answer.Code, answer.Body.String(), want)
		}
		queries := checkedIssueClientTimeline(t, spans, statements)
		t.Logf("client profile %s: %d SQL positions, %d total spans, %d matching body bytes, %s wall", name, len(queries), len(spans), len(want), elapsed)
	}
}

func controlIssueClientTiming(t *testing.T, database *store.Store, cut asof.Cut, where string) {
	t.Helper()
	for _, control := range []struct {
		name, sql string
	}{
		{"control-ordinary", "select 7 as issue_client_timing_control from pg_sleep(0)"},
		{"control-delay", "select 7 as issue_client_timing_control from pg_sleep(0.050)"},
	} {
		trace := &issueClientTimeline{zero: time.Now()}
		ctx, statements := trace.requestContext(asof.WithCut(t.Context(), cut))
		var batch pgx.Batch
		batch.Queue(control.sql)
		results := database.Pool.SendBatchInOneTrip(ctx, &batch)
		var seven int
		readErr := results.QueryRow().Scan(&seven)
		closeErr := results.Close()
		elapsed := time.Since(trace.zero)
		spans := trace.read()
		saveIssueClientCapture(t, where, control.name, elapsed, 0, spans)
		if seven != 7 || readErr != nil || closeErr != nil {
			t.Fatalf("client profile %s: read %d, scan %v, close %v", control.name, seven, readErr, closeErr)
		}
		queries := checkedIssueClientTimeline(t, spans, statements)
		var controlRow *issueClientSpan
		for i := range queries {
			if queries[i].Kind == "batch-result" && queries[i].SQL == control.sql {
				if controlRow != nil {
					t.Fatalf("client profile %s: the control statement appeared twice", control.name)
				}
				controlRow = &queries[i]
			}
		}
		if controlRow == nil {
			t.Fatalf("client profile %s: one-statement batch duration was missing", control.name)
		}
		observed := time.Duration(controlRow.EndNS - controlRow.StartNS)
		if control.name == "control-delay" {
			if observed < 49*time.Millisecond {
				t.Fatalf("client profile %s: 50 ms delay appeared as %s in its SQL row", control.name, observed)
			}
		}
		t.Logf("client profile %s: %q took %s in its own batch-result span, %s wall", control.name, control.sql, observed, elapsed)
	}
}

func checkedIssueClientTimeline(t *testing.T, spans []issueClientSpan, statements *apitest.RequestTrace) []issueClientSpan {
	t.Helper()
	var queries []issueClientSpan
	acquires := 0
	batches := map[int]int{}
	for _, span := range spans {
		if span.StartNS < 0 || span.EndNS < span.StartNS || span.Backend == 0 || span.Error != "" {
			t.Fatalf("invalid client trace span: %+v", span)
		}
		switch span.Kind {
		case "acquire":
			acquires++
		case "query", "batch-result":
			queries = append(queries, span)
			if span.Kind == "batch-result" {
				batches[span.Group]++
			}
		}
	}
	for _, span := range spans {
		if span.Kind == "batch" && batches[span.Group] != span.Queued {
			t.Fatalf("batch %d recorded %d of %d result spans", span.Group, batches[span.Group], span.Queued)
		}
	}
	traced := statements.Read()
	if len(queries) == 0 || len(queries) != len(traced) || acquires == 0 || len(batches) == 0 {
		t.Fatalf("incomplete client trace: %d timed queries, %d traced statements, %d acquisitions, %d nonempty batches", len(queries), len(traced), acquires, len(batches))
	}
	for i, span := range queries {
		if span.SQL != traced[i].Sql || span.Backend != traced[i].Conn.PgConn().PID() {
			t.Fatalf("client trace position %d: %q on backend %d, want %q on %d", i+1, span.SQL, span.Backend, traced[i].Sql, traced[i].Conn.PgConn().PID())
		}
	}
	return queries
}

func saveIssueClientCapture(t *testing.T, directory, name string, elapsed time.Duration, bodySize int, spans []issueClientSpan) {
	t.Helper()
	capture := struct {
		Name      string
		ElapsedNS int64
		BodySize  int
		Spans     []issueClientSpan
	}{name, elapsed.Nanoseconds(), bodySize, spans}
	payload, err := json.Marshal(capture)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "past-issue-client-"+name+".json"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
}

type issueClientTracer struct{}

type issueClientTimeline struct {
	zero   time.Time
	mu     sync.Mutex
	spans  []issueClientSpan
	groups int
}

type issueClientSpan struct {
	Kind          string
	SQL           string `json:",omitempty"`
	Backend       uint32
	Group, Queued int
	StartNS       int64
	EndNS         int64
	Error         string `json:",omitempty"`
}

type issueClientTraceKey struct{}
type issueClientSpanKey string

func (r *issueClientTimeline) requestContext(ctx context.Context) (context.Context, *apitest.RequestTrace) {
	trace := &apitest.RequestTrace{}
	ctx = context.WithValue(ctx, apitest.RequestTraceKey{}, trace)
	return context.WithValue(ctx, issueClientTraceKey{}, r), trace
}

func (r *issueClientTimeline) read() []issueClientSpan {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]issueClientSpan(nil), r.spans...)
}

func (r *issueClientTimeline) elapsed(at time.Time) int64 {
	if at.IsZero() {
		return -1
	}
	return at.Sub(r.zero).Nanoseconds()
}

func (r *issueClientTimeline) end(span issueClientSpan, conn *pgx.Conn, err error) {
	span.EndNS = r.elapsed(time.Now())
	if conn != nil {
		span.Backend = conn.PgConn().PID()
	}
	if err != nil {
		span.Error = err.Error()
	}
	r.mu.Lock()
	r.spans = append(r.spans, span)
	r.mu.Unlock()
}

func startIssueClientSpan(ctx context.Context, span issueClientSpan) context.Context {
	r, _ := ctx.Value(issueClientTraceKey{}).(*issueClientTimeline)
	if r == nil {
		return ctx
	}
	span.StartNS = r.elapsed(time.Now())
	if span.Kind == "batch" {
		r.mu.Lock()
		r.groups++
		span.Group = r.groups
		r.mu.Unlock()
	}
	return context.WithValue(ctx, issueClientSpanKey(span.Kind), span)
}

func endIssueClientSpan(ctx context.Context, kind string, conn *pgx.Conn, err error) {
	if span, ok := ctx.Value(issueClientSpanKey(kind)).(issueClientSpan); ok {
		ctx.Value(issueClientTraceKey{}).(*issueClientTimeline).end(span, conn, err)
	}
}

func (issueClientTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return startIssueClientSpan(ctx, issueClientSpan{Kind: "query", SQL: data.SQL})
}

func (issueClientTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	endIssueClientSpan(ctx, "query", conn, data.Err)
}

func (issueClientTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return startIssueClientSpan(ctx, issueClientSpan{Kind: "batch", Queued: data.Batch.Len()})
}

func (issueClientTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if batch, ok := ctx.Value(issueClientSpanKey("batch")).(issueClientSpan); ok {
		r := ctx.Value(issueClientTraceKey{}).(*issueClientTimeline)
		r.end(issueClientSpan{Kind: "batch-result", SQL: data.SQL, Group: batch.Group, StartNS: r.elapsed(data.ReadStartTime)}, conn, data.Err)
	}
}

func (issueClientTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	endIssueClientSpan(ctx, "batch", conn, data.Err)
}

func (issueClientTracer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return startIssueClientSpan(ctx, issueClientSpan{Kind: "prepare", SQL: data.SQL})
}

func (issueClientTracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	endIssueClientSpan(ctx, "prepare", conn, data.Err)
}

func (issueClientTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return startIssueClientSpan(ctx, issueClientSpan{Kind: "acquire"})
}

func (issueClientTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	endIssueClientSpan(ctx, "acquire", data.Conn, data.Err)
}
