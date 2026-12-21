package api

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A normal plan on this small corpus can sort exactly and never exercise a partition's graph.
// The fixture's projects get their meaning_vectors partitions and graphs, and each walk is forced
// over the fixture's near-duplicate vectors; each arm's candidate set is compared with an exact
// sort of the same projects. Counting candidates also catches a
// window arm that still reaches 100 items but loses most of the 1,000 windows from which it
// chooses them.
func TestPerKindMeaningWalksKeepExactSortReach(t *testing.T) {
	t.Parallel()
	fixture := newSearchResultsFixture(t)
	ctx := context.Background()
	buildWalkTwinGraphs(t, fixture.database, fixture.projects[:]...)
	walkSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), searchPlanSettings...)
	walkSettings = append(walkSettings, "set local jit = off", searchGenericPlanSetting)
	// Exact reference work is not a production latency check, as the oracle's reference settings
	// say (TestSearchAnswersMainsRowsOrderTotalAndReachable): the reference reads every walked
	// project exactly, drops the approximate indexes in its own transaction
	// (searchWithoutApproximateIndexes) and lifts its timeout. The walks keep the production bound;
	// the test binary's -timeout bounds these. The subtests run one after another on this test's
	// own clone, so the drop's lock blocks no walk.
	exactSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local statement_timeout = 0",
		searchWithoutApproximateIndexes, "set local jit = off")
	requireWalk := func(t *testing.T, statement string, arguments []any) {
		t.Helper()
		var raw []byte
		runSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+statement, arguments, walkSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		countMeaningDistanceReads(t, nodes)
		for _, node := range nodes {
			if walkTwinPartitionGraph.MatchString(node.Index) && node.Loops > 0 {
				return
			}
		}
		t.Fatalf("candidate read never walked a partition's graph:\n%s", raw)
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
				// This build's statement takes the bm25 read's answer and the vector arms' reach
				// after its own arguments. The reference is the same statement with every project the
				// reach walks read exactly (meaningVectorReachExactly).
				base := presentSearchArguments(t, ctx, fixture.database, parameters,
					searchMeaningQueryArguments(ctx, parameters, vector, fixture.embedder.Identity()))
				reach := testMeaningVectorReach(t, ctx, fixture.database, parameters)
				if !reach.walks() {
					t.Fatalf("the search walks no project (reach %+v); want the fixture's graphs walked", reach)
				}
				arguments := append(slices.Clip(base), meaningVectorBindings(reach)...)
				exactArguments := append(slices.Clip(base), meaningVectorBindings(meaningVectorReachExactly(reach))...)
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
				candidates := "meaning_" + kind.kind + "_candidates"
				countQuery := func(statement, source string, types []string) string {
					before, _, found := strings.Cut(statement, "kinds as (select * from (")
					if !found {
						t.Fatal("statement has no kinds CTE")
					}
					typed := make([]string, len(types))
					for at, name := range types {
						typed[at] = "$" + strconv.Itoa(at+1) + "::" + name
					}
					// Keep the page's parameters typed even though this probe reads only candidates.
					return before + `reach_bound_parameters as (
  select ` + strings.Join(typed, ", ") + `
)
select count(*) from ` + source
				}
				// The parameters the statement binds, by type: the page's eleven, then this build's
				// four with the credential, viewer, snippet-origin flag and cut, words, conditions,
				// BM25 arrays, the capped count's answer (searchBM25StatementArguments) and the
				// vector arms' reach (meaningVectorBindings).
				liveTypes := []string{"text", "text", "bigint", "text", "text", "bigint", "bigint", "int", "vector", "double precision", "text",
					"text[]", "text", "text", "timestamptz", "jsonb", "jsonb",
					"boolean", "timestamptz", "text", "text", "text[]", "text[]", "text[]", "timestamptz[]", "bigint"}
				for range meaningVectorArmKinds {
					liveTypes = append(liveTypes, "text[]", "text[]")
				}
				liveTypes = append(liveTypes, "boolean")
				// Simple protocol substitutes all parameters before planning, including ones only
				// the removed page tail used. The candidate SQL itself is the production text.
				// Simple protocol sends []byte as bytea, so the viewer goes as JSON text.
				simple := func(arguments []any) []any {
					bound := append([]any{pgx.QueryExecModeSimpleProtocol}, arguments...)
					bound[searchMeaningSeenParam+1] = string(bound[searchMeaningSeenParam+1].([]byte))
					return bound
				}
				liveCount := countQuery(live, candidates, liveTypes)
				requireWalk(t, liveCount, simple(arguments))
				count := func(countArguments []any, settings []string) int64 {
					var n int64
					runSearchStatement(t, ctx, fixture.database, liveCount, countArguments, settings,
						func(row pgx.CollectableRow) error { return row.Scan(&n) })
					return n
				}
				want := count(simple(exactArguments), exactSettings)
				if want < contracts.SearchKindDepth {
					t.Fatalf("exact control reaches only %d candidates", want)
				}
				got := count(simple(arguments), walkSettings)
				if got != want {
					t.Errorf("the partition walk reaches %d candidates, want the exact read's %d", got, want)
				}
				wantAnswer := readStatementAnswer(t, ctx, fixture.database, live, exactArguments, exactSettings)
				gotAnswer := readStatementAnswer(t, ctx, fixture.database, live, arguments, walkSettings)
				if gotAnswer.reachable != wantAnswer.reachable {
					t.Errorf("reachable = %d, want the exact read's %d", gotAnswer.reachable, wantAnswer.reachable)
				}
				t.Logf("%s: candidates %d/%d, reachable %d/%d", candidates, got, want, gotAnswer.reachable, wantAnswer.reachable)
			})
		}
	}

	t.Run("a walked partition is read by its walk, its capped count and the exact read in its place alone", func(t *testing.T) {
		parameters := searchParameters{text: "unmatchedlexeme", limit: searchDefaultLimit, kinds: searchNoKind &^ 1, viewer: everyProjectViewer}
		arguments := presentMeaningArguments(t, ctx, fixture.database, parameters, fixture.embedder.vectors["wombat"], fixture.embedder.Identity())
		arguments[6] = 10 // $7, the depth each list is ranked to.
		statement := parameters.kinds.statements().meaningEvery
		explain := func(statement string) json.RawMessage {
			var raw []byte
			runSearchStatement(t, ctx, fixture.database, "explain (analyze, format json) "+statement, arguments, walkSettings,
				func(row pgx.CollectableRow) error { return row.Scan(&raw) })
			return explaintest.OnePlan(t, raw)
		}
		// check holds a plan to reading the walked projects' partitions in the issue arm's walk, in
		// the capped count of its completeness test (meaning_issue_walk_full) and in the exact read
		// of the walked projects in the walk's place (meaning_issue_walk_exact), and never in the
		// exact read of the projects the arm does not walk (meaning_issue_exact) or anywhere else.
		// This fixture's near-duplicate vectors end the walk short, so the exact read in its place
		// runs here; TestACompleteShortWalkReadsItsPartitionOnlyInItsCount holds the branch where
		// the walk is used.
		check := func(tb testing.TB, nodes []explaintest.Node) {
			owner := map[int]string{}
			for at, node := range nodes {
				if name, found := strings.CutPrefix(node.SubplanName, "CTE "); found && strings.HasPrefix(name, "meaning_issue_") {
					for _, child := range explaintest.Subtree(nodes, at) {
						owner[child] = name
					}
				}
			}
			walked := false
			for at, node := range nodes {
				switch name := owner[at]; {
				case name == "meaning_issue_walk":
					walked = walked || (walkTwinPartitionGraph.MatchString(node.Index) && node.Loops > 0)
				case !walkTwinPartition.MatchString(node.Relation) || node.Loops == 0:
				case name == "meaning_issue_walk_full", name == "meaning_issue_walk_exact":
				default:
					tb.Errorf("a walked project's partition was read outside its walk, its count and the exact read in its place, in %q: %s (%g loops)",
						name, node.String(), node.Loops)
				}
			}
			if !walked {
				tb.Errorf("the walked project's arm never walked its partition's graph")
			}
		}
		check(t, explaintest.Nodes(t, explain(statement)))
		// The control's exact read of the projects the arm does not walk reads the walked ones too.
		exactAt := strings.Index(statement, "meaning_issue_exact as materialized (")
		projects := regexp.MustCompile(`v\.project_key = any\(\$(\d+)::text\[\]\)`).FindStringSubmatchIndex(statement[max(exactAt, 0):])
		if exactAt < 0 || projects == nil {
			t.Fatalf("the statement holds no exact read of the issue arm's unwalked projects:\n%s", statement)
		}
		exact, _ := strconv.Atoi(statement[exactAt+projects[2] : exactAt+projects[3]])
		match := statement[exactAt+projects[0] : exactAt+projects[1]]
		readsWalked := statement[:exactAt+projects[0]] + "(" + match + " or v.project_key = any($" + strconv.Itoa(exact-1) + "::text[]))" + statement[exactAt+projects[1]:]
		control := explain(readsWalked)
		explaintest.RequireControlFails(t, "the issue arm's exact read", "the control",
			"an exact read of the unwalked projects from one that reads the walked ones too", control,
			func(tb testing.TB) { check(tb, explaintest.Nodes(t, control)) })
		answer := readStatementAnswer(t, ctx, fixture.database, statement, arguments, walkSettings)
		if answer.reachable != 10 {
			t.Errorf("walked reachable = %d, want 10", answer.reachable)
		}
	})

	t.Run("control: a walk that computes the full distance twice fails the cosine count", func(t *testing.T) {
		parameters := searchParameters{text: "unmatchedlexeme", limit: searchDefaultLimit, kinds: searchNoKind &^ 1, viewer: everyProjectViewer}
		arguments := presentMeaningArguments(t, ctx, fixture.database, parameters, fixture.embedder.vectors["wombat"], fixture.embedder.Identity())
		const distance = "v.embedding <=> $9::vector::halfvec(1536) as distance"
		statement := parameters.kinds.statements().meaningEvery
		if !strings.Contains(statement, distance) {
			t.Fatalf("the statement holds no walk distance %q", distance)
		}
		twice := strings.Replace(statement, distance,
			"(v.embedding <=> $9::vector::halfvec(1536)) + 0 * (v.embedding <=> $9::vector::halfvec(1536)) as distance", 1)
		var raw []byte
		runSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+twice, arguments, walkSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		plan := explaintest.OnePlan(t, raw)
		nodes := explaintest.Nodes(t, plan)
		explaintest.RequireControlFails(t, "the issue arm's walk", "the control",
			"a walk that computes the full distance once from one that computes it twice", plan,
			func(tb testing.TB) { countMeaningDistanceReads(tb, nodes) })
	})

	t.Run("an exact project read scores each window once", func(t *testing.T) {
		// A fixture of its own whose projects have no partition graph, so the reach reads every
		// project exactly (meaningVectorReachOf, exactWhenUnwalkable).
		exact := newSearchResultsFixture(t)
		exactPlanSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local statement_timeout = 0",
			"set local enable_indexscan = off", "set local enable_bitmapscan = off", "set local jit = off")
		parameters := searchParameters{text: "unmatchedlexeme", project: exact.projects[0], status: "todo",
			limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << 3), viewer: everyProjectViewer} // Ask windows only.
		arguments := presentMeaningArguments(t, ctx, exact.database, parameters,
			exact.embedder.vectors["quokka"], exact.embedder.Identity())
		statement := parameters.kinds.statements().meaningScoped
		var raw []byte
		runSearchStatement(t, ctx, exact.database, "explain (analyze, verbose, format json) "+statement, arguments, exactPlanSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		computingReads := countMeaningDistanceReads(t, nodes)
		if computingReads != 1 {
			t.Errorf("an exact project read executes %d vector-computing reads, want one", computingReads)
		}
		answer := readStatementAnswer(t, ctx, exact.database, statement, arguments, exactPlanSettings)
		if answer.reachable != 100 {
			t.Errorf("an exact project read reaches %d items, want 100", answer.reachable)
		}
	})
}

