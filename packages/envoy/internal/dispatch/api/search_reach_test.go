package api

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// If this test fails because it is brittle, delete it.
func TestPerKindMeaningWalksKeepExactSortReach(t *testing.T) {
	t.Parallel()
	times := newPhaseTimes()
	defer times.log(t, "perkind")
	began := time.Now()
	fixture := newSearchResultsFixture(t)
	times.since("fixture", began)
	probeExtensions(t, fixture.database.Pool)
	ctx := context.Background()
	if retiredGraphStands(t, fixture.database) {
		t.Fatal("embeddings_cosine stands on the fixture; want it retired, so the walk uses its kind's own index")
	}
	walkSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), searchPlanSettings...)
	walkSettings = append(walkSettings, "set local jit = off", searchGenericPlanSetting)
	exactSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local statement_timeout = 0",
		searchWithoutApproximateIndexes, "set local jit = off")
	exactPlanSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local statement_timeout = 0",
		"set local enable_indexscan = off", "set local enable_bitmapscan = off", "set local jit = off")
	requireWalk := func(t *testing.T, statement string, arguments []any, indexName string) {
		t.Helper()
		var raw []byte
		began := time.Now()
		runSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+statement, arguments, walkSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		times.since("walk explain", began)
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
				parameters := searchParameters{text: "unmatchedlexeme", project: shape.project, status: shape.status,
					limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << index), viewer: everyProjectViewer}
				vector := fixture.embedder.vectors[kind.word]
				meaningArguments := searchMeaningQueryArguments(ctx, parameters, vector, fixture.embedder.Identity())
				began := time.Now()
				arguments := presentSearchArguments(t, ctx, fixture.database, parameters, meaningArguments)
				times.since("present args", began)
				mainArguments := mainAt4975Arguments(meaningArguments, true)
				selectText := func(s *searchStatements) string {
					switch shape.field {
					case "meaningScoped":
						return s.meaningScoped
					case "meaningJoined":
						return s.meaningJoined
					default:
						return s.meaningEvery
					}
				}
				live := selectText(parameters.kinds.statements())
				main := selectText(mainAt4975Statements(uint8(parameters.kinds)))
				candidates := "meaning_" + kind.kind + "_candidates"
				if kind.kind == "issue" && shape.status != "" && shape.field != "meaningJoined" {
					candidates = "meaning_issue_filtered_candidates"
				}
				countQuery := func(statement, source string, types []string) string {
					before, _, found := strings.Cut(statement, "kinds as (select * from (")
					if !found {
						t.Fatal("statement has no kinds CTE")
					}
					typed := make([]string, len(types))
					for at, name := range types {
						typed[at] = "$" + strconv.Itoa(at+1) + "::" + name
					}
					return before + `reach_bound_parameters as (
  select ` + strings.Join(typed, ", ") + `
)
select count(*) from ` + source
				}
				page := []string{"text", "text", "bigint", "text", "text", "bigint", "bigint", "int", "vector", "double precision", "text"}
				mainTypes := append(slices.Clone(page), "text", "text", "text[]", "text", "text", "timestamptz", "jsonb")
				liveTypes := append(slices.Clone(page), "text[]", "text", "text", "timestamptz", "jsonb", "jsonb",
					"boolean", "timestamptz", "text", "text", "text[]", "text[]", "text[]", "timestamptz[]", "boolean", "bigint")
				if len(liveTypes) != len(arguments) {
					t.Fatalf("the live count query declares %d parameter types and the live statement takes %d arguments; a parameter moved, so give the new one its type", len(liveTypes), len(arguments))
				}
				if len(mainTypes) != len(mainArguments) {
					t.Fatalf("the main count query declares %d parameter types and main's statement takes %d arguments", len(mainTypes), len(mainArguments))
				}
				liveArguments := append([]any{pgx.QueryExecModeSimpleProtocol}, arguments...)
				liveArguments[searchMeaningSeenParam+1] = string(liveArguments[searchMeaningSeenParam+1].([]byte))
				mainCountArguments := append([]any{pgx.QueryExecModeSimpleProtocol}, mainArguments...)
				liveCount, mainCount := countQuery(live, candidates, liveTypes), countQuery(main, "meaning_"+kind.kind+"_candidates", mainTypes)
				indexName := searchMeaningArmIndexes[kind.kind]
				requireWalk(t, liveCount, liveArguments, indexName)
				count := func(statement string, countArguments []any, settings []string) int64 {
					var n int64
					runSearchStatement(t, ctx, fixture.database, statement, countArguments, settings,
						func(row pgx.CollectableRow) error { return row.Scan(&n) })
					return n
				}
				began = time.Now()
				want := count(mainCount, mainCountArguments, exactSettings)
				times.since("main count", began)
				if want < contracts.SearchKindDepth {
					t.Fatalf("exact control reaches only %d candidates", want)
				}
				began = time.Now()
				got := count(liveCount, liveArguments, walkSettings)
				times.since("live count", began)
				if got != want {
					t.Errorf("%s reaches %d candidates, want exact sort's %d", indexName, got, want)
				}
				began = time.Now()
				wantAnswer := readStatementAnswer(t, ctx, fixture.database, main, mainArguments, exactSettings)
				times.since("main answer", began)
				began = time.Now()
				gotAnswer := readStatementAnswer(t, ctx, fixture.database, live, arguments, walkSettings)
				times.since("live answer", began)
				if gotAnswer.reachable != wantAnswer.reachable {
					t.Errorf("reachable = %d, want exact sort's %d", gotAnswer.reachable, wantAnswer.reachable)
				}
				t.Logf("%s: candidates %d/%d, reachable %d/%d", indexName, got, want, gotAnswer.reachable, wantAnswer.reachable)
			})
		}
	}

	t.Run("full walk skips the exact read", func(t *testing.T) {
		parameters := searchParameters{text: "unmatchedlexeme", limit: searchDefaultLimit, kinds: searchNoKind &^ 1, viewer: everyProjectViewer}
		arguments := presentSearchArguments(t, ctx, fixture.database, parameters,
			searchMeaningQueryArguments(ctx, parameters, fixture.embedder.vectors["wombat"], fixture.embedder.Identity()))
		arguments[6] = 10
		statement := parameters.kinds.statements().meaningEvery
		var raw []byte
		runSearchStatement(t, ctx, fixture.database, "explain (analyze, format json) "+statement, arguments, walkSettings,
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
		answer := readStatementAnswer(t, ctx, fixture.database, statement, arguments, walkSettings)
		if answer.reachable != 10 {
			t.Errorf("full-walk reachable = %d, want 10", answer.reachable)
		}
	})

	t.Run("short exact scope reads distance once", func(t *testing.T) {
		parameters := searchParameters{text: "unmatchedlexeme", project: fixture.projects[0], status: "todo",
			limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << 3), viewer: everyProjectViewer}
		arguments := presentMeaningArguments(t, ctx, fixture.database, parameters,
			fixture.embedder.vectors["quokka"], fixture.embedder.Identity())
		statement := parameters.kinds.statements().meaningScoped
		var raw []byte
		planStatement := strings.Replace(statement, searchStatusCommentBodySQL("c.body", "c.author", searchViewer), "c.body", 1)
		if planStatement == statement {
			t.Fatal("the exact-scope EXPLAIN did not replace the status-comment rendering")
		}
		began := time.Now()
		runSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+planStatement, arguments, exactPlanSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		times.since("short exact explain", began)
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		computingReads := countMeaningDistanceReads(t, nodes)
		if computingReads != 1 {
			t.Errorf("naturally small exact scope executes %d vector-computing reads, want one", computingReads)
		}
		began = time.Now()
		answer := readStatementAnswer(t, ctx, fixture.database, statement, arguments, exactPlanSettings)
		times.since("short exact answer", began)
		if answer.reachable != 100 {
			t.Errorf("short exact scope reaches %d items, want 100", answer.reachable)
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
