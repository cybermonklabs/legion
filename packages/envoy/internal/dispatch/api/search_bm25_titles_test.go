package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Where many names score alike, their texts order the title list (searchBM25ReadSQL): of twenty
// issues titled Orrery and a number, each name the issue's key and its title
// (store.SearchNameOfIssue), four words of which orrery is one, and so each name's score the same,
// the one whose text holds the word most leads the answer, though it is the oldest. A title list
// that took tied names in a scan's order and broke the tie by recency placed it last there, and
// the newer issues, each in both lists, stood above it.
func TestTheBestTextLeadsAmongNamesThatScoreAlike(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	best := createInteractionIssue(t, handler, "RTIED", "Orrery 0", "Orrery orrery orrery: the orrery's gears, the orrery's case.")
	for i := 1; i < 20; i++ {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "RTIED", "title": fmt.Sprintf("Orrery %d", i), "force": true,
			"spec": fmt.Sprintf("A note on the gears, %d, of the orrery and of the clock tower beside it.", i),
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %d: status=%d body=%s", i, response.Code, response.Body.String())
		}
	}
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {"orrery"}, "kind": {"issue"}, "project": {"RTIED"}, "keywords_only": {mode}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != best.Key {
			first := ""
			if len(body.Results) > 0 {
				first = body.Results[0].ID
			}
			t.Fatalf("keywords_only=%s: q=orrery leads with %q; want %s, whose text holds the word most among twenty issues whose names score alike", mode, first, best.Key)
		}
	}
}

// The title list reads the query as a name is written: the ranked words put through
// store.SearchNameWords, the function that writes every name, so a query that writes a key, a
// hyphenated or a dotted word, or two words apart at a space other than ASCII's, finds the name
// that holds it (searchBM25ReadArguments).
func TestTheTitleListReadsTheQueryAsANameIsWritten(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	wellKnown := createInteractionIssue(t, handler, "RNAME", "Well-known controller", "")
	nodeJS := createInteractionIssue(t, handler, "RNAMEB", "Node.js runtime notes", "")
	stateOfTheArt := createInteractionIssue(t, handler, "RNAMEC", "State of the Art", "")
	alphaBeta := createInteractionIssue(t, handler, "RNAMED", "Alpha Beta controller", "")
	ctx := t.Context()
	drainSearchItems(t, ctx, database)
	for _, c := range []struct{ q, key string }{
		{"well-known controller", wellKnown.Key},
		{wellKnown.Key + " controller", wellKnown.Key},
		{"node.js runtime", nodeJS.Key},
		// A distance digit that read as a ranked word asked the name for a 3 it does not hold.
		{`"state of the art" - 3`, stateOfTheArt.Key},
		// An em space and an ideographic space, which store.SearchNameWords reads as spaces. Only on
		// a database whose ctype is C do these rows hold the title list to that reading: Postgres's
		// parser there reads a character past ASCII as part of a word, so `Alpha<U+2003>Beta` is one
		// lexeme, where on a database of another ctype it splits at either space as SearchNameWords
		// does. A database of ctype C can still be encoded in UTF8, since its encoding is not its
		// locale, as an issue pod's test database is.
		{"Alpha\u2003Beta controller", alphaBeta.Key},
		{"Alpha\u3000Beta controller", alphaBeta.Key},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		read, err := readBM25ForTest(ctx, tx, searchParameters{text: c.q, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}, time.Minute)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatalf("read %q: %v", c.q, err)
		}
		var titled []string
		for i := range read.ids {
			if read.lists[i] == searchListTitle {
				titled = append(titled, read.kinds[i]+"/"+read.ids[i])
			}
		}
		if !slices.Contains(titled, "issue/"+c.key) {
			t.Errorf("q=%q: the title list holds %v; want the issue %s, whose name holds every word", c.q, titled, c.key)
		}
	}
}

