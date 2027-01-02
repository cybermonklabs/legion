//go:build testhooks

package search_test

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func takeEveryVersionsWordsOut(t *testing.T, database *store.Store) {
	t.Helper()
	storetest.PastTheTriggers(t, database, "write past the triggers", `update artifact_versions set search = null`, `update document_search set search = null`)
}

func storeTheRowsOfEachDocument(t *testing.T, database *store.Store, stored func(document string)) {
	t.Helper()
	for _, first := range []bool{false, true} {
		for {
			documents, err := database.DocumentsWithoutWordRows(t.Context(), first)
			if err != nil {
				t.Fatalf("DocumentsWithoutWordRows: %v", err)
			}
			if len(documents) == 0 {
				break
			}
			for _, document := range documents {
				if done, err := database.StoreDocumentWords(t.Context(), document); err != nil || !done {
					t.Fatalf("store the words of document %s in rows: %t, %v", document.ArtifactID, done, err)
				}
				stored(document.ArtifactID)
			}
		}
	}
}

func TestASearchAtACutAnswersTheSameWhereVersionsStandWithoutTheirWords(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASMW", "Stow the marlinspike", "The marlinspike notes.")
	upload := func(name, text string) string {
		t.Helper()
		return apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, name, text).ID
	}
	stands := upload("stands.md", "# Stands\n\nThe marlinspike lies aft, and the marlinspike is sharp.\n")
	changed := upload("changed.md", "# Changed\n\nThe marlinspike lies forward.\n")
	upload("kept.md", "# Kept\n\nThe sextant lies aft.\n")
	const keptText = "# Kept\n\nA marlinspike lies below, beside a second marlinspike and a third marlinspike.\n"
	kept := upload("kept.md", keptText)
	both := upload("both.md", "# Both\n\nA marlinspike hangs on the belaying pin.\n")
	apart := upload("apart.md", "# Apart\n\nMarlinspike the anchor, then marlinspike marlinspike. The pin lies beside the belaying rail.\n")
	hyphen := upload("hyphen.md", "# Hyphen\n\nThe marlinspike waits for an e2e-test.\n")
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	upload("changed.md", "# Changed\n\nThe belaying pin lies forward.\n")
	const keptNow = "# Kept\n\nThe belaying pin lies below.\n"
	upload("kept.md", keptNow)
	later := upload("later.md", "# Later\n\nThe marlinspike came later.\n")
	w.Fill(t, cut)
	storetest.MakeVersionWords(t, w.database)

	var keptVersion string
	if err := w.database.Pool.QueryRow(t.Context(), `select id::text from artifact_versions where artifact_id = $1 and number = 2`, kept).Scan(&keptVersion); err != nil {
		t.Fatalf("read the version at the cut: %v", err)
	}
	sum := sha256.Sum256([]byte(keptText))
	apitest.SeedExec(t, w.database, "keep the version at the cut as a difference", versions.DemoteStatement,
		keptVersion, 3, string(versions.Encode(keptNow, keptText)), sum[:], len(keptText))

	with := func(query url.Values, name, value string) url.Values {
		query.Set(name, value)
		return query
	}
	searches := map[string]url.Values{
		"a word":                            apitest.Keywords("marlinspike"),
		"a word by meaning":                 meaning("marlinspike"),
		"a word in the project":             with(apitest.Keywords("marlinspike"), "project", "ASMW"),
		"a phrase":                          apitest.Keywords(`"marlinspike lies"`),
		"a phrase in the project":           with(apitest.Keywords(`"marlinspike lies"`), "project", "ASMW"),
		"a word and one to leave out":       apitest.Keywords("marlinspike -forward"),
		"only a word to leave out":          apitest.Keywords("the -sextant"),
		"a word under a status":             with(apitest.Keywords("marlinspike"), "status", "triage"),
		"a word under another status":       with(apitest.Keywords("marlinspike"), "status", "icebox"),
		"a word of an author":               with(apitest.Keywords("marlinspike"), "author", "bob"),
		"a word of their author":            with(apitest.Keywords("marlinspike"), "author", "alice"),
		"a word that came later":            apitest.Keywords("belaying"),
		"a word since after the cut":        with(apitest.Keywords("marlinspike"), "updated_since", cut.Time().AddDate(0, 0, 1).Format(time.RFC3339)),
		"a word since before the cut":       with(apitest.Keywords("marlinspike"), "updated_since", cut.Time().AddDate(0, 0, -1).Format(time.RFC3339)),
		"a word of documents alone":         with(apitest.Keywords("marlinspike"), "kind", "document"),
		"a word of a version replaced":      apitest.Keywords("sextant"),
		"a word and a mark":                 apitest.Keywords("marlinspike:*"),
		"a word's beginning":                apitest.Keywords("marlinsp:*"),
		"a word and a phrase to leave out":  apitest.Keywords(`marlinspike -"belaying pin"`),
		"a word and a hyphen to leave out":  apitest.Keywords("marlinspike -e2e-test"),
		"a word or one to leave out":        apitest.Keywords("sextant OR -marlinspike"),
		"a word to leave out alone":         apitest.Keywords("-marlinspike"),
		"a phrase around a word not stored": apitest.Keywords(`"marlinspike the anchor"`),
		"a phrase of one word two times":    apitest.Keywords(`"marlinspike marlinspike"`),
		"a word and a phrase":               apitest.Keywords(`marlinspike "lies aft"`),
		"two phrases":                       apitest.Keywords(`"marlinspike lies" "lies aft"`),
		"a phrase and one to leave out":     apitest.Keywords(`"marlinspike lies" -"lies forward"`),
		"a phrase or a word":                apitest.Keywords(`"marlinspike lies" OR anchor`),
		"a word and a hyphen":               apitest.Keywords("marlinspike e2e-test"),
	}
	names := slices.Sorted(maps.Keys(searches))
	targets := map[string]string{}
	for _, name := range names {
		targets[name] = testserver.WithAsOf(t, "/api/v1/search/results?"+searches[name].Encode(), cut)
	}
	// Two at a time stay within the connections of one test, as in
	// TestAMoveOfAProjectsVectorsShowsOnlyToItsReaders. Only one of these searches asks for meaning, so
	// none finds the server's places for that taken.
	const searchesAtOnce = 2
	answers := func(asked []string) map[string]any {
		t.Helper()
		responses := make([]*httptest.ResponseRecorder, len(asked))
		var searching sync.WaitGroup
		for first := range searchesAtOnce {
			searching.Go(func() {
				for index := first; index < len(asked); index += searchesAtOnce {
					responses[index] = apitest.DispatchRequest(t, w.handler, http.MethodGet, targets[asked[index]], nil, "alice")
				}
			})
		}
		searching.Wait()
		found := map[string]any{}
		for index, name := range asked {
			found[name] = answerAtCut(t, targets[name], cut, responses[index]).raw["results"]
		}
		return found
	}
	documents := func(when string) []string {
		t.Helper()
		var found []string
		answer := w.searchAt(t, apitest.Keywords("marlinspike"), cut)
		for _, id := range []string{stands, changed, kept, w.spec, both, apart, hyphen, later} {
			if answer.hit("document", id) != nil {
				found = append(found, id)
			}
		}
		return found
	}
	withoutLinks := func(found any) []map[string]any {
		var items []map[string]any
		for _, item := range found.([]any) {
			item := maps.Clone(item.(map[string]any))
			delete(item, "href")
			items = append(items, item)
		}
		return items
	}
	before, all := answers(names), []string{stands, changed, kept, w.spec, both, apart, hyphen}
	if found := documents("with every word stored"); !slices.Equal(found, all) {
		t.Fatalf("with every word stored, the search at the cut finds the documents %v, want %v", found, all)
	}
	if !reflect.DeepEqual(withoutLinks(before["a word and a mark"]), withoutLinks(before["a word"])) || len(before["a word's beginning"].([]any)) != 0 {
		t.Fatalf("the search at the cut for marlinspike:* answers\n%v\nand for marlinsp:*\n%v\nwant the answers of marlinspike, and none, because a search matches whole words", before["a word and a mark"], before["a word's beginning"])
	}
	for name, want := range map[string]int{"a word and a phrase to leave out": 7, "a word and a hyphen to leave out": 7, "a phrase around a word not stored": 1, "a phrase of one word two times": 1,
		"a word and a phrase": 1, "two phrases": 1, "a phrase and one to leave out": 2, "a phrase or a word": 4, "a word and a hyphen": 1} {
		if found := before[name].([]any); len(found) != want {
			t.Fatalf("the search at the cut for %s answers %d items, want %d:\n%v", name, len(found), want, found)
		}
	}
	requireSame := func(when string, asked []string) {
		t.Helper()
		for name, now := range answers(asked) {
			if !reflect.DeepEqual(now, before[name]) {
				t.Errorf("%s, the search at the cut for %s answers\n%v\nwant, as with every word stored,\n%v", when, name, now, before[name])
			}
		}
	}
	takeEveryVersionsWordsOut(t, w.database)
	requireSame("where no version has its words", names)
	few, waiting, made := []string{"a word", "a phrase"}, apitest.CountRows(t, w.database, versionsWithoutWords), int64(0)
	for {
		filled, err := w.database.FillVersionWords(t.Context())
		if err != nil {
			t.Fatalf("FillVersionWords: %v", err)
		}
		if filled.ID == "" {
			break
		}
		asked := few
		if made++; made == waiting/2 {
			asked = names
		}
		requireSame("once version "+filled.ID+" has its words again", asked)
	}
	requireSame("where every version has its words again", names)
	inRows := 0
	storeTheRowsOfEachDocument(t, w.database, func(document string) {
		asked := few
		if inRows++; inRows == len(all)/2 {
			asked = names
		}
		requireSame("once document "+document+" has its words in rows", asked)
	})
	requireSame("where every document has its words in rows", names)
	storetest.PastTheTriggers(t, w.database, "write past the triggers", `update document_search set search = strip(search)`)
	for _, name := range names {
		if now := w.searchAt(t, searches[name], cut).raw["results"]; !reflect.DeepEqual(now, before[name]) {
			t.Errorf("with the words of the newest versions in rows alone, the search at the cut for %s answers\n%v\nwant\n%v", name, now, before[name])
		}
	}

	takeEveryVersionsWordsOut(t, w.database)
	storetest.PastTheTriggers(t, w.database, "write past the triggers", `delete from document_words`, `update document_search set words_no = null, words_version = null`)
	apitest.SeedExec(t, w.database, "make no words", `create or replace function public.document_version_words(p_text text) returns tsvector
		language sql immutable strict as 'select ''''::tsvector'`)
	if found := documents("without words"); len(found) != 0 {
		t.Errorf("where no words can be made, the search at the cut still finds the documents %v, so it does not rest on them", found)
	}
}

