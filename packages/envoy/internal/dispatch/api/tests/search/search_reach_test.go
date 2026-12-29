//go:build testhooks

package search_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestPerKindMeaningWalksKeepExactSortReach(t *testing.T) {
	t.Parallel()
	fixture := newSearchResultsFixture(t)
	ctx := context.Background()
	if apitest.RetiredGraphStands(t, fixture.database) {
		t.Fatal("embeddings_cosine stands on the fixture; want it retired, so the walk uses its kind's own index")
	}
	walkSettings := append(core.SearchScanSettingsForTest((*core.SearchMeaningScanForTest), core.SearchStatementBoundForTest), searchPlanSettings...)
	walkSettings = append(walkSettings, "set local jit = off", searchGenericPlanSetting)
	exactSettings := append(core.SearchScanSettingsForTest((*core.SearchMeaningScanForTest), core.SearchStatementBoundForTest), "set local statement_timeout = 0",
		searchWithoutApproximateIndexes, "set local jit = off")
	exactPlanSettings := append(core.SearchScanSettingsForTest((*core.SearchMeaningScanForTest), core.SearchStatementBoundForTest), "set local statement_timeout = 0",
		"set local enable_indexscan = off", "set local enable_bitmapscan = off", "set local jit = off")
	requireWalk := func(t *testing.T, statement string, arguments []any, indexName string) {
		t.Helper()
		var raw []byte
		apitest.RunSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+statement, arguments, walkSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		countMeaningDistanceReads(t, nodes)
		for _, node := range nodes {
			if node.Index == indexName && node.Loops > 0 {
				return
			}
		}
		t.Fatalf("candidate read never executed %s:\n%s", indexName, raw)
	}
	for index, kind := range searchResultsKinds {
		if kind.kind != "issue" && kind.kind != "ask" && kind.kind != "message" {
			continue
		}
		for _, shape := range []struct {
			name, field, project, status string
		}{
			{"every", "meaningEvery", "", ""},
			{"scoped", "meaningScoped", fixture.projects[0], ""},
			{"every filtered", "meaningEvery", "", "todo"},
			{"scoped filtered", "meaningScoped", fixture.projects[0], "todo"},
			{"joined", "meaningJoined", "", "todo"},
			{"joined scoped", "meaningJoined", fixture.projects[0], "todo"},
		} {
			t.Run(kind.kind+"/"+shape.name, func(t *testing.T) {
				parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "unmatchedlexeme", Project: shape.project, Status: shape.status,
					Limit: core.SearchDefaultLimitForTest, Kinds: core.SearchNoKindForTest &^ (1 << index), Viewer: apitest.EveryProjectViewer})
				vector := fixture.embedder.Vectors[kind.word]
				meaningArguments := core.SearchMeaningQueryArgumentsForTest(ctx, parameters, vector, fixture.embedder.Identity())
				arguments := testserver.PresentSearchArguments(t, ctx, fixture.database, parameters, meaningArguments)
				mainArguments := apitest.MainAt4975Arguments(meaningArguments, true)
				selectText := func(s *core.SearchStatementsForTest) string {
					switch shape.field {
					case "meaningScoped":
						return core.SearchStatementsMeaningScopedForTest(s)
					case "meaningJoined":
						return core.SearchStatementsMeaningJoinedForTest(s)
					default:
						return core.SearchStatementsMeaningEveryForTest(s)
					}
				}
				live := selectText(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters))))
				main := selectText(mainAt4975Statements(uint8((*core.SearchParametersKindsForTest(&parameters)))))
				candidates := "meaning_" + kind.kind + "_candidates"
				if kind.kind == "issue" && shape.status != "" && shape.field != "meaningJoined" {
					candidates = "meaning_issue_filtered_candidates"
				}
				countQuery := func(statement, source string) string {
					before, _, found := strings.Cut(statement, "kinds as (select * from (")
					if !found {
						t.Fatal("statement has no kinds CTE")
					}
					connection, err := fixture.database.Pool.Acquire(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer connection.Release()
					types := apitest.StatementTypes(t, connection, statement)
					typed := make([]string, len(types))
					for at, name := range types {
						typed[at] = "$" + strconv.Itoa(at+1) + "::" + name
					}
					return before + `reach_bound_parameters as (
  select ` + strings.Join(typed, ", ") + `
)
select count(*) from ` + source
				}
				liveArguments := append([]any{pgx.QueryExecModeSimpleProtocol}, arguments...)
				liveArguments[core.SearchMeaningSeenParamForTest+1] = string(liveArguments[core.SearchMeaningSeenParamForTest+1].([]byte))
				mainCountArguments := append([]any{pgx.QueryExecModeSimpleProtocol}, mainArguments...)
				liveCount, mainCount := countQuery(live, candidates), countQuery(main, "meaning_"+kind.kind+"_candidates")
				indexName := searchMeaningArmIndexes[kind.kind]
				requireWalk(t, liveCount, liveArguments, indexName)
				count := func(statement string, countArguments []any, settings []string) int64 {
					var n int64
					apitest.RunSearchStatement(t, ctx, fixture.database, statement, countArguments, settings,
						func(row pgx.CollectableRow) error { return row.Scan(&n) })
					return n
				}
				want := count(mainCount, mainCountArguments, exactSettings)
				if want < contracts.SearchKindDepth {
					t.Fatalf("exact control reaches only %d candidates", want)
				}
				got := count(liveCount, liveArguments, walkSettings)
				if got != want {
					t.Errorf("%s reaches %d candidates, want exact sort's %d", indexName, got, want)
				}
				wantAnswer := apitest.ReadStatementAnswer(t, ctx, fixture.database, main, mainArguments, exactSettings)
				gotAnswer := apitest.ReadStatementAnswer(t, ctx, fixture.database, live, arguments, walkSettings)
				if gotAnswer.Reachable != wantAnswer.Reachable {
					t.Errorf("reachable = %d, want exact sort's %d", gotAnswer.Reachable, wantAnswer.Reachable)
				}
				t.Logf("%s: candidates %d/%d, reachable %d/%d", indexName, got, want, gotAnswer.Reachable, wantAnswer.Reachable)
			})
		}
	}

	t.Run("full walk skips the exact read", func(t *testing.T) {
		parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "unmatchedlexeme", Limit: core.SearchDefaultLimitForTest, Kinds: core.SearchNoKindForTest &^ 1, Viewer: apitest.EveryProjectViewer})
		arguments := testserver.PresentSearchArguments(t, ctx, fixture.database, parameters,
			core.SearchMeaningQueryArgumentsForTest(ctx, parameters, fixture.embedder.Vectors["wombat"], fixture.embedder.Identity()))
		arguments[6] = 10
		statement := core.SearchStatementsMeaningEveryForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters))))
		var raw []byte
		apitest.RunSearchStatement(t, ctx, fixture.database, "explain (analyze, format json) "+statement, arguments, walkSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		inWalk := map[int]bool{}
		for at, node := range nodes {
			if node.SubplanName == "CTE meaning_issue_walk" {
				if node.Rows != 10 || node.Loops != 1 {
					t.Fatalf("the full-walk control read %g rows in %g loops, want 10 rows once", node.Rows, node.Loops)
				}
				for _, child := range explaintest.Subtree(nodes, at) {
					inWalk[child] = true
				}
			}
		}
		walked := false
		for at, node := range nodes {
			if inWalk[at] && node.Index == "embeddings_cosine_issue" && node.Loops > 0 {
				walked = true
			}
			if !inWalk[at] && node.Relation == "embeddings" && node.Loops > 0 {
				t.Errorf("a full walk still ran an exact embedding read: %s (%g loops)", node.String(), node.Loops)
			}
		}
		if !walked {
			t.Fatalf("the full-walk control never executed embeddings_cosine_issue:\n%s", raw)
		}
		answer := apitest.ReadStatementAnswer(t, ctx, fixture.database, statement, arguments, walkSettings)
		if answer.Reachable != 10 {
			t.Errorf("full-walk reachable = %d, want 10", answer.Reachable)
		}
	})

	t.Run("short exact scope reads distance once", func(t *testing.T) {
		parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "unmatchedlexeme", Project: fixture.projects[0], Status: "todo",
			Limit: core.SearchDefaultLimitForTest, Kinds: core.SearchNoKindForTest &^ (1 << 3), Viewer: apitest.EveryProjectViewer})
		arguments := testserver.PresentMeaningArguments(t, ctx, fixture.database, parameters,
			fixture.embedder.Vectors["quokka"], fixture.embedder.Identity())
		statement := core.SearchStatementsMeaningScopedForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters))))
		var raw []byte
		planStatement := strings.Replace(statement, refs.StatusCommentBodySQL("c.body", "c.author", core.SearchViewerForTest), "c.body", 1)
		if planStatement == statement {
			t.Fatal("the exact-scope EXPLAIN did not replace the status-comment rendering")
		}
		apitest.RunSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+planStatement, arguments, exactPlanSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		computingReads := countMeaningDistanceReads(t, nodes)
		if computingReads != 1 {
			t.Errorf("naturally small exact scope executes %d vector-computing reads, want one", computingReads)
		}
		answer := apitest.ReadStatementAnswer(t, ctx, fixture.database, statement, arguments, exactPlanSettings)
		if answer.Reachable != 100 {
			t.Errorf("short exact scope reaches %d items, want 100", answer.Reachable)
		}
	})
}

func countMeaningDistanceReads(t *testing.T, nodes []explaintest.Node) int {
	t.Helper()
	cosines := func(node explaintest.Node) int {
		n := 0
		for _, expression := range node.Output {
			n += strings.Count(expression, "<=>")
		}
		return n
	}
	reads := 0
	for at, node := range nodes {
		if node.Loops == 0 || node.Rows == 0 {
			continue
		}
		calls := cosines(node)
		if calls == 0 {
			continue
		}
		for _, child := range nodes {
			if child.Parent == at && child.Loops > 0 && child.Rows > 0 && cosines(child) > 0 {
				calls = 0
				break
			}
		}
		if calls > 0 {
			reads++
			if calls != 1 {
				t.Errorf("%s computes cosine %d times in one row projection", node.String(), calls)
			}
		}
	}
	return reads
}