// The title list reads the names that hold every word of the query and no others
// (searchBM25RankedTitleScan, searchBM25FewTitlesScan). Of three hundred issues whose titles hold
// orrery, two hold gears too: a search for `orrery gears` answers those two as its title list, and
// its title scans read those two names and hold back none, through the few names' Boolean scan. The
// control is the read with its ordered title scans alone: each reads
// the names that hold any of the words in score order and holds back each that lacks one, so it
// reads all three hundred to answer two, and the check fails it. On production's shape that scan
// read 25,907 document names for `write the spec for legion` to answer 3, 11.8 s from a cold cache.
// A search for `orrery` alone, which every one of those names holds, takes the ordered scan, which
// stops at the depth it keeps. Both searches answer what the control answers, row for row. Every
// name the fixture writes meets the read's other conditions, so a name a title scan holds back is
// one that lacks a word.
func TestATitleListReadsOnlyTheNamesThatHoldEveryWord(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createInteractionIssue(t, handler, "RTITLES", "Ledger survey", "")
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'RTITLES-' || n, 'RTITLES', n, case when n <= 3 then 'Orrery gears ' || n else 'Orrery survey ' || n end,
		       '{"kind":"user","id":"alice"}', 'U' || n
		  from generate_series(2, $1::int + 1) n`, 3*contracts.SearchKindDepth); err != nil {
		t.Fatalf("write the issues: %v", err)
	}
	drainSearchItems(t, ctx, database)
	issues, _ := parseSearchKinds([]string{"issue"})
	for _, c := range []struct {
		q      string
		titled int
	}{{"orrery gears", 2}, {"orrery", contracts.SearchKindDepth}} {
		parameters := searchParameters{text: c.q, kinds: issues, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
		text, path := bm25ReadOf(t, database, parameters)
		read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
		titled := 0
		for _, list := range read.lists {
			if list == searchListTitle {
				titled++
			}
		}
		if titled != c.titled {
			t.Errorf("q=%q: the title list holds %d issues; want %d, the names that hold every word up to the depth", c.q, titled, c.titled)
		}
		ranked := rankedTitleScansAlone(t, ctx, database, parameters)
		old := bm25ReadAnswerWith(t, ctx, database, text, path, parameters, &ranked)
		if !slices.Equal(read.lists, old.lists) || !slices.Equal(read.kinds, old.kinds) || !slices.Equal(read.ids, old.ids) ||
			!slices.EqualFunc(read.written, old.written, time.Time.Equal) {
			t.Errorf("q=%q answered %v %v; want the ordered title scans' answer %v %v", c.q, read.lists, read.ids, old.lists, old.ids)
		}
		name := fmt.Sprintf("q=%q", c.q)
		requireTitleScansHoldNoNameBack(t, name, explainBM25Read(t, ctx, database, "explain (analyze, buffers, format json) ", text, path, parameters), titled)
		if c.titled < contracts.SearchKindDepth {
			control := explainBM25ReadWith(t, ctx, database, "explain (analyze, buffers, format json) ", text, path, parameters, &ranked)
			explaintest.RequireControlFails(t, name+" through the ordered title scans alone", "the control",
				"a title list that reads only the names holding every word from one that reads every name holding any", control,
				func(tb testing.TB) {
					requireTitleScansHoldNoNameBack(tb, name+" through the ordered title scans alone", control, titled)
				})
		}
	}
}

// The keystroke tier's title scans keep a page of names of each kind (searchKeystrokeTitleDepth),
// and the whole search's contracts.SearchKindDepth. Twenty documents are named zyxel plan, and
// their markdown writes zyxel, so the vocabulary, which counts a document's markdown and not its
// name, completes zy to it; a keystroke search for `zy`, a word too short for the texts to complete
// and that no vector holds, finds them through the title scans alone, which hold eight, since more
// names match than a page; a whole search for `zyxel` holds all twenty in its title list, through
// the few names' scan and the body scans.
//
// Negative control: a keystroke title depth of contracts.SearchKindDepth holds all twenty in the
// keystroke tier too; seen failing so.
func TestTheKeystrokeTitleScansKeepAPageOfNames(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "RPAGE")
	for n := range 20 {
		createProjectDocument(t, handler, "RPAGE", fmt.Sprintf("zyxel plan %d.md", n), "# Steps\n\nThe zyxel rollout.\n")
	}
	refreshVocabulary(t, ctx, database)
	documents, _ := parseSearchKinds([]string{"document"})
	for _, c := range []struct {
		q         string
		keystroke bool
		titled    int
	}{{"zy", true, 8}, {"zyxel", false, 20}} {
		parameters := searchParameters{text: c.q, kinds: documents, limit: searchDefaultLimit, keywordsOnly: c.keystroke,
			who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
		text, path := bm25ReadOf(t, database, parameters)
		read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
		titled := 0
		for _, list := range read.lists {
			if list == searchListTitle {
				titled++
			}
		}
		if titled != c.titled {
			t.Errorf("q=%q keywords_only=%t: the title list holds %d documents; want %d", c.q, c.keystroke, titled, c.titled)
		}
	}
}

// A keystroke search of a two-letter word whose start more names hold than a page still answers
// names: the ordered title scans order names by the words the names statement gives them, and for
// a word too short to complete in the text it still gives the names its most frequent completions.
// Twelve issues are titled Plover survey; `pl` holds eight of them in its title list.
//
// Negative control: no completions for a two-letter word leaves the ordered scans only `pl`, a word
// no name holds, and the title list empty; seen failing so.
func TestATwoLetterKeystrokeFindsNamesWhenMoreMatchThanAPage(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createInteractionIssue(t, handler, "RPLOV", "Ledger survey", "")
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'RPLOV-' || n, 'RPLOV', n, 'Plover survey ' || n, '{"kind":"user","id":"alice"}', 'U' || n
		  from generate_series(2, 13) n`); err != nil {
		t.Fatalf("write the issues: %v", err)
	}
	refreshVocabulary(t, ctx, database)
	issues, _ := parseSearchKinds([]string{"issue"})
	parameters := searchParameters{text: "pl", kinds: issues, limit: searchDefaultLimit, keywordsOnly: true,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	text, path := bm25ReadOf(t, database, parameters)
	read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
	titled := 0
	for _, list := range read.lists {
		if list == searchListTitle {
			titled++
		}
	}
	if titled != 8 {
		t.Errorf("q=pl keywords_only=true: the title list holds %d issues; want 8 of the twelve titled Plover survey", titled)
	}
}