func TestASearchAtACutReadsTheNewTextOfADocumentWhoseWordsAreNotMadeYet(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASNW", "Stow the marlinspike", "The stowage notes.")
	upload := func(text string) string {
		t.Helper()
		return apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "locker.md", text).ID
	}
	document := upload("# Locker\n\nThe marlinspike lies aft.\n")
	storetest.MakeVersionWords(t, w.database)
	storeTheRowsOfEachDocument(t, w.database, func(string) {})
	upload("# Locker\n\nThe sextant lies forward.\n")
	cut := w.Cut(t)
	w.Fill(t, cut)
	if without := apitest.CountRows(t, w.database, versionsWithoutWords); without != 1 {
		t.Fatalf("after the save, %d versions stand without their words, want the saved one", without)
	}
	requireNewText := func(when string) {
		t.Helper()
		for word, want := range map[string]bool{"sextant": true, "marlinspike": false} {
			if found := w.searchAt(t, apitest.Keywords(word), cut).hit("document", document) != nil; found != want {
				t.Errorf("%s, a search for %s finds the document: %t, want %t", when, word, found, want)
			}
		}
	}
	requireNewText("between the save and the builder")
	storetest.MakeVersionWords(t, w.database)
	requireNewText("with the new words and the rows of the version before")
	storeTheRowsOfEachDocument(t, w.database, func(string) {})
	requireNewText("with the rows of the new version")
}

