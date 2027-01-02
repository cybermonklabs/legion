package search_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestCommonWordsProbe(t *testing.T) {
	for _, size := range []struct{ documents, share int }{{1500, 75}, {1500, 90}, {4000, 75}, {4000, 82}, {4000, 90}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			statements := &apitest.StatementCounter{}
			w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASWI", "Stow the rigging", "The stowage notes.")
			apitest.CreateTestProject(t, w.handler, "ASWO")
			cut := w.Cut(t)
			w.Fill(t, cut)
			apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
			apitest.SeedExec(t, w.database, "documents", documentsMostlyOfTheSameWords, "ASWO", size.documents, cut.Time().Add(-10*time.Minute), size.share)
			apitest.SeedExec(t, w.database, "the words of those documents", `
		with made as (
		  update artifact_versions set search = document_version_words(markdown)
		   where search is null and mime is null returning artifact_id, number, search)
		update document_search d set search = made.search from made where d.artifact_id = made.artifact_id and d.number = made.number`)
			if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
				t.Fatal(err)
			}
			waysToDocuments := func(statement explaintest.Statement) []string {
				t.Helper()
				var ways []string
				for _, scan := range explaintest.ScanReads(t, searchPlanAtTheCut(t, w.database, statement, nil, "costs off")) {
					if scan.Relation == "document_search" && (scan.Node.Index != "" || strings.Contains(scan.Node.Filter+scan.Node.RecheckCond, "@@")) {
						ways = append(ways, scan.Node.String())
					}
				}
				return ways
			}
			for _, project := range []string{"", "ASWO"} {
				query := meaning(`"locker holds"`)
				query.Set("project", project)
				sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut), cut.String(), "statements that read the documents' words",
					func(sql string) bool { return strings.Contains(sql, searchkit.SearchAsOfPriceOfWordsForTest) },
					func(answer displaymodel.SearchResponse) string {
						if len(answer.Results) == 0 {
							return "finds nothing"
						}
						return ""
					})
				const cheap = `
           and (case when v.number < 0 then to_tsvector('english', v.number::text)::text else '' end) is not null`
				for name, price := range map[string]string{"none": "", "old": cheap, "new": searchkit.SearchAsOfPriceOfWordsForTest} {
					priced := sent
					priced.SQL = strings.ReplaceAll(sent.SQL, searchkit.SearchAsOfPriceOfWordsForTest, price)
					t.Errorf("PROBE %v project %q price %s: %q", size, project, name, waysToDocuments(priced))
				}
			}
		})
	}
}