// requireTitleScansHoldNoNameBack fails tb where plan, an analyzed bm25 read whose title list held
// titled items, read a row of search_items through a title scan that the scan held back: a read of
// a name index (searchBM25KindNameIndex, searchBM25NameIndex) or by ctid (searchBM25FewTitlesScan)
// whose Filter removed a row. It fails where those reads read fewer rows than the list holds too,
// since a plan that read nothing would hold nothing back and say nothing of the read. It logs the
// rows they read.
func requireTitleScansHoldNoNameBack(tb testing.TB, name string, plan json.RawMessage, titled int) {
	tb.Helper()
	var read, heldBack float64
	for _, scan := range explaintest.ScanReads(tb, plan) {
		if scan.Relation != "search_items" || (scan.Node.Type != "Tid Scan" && !strings.HasPrefix(scan.Node.Index, searchBM25NameIndex)) {
			continue
		}
		read += scan.RowsRead
		heldBack += scan.Node.Loops * scan.Node.RowsRemovedByFilter
	}
	tb.Logf("%s: the title scans read %.0f rows of search_items and held back %.0f for a title list of %d", name, read, heldBack, titled)
	switch {
	case read < float64(titled) || titled == 0:
		tb.Errorf("%s: the title scans read %.0f rows of search_items for a title list of %d, so the plan is no read of the list:\n%s",
			name, read, titled, explaintest.Outline(tb, plan))
	case heldBack > 0:
		tb.Errorf("%s: the title scans held back %.0f of the %.0f names they read, each one that lacks a word of the query; want none:\n%s",
			name, heldBack, read, explaintest.Outline(tb, plan))
	}
}

