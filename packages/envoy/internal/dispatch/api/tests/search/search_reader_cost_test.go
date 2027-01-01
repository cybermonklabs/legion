//go:build testhooks

package search_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const (
	readerCostWord   = "routine"
	readerCostOpen   = 100
	readerCostHidden = 10 * readerCostOpen
)

func readerCostFilled(t testing.TB) storetest.Filled {
	t.Helper()
	requireEagerUser(t, readerCostUsers)
	return storetest.Filled{
		Key: "OPEN and VAULT, ten times its size, each item holding the word routine (seedReaderCostCorpus)",
		Fill: func(ctx context.Context, database *store.Store) error {
			seedReaderCostCorpus(t, ctx, database)
			return nil
		},
	}
}

func seedReaderCostCorpus(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, table := range []string{"projects", "issues", "comments", "asks", "messages", "artifacts", "artifact_versions", "search_items"} {
		apitest.SeedExec(t, database, "hold "+table+"'s statistics still",
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)")
	}
	const author = `'{"kind":"user","id":"alice"}'`
	sized := `(values ('OPEN', ` + strconv.Itoa(readerCostOpen) + `), ('VAULT', ` + strconv.Itoa(readerCostHidden) + `)) p(key, size)
		cross join lateral generate_series(1, p.size) n`
	for _, step := range []struct{ what, statement string }{
		{"the projects", `insert into projects (key, name, default_assignee) values ('OPEN', 'Open', 'alice'), ('VAULT', 'Vault', 'alice')`},
		{"the issues", `insert into issues (key, project_key, number, title, created_by, rank)
			select p.key || '-' || n, p.key, n, 'Routine survey ' || n, ` + author + `, 'R' || lpad(n::text, 6, '0') from ` + sized},
		{"the comments", `insert into comments (issue_key, author, body) select key, ` + author + `, 'Routine remark ' || number from issues`},
		{"the asks", `insert into asks (issue_key, author, question) select key, ` + author + `, 'Routine question ' || number from issues`},
		{"the messages", `insert into messages (issue_key, author, body) select key, ` + author + `, 'Routine message ' || number from issues`},
		{"the documents", `insert into artifacts (project_key, slug, name, kind, created_by)
			select p.key, 'sheet-' || n, 'Sheet ' || n || '.md', 'doc', ` + author + ` from ` + sized},
		{"the documents' text", `insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, 'Routine notes on ' || slug || chr(10), '[]' from artifacts where slug like 'sheet-%'`},
	} {
		apitest.SeedExec(t, database, step.what, step.statement)
	}
	apitest.DrainThenAnalyze(t, ctx, database, "vacuum analyze")
}

func dropPreparedStatements(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection the plans are read on: %v", err)
	}
	defer conn.Release()
	if err := conn.Conn().DeallocateAll(ctx); err != nil {
		t.Fatalf("drop the connection's prepared statements: %v", err)
	}
}

type readerCost struct{ first, later int }

type readerCostNotices struct {
	mu      sync.Mutex
	sent    []apitest.SentText
	buffers [][]int
	faults  []string
}

func (n *readerCostNotices) notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
	_, plan, found := strings.Cut(notice.Message, " plan:\n")
	if !strings.HasPrefix(notice.Message, "duration: ") || !found {
		return
	}
	var explained struct {
		Text string          `json:"Query Text"`
		Plan json.RawMessage `json:"Plan"`
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if err := json.Unmarshal([]byte(plan), &explained); err != nil {
		n.faults = append(n.faults, fmt.Sprintf("read the plan of a notice (%v): %.200s", err, notice.Message))
		return
	}
	var stages []int
	for i, sent := range n.sent {
		if sent.Is(explained.Text) {
			stages = append(stages, i)
		}
	}
	if len(stages) == 0 {
		return
	}
	buffers, err := topBuffers(explained.Plan)
	if err != nil {
		n.faults = append(n.faults, fmt.Sprintf("read the top node of a plan (%v): %.200s", err, notice.Message))
		return
	}
	for _, stage := range stages {
		n.buffers[stage] = append(n.buffers[stage], buffers)
	}
}

