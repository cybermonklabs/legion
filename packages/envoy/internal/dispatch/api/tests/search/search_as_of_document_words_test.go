//go:build testhooks

package search_test

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const documentsOfTwoAuthors = `
	with document as (
		insert into artifacts (project_key, slug, name, kind, created_by, created_at)
		select $1, 'deck-' || n, 'deck-' || n || '.md', 'doc', jsonb_build_object('kind', 'user', 'id', case when n <= 3 then 'alice' else 'bob' end), $3
		from generate_series(1, $2::int) n returning id, slug
	)
	insert into artifact_versions (artifact_id, number, markdown, created_at)
	select document.id, 1, case when substr(document.slug, 6)::int <= 2 then 'The marlinspike locker lies aft. ' else 'A locker aft holds a marlinspike. ' end || words.of_each, $3
	from document cross join (select string_agg(md5(g::text), ' ') as of_each from generate_series(1, 40) g) words`

// TestASearchAtACutReadsTheRowsOfItsOwnWords: a search at a cut reads from document_words, by its index, one row for
// each of its words and each document that holds them. Where its answers must hold a phrase it reads the rows of the
// phrase's words first, and those of each of its words for the two documents that hold it alone. It reads no row of a
// document that its project, its author, its time or its status leaves out, and none for a search of excluded words
// alone. Another project holds as many documents of the same words, and none of them belongs to an issue.
func TestASearchAtACutReadsTheRowsOfItsOwnWords(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASRW", "Stow the rigging", "The stowage notes.")
	apitest.CreateTestProject(t, w.handler, "ASRD")
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	const documents = 300
	saved := cut.Time().Add(-10 * time.Minute)
	for _, project := range []string{"ASRD", "ASRW"} {
		apitest.SeedExec(t, w.database, "documents of two authors in "+project, documentsOfTwoAuthors, project, documents, saved)
	}
	storetest.MakeVersionWords(t, w.database)
	storeTheRowsOfEachDocument(t, w.database, func(string) {})
	if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	with := func(query url.Values, name, value string) url.Values {
		query.Set(name, value)
		return query
	}
	const twoWords, phrase = `marlinspike locker`, `"marlinspike locker" aft`
	for _, search := range []struct {
		name  string
		query url.Values
		scan  []string
		found int
		rows  float64
	}{
		{"for two words", apitest.Keywords(twoWords), *searchkit.SearchKeywordScanForTest, documents, 2 * documents},
		{"for two words by meaning", meaning(twoWords), *searchkit.SearchMeaningScanForTest, documents, 2 * documents},
		{"for a phrase and a word", apitest.Keywords(phrase), *searchkit.SearchKeywordScanForTest, 2, 2*documents + 3*2},
		{"for a phrase and a word by meaning", meaning(phrase), *searchkit.SearchMeaningScanForTest, 2, 2*documents + 3*2},
		{"of an author", with(apitest.Keywords(twoWords), "author", "alice"), *searchkit.SearchKeywordScanForTest, 3, 2 * 3},
		{"since a later time", with(apitest.Keywords(twoWords), "updated_since", saved.Add(time.Minute).Format(time.RFC3339)), *searchkit.SearchKeywordScanForTest, 0, 0},
		{"of a status", with(apitest.Keywords(twoWords), "status", "triage"), *searchkit.SearchKeywordScanForTest, 0, 0},
		{"for everything but a word", apitest.Keywords("-quiet"), *searchkit.SearchKeywordScanForTest, documents, 0},
	} {
		search.query.Set("project", "ASRD")
		sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+search.query.Encode(), cut), cut.String(), "statements that read the documents' words",
			func(sql string) bool { return strings.Contains(sql, searchkit.SearchAsOfPriceOfWordsForTest) },
			func(answer displaymodel.SearchResponse) string {
				if answer.Total != search.found {
					return fmt.Sprintf("finds %d items, want %d", answer.Total, search.found)
				}
				return ""
			})
		var rows float64
		for _, read := range explaintest.ScanReads(t, searchPlanAtTheCut(t, w.database, sent, search.scan, "analyze")) {
			if read.Relation != "document_words" || read.Node.Loops == 0 {
				continue
			}
			rows += read.RowsRead
			if read.Node.Type != "Index Only Scan" {
				t.Errorf("a search %s reads document_words by %s, want its index alone", search.name, read)
			}
		}
		if rows != search.rows {
			t.Errorf("a search %s reads %.0f rows of document_words, want %.0f", search.name, rows, search.rows)
		}
	}
}
