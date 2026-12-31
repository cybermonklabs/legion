//go:build testhooks

package search_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAListForEachKindSendsTheStatementsItSentBeforeTheOneList holds every statement of a search
// with DISPATCH_SEARCH_KEYWORD_LIST=kinds, of every set of kinds and with each index missing, to
// the hash of its text before the one list came. A change that means to alter one of those texts
// takes the hash that this test prints.
func TestAListForEachKindSendsTheStatementsItSentBeforeTheOneList(t *testing.T) {
	t.Parallel()
	missing := []store.SearchIndexSet{0}
	for at := range store.PresentSearchIndexes() {
		missing = append(missing, store.SearchIndexSet(1)<<at)
	}
	reads, keywordPages, meaningPages := sha256.New(), sha256.New(), sha256.New()
	sent := 0
	for kinds := core.SearchKinds(0); kinds < core.SearchNoKindForTest; kinds++ {
		for _, set := range missing {
			for _, builtin := range []bool{false, true} {
				read, keyword, meaning := core.SearchStatementTextsForTest(kinds, set, builtin, true)
				for _, text := range read {
					reads.Write([]byte(text + "\x00"))
				}
				for _, text := range keyword {
					keywordPages.Write([]byte(text + "\x00"))
				}
				for _, text := range meaning {
					meaningPages.Write([]byte(text + "\x00"))
				}
				sent += len(read) + len(keyword) + len(meaning)
			}
		}
	}
	for _, group := range []struct{ name, got, want string }{
		{"keyword reads and counts", hex.EncodeToString(reads.Sum(nil)), "00bae9b49b92bb31d3c836126982dea1f036c0c4afc1f571bc2a9931e33c1da3"},
		{"keyword pages", hex.EncodeToString(keywordPages.Sum(nil)), "ac64057f7286ec87d4760942c7347978f1aaffd2858ff75d6ac1c3519cbc4eb4"},
		{"meaning pages", hex.EncodeToString(meaningPages.Sum(nil)), "ec0475c0e7b0e9269f7005ec00c9652cd505b54f026145c2839632b415a9ff10"},
	} {
		if group.got != group.want {
			t.Errorf("the %s hash to %s, want %s", group.name, group.got, group.want)
		}
	}
	if sent == 0 {
		t.Error("no statement was hashed")
	}
}

// TestTheOneListWaitsForTheFillOfTheStoredTerms searches a server that is set to the one list while
// the record of the fill of search_items_bm25_terms is not done, is missing, and is done. Only with a
// finished fill does the search read the one list, since its score of a long text rests on the stored
// terms, and only with search_items_unwritten, which the list reads. A process that saw both does not
// read the record again.
func TestTheOneListWaitsForTheFillOfTheStoredTerms(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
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