func TestASearchAtACutMakesNoWordsOfATextItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	takeEveryVersionsWordsOut(t, f.Database)
	apitest.SeedExec(t, f.Database, "refuse to make the words of a text of VAULT", `
		create or replace function public.document_version_words(p_text text) returns tsvector
		language plpgsql immutable strict security definer as $$
		begin
		  if exists (select from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id
		              where a.project_key = 'VAULT' and v.markdown = p_text
		                and not exists (select from public.artifact_versions o join public.artifacts b on b.id = o.artifact_id
		                                 where b.project_key = 'OPEN' and o.markdown = p_text)) then
		    raise exception 'the words of a text of VAULT are made';
		  end if;
		  return public.search_vector('', public.search_document_text(p_text));
		end $$`)
	storetest.PastTheTriggers(t, f.Database, "write past the triggers", `update artifact_versions v set markdown = v.markdown || ' Of the vault.'
		from artifacts a where a.id = v.artifact_id and a.project_key = 'VAULT'`)
	for _, suffix := range []string{"", "&keywords_only=true", "&project=VAULT&keywords_only=true", "&project=OPEN&keywords_only=true"} {
		target := testserver.WithAsOf(t, "/api/v1/search/results?q="+url.QueryEscape(apitest.ProjectAccessWord)+suffix, f.Cut)
		found := f.Search(t, target, "bob")
		if suffix != "&project=VAULT&keywords_only=true" && !slices.Contains(found.Hits, f.Items["OPEN"][1]) {
			t.Errorf("bob reads %v at %s, want OPEN's %s, whose words the search makes", found.Hits, target, f.Items["OPEN"][1])
		}
		for _, item := range f.Items["VAULT"] {
			if slices.Contains(found.Hits, item) {
				t.Errorf("bob reads VAULT's %s at %s", item, target)
			}
		}
	}
	target := testserver.WithAsOf(t, "/api/v1/search/results?keywords_only=true&q="+url.QueryEscape(apitest.ProjectAccessWord), f.Cut)
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice"); response.Code == http.StatusOK {
		t.Errorf("alice, who may read VAULT, gets an answer at %s, so the search does not make the words that the test refuses: %s", target, response.Body.String())
	}
}

