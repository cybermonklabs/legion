package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	readerCostWord   = "routine"
	readerCostOpen   = 100
	readerCostHidden = 10 * readerCostOpen
)

func seedReaderCostCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	for _, table := range []string{"projects", "issues", "comments", "asks", "messages", "artifacts", "artifact_versions", "search_items"} {
		seedExec(t, database, "hold "+table+"'s statistics still",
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
		seedExec(t, database, step.what, step.statement)
	}
	drainThenAnalyze(t, t.Context(), database, "vacuum analyze")
}

type readerCost struct{ first, later int }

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
// auto_explain reports the plans Postgres ran. Each search runs nine times on one connection: a
// connection's first search also fills its caches and is left out, and from the sixth run Postgres
// may keep a prepared statement's generic plan, so the later runs are judged apart. The least of
// each group counts, since another test's DDL on the server makes a run read more.
//
// Negative control: the count of the reader of OPEN alone with VAULT left among the projects he
// names, which the server takes out, reads VAULT's rows and fails the bound.
func TestAReaderOfOneProjectCostsNoMoreThanAReaderOfAllWhoAsksForIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, deps := newTestServer(t, testServerOptions{})
	seedReaderCostCorpus(t, database)

	plans := &reportedPlans{sent: sentAs("")}
	deps.Store = explainedStore(t, ctx, database, plans, "set auto_explain.log_buffers = on")
	served := directServer(deps)
	stages := []struct {
		name string
		of   func(searchParameters) string
	}{
		{"the candidate read", func(p searchParameters) string {
			read, _ := bm25ReadOf(t, deps.Store, p)
			return read
		}},
		{"the count", searchParameters.bm25Count},
		{"the page", searchParameters.keywordStatement},
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	costs := func(t *testing.T, who string, parameters searchParameters) []readerCost {
		t.Helper()
		parameters.text, parameters.limit, parameters.who = readerCostWord, searchDefaultLimit, bob
		read := make([]readerCost, len(stages))
		for i, stage := range stages {
			plans.sent = sentAs(stage.of(parameters))
			plans.take(t)
			var buffers []int
			for run := 1; run <= 9; run++ {
				answer, err := served.runKeywordSearch(withHeldViewer(ctx, parameters.viewer), parameters, searchStatementBound)
				if err != nil {
					t.Fatalf("run %d of the search %s: %v", run, who, err)
				}
				if want := 5 * readerCostOpen; answer.Total != want {
					t.Fatalf("the search %s counts %d items, want OPEN's %d", who, answer.Total, want)
				}
				reported := plans.take(t)
				if len(reported) != 1 {
					t.Fatalf("run %d of the search %s reported %d plans of %s, want the one it ran", run, who, len(reported), stage.name)
				}
				top := explaintest.Nodes(t, reported[0])[0]
				buffers = append(buffers, int(top.SharedHitBlocks+top.SharedReadBlocks))
			}
			read[i] = readerCost{first: slices.Min(buffers[1:5]), later: slices.Min(buffers[5:])}
			if read[i].first == 0 || read[i].later == 0 {
				t.Fatalf("%s of the search %s reads no buffer: %v", stage.name, who, buffers)
			}
			t.Logf("%s of the search %s reads %v shared buffers", stage.name, who, buffers)
		}
		return read
	}

	everyProject := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"OPEN", "VAULT"}}
	restricted := model.Viewer{Restricted: true, AnyPrivate: true, Sees: []string{"OPEN"}}
	both := []string{"OPEN", "VAULT"}
	alone := costs(t, "of OPEN by a reader of every project", searchParameters{project: "OPEN", viewer: everyProject})
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
	}{
		{"a full member", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"OPEN"}}},
		{"a restricted member", restricted},
	} {
		for _, ask := range []struct {
			name       string
			parameters searchParameters
		}{
			{"of OPEN", searchParameters{project: "OPEN"}},
			{"of OPEN and VAULT", searchParameters{projects: both}},
		} {
			who := fmt.Sprintf("%s by %s who may read OPEN alone", ask.name, reader.name)
			t.Run(who, func(t *testing.T) {
				ask.parameters.viewer = reader.viewer
				for i, cost := range costs(t, who, ask.parameters) {
					requireReaderCost(t, stages[i].name+" of the search "+who, cost, alone[i])
				}
			})
		}
	}

	left := searchParameters{text: readerCostWord, projects: both, limit: searchDefaultLimit, who: bob, viewer: everyProject}
	engine, err := readSearchEngine(ctx, deps.Store.Pool, left.text)
	if err != nil {
		t.Fatalf("read %q: %v", left.text, err)
	}
	arguments := searchBM25CountArguments(left, engine)
	arguments[len(arguments)-1] = access.VisibilityArgument(restricted)
	var raw json.RawMessage
	if err := deps.Store.Pool.QueryRow(ctx, "explain (analyze, buffers, timing off, format json) "+left.bm25Count(), arguments...).Scan(&raw); err != nil {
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
