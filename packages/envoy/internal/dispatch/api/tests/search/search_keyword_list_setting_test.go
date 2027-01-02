//go:build testhooks

package search_test

import (
	"crypto/sha256"
	"encoding/hex"
	"math/bits"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAListForEachKindSendsTheStatementsItSentBeforeTheOneList holds every statement of a search
// with DISPATCH_SEARCH_KEYWORD_LIST=kinds to the hash of its text before the one list came: of every
// set of kinds, and with each index missing for every kind alone and for all of them. A change that
// means to alter one of those texts takes the hash that this test prints.
func TestAListForEachKindSendsTheStatementsItSentBeforeTheOneList(t *testing.T) {
	t.Parallel()
	missing := []store.SearchIndexSet{0}
	for at := range store.PresentSearchIndexes() {
		missing = append(missing, store.SearchIndexSet(1)<<at)
	}
	reads, keywordPages, meaningPages := sha256.New(), sha256.New(), sha256.New()
	engine := sha256.Sum256([]byte(searchkit.SearchEngineReadingForTest))
	sent := 0
	for kinds := searchkit.SearchKinds(0); kinds < searchkit.SearchNoKind; kinds++ {
		left := len(searchkit.SearchIndexedKinds) - bits.OnesCount64(uint64(kinds))
		for _, set := range missing {
			if set != 0 && left != 1 && left != len(searchkit.SearchIndexedKinds) {
				continue
			}
			for _, builtin := range []bool{false, true} {
				read, keyword, meaning := searchkit.SearchStatementTextsForTest(kinds, set, builtin, kindLists)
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
		{"reading of the search's words", hex.EncodeToString(engine[:]), "62f66402972ea1d70bc61ded485a316036fb3d95f292dc5b4b39b984a73dc096"},
		{"keyword reads and counts", hex.EncodeToString(reads.Sum(nil)), "449911621cf2493e427f85a39be0e658e70aafc4158ddb27a22b64ab98950f11"},
		{"keyword pages", hex.EncodeToString(keywordPages.Sum(nil)), "2e04f05d1345f1a387fb4c08d217307ab7c47da07880df42a7c809d7900c99a6"},
		{"meaning pages", hex.EncodeToString(meaningPages.Sum(nil)), "2205f7753d1d2bbed5e5e2f355cf115d140d98f4a4b3e89446c707245f6a797e"},
	} {
		if group.got != group.want {
			t.Errorf("the %s hash to %s, want %s", group.name, group.got, group.want)
		}
	}
	if sent == 0 {
		t.Error("no statement was hashed")
	}
}

var searchRowsRead = regexp.MustCompile(`websearch_to_tsquery|from search_items s\b`)

func meaningQueueItem(statement string) bool {
	for _, marker := range searchkit.MeaningItemMarkerForTest {
		if strings.HasPrefix(statement, "/* meaning "+marker+" ") {
			return true
		}
	}
	return false
}

// TestTheRouteSendsNoStatementOfTheOneListWithAListForEachKind records what the search route sends
// with DISPATCH_SEARCH_KEYWORD_LIST=kinds. Each statement that reads the search's words or its rows
// is a text of the lists for each kind, whose hashes the test above holds, or an item of the meaning
// queue, whose text no keyword list setting changes. A search by meaning sends such items.
//
// Control: with DISPATCH_SEARCH_KEYWORD_LIST=one each of the same searches sends a text that is none of
// them, but for the page of an issue's key, which is the same with both settings.
func TestTheRouteSendsNoStatementOfTheOneListWithAListForEachKind(t *testing.T) {
	t.Parallel()
	known := map[string]bool{searchkit.SearchEngineReadingForTest: true}
	for kinds := searchkit.SearchKinds(0); kinds < searchkit.SearchNoKind; kinds++ {
		read, keyword, meaning := searchkit.SearchStatementTextsForTest(kinds, 0, false, kindLists)
		for _, text := range slices.Concat(read, keyword, meaning) {
			known[text] = true
		}
		known[searchkit.SearchBM25AuthorCountForTest(searchkit.SearchStatementsBm25CountForTest(searchkit.SearchKindsStatementsForTest(kinds)))] = true
	}
	for _, lists := range []searchkit.SearchKeywordLists{kindLists, oneList} {
		queueItems := 0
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
				read, items, others := 0, 0, []string{}
				for _, statement := range searchStatementsSince(recorder, mark) {
					switch {
					case known[statement]:
						read++
					case !searchRowsRead.MatchString(statement):
					case meaningQueueItem(statement):
						items++
					default:
						others = append(others, statement[:min(len(statement), 300)])
					}
				}
				queueItems += items
				if meaning != "" && items > 0 {
					t.Errorf("%s%s: a search by keywords alone sent %d items of the meaning queue, want none", query, meaning, items)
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
		if queueItems == 0 {
			t.Errorf("control: a server with a list for each kind: %t: no search by meaning sent an item of the meaning queue", lists == kindLists)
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
		{"done, without search_items_unwritten", `insert into search_items_bm25_terms_fill (done, completed_at) values (true, now());
			alter table search_items_unwritten rename to search_items_unwritten_away`, "", "wide"},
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
		read := slices.IndexFunc(record.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepBM25ReadForTest })
		if read < 0 || record.Steps[read].Path != state.path {
			t.Errorf("%s: the record's steps are %+v, want %s on %s", state.name, record.Steps, searchkit.SearchStepBM25ReadForTest, state.path)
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
		want searchkit.SearchKeywordLists
	}{
		"every index":              {store.SearchRead{}, oneList},
		"no pg_textsearch":         {store.SearchRead{Builtin: true}, kindLists},
		"no index over every kind": {store.SearchRead{Missing: missingSearchIndex(t, searchkit.SearchBM25IndexForTest)}, kindLists},
		"no index of the comments": {store.SearchRead{Missing: missingSearchIndex(t, searchkit.SearchBM25KindIndexForTest("comment"))}, oneList},
	} {
		if got := searchkit.ServerSearchKeywordListsForTest(served.Server, t.Context(), state.read); got != state.want {
			t.Errorf("%s: the server ranks by the lists %d, want %d", name, got, state.want)
		}
	}
}