// TestASearchAtACutReadsNoRowsOfAProjectItsReaderMayNotSee: the rows of a hidden project's words are no list of words
// here, so a statement that reads one of them fails, whatever it would answer.
func TestASearchAtACutReadsNoRowsOfAProjectItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	storetest.MakeVersionWords(t, f.Database)
	storeTheRowsOfEachDocument(t, f.Database, func(string) {})
	apitest.SeedExec(t, f.Database, "rows of VAULT that make no list", `update document_words w set places = 'nowhere'
		from document_search d join artifacts a on a.id = d.artifact_id where d.words_no = w.no and a.project_key = 'VAULT'`)
	for _, suffix := range []string{"", "&keywords_only=true", "&project=OPEN&keywords_only=true"} {
		target := testserver.WithAsOf(t, "/api/v1/search/results?q="+url.QueryEscape(apitest.ProjectAccessWord)+suffix, f.Cut)
		if found := f.Search(t, target, "bob"); !slices.Contains(found.Hits, f.Items["OPEN"][1]) || found.Degraded != "" {
			t.Errorf("bob reads %v, degraded %q, at %s, want OPEN's %s and no failure", found.Hits, found.Degraded, target, f.Items["OPEN"][1])
		}
	}
	target := testserver.WithAsOf(t, "/api/v1/search/results?keywords_only=true&q="+url.QueryEscape(apitest.ProjectAccessWord), f.Cut)
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice"); response.Code == http.StatusOK {
		t.Errorf("alice, who may read VAULT, gets an answer at %s, so the search does not read the rows that the test broke: %s", target, response.Body.String())
	}
}