func topBuffers(plan json.RawMessage) (int, error) {
	decoder := json.NewDecoder(bytes.NewReader(plan))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return 0, fmt.Errorf("want the plan's top node, got %v (%v)", token, err)
	}
	counts := map[string]int{}
	for len(counts) < 2 && decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return 0, err
		}
		switch key {
		case "Shared Hit Blocks", "Shared Read Blocks":
			count, err := decoder.Token()
			if err != nil {
				return 0, err
			}
			number, ok := count.(float64)
			if !ok {
				return 0, fmt.Errorf("%v is %v, not a number of blocks", key, count)
			}
			counts[key.(string)] = int(number)
		default:
			var skipped json.RawMessage
			if err := decoder.Decode(&skipped); err != nil {
				return 0, err
			}
		}
	}
	if len(counts) < 2 {
		return 0, fmt.Errorf("the plan's top node has no shared buffer counts")
	}
	return counts["Shared Hit Blocks"] + counts["Shared Read Blocks"], nil
}

func (n *readerCostNotices) take(t *testing.T) [][]int {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.faults) > 0 {
		t.Fatalf("auto_explain sent plans the test could not read: %q", n.faults)
	}
	taken := n.buffers
	n.buffers = make([][]int, len(n.sent))
	return taken
}

func requireReaderCost(t testing.TB, what string, got, alone readerCost) {
	t.Helper()
	for _, runs := range []struct {
		when       string
		got, alone int
	}{{"first runs", got.first, alone.first}, {"later runs", got.later, alone.later}} {
		if runs.got > runs.alone*5/4+64 {
			t.Errorf("%s, %s: reads %d shared buffers, and %d for a reader of every project who asks for OPEN alone, want at most a quarter more beside 64",
				what, runs.when, runs.got, runs.alone)
		}
	}
}

// TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForIt runs a keyword search as the
// server runs it, for a reader of OPEN beside VAULT, a project ten times its size that he may not
// read, and for a reader of both who asks for OPEN alone. The candidate read, the count and the page
// of the first each read at most a quarter more shared buffers than the second's, beside 64, whether
// he names OPEN or both projects.
//
// auto_explain reports the plans Postgres ran. Each reader's search runs nine times on one
// connection, whose prepared statements are dropped first, and each run gives the plan of all three
// statements. The first run also fills the connection's caches and is left out. The count and the
// page are prepared statements: Postgres plans them for their values five times, and from the sixth
// run it may keep a generic plan, so the later runs are judged apart. The candidate read goes as the
// unnamed statement, and its transaction sets plan_cache_mode = force_custom_plan, so Postgres plans
// it for its values every time. The least of each group counts, since another test's DDL on the
// server makes a run read more.
//
// Negative control: the count of the reader of OPEN alone with VAULT left among the projects he
// names, which the server takes out, reads VAULT's rows and fails the bound.
func TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForIt(t *testing.T) {
	t.Parallel()
	aReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForIt(t, kindLists)
}

// TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForItOnTheOneKeywordList compares the same
// buffers with DISPATCH_SEARCH_KEYWORD_LIST=one, whose count runs under plan_cache_mode =
// force_custom_plan as its candidate read does.
func TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForItOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForIt(t, oneList)
}

func aReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForIt(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	ctx := context.Background()
	database := storetest.OpenFilled(t, readerCostFilled(t))
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})

	stages := []struct {
		name string
		of   func(searchkit.SearchParametersForTest) string
	}{
		{name: "the candidate read", of: func(p searchkit.SearchParametersForTest) string {
			read, _ := testserver.Bm25ReadOf(t, deps.Store, p)
			return read
		}},
		{name: "the count", of: searchkit.SearchParametersBm25CountForTest},
		{name: "the page", of: searchkit.SearchParametersKeywordStatementForTest},
	}
	notices := &readerCostNotices{sent: make([]apitest.SentText, len(stages)), buffers: make([][]int, len(stages))}
	for i := range stages {
		notices.sent[i] = apitest.SentAs("")
	}
	deps.Store = apitest.ExplainedStore(t, ctx, database, notices.notice, "set auto_explain.log_buffers = on")
	served := testserver.DirectServer(deps)
	bob := model.Actor{Kind: "user", ID: "bob"}
	costs := func(t *testing.T, who string, parameters searchkit.SearchParametersForTest) []readerCost {
		t.Helper()
		parameters.Text, parameters.Limit, parameters.Who = readerCostWord, searchkit.SearchDefaultLimitForTest, bob
		*searchkit.SearchParametersListsForTest(&parameters) = lists
		statements := make([]string, len(stages))
		for i := range stages {
			statements[i] = stages[i].of(parameters)
		}
		notices.mu.Lock()
		for i := range stages {
			notices.sent[i] = apitest.SentAs(statements[i])
		}
		notices.mu.Unlock()
		notices.take(t)
		dropPreparedStatements(t, ctx, deps.Store)
		buffers := make([][]int, len(stages))
		for run := 1; run <= 9; run++ {
			answer, err := api.ServerRunKeywordSearchForTest(served, core.WithHeldViewerForTest(ctx, parameters.Viewer), parameters, searchkit.SearchStatementBoundForTest)
			if err != nil {
				t.Fatalf("run %d of the search %s: %v", run, who, err)
			}
			if want := 5 * readerCostOpen; answer.Total != want {
				t.Fatalf("the search %s counts %d items, want OPEN's %d", who, answer.Total, want)
			}
			reported := notices.take(t)
			for i := range stages {
				if len(reported[i]) != 1 {
					t.Fatalf("run %d of the search %s reported %d plans of %s, want the one it ran", run, who, len(reported[i]), stages[i].name)
				}
				buffers[i] = append(buffers[i], reported[i][0])
			}
		}
		read := make([]readerCost, len(stages))
		for i := range stages {
			read[i] = readerCost{first: slices.Min(buffers[i][1:5]), later: slices.Min(buffers[i][5:])}
			if read[i].first == 0 || read[i].later == 0 {
				t.Fatalf("%s of the search %s reads no buffer: %v", stages[i].name, who, buffers[i])
			}
			t.Logf("%s of the search %s reads %v shared buffers", stages[i].name, who, buffers[i])
		}
		return read
	}

	everyProject := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"OPEN", "VAULT"}}
	restricted := model.Viewer{Restricted: true, AnyPrivate: true, Sees: []string{"OPEN"}}
	both := []string{"OPEN", "VAULT"}
	alone := costs(t, "of OPEN by a reader of every project", *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Project: "OPEN", Viewer: everyProject}))
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
	}{
		{"a full member", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"OPEN"}}},
		{"a restricted member", restricted},
	} {
		for _, ask := range []struct {
			name       string
			parameters searchkit.SearchParametersForTest
		}{
			{"of OPEN", *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Project: "OPEN"})},
			{"of OPEN and VAULT", *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Projects: both})},
		} {
			who := fmt.Sprintf("%s by %s who may read OPEN alone", ask.name, reader.name)
			t.Run(who, func(t *testing.T) {
				ask.parameters.Viewer = reader.viewer
				for i, cost := range costs(t, who, ask.parameters) {
					requireReaderCost(t, stages[i].name+" of the search "+who, cost, alone[i])
				}
			})
		}
	}

	left := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: readerCostWord, Projects: both, Limit: searchkit.SearchDefaultLimitForTest, Who: bob, Viewer: everyProject, Lists: lists})
	engine, err := searchkit.ReadSearchEngineForTest(ctx, deps.Store.Pool, left.Text)
	if err != nil {
		t.Fatalf("read %q: %v", left.Text, err)
	}
	arguments := searchkit.SearchBM25CountArgumentsForTest(left, engine)
	arguments[len(arguments)-1] = access.VisibilityArgument(restricted)
	var raw json.RawMessage
	if err := deps.Store.Pool.QueryRow(ctx, "explain (analyze, buffers, timing off, format json) "+searchkit.SearchParametersBm25CountForTest(left), arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the count with VAULT left in: %v", err)
	}
	plan := explaintest.OnePlan(t, raw)
	explaintest.RequireControlFails(t, "the count of the reader of OPEN alone with VAULT left in", "the control",
		"a count that reads the hidden project's rows from one that does not", plan, func(tb testing.TB) {
			top := explaintest.Nodes(tb, plan)[0]
			buffers := int(top.SharedHitBlocks + top.SharedReadBlocks)
			requireReaderCost(tb, "the count with VAULT left in", readerCost{first: buffers, later: buffers}, alone[1])
		})
}