// Count the lowest executed projections: parent sorts and joins can print expressions their
// children already computed. A one-time gate with zero output rows evaluates no output expression.
// A walked row is ordered by its prefix's distance and scored by its full vector's, so a projection
// may compute each once (meaningVectorPrefixDistance); no projection may compute either twice.
func countMeaningDistanceReads(t testing.TB, nodes []explaintest.Node) int {
	t.Helper()
	cosines := func(node explaintest.Node) (full, prefix int) {
		for _, expression := range node.Output {
			all, ofPrefix := strings.Count(expression, "<=>"), strings.Count(expression, "embedding_prefix <=>")
			full, prefix = full+all-ofPrefix, prefix+ofPrefix
		}
		return full, prefix
	}
	reads := 0
	for at, node := range nodes {
		if node.Loops == 0 || node.Rows == 0 {
			continue
		}
		full, prefix := cosines(node)
		if full+prefix == 0 {
			continue
		}
		lowest := true
		for _, child := range nodes {
			if childFull, childPrefix := cosines(child); child.Parent == at && child.Loops > 0 && child.Rows > 0 && childFull+childPrefix > 0 {
				lowest = false
				break
			}
		}
		if lowest {
			reads++
			if full > 1 || prefix > 1 {
				t.Errorf("%s computes the full distance %d times and the prefix's %d times in one row projection, want each at most once: %s",
					node.String(), full, prefix, strings.Join(node.Output, ", "))
			}
		}
	}
	return reads
}