// TestASearchAtACutReadsTheVersionsWithoutWordsByTheirIndexAlone: PostgreSQL has no statistics of two columns together, so
// it expects a fifth of these versions to stand without their words, where three do, and without a price for each row it
// reads the whole table for them. The two ways cost nearly the same in such a table, so the statement without the price is
// read with pages apart at twice their cost, and then takes the table by far. With workers that cost nothing, the three are
// still read without them, and each other step keeps the workers that it has without that price.
func TestASearchAtACutReadsTheVersionsWithoutWordsByTheirIndexAlone(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASWI", "Stow the marlinspike", "The stowage notes.")
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "many.md", "The marlinspike lies aft.\n").ID
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	storetest.MakeVersionWords(t, w.database)
	const stored, bytes = 20_000, 1250
	storetest.PastTheTriggers(t, w.database, "write many versions, three of them without words", fmt.Sprintf(`
		with file as (
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
			values ('%s', 'ASWI', 'image-png', 'image.png', 'image', '{"kind":"user","id":"alice"}', now() - interval '1 day') returning id
		)
		insert into artifact_versions (artifact_id, number, content, mime, size, authors, created_at)
		select file.id, n, convert_to(rpad('', %d, 'x'), 'UTF8'), 'image/png', %d, '[]', now() - n * interval '1 second'
		  from file cross join generate_series(1, %d) n order by md5(n::text)`, w.issue, bytes, bytes, stored*3/10), fmt.Sprintf(`
		insert into artifact_versions (artifact_id, number, markdown, search, size, authors, created_at)
		select '%s', n, rpad('The marlinspike lies aft.', %d, ' .'), to_tsvector('english', 'The marlinspike lies aft.'), %d, '[]', now() - n * interval '1 second'
		  from generate_series(2, %d) n order by md5(n::text)`, document, bytes, bytes, stored*7/10),
		fmt.Sprintf(`update artifact_versions set search = null where artifact_id = '%s' and number in (30, 20, 10)`, document))
	if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	const byTheIndexAlone = "Bitmap Heap Scan on artifact_versions, Bitmap Index Scan using artifact_versions_without_words"
	dearPages := []string{"set local random_page_cost = 8"}
	freeWorkers := []string{"set local max_parallel_workers_per_gather = 2", "set local parallel_setup_cost = 0", "set local parallel_tuple_cost = 0",
		"set local min_parallel_table_scan_size = 0", "set local min_parallel_index_scan_size = 0"}
	read := func(statement explaintest.Statement, settings []string) (waiting string, byWorkers []string, outline string) {
		t.Helper()
		plan := searchPlanAtTheCut(t, w.database, statement, append(slices.Clone(*searchkit.SearchKeywordScanForTest), settings...), "costs off")
		tree := apitest.NewSearchPlanTree(t, plan)
		var ways []string
		for at, node := range tree.Nodes {
			if node.Relation == "" {
				continue
			}
			shared := tree.Above(at, func(above int) bool { return strings.HasPrefix(tree.Nodes[above].Type, "Gather") })
			if node.Relation != "artifact_versions" || !strings.Contains(node.Filter+node.RecheckCond, "search IS NULL") {
				if shared {
					byWorkers = append(byWorkers, node.String())
				}
				continue
			}
			for _, part := range explaintest.Subtree(tree.Nodes, at) {
				if scan := tree.Nodes[part]; scan.Relation != "" || scan.Index != "" {
					ways = append(ways, scan.String())
				}
			}
			if shared {
				ways = append(ways, "by workers")
			}
		}
		return strings.Join(ways, ", "), byWorkers, explaintest.Outline(t, plan)
	}
	workersSeen := false
	for name, query := range map[string]url.Values{"by words": apitest.Keywords("marlinspike"), "by meaning": meaning("marlinspike")} {
		sent := searchStatementSent(t, statements, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut), cut.String(), "statements that read the documents' words",
			func(sql string) bool { return strings.Contains(sql, searchkit.SearchAsOfPriceOfWordsForTest) },
			func(answer displaymodel.SearchResponse) string {
				if len(answer.Results) == 0 {
					return "finds nothing"
				}
				return ""
			})
		price := searchkit.SearchAsOfPriceOfRowForTest("x.number")
		if count := strings.Count(sent.SQL, price); count != 1 {
			t.Fatalf("the statement of a search %s names the price of a version without words %d times, want once", name, count)
		}
		unpriced := sent
		unpriced.SQL = strings.Replace(sent.SQL, price, "", 1)
		for costs, settings := range map[string][]string{"at PostgreSQL's own costs": nil, "with pages apart at twice their cost": dearPages, "with workers that cost nothing": freeWorkers} {
			if waiting, _, outline := read(sent, settings); waiting != byTheIndexAlone {
				t.Errorf("a search %s, %s, reads the versions without words by %q, want %q\n%s", name, costs, waiting, byTheIndexAlone, outline)
			}
		}
		if waiting, _, outline := read(unpriced, dearPages); waiting != "Seq Scan on artifact_versions" {
			t.Errorf("a search %s with no price for a row reads the versions without words by %q and not by the whole table, so this test shows nothing\n%s", name, waiting, outline)
		}
		_, byWorkers, _ := read(sent, freeWorkers)
		waiting, before, _ := read(unpriced, freeWorkers)
		if !slices.Equal(byWorkers, before) {
			t.Errorf("with workers that cost nothing, a search %s gives them %q, want what they read with no price for a version without words, %q", name, byWorkers, before)
		}
		t.Logf("with no price for a row and workers that cost nothing, a search %s reads the versions without words by %q, and by workers %q", name, waiting, before)
		workersSeen = workersSeen || strings.HasSuffix(waiting, "by workers")
	}
	if !workersSeen {
		t.Error("no search reads the versions without words by workers where they cost nothing and no price stands, so this test shows nothing of them")
	}
}
