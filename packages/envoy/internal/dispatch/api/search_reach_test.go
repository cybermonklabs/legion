package api

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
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
		runSearchStatement(t, ctx, fixture.database, "explain (analyze, format json) "+statement, arguments, walkSettings,
			func(row pgx.CollectableRow) error { return row.Scan(&raw) })
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, raw)) {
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
					limit: searchDefaultLimit, kinds: searchNoKind &^ (1 << index)}
				vector := fixture.embedder.vectors[kind.word]
				arguments := searchMeaningQueryArguments(parameters, vector, fixture.embedder.Identity())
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
				// the removed page tail used. The candidate SQL itself is the production text.
				countArguments := append([]any{pgx.QueryExecModeSimpleProtocol}, arguments...)
				liveCount, mainCount := countQuery(live, candidates), countQuery(main, "meaning_"+kind.kind+"_candidates")
				indexName := searchMeaningArmIndexes[kind.kind]
				requireWalk(t, liveCount, countArguments, indexName)
				count := func(statement string, settings []string) int64 {
					var n int64
					runSearchStatement(t, ctx, fixture.database, statement, countArguments, settings,
						func(row pgx.CollectableRow) error { return row.Scan(&n) })
					return n
				}
				want := count(mainCount, exactSettings)
				if want < contracts.SearchKindDepth {
					t.Fatalf("exact control reaches only %d candidates", want)
				}
				got := count(liveCount, walkSettings)
				if got != want {
					t.Errorf("%s reaches %d candidates, want exact sort's %d", indexName, got, want)
				}
				wantAnswer := readStatementAnswer(t, ctx, fixture.database, main, arguments, exactSettings)
				gotAnswer := readStatementAnswer(t, ctx, fixture.database, live, arguments, walkSettings)
				if gotAnswer.reachable != wantAnswer.reachable {
					t.Errorf("reachable = %d, want exact sort's %d", gotAnswer.reachable, wantAnswer.reachable)
				}
				t.Logf("%s: candidates %d/%d, reachable %d/%d", indexName, got, want, gotAnswer.reachable, wantAnswer.reachable)
			})
		}
	}

	t.Run("full walk skips the exact read", func(t *testing.T) {
		parameters := searchParameters{text: "unmatchedlexeme", limit: searchDefaultLimit, kinds: searchNoKind &^ 1}
		arguments := searchMeaningQueryArguments(parameters, fixture.embedder.vectors["wombat"], fixture.embedder.Identity())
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

	t.Run("cross-project answered questions", func(t *testing.T) {
		if _, err := fixture.database.Pool.Exec(ctx,
			`update asks set kind = 'question', state = 'answered', answer = '{"text":"A settled answer."}'`); err != nil {
			t.Fatal(err)
		}
		arguments := []any{embed.Literal(fixture.embedder.vectors["quokka"]), "OTHER", fixture.embedder.Identity(), searchMeaningFloor, contracts.SearchKindDepth}
		requireWalk(t, relatedOtherProjectsSQL, arguments, "embeddings_cosine_ask_part")
		count := func(settings []string) int {
			n := 0
			runSearchStatement(t, ctx, fixture.database, relatedOtherProjectsSQL, arguments, settings,
				func(row pgx.CollectableRow) error { n++; return nil })
			return n
		}
		want, got := count(exactSettings), count(walkSettings)
		if want != contracts.SearchKindDepth || got != want {
			t.Errorf("cross-project leg reaches %d asks, want exact sort's %d (depth %d)", got, want, contracts.SearchKindDepth)
		}
		t.Logf("cross-project asks: %d/%d", got, want)
	})
}