// rankedTitleScansAlone is the names that take parameters' title list by the ordered title scans
// alone (searchBM25RankedTitleScan): the names statement's answer for its search with many names
// matching and none read by ctid, the answer that runs the ordered scans and not the scan of the
// few names (searchBM25FewTitlesScan). A test binds them through bm25ReadAnswerWith or
// explainBM25ReadWith.
func rankedTitleScansAlone(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) searchNames {
	t.Helper()
	engine, err := readSearchEngine(ctx, database.Pool, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	names := namesForTest(t, ctx, database.Pool, parameters, engine)
	if names.query == "" {
		t.Fatalf("the names statement reads no name query of %q", parameters.text)
	}
	names.items, names.many = []string{}, true
	return names
}

// bm25ReadAnswerOf is the answer of read, the text of a bm25 read for parameters on path, each
// row's list, kind, id and written time in its order, run as readBM25 runs its read
// (explainBM25Read), once search_items_queue is drained, binding the names statement's answer
// (namesForTest).
func bm25ReadAnswerOf(t testing.TB, ctx context.Context, database *store.Store, read string, path searchBM25Path, parameters searchParameters) searchBM25Read {
	t.Helper()
	return bm25ReadAnswerWith(t, ctx, database, read, path, parameters, nil)
}

// bm25ReadAnswerWith is bm25ReadAnswerOf binding names in place of the names statement's answer
// where names is not nil: the names a test sets.
func bm25ReadAnswerWith(t testing.TB, ctx context.Context, database *store.Store, read string, path searchBM25Path,
	parameters searchParameters, names *searchNames) searchBM25Read {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	var found searchNames
	if names != nil {
		found = *names
	} else {
		found = namesForTest(t, ctx, tx, parameters, engine)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatalf("%s: %v", searchBM25ReadPlanSettings, err)
	}
	_, uses := parameters.bm25Read(path)
	rows, err := tx.Query(ctx, read, searchBM25ReadArguments(parameters, engine, found, uses)...)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	answer, err := scanBM25Read(rows, engine)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	return answer
}

// bm25ReadReplacingOwnerFilter is read, a one-project BM25 read of the present, with each copy of
// its owner filter (searchBM25OwnerFilter, bound to the read's own viewer) replaced by
// replace(filter). It fails tb unless read holds the filter and the replacement changes it.
func bm25ReadReplacingOwnerFilter(tb testing.TB, read string, replace func(filter string) string) string {
	tb.Helper()
	filter := searchBM25OwnerFilter(searchOneProject, searchParam(searchBM25ReadParams(searchSince).viewer))
	if !strings.Contains(read, filter) {
		tb.Fatal("the BM25 read holds no owner filter to replace")
	}
	replaced := replace(filter)
	if replaced == filter {
		tb.Fatal("the replacement leaves the BM25 read's owner filter as it is")
	}
	return strings.ReplaceAll(read, filter, replaced)
}

// bm25ReadWithoutOwnerFilter is read with its owner filter replaced by a stub every row passes,
// the control of a test that the filter keeps a row out. The stub still names the project ($2)
// and the viewer, which no other part of the read names: the read goes over pgx's simple
// protocol, which refuses an argument the text does not name.
func bm25ReadWithoutOwnerFilter(tb testing.TB, read string) string {
	tb.Helper()
	return bm25ReadReplacingOwnerFilter(tb, read, func(string) string {
		return "($2::text is not null and " + searchParam(searchBM25ReadParams(searchSince).viewer) + "::text is not null)"
	})
}
