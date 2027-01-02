//go:build testhooks

package search_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const deleteFileItemsSQL = `
do $$
declare
  reached uuid := '00000000-0000-0000-0000-000000000000';
  batch uuid[];
begin
  loop
    perform pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0);
    select array_agg(artifact_id order by artifact_id) into batch
      from (select artifact_id from file_text where artifact_id > reached order by artifact_id limit 10) next;
    exit when batch is null;
    delete from search_items where kind = 'document' and id = any(batch::text[]);
    reached := batch[cardinality(batch)];
    commit;
  end loop;
end $$`

// TestASearchWithFileSearchOffLeavesOutTheFilesOfTheSearchTable searches a table where more files
// than the total counts hold the words of a few other items, and rank above them. With
// DISPATCH_FILE_SEARCH at all, and at uploads, which sends the same statements, each search finds a
// file. At off it answers what it answers once the files' rows are deleted: the same hits, total and
// reach, in each form of a search, with each keyword list, read wide and narrow.
func TestASearchWithFileSearchOffLeavesOutTheFilesOfTheSearchTable(t *testing.T) {
	t.Parallel()
	const (
		files    = contracts.SearchTotalCap + 20
		liveMean = "one list, with the live mean"
	)
	first, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	apitest.CreateInteractionIssue(t, first, "HOME", "Host thread", "")
	apitest.CreateInteractionIssue(t, first, "SIDE", "Host thread", "")
	var rows []keywordRow
	for at := range 2 * len(keywordListKinds) {
		rows = append(rows, keywordRow{kind: keywordListKinds[at%len(keywordListKinds)], project: "HOME", at: keywordRowsEpoch, text: fmt.Sprintf("the garnet tidewater ledger 471147114711 r%d of a longer text about other things", at)})
	}
	seedKeywordRows(t, database, rows)
	apitest.SeedExec(t, database, "a document with a file's name", `update artifacts set name = 'upload-notes.md' where slug = 'doc-1' and project_key = 'HOME'`)
	apitest.SeedExec(t, database, "uploaded text files", `with made as (
		insert into artifacts (project_key, slug, name, kind, created_by)
		select 'HOME', 'upload-' || n, 'upload-' || n || '.log', 'file', '{"kind":"user","id":"alice"}' from generate_series(1, $1) n returning id)
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, '\x', 'text/plain', 0, '', '[]' from made`, files)
	apitest.SeedExec(t, database, "the files' text", `update file_text set state = 'text', text = 'garnet tidewater garnet tidewater 471147114711'`)
	apitest.SeedExec(t, database, "a file that references an issue", `insert into refs (from_kind, from_id, to_kind, to_id)
		select 'artifact', id::text, 'issue', 'HOME-1' from artifacts where slug = 'upload-1'`)
	apitest.DrainSearchItems(t, t.Context(), database)
	spillSearchIndexes(t, database)

	servers := map[string]http.Handler{"a list for each kind, by the table's size": first}
	for name, options := range map[string]apitest.SearchTestOptions{
		"a list for each kind, wide": {KeywordListWideRows: 1},
		"one list, wide":             {SearchOneKeywordList: true, KeywordListWideRows: 1},
		"one list, narrow":           {SearchOneKeywordList: true, KeywordListWideRows: 2 * files},
		liveMean:                     {SearchOneKeywordList: true, SearchLiveMean: true, KeywordListWideRows: 1},
	} {
		options.Embedder = &apitest.FakeEmbedder{}
		servers[name], _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, SearchTestOptions: options})
	}
	searches := map[string]string{
		"a word":                             "q=garnet&keywords_only=true",
		"a word in one project":              "q=garnet&keywords_only=true&project=HOME",
		"a word in two projects":             "q=garnet&keywords_only=true&project=HOME&project=SIDE",
		"quotes":                             "q=%22garnet+tidewater%22&keywords_only=true",
		"a word and quotes":                  "q=garnet+%22tidewater+garnet%22+OR+%22garnet+tidewater%22&keywords_only=true",
		"a number":                           "q=471147114711&keywords_only=true",
		"the name of a file":                 "q=upload&keywords_only=true",
		"documents alone":                    "q=garnet&keywords_only=true&kind=document",
		"documents and comments":             "q=garnet&keywords_only=true&kind=document&kind=comment",
		"one author's":                       "q=garnet&keywords_only=true&author=alice",
		"written between":                    "q=garnet&keywords_only=true&from=2001-01-01T00:00:00Z&to=2100-01-01T00:00:00Z",
		"words that no item holds together":  "q=garnet+basilisk&keywords_only=true",
		"by meaning and words":               "q=garnet+tidewater",
		"by meaning and words, in a project": "q=garnet+tidewater&project=HOME",
		"an issue's key alone":               "q=HOME-1",
	}
	type asked struct{ server, search string }
	type answer struct {
		hits             []string
		total, reachable int
		capped           bool
	}
	read := func(handler http.Handler, query string) (answer, error) {
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?limit=20&"+query, "alice", ""))
		if response.Code != http.StatusOK {
			return answer{}, fmt.Errorf("the search answered %d %s", response.Code, response.Body)
		}
		var page struct {
			Items            []displaymodel.SearchResult
			Total, Reachable int
			TotalCapped      bool `json:"total_capped"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			return answer{}, fmt.Errorf("read the answer: %w", err)
		}
		found := answer{total: page.Total, reachable: page.Reachable, capped: page.TotalCapped}
		for _, hit := range page.Items {
			name := ""
			if hit.Artifact != nil {
				name = hit.Artifact.Name
			}
			found.hits = append(found.hits, hit.Kind+" "+hit.ID+" "+hit.Href+" "+name)
		}
		slices.Sort(found.hits)
		return found, nil
	}
	ask := func(t *testing.T, value store.FileSearch, servers map[string]http.Handler) (answers map[asked]answer) {
		t.Helper()
		database.FileSearch = value
		answers = map[asked]answer{}
		var (
			answered sync.Mutex
			asking   sync.WaitGroup
			slots    = make(chan struct{}, 8)
			refused  bool
		)
		for server, handler := range servers {
			for search, query := range searches {
				slots <- struct{}{}
				asking.Go(func() {
					defer func() { <-slots }()
					found, err := read(handler, query)
					answered.Lock()
					defer answered.Unlock()
					if err != nil {
						t.Errorf("%s: %s: %v", server, search, err)
						refused = true
					}
					answers[asked{server, search}] = found
				})
			}
		}
		asking.Wait()
		if refused {
			t.FailNow()
		}
		return answers
	}
	isFile := func(hit string) bool {
		return strings.Contains(hit, "upload-") && !strings.Contains(hit, "upload-notes")
	}
	production := map[string]http.Handler{liveMean: servers[liveMean]}
	for _, on := range []struct {
		name    string
		value   store.FileSearch
		servers map[string]http.Handler
	}{{"uploads", store.FileSearchUploads, production}, {"all", store.FileSearchAll, servers}} {
		for of, found := range ask(t, on.value, on.servers) {
			if !slices.ContainsFunc(found.hits, isFile) {
				t.Errorf("at %s, %s: %s finds %d hits and no file among them: %q", on.name, of.server, of.search, found.total, found.hits)
			}
		}
	}
	off := ask(t, store.FileSearchOff, servers)
	operator, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect as an operator does: %v", err)
	}
	_, err = operator.Exec(t.Context(), deleteFileItemsSQL)
	if closed := operator.Close(t.Context()); err != nil || closed != nil {
		t.Fatalf("delete the files' rows: %v", errors.Join(err, closed))
	}
	var left, others int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where a.kind = 'file'), count(*) filter (where a.kind = 'doc')
		from search_items s join artifacts a on a.id::text = s.id where s.kind = 'document'`).Scan(&left, &others); err != nil {
		t.Fatal(err)
	}
	if left != 0 || others < 2 {
		t.Errorf("the statement leaves the rows of %d files and %d documents, want no file's and the documents'", left, others)
	}
	without := ask(t, store.FileSearchAll, production)
	for of, got := range off {
		want := without[asked{liveMean, of.search}]
		if len(want.hits) == 0 || slices.ContainsFunc(want.hits, isFile) {
			t.Errorf("with the files' rows deleted, %s finds %q, want hits that are no files", of.search, want.hits)
		}
		if !slices.Equal(got.hits, want.hits) || got.total != want.total || got.reachable != want.reachable || got.capped != want.capped {
			t.Errorf("at off, %s: %s finds %d of %d (capped %t) %q, want what it finds with the files' rows deleted, %d of %d (capped %t) %q",
				of.server, of.search, got.reachable, got.total, got.capped, got.hits, want.reachable, want.total, want.capped, want.hits)
		}
	}
}

