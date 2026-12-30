//go:build testhooks

package search_test

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

func TestTextsNearerToEachOtherThanTheirCopiesTellAreInTheExactOrder(t *testing.T) {
	t.Parallel()
	const near, group, depth = 400, 40, 20
	random := rand.New(rand.NewPCG(7377, 1))
	unit := func(along []float32, cosine float64) []float32 {
		values, product, length := make([]float64, len(along)), 0.0, 0.0
		for at := range values {
			values[at] = random.NormFloat64()
			product += values[at] * float64(along[at])
		}
		for at := range values {
			values[at] -= product * float64(along[at])
			length += values[at] * values[at]
		}
		turned := make([]float32, len(along))
		for at := range turned {
			turned[at] = float32(cosine*float64(along[at]) + math.Sqrt(1-cosine*cosine)/math.Sqrt(length)*values[at])
		}
		return turned
	}
	nearCounts := cutReadsCounts
	nearCounts.documentWindows, nearCounts.commentWindows, nearCounts.messageWindows, nearCounts.askWindows = 1_400, 1_500, 950, 600
	for name, asked := range map[string]struct {
		query    []float32
		reorders bool
	}{
		"a query along one axis, whose texts' copies only tie":           {apitest.QueryVector(), false},
		"a query with every value set, whose texts' copies change order": {unit(apitest.QueryVector(), 0.1), true},
	} {
		t.Run(name, func(t *testing.T) {
			query := asked.query
			t.Parallel()
			built := newCutReadsCorpus(t, nearCounts, false)
			run := func(sql string, arguments ...any) {
				t.Helper()
				if _, err := built.database.Pool.Exec(t.Context(), sql, arguments...); err != nil {
					t.Fatal(err)
				}
			}
			vectors := make([]string, near)
			for at := range vectors {
				vectors[at] = embed.Literal(unit(query, 0.95-0.004*float64(at/group)-2e-7*float64(at%group)))
			}
			run(`update embeddings e set embedding = moved.embedding::vector
				from (select id, row_number() over (order by md5(id)) as place from embeddings where kind = 'issue' and project_key = $2) chosen
				join unnest($1::text[]) with ordinality moved(embedding, place) using (place)
				where e.kind = 'issue' and e.id = chosen.id`, vectors, built.project)
			copies, err := os.ReadFile("testdata/search-halves.sql")
			if err != nil {
				t.Fatal(err)
			}
			run(string(copies))

			statements := &apitest.StatementCounter{}
			handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: built.database, Tracer: statements,
				Embedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutQuery: query}}})
			sent := searchStatementSent(t, statements, handler,
				testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutQuery}, "kind": {"issue"}, "limit": {"50"}}.Encode(), built.cut), built.cut.String(),
				"statements of the page", func(sql string) bool { return strings.Contains(sql, "::json->'standing'") },
				func(answer displaymodel.SearchResponse) string {
					if answer.Degraded != "" || len(answer.Results) != 50 {
						return fmt.Sprintf("answered %d results, degraded %q, want 50", len(answer.Results), answer.Degraded)
					}
					return ""
				})
			arguments := slices.Clone(sent.Args)
			if arguments[6] != contracts.SearchKindDepth {
				t.Fatalf("the statement's seventh argument is %v, want the depth %d", arguments[6], contracts.SearchKindDepth)
			}
			arguments[6] = depth
			answers := func(sql string) []string {
				t.Helper()
				rows, err := built.database.Pool.Query(t.Context(), "select to_jsonb(answer)::text from ("+sql+") answer", arguments...)
				if err != nil {
					t.Fatal(err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatal(err)
				}
				return lines
			}
			const band = "n.distance + 0.00252"
			if strings.Count(sent.SQL, band) != 1 {
				t.Fatalf("the statement holds %q %d times, want once", band, strings.Count(sent.SQL, band))
			}
			copied, narrow := answers(sent.SQL), answers(strings.Replace(sent.SQL, band, "n.distance", 1))
			run(`create or replace function search_halves_ready() returns boolean language sql stable as 'select false'`)
			exact := answers(sent.SQL)
			if len(exact) == 0 || !slices.Equal(copied, exact) {
				t.Errorf("the search by the copies answers %d rows that are not the %d of the exact comparison", len(copied), len(exact))
			}
			if asked.reorders && slices.Equal(narrow, exact) {
				t.Error("the control, whose band is empty, answers as the exact comparison does: the texts lie too far apart to tell the two")
			}
		})
	}
}
