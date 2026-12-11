package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A normal plan on this small corpus can sort exactly and never exercise the per-kind
// HNSW index. Force its walk over the fixture's near-duplicate vectors, and compare each
// candidate set with the exact sort the issue, ask and message arms used before those indexes.
// Counting candidates also catches a window arm that still reaches 100 items but loses most
// of the 1,000 windows from which it chooses them.
func TestPerKindMeaningWalksKeepExactSortReach(t *testing.T) {
	t.Parallel()
	fixture := newSearchResultsFixture(t)
	ctx := context.Background()
	// The shared index can win on a tiny limit even with sorting disabled. Remove it only
	// from this disposable database, so the executed walk must use its own kind's index.
	if _, err := fixture.database.Pool.Exec(ctx, "drop index embeddings_cosine"); err != nil {
		t.Fatal(err)
	}
	walkSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound), searchPlanSettings...)
	walkSettings = append(walkSettings, "set local jit = off", searchGenericPlanSetting)
	exactSettings := append(searchScanSettings(searchMeaningScan, searchStatementBound),
		"set local enable_indexscan = off", "set local enable_bitmapscan = off", "set local jit = off")
	requireWalk := func(t *testing.T, statement string, arguments []any, indexName string) {
		t.Helper()
		var raw []byte
		runSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+statement, arguments, walkSettings,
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
				parameters := searchParameters{text: "unmatchedlexeme", project: shape.project, status: shape.status,
					limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << index), viewer: everyProjectViewer}
				vector := fixture.embedder.vectors[kind.word]
				arguments := searchMeaningQueryArguments(ctx, parameters, vector, fixture.embedder.Identity())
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
				countQuery := func(statement, source string) string {
					before, _, found := strings.Cut(statement, "kinds as (select * from (")
					if !found {
						t.Fatal("statement has no kinds CTE")
					}
					// Keep the page's parameters typed even though this probe reads only candidates.
					return before + `reach_bound_parameters as (
  select $1::text, $2::text, $3::bigint, $4::text, $5::text, $6::bigint,
         $7::bigint, $8::int, $9::vector, $10::double precision, $11::text,
         $12::text, $13::text, $14::text[], $15::text, $16::text, $17::timestamptz, $18::jsonb
)
select count(*) from ` + source
				}
				// Simple protocol substitutes all parameters before planning, including ones only
				// the removed page tail used; neither side takes the snippet-origin flag and cut,
				// which that tail alone reads. The candidate SQL itself is the production text. It
				// sends a []byte as bytea, so the viewer, jsonb, goes as its text; main's statement
				// binds no viewer (withoutViewer).
				liveArguments := append([]any{pgx.QueryExecModeSimpleProtocol}, searchArgumentsWithoutOrigins(arguments)...)
				liveArguments[len(liveArguments)-1] = string(liveArguments[len(liveArguments)-1].([]byte))
				mainArguments := append([]any{pgx.QueryExecModeSimpleProtocol}, withoutViewer(searchArgumentsWithoutOrigins(arguments))...)
				liveCount, mainCount := countQuery(live, candidates), countQuery(main, "meaning_"+kind.kind+"_candidates")
				indexName := searchMeaningArmIndexes[kind.kind]
				requireWalk(t, liveCount, liveArguments, indexName)
				count := func(statement string, countArguments []any, settings []string) int64 {
					var n int64
					runSearchStatement(t, ctx, fixture.database, statement, countArguments, settings,
						func(row pgx.CollectableRow) error { return row.Scan(&n) })
					return n
				}
				want := count(mainCount, mainArguments, exactSettings)
				if want < contracts.SearchKindDepth {
					t.Fatalf("exact control reaches only %d candidates", want)
				}
				got := count(liveCount, liveArguments, walkSettings)
				if got != want {
					t.Errorf("%s reaches %d candidates, want exact sort's %d", indexName, got, want)
				}
				wantAnswer := readStatementAnswer(t, ctx, fixture.database, main, withoutViewer(searchArgumentsWithoutOrigins(arguments)), exactSettings)
				gotAnswer := readStatementAnswer(t, ctx, fixture.database, live, arguments, walkSettings)
				if gotAnswer.reachable != wantAnswer.reachable {
					t.Errorf("reachable = %d, want exact sort's %d", gotAnswer.reachable, wantAnswer.reachable)
				}
				t.Logf("%s: candidates %d/%d, reachable %d/%d", indexName, got, want, gotAnswer.reachable, wantAnswer.reachable)
			})
		}
	}

	t.Run("full walk skips the exact read", func(t *testing.T) {
		// Every vector of the fixture carries its project, which the label trigger writes on
		// each insert (20261110064913), as the done of a finished fill records: the issue arm
		// reads unlabelled vectors beside a full walk only while the fill has not recorded itself
		// done (searchMeaningIssueArm), and a fixture's database never runs the fill.
		recordEmbeddingProjectKeyFill(t, fixture.database, true)
		parameters := searchParameters{text: "unmatchedlexeme", limit: searchDefaultLimit, kinds: searchNoKind &^ 1, viewer: everyProjectViewer}
		arguments := searchMeaningQueryArguments(ctx, parameters, fixture.embedder.vectors["wombat"], fixture.embedder.Identity())
		arguments[6] = 10 // Below this graph's short walk, so the candidate walk is full.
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
			limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << 3), viewer: everyProjectViewer} // Ask windows only.
		arguments := searchMeaningQueryArguments(ctx, parameters, fixture.embedder.vectors["quokka"], fixture.embedder.Identity())
		statement := parameters.kinds.statements().meaningScoped
		var raw []byte
		runSearchStatement(t, ctx, fixture.database, "explain (analyze, verbose, format json) "+statement, arguments, exactSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
		computingReads := countMeaningDistanceReads(t, nodes)
		if computingReads != 1 {
			t.Errorf("naturally small exact scope executes %d vector-computing reads, want one", computingReads)
		}
		answer := readStatementAnswer(t, ctx, fixture.database, statement, arguments, exactSettings)
		if answer.reachable != 100 {
			t.Errorf("short exact scope reaches %d items, want 100", answer.reachable)
		}
	})
}

// Count the lowest executed projections: parent sorts and joins can print expressions their
// children already computed. A one-time gate with zero output rows evaluates no output expression.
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