// TestAStatementWithFileSearchOffIsTheUsualOneWithoutItsFiles: each statement of a search at
// DISPATCH_FILE_SEARCH=off is the one of the other values, less the clause that lets a file in. It
// takes each set of kinds with every index there, and each index missing for every kind and for
// documents, the kind that a file's row has.
func TestAStatementWithFileSearchOffIsTheUsualOneWithoutItsFiles(t *testing.T) {
	t.Parallel()
	changed := 0
	compare := func(kinds searchkit.SearchKinds, missing store.SearchIndexSet, rerank bool) {
		t.Helper()
		for _, lists := range []searchkit.SearchKeywordLists{kindLists, oneList} {
			for _, builtin := range []bool{false, true} {
				with, without := searchkit.SearchStatementTextsWithoutFilesForTest(kinds, missing, builtin, rerank, lists)
				for at, text := range with {
					want := strings.ReplaceAll(text, searchkit.SearchBM25FileOwnerTestForTest, "")
					if without[at] != want {
						t.Fatalf("statement %d of the kinds %b, the missing indexes %b, builtin %t, rerank %t, lists %v is at off\n%s\nwant\n%s", at, kinds, missing, builtin, rerank, lists, without[at], want)
					}
					if want != text {
						changed++
					}
				}
			}
		}
	}
	for kinds := searchkit.SearchKinds(0); kinds < searchkit.SearchNoKind; kinds++ {
		compare(kinds, 0, false)
	}
	compare(0, 0, true)
	documents := searchkit.SearchNoKind &^ (1 << slices.Index(searchkit.SearchIndexedKinds[:], "document"))
	for at := range store.PresentSearchIndexes() {
		compare(0, 1<<at, false)
		compare(documents, 1<<at, false)
	}
	if changed == 0 {
		t.Error("no statement has the clause that lets a file in")
	}
}
