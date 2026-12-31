//go:build testhooks

package search_test

import (
	"net/http"
	"regexp"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var searchRowsRead = regexp.MustCompile(`websearch_to_tsquery|from search_items s\b`)

// TestTheRouteSendsNoStatementOfTheOneListWithAListForEachKind records what the search route sends
// with DISPATCH_SEARCH_KEYWORD_LIST=kinds. Each statement that reads the search's words or its rows
// is one of the texts that the lists for each kind make of any set of kinds, so a change of such a text
// changes both sides here and leaves this test green.
//
// Control: with DISPATCH_SEARCH_KEYWORD_LIST=one each of the same searches sends a text that is none of
// them, but for the page of an issue's key, which is the same with both settings.
func TestTheRouteSendsNoStatementOfTheOneListWithAListForEachKind(t *testing.T) {
	t.Parallel()
	known := map[string]bool{core.SearchEngineReadingForTest: true}
	for kinds := core.SearchKinds(0); kinds < core.SearchNoKindForTest; kinds++ {
		read, keyword, meaning := core.SearchStatementTextsForTest(kinds, 0, false, false, kindLists)
		for _, text := range slices.Concat(read, keyword, meaning) {
			known[text] = true
		}
		known[core.SearchBM25AuthorCountForTest(core.SearchStatementsBm25CountForTest(core.SearchKindsStatementsForTest(kinds)))] = true
	}
	for _, lists := range []core.SearchKeywordListsForTest{kindLists, oneList} {
		recorder := &storetest.StatementRecorder{}
		options := serverOnLists(lists)
		options.Tracer, options.Embedder = recorder, &apitest.FakeEmbedder{}
		handler, database, _ := testserver.NewTestServer(t, options)
		issue := apitest.CreateInteractionIssue(t, handler, "ALPHA", "Aurora over the harbour", "")
		apitest.SearchComment(t, handler, issue.Key, "alice", "The aurora stands over the harbour in run 20260731.")
		apitest.DrainSearchItems(t, t.Context(), database)
		for _, query := range []string{
			"q=" + issue.Key + "&kind=issue", "q=" + issue.Key, "q=aurora", "q=aurora&kind=comment", "q=aurora&project=ALPHA", "q=aurora&project=ALPHA&kind=issue",
			"q=aurora&author=alice", "q=aurora&author=alice&kind=comment", "q=%22aurora+stands%22", "q=aurora+-ferry", "q=aurora+OR+ferry", "q=20260731", "q=%22aurora+ferry%22",
		} {
			for _, meaning := range []string{"", "&keywords_only=true"} {
				mark := len(recorder.Statements())
				if response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?"+query+meaning, "alice", "")); response.Code != http.StatusOK {
					t.Fatalf("%s%s: the search answered %d %s, want 200", query, meaning, response.Code, response.Body)
				}
				read, others := 0, []string{}
				for _, statement := range searchStatementsSince(recorder, mark) {
					switch {
					case known[statement]:
						read++
					case !searchRowsRead.MatchString(statement):
					default:
						others = append(others, statement[:min(len(statement), 300)])
					}
				}
				keyPage := query == "q="+issue.Key+"&kind=issue"
				switch {
				case (lists == kindLists || keyPage) && (read == 0 || len(others) > 0):
					t.Errorf("%s%s: a server with a list for each kind: %t, sent %d known texts and besides %q, want only known texts", query, meaning, lists == kindLists, read, others)
				case lists == oneList && !keyPage && len(others) == 0:
					t.Errorf("control: %s%s: a server with the one list sent only texts of the lists for each kind", query, meaning)
				}
			}
		}
	}
}

// TestTheOneListWaitsForTheFillOfTheStoredTerms searches a server that is set to the one list while
// the record of the fill of search_items_bm25_terms is not done, is missing, and is done. Only with a
// finished fill does the search read the one list, since its score of a long text rests on the stored
// terms, and only with search_items_unwritten, which the list reads. A process that saw both does not
// read the record again.
func TestTheOneListWaitsForTheFillOfTheStoredTerms(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, serverOnLists(oneList))
	apitest.CreateInteractionIssue(t, handler, "HOME", "Aurora over the harbour", "")
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, state := range []struct{ name, record, project, path string }{
		{"not done", `update search_items_bm25_terms_fill set done = false, completed_at = null`, "", "wide"},
		{"not done, one project", `update search_items_bm25_terms_fill set done = false, completed_at = null`, "HOME", "narrow"},
		{"no record", `delete from search_items_bm25_terms_fill`, "", "wide"},
		{"done, without search_items_unwritten", `do $$ begin
			insert into search_items_bm25_terms_fill (done, completed_at) values (true, now());
			alter table search_items_unwritten rename to search_items_unwritten_away;
		end $$`, "", "wide"},
		{"done, with search_items_unwritten", `alter table search_items_unwritten_away rename to search_items_unwritten`, "", pathOneWide},
		{"reopened after this process saw it done", `update search_items_bm25_terms_fill set done = false, completed_at = null`, "", pathOneWide},
	} {
		apitest.SeedExec(t, database, "the fill's record: "+state.name, state.record)
		core.FillRecordReadRereadAtForTest(&served.KeywordListReady).Store(0)
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=aurora&keywords_only=true&project="+state.project, "alice", "dispatch/1.4.0 (fill)"))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: the search answered %d %s, want 200", state.name, response.Code, response.Body)
		}
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", apitest.SearchIDOf(t, state.name, response))
		read := slices.IndexFunc(record.Steps, func(step core.SearchStepForTest) bool { return step.Name == core.SearchStepBM25ReadForTest })
		if read < 0 || record.Steps[read].Path != state.path {
			t.Errorf("%s: the record's steps are %+v, want %s on %s", state.name, record.Steps, core.SearchStepBM25ReadForTest, state.path)
		}
	}
}

// TestAServerWithoutTheIndexOverEveryKindReadsAsWithoutTheSetting asks which list a server that is set to
// the one list ranks. Without pg_textsearch, and while the index over every kind is missing, it is the
// list for each kind that DISPATCH_SEARCH_KEYWORD_LIST=kinds ranks.
func TestAServerWithoutTheIndexOverEveryKindReadsAsWithoutTheSetting(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, serverOnLists(oneList))
	for name, state := range map[string]struct {
		read store.SearchRead
		want core.SearchKeywordListsForTest
	}{
		"every index":              {store.SearchRead{}, oneList},
		"no pg_textsearch":         {store.SearchRead{Builtin: true}, kindLists},
		"no index over every kind": {store.SearchRead{Missing: missingSearchIndex(t, core.SearchBM25IndexForTest)}, kindLists},
		"no index of the comments": {store.SearchRead{Missing: missingSearchIndex(t, core.SearchBM25KindIndexForTest("comment"))}, oneList},
	} {
		if got := core.ServerSearchKeywordListsForTest(served.Server, t.Context(), state.read, core.SearchParametersForTest{}); got != state.want {
			t.Errorf("%s: the server ranks by the lists %d, want %d", name, got, state.want)
		}
	}
}
