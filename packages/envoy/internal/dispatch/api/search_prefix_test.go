package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// prefixSearch is GET /api/v1/search for values as login.
func prefixSearch(t *testing.T, handler http.Handler, login string, values url.Values) displaymodel.SearchResponse {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+values.Encode(), nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/search?%s as %s: status=%d body=%s", values.Encode(), login, response.Code, response.Body.String())
	}
	return decodeBody[displaymodel.SearchResponse](t, response)
}

// The names statement reads the names that match a query through search_items_name_words, a
// bitmap scan of the index of the names' words whose index condition is the match, and reads
// search_items no other way (RN4). It runs in the read's transaction (readSearchBM25), under the
// read's plan settings, which turn off sequential and bitmap scans alike, so the plan is read
// under those settings: the planner weighs the two disabled plans by cost, and the bitmap scan,
// which computes no name's vector, is the cheaper. So does a search of one project, whose project
// is a test of each row the index answers (TestTheNamesStatementCountsTheSearchsOwnProjects), made
// outside a subquery that ends in `offset 0`.
//
// Controls: the statement over the english vector of the name alone, which the index does not
// hold, can read the partial index only whole, with no index condition, and the check fails; and
// the statement without `offset 0`, whose project test Postgres pushes into the read, plans a
// search of one project as a sequential scan of search_items, seen so at be758c75, and the check
// fails.
func TestTheNamesStatementReadsTheIndexOfTheNamesWords(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXP")
	createSearchIssue(t, handler, "PFXP", "Outbox latency", "Delays in the queue.")
	createProjectDocument(t, handler, "PFXP", "picker-and-route-design.md", "# Design\n\nThe picker.\n")
	drainSearchItems(t, ctx, database)
	check := func(tb testing.TB, statement string, projects []string) {
		tb.Helper()
		nodes := namesStatementPlan(t, ctx, database, statement, projects)
		bitmap, other := false, false
		for _, node := range nodes {
			switch {
			case node.Type == "Bitmap Index Scan" && node.Index == searchNameWordsIndex && strings.Contains(node.IndexCond, "@@"):
				bitmap = true
			case node.Relation == "search_items" && node.Type != "Bitmap Heap Scan":
				other = true
			}
		}
		if !bitmap || other {
			tb.Errorf("the names statement plans %v; want search_items read through a bitmap scan of %s on the match alone", nodes, searchNameWordsIndex)
		}
	}
	check(t, searchNamesSQL, nil)
	check(t, searchNamesSQL, []string{"PFXP"})
	control := strings.Replace(searchNamesSQL, store.SearchNameVector("n.name"), "to_tsvector('english', n.name)", 1)
	if control == searchNamesSQL {
		t.Fatal("the control did not replace the names statement's vector")
	}
	explaintest.RequireControlFails(t, "the names statement", "over the english vector alone", "a read of the index from any other", nil,
		func(tb testing.TB) { check(tb, control, nil) })
	unfenced := strings.Replace(searchNamesSQL, "\n          offset 0) m", ") m", 1)
	if unfenced == searchNamesSQL {
		t.Fatal("the control did not remove the names statement's offset 0")
	}
	explaintest.RequireControlFails(t, "the names statement of one project", "without offset 0", "a read of the index from any other", nil,
		func(tb testing.TB) { check(tb, unfenced, []string{"PFXP"}) })
}

// namesStatementPlan is the plan of statement, a text of the names statement, for the query
// `picker-rou` read as the keystroke tier reads it in projects (nil for every project), under the
// bm25 read's plan settings (searchBM25ReadPlanSettings), in a transaction of its own, its values
// written into its text as the pool's simple protocol writes them.
func namesStatementPlan(t testing.TB, ctx context.Context, database *store.Store, statement string, projects []string) []explaintest.Node {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the names statement's plan: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatalf("set the read's plan settings: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+statement, pgx.QueryExecModeSimpleProtocol,
		[]string{"picker", "rou"}, true, true, "", projects, searchKeystrokeTitleDepth, false, searchStatementBound.Milliseconds()).Scan(&raw); err != nil {
		t.Fatalf("explain the names statement: %v", err)
	}
	return explaintest.Nodes(t, explaintest.OnePlan(t, raw))
}

// refreshVocabulary writes every project's word counts, as the server's refresh does at boot and
// every SearchTermStatsInterval, and drains the search items queue, so a search reads every
// fixture item and every word of them.
func refreshVocabulary(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	drainSearchItems(t, ctx, database)
	RefreshEverySearchTermStats(ctx, database.Pool)
}

// The keystroke tier reads the last word of a query of plain words as the start of a word, in
// the text of an item and in its name, and every other word whole, as Elasticsearch's
// match_bool_prefix does: `comman` finds the issue titled Command bar, and `unified inb` ranks
// the comment that holds `unified inbox` above twelve that hold `unified` alone, though its text
// is the longest. The whole search reads the last word whole, so both answer there as they answer
// on main: no Command bar, and a shorter `unified` comment first. That is the control that the
// prefix is the keystroke tier's alone.
//
// Negative control: a read that takes the last word whole (completions dropped from the words
// the read ranks by, and the name's last word whole) finds nothing for `comman` and ranks a
// shorter `unified` comment first; seen failing so on main, in both tiers.
func TestTheKeystrokeTierReadsTheLastWordAsTheStartOfAWord(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXW")
	command := createSearchIssue(t, handler, "PFXW", "Command bar", "Opens on a key press.")
	holder := createSearchIssue(t, handler, "PFXW", "Ledger survey", "Notes for the ledger.")
	for _, body := range []string{"A unified pipeline.", "A unified view.", "A unified ledger.", "A unified form.",
		"A unified list.", "A unified page.", "A unified chart.", "A unified grid.", "A unified menu.",
		"A unified panel.", "A unified table.", "A unified sheet."} {
		createThreadComment(t, handler, holder, map[string]any{"body": body}, "alice")
	}
	inbox := createThreadComment(t, handler, holder, map[string]any{
		"body": "Our unified inbox gathers every notice from every project of the deployment in one place for each reader.",
	}, "alice")
	refreshVocabulary(t, ctx, database)

	for _, keywordsOnly := range []bool{true, false} {
		tier := url.Values{"keywords_only": {strconv.FormatBool(keywordsOnly)}}
		found := prefixSearch(t, handler, "alice", withValues(tier, url.Values{"q": {"comman"}}))
		if (searchResultOf(found, "issue", command) != nil) != keywordsOnly {
			t.Errorf("keywords_only=%t: q=comman answered %v; want the issue %s titled Command bar in the keystroke tier alone",
				keywordsOnly, searchRowsOf(found), command)
		}
		ranked := prefixSearch(t, handler, "alice", withValues(tier, url.Values{"q": {"unified inb"}, "kind": {"comment"}}))
		if first := len(ranked.Results) > 0 && ranked.Results[0].ID == inbox.ID; first != keywordsOnly {
			t.Errorf("keywords_only=%t: q=%q answered %v; want the comment %s, which holds unified inbox, first in the keystroke tier alone",
				keywordsOnly, "unified inb", searchRowsOf(ranked), inbox.ID)
		}
	}
}

// withValues is base with every value of more added.
func withValues(base, more url.Values) url.Values {
	values := url.Values{}
	for _, from := range []url.Values{base, more} {
		for key, list := range from {
			values[key] = append(values[key], list...)
		}
	}
	return values
}

// The keystroke tier's last word matches the start of a word in an item's text, not only in a
// name: `contr` finds the comment that holds controller and no other word of the query, where no
// name holds a word that starts with contr. The whole search reads contr whole and finds nothing.
//
// Negative control: completions that reach items only through names, or only rank the items the
// typed words found, find nothing for `contr`; seen failing so.
func TestTheKeystrokeTierFindsATextThatHoldsACompletionAlone(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXT")
	holder := createSearchIssue(t, handler, "PFXT", "Ledger notes", "Notes for the ledger.")
	comment := createThreadComment(t, handler, holder, map[string]any{"body": "The controller restarted."}, "alice")
	refreshVocabulary(t, ctx, database)
	for _, keywordsOnly := range []bool{true, false} {
		body := prefixSearch(t, handler, "alice", url.Values{"q": {"contr"}, "keywords_only": {strconv.FormatBool(keywordsOnly)}})
		if (searchResultOf(body, "comment", comment.ID) != nil) != keywordsOnly {
			t.Errorf("keywords_only=%t: q=contr answered %v; want the comment %s holding controller in the keystroke tier alone",
				keywordsOnly, searchRowsOf(body), comment.ID)
		}
	}
}

// The keystroke tier completes a last word of three letters or more, and no shorter one: `tu`
// finds the issue titled Tumbler set, whose name holds a word that starts with it, and not the
// comment holding tumbleweed, which only a completion reaches; `tum` finds both. A completion of a
// two-letter word is one of the vocabulary's most common words of all and costs the read most
// while saying least.
//
// Negative control: completing a two-letter last word (searchCompletable of {2,}) answers the
// tumbleweed comment for `tu`; seen failing so before the bound.
func TestTheKeystrokeTierCompletesNoLastWordOfFewerThanThreeLetters(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXM")
	tumbler := createSearchIssue(t, handler, "PFXM", "Tumbler set", "Glasses for the bar.")
	holder := createSearchIssue(t, handler, "PFXM", "Ledger notes", "Notes for the ledger.")
	weed := createThreadComment(t, handler, holder, map[string]any{"body": "A tumbleweed rolls by."}, "alice")
	refreshVocabulary(t, ctx, database)
	short := prefixSearch(t, handler, "alice", url.Values{"q": {"tu"}, "keywords_only": {"true"}})
	if searchResultOf(short, "issue", tumbler) == nil || searchResultOf(short, "comment", weed.ID) != nil {
		t.Errorf("q=tu answered %v; want the issue %s titled Tumbler set and not the comment %s holding tumbleweed",
			searchRowsOf(short), tumbler, weed.ID)
	}
	long := prefixSearch(t, handler, "alice", url.Values{"q": {"tum"}, "keywords_only": {"true"}})
	if searchResultOf(long, "issue", tumbler) == nil || searchResultOf(long, "comment", weed.ID) == nil {
		t.Errorf("q=tum answered %v; want the issue %s titled Tumbler set and the comment %s holding tumbleweed",
			searchRowsOf(long), tumbler, weed.ID)
	}
}

// The keystroke tier completes its last word with the three words that start with it and that most
// items hold: of parsnip (three comments), parcel and parade (two each) and parka (one), `par`
// finds the comments holding the first three and not the one holding parka. The seven comments fit
// in a completion scan's page of eight.
//
// Negative control: eight completions (searchCompletions of 8) answer the parka comment too; seen
// failing so before the bound.
func TestTheKeystrokeTierCompletesTheThreeWordsMostItemsHold(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXC")
	holder := createSearchIssue(t, handler, "PFXC", "Ledger notes", "Notes for the ledger.")
	held := map[string][]string{}
	for word, count := range map[string]int{"parsnip": 3, "parcel": 2, "parade": 2, "parka": 1} {
		for n := range count {
			comment := createThreadComment(t, handler, holder, map[string]any{"body": fmt.Sprintf("Note %d: a %s.", n, word)}, "alice")
			held[word] = append(held[word], comment.ID)
		}
	}
	refreshVocabulary(t, ctx, database)
	body := prefixSearch(t, handler, "alice", url.Values{"q": {"par"}, "kind": {"comment"}, "keywords_only": {"true"}})
	for word, want := range map[string]bool{"parsnip": true, "parcel": true, "parade": true, "parka": false} {
		for _, id := range held[word] {
			if (searchResultOf(body, "comment", id) != nil) != want {
				t.Errorf("q=par answered %v; want the comment %s holding %s: %t", searchRowsOf(body), id, word, want)
			}
		}
	}
}

// titleListHolds is whether the title list of the bm25 read of q over documents, in the keystroke
// tier where keywordsOnly holds and in the whole search otherwise, holds the document id: the list
// a name match fills. A document's name and slug are in its vector (20261221020310), so the body
// list finds a document by the words of its name too, and a search's answer alone cannot tell a
// name match from a match in the text.
func titleListHolds(t *testing.T, ctx context.Context, database *store.Store, q string, keywordsOnly bool, id string) bool {
	t.Helper()
	documents, _ := parseSearchKinds([]string{"document"})
	parameters := searchParameters{text: q, kinds: documents, limit: searchDefaultLimit, keywordsOnly: keywordsOnly,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	text, path := bm25ReadOf(t, database, parameters)
	read := bm25ReadAnswerOf(t, ctx, database, text, path, parameters)
	for at, list := range read.lists {
		if list == searchListTitle && read.ids[at] == id {
			return true
		}
	}
	return false
}

// A search finds a document by its file name: the query read as a name is written
// (store.SearchNameWords), with a trailing extension left out as a document's name leaves it out,
// so `world-class-search.md` finds the document of that name, whose markdown holds none of its
// words, in both tiers. In the keystroke tier a name match finds it whatever the query writes:
// `world class search` and `World_Class_Search`, and `world-class-sea`, whose last word is the
// start of a word of the name. The whole search finds it for each of the four too, since
// 20261221020310 puts a document's name and its slug in its vector and its body list holds it, so
// the name match is read from the title list: it holds the document for all four in the keystroke
// tier, and in the whole search, which reads the last word whole, for the three that write the
// name's words whole.
//
// Negative control: a name query that keeps the file name's extension (`md` a word every name must
// hold) leaves the document out of the title list for `world-class-search.md` in both tiers, though
// the body list still answers it.
func TestASearchFindsADocumentByItsFileName(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXF")
	document := createProjectDocument(t, handler, "PFXF", "world-class-search.md", "# Ranking\n\nNotes on ranking quality.\n")
	createProjectDocument(t, handler, "PFXF", "other.md", "# Other\n\nNotes on ranking.\n")
	refreshVocabulary(t, ctx, database)
	for _, c := range []struct {
		q     string
		whole bool
	}{{"world-class-search.md", true}, {"world class search", true}, {"World_Class_Search", true}, {"world-class-sea", false}} {
		for _, keywordsOnly := range []bool{true, false} {
			body := prefixSearch(t, handler, "alice", url.Values{"q": {c.q}, "kind": {"document"}, "keywords_only": {strconv.FormatBool(keywordsOnly)}})
			if searchResultOf(body, "document", document.ID) == nil {
				t.Errorf("keywords_only=%t: q=%q answered %v; want the document %s named world-class-search.md",
					keywordsOnly, c.q, searchRowsOf(body), document.ID)
			}
			if named, want := titleListHolds(t, ctx, database, c.q, keywordsOnly, document.ID), keywordsOnly || c.whole; named != want {
				t.Errorf("keywords_only=%t: q=%q: the title list holds the document %s named world-class-search.md: %t, want %t",
					keywordsOnly, c.q, document.ID, named, want)
			}
		}
	}
}

// In the whole search, a query that writes a file name adds a document whose name matches it
// whatever its text holds, and no issue: an issue's title is in its vector already, and a file
// name's stem is a common word of titles. `main.go` finds the document main.go and not the issue
// Main dashboard layout, and `package.json` the document package.json and not the issue Package
// registry outage, though both issues' names hold the stem; the keystroke tier, which adds a name
// match of either kind, finds both.
//
// Negative control: a name match that adds an item of every kind for a file name answers both
// issues in the whole search; seen failing so before the fix.
func TestTheWholeSearchAddsAFileNameMatchOnlyForADocument(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXG")
	for _, c := range []struct{ file, title string }{
		{"main.go", "Main dashboard layout"},
		{"package.json", "Package registry outage"},
	} {
		document := createProjectDocument(t, handler, "PFXG", c.file, "# Notes\n\nWhat this file holds.\n")
		issue := createSearchIssue(t, handler, "PFXG", c.title, "Widgets and outages for the front page.")
		refreshVocabulary(t, ctx, database)
		for _, keywordsOnly := range []bool{true, false} {
			body := prefixSearch(t, handler, "alice", url.Values{"q": {c.file}, "keywords_only": {strconv.FormatBool(keywordsOnly)}})
			if searchResultOf(body, "document", document.ID) == nil || (searchResultOf(body, "issue", issue) != nil) != keywordsOnly {
				t.Errorf("keywords_only=%t: q=%q answered %v; want the document %s, and the issue %s titled %q in the keystroke tier alone",
					keywordsOnly, c.file, searchRowsOf(body), document.ID, issue, c.title)
			}
		}
	}
}

// A query that writes a file name matches a name's words as written, not as stemmed: `go.mod`
// finds the document go.mod and not the document Going forward, whose name the english
// configuration reads as go too, in either tier; `baseline.md` still finds baseline.md.
//
// Negative control: the stemmed clause for a file name's words answers Going forward for
// `go.mod`; seen failing so before the fix.
func TestAFileNameMatchesANamesWordsAsWritten(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXE")
	gomod := createProjectDocument(t, handler, "PFXE", "go.mod", "# Module\n\nThe module's requirements.\n")
	going := createProjectDocument(t, handler, "PFXE", "Going forward", "# Plan\n\nWhat comes next.\n")
	baseline := createProjectDocument(t, handler, "PFXE", "baseline.md", "# Measured\n\nValues from the first run.\n")
	refreshVocabulary(t, ctx, database)
	for _, keywordsOnly := range []bool{true, false} {
		tier := strconv.FormatBool(keywordsOnly)
		body := prefixSearch(t, handler, "alice", url.Values{"q": {"go.mod"}, "kind": {"document"}, "keywords_only": {tier}})
		if searchResultOf(body, "document", gomod.ID) == nil || searchResultOf(body, "document", going.ID) != nil {
			t.Errorf("keywords_only=%t: q=go.mod answered %v; want the document %s named go.mod and not %s named Going forward",
				keywordsOnly, searchRowsOf(body), gomod.ID, going.ID)
		}
		body = prefixSearch(t, handler, "alice", url.Values{"q": {"baseline.md"}, "kind": {"document"}, "keywords_only": {tier}})
		if searchResultOf(body, "document", baseline.ID) == nil {
			t.Errorf("keywords_only=%t: q=baseline.md answered %v; want the document %s named baseline.md", keywordsOnly, searchRowsOf(body), baseline.ID)
		}
	}
}

// In the keystroke tier a last word that is an English stop word is still the start of a word:
// `out` finds the issue titled Outbox latency and `over` the document overview.md, as `ou` and
// `outb` do, where the whole search reads each as a stop word and answers nothing.
//
// Negative control: returning no hit for a query of no lexeme before the names statement runs
// answers nothing for both; seen failing so before the fix.
func TestTheKeystrokeTierReadsAStopWordAsTheStartOfAWord(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXQ")
	outbox := createSearchIssue(t, handler, "PFXQ", "Outbox latency", "Delays in the queue.")
	overview := createProjectDocument(t, handler, "PFXQ", "overview.md", "# Map\n\nThe parts and how they meet.\n")
	refreshVocabulary(t, ctx, database)
	for _, c := range []struct{ q, kind, id string }{{"out", "issue", outbox}, {"over", "document", overview.ID}} {
		for _, keywordsOnly := range []bool{true, false} {
			body := prefixSearch(t, handler, "alice", url.Values{"q": {c.q}, "keywords_only": {strconv.FormatBool(keywordsOnly)}})
			if (searchResultOf(body, c.kind, c.id) != nil) != keywordsOnly {
				t.Errorf("keywords_only=%t: q=%q answered %v; want the %s %s in the keystroke tier alone",
					keywordsOnly, c.q, searchRowsOf(body), c.kind, c.id)
			}
		}
	}
}

// A document a search matches by its name is on the first page of eight of a document search,
// though more than eight other documents hold the words of its name in their text: `baseline.md`
// pages the document named baseline.md in both tiers, and `baseline` in the keystroke tier, among
// ten documents whose text holds baseline twice and whose names do not. Its name is in its vector
// too (20261221020310), so the test also reads that the name match put it in the title list.
//
// Negative control: a name query that keeps the file name's extension (`md` a word every name must
// hold) leaves the document out of the title list for `baseline.md` in both tiers.
func TestANameMatchPutsTheDocumentOnTheFirstPage(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXB")
	for n := range 10 {
		createProjectDocument(t, handler, "PFXB", "run-"+string(rune('a'+n))+".md",
			"# Run\n\nThe baseline numbers of this run, set against the baseline.\n")
	}
	baseline := createProjectDocument(t, handler, "PFXB", "baseline.md", "# Measured\n\nValues from the first run.\n")
	refreshVocabulary(t, ctx, database)
	for _, c := range []struct {
		q            string
		keywordsOnly bool
	}{{"baseline", true}, {"baseline.md", true}, {"baseline.md", false}} {
		body := prefixSearch(t, handler, "alice", url.Values{"q": {c.q}, "kind": {"document"}, "limit": {"8"},
			"keywords_only": {strconv.FormatBool(c.keywordsOnly)}})
		if searchResultOf(body, "document", baseline.ID) == nil {
			t.Errorf("keywords_only=%t: q=%q paged %v; want the document %s named baseline.md on the first page of 8",
				c.keywordsOnly, c.q, searchRowsOf(body), baseline.ID)
		}
		if !titleListHolds(t, ctx, database, c.q, c.keywordsOnly, baseline.ID) {
			t.Errorf("keywords_only=%t: q=%q: the title list does not hold the document %s named baseline.md", c.keywordsOnly, c.q, baseline.ID)
		}
	}
}

// The last word of a keystroke tier's query matches the start of a word of a name, and each other
// word a whole word: `picker-rou` matches the name picker-and-route-design.md and gives
// picker-design.md no name match, so of the two documents, whose texts are the same, the first
// ranks above the second, which the query still finds by the word picker in its text. The whole
// search, which reads the last word whole, matches neither name and ranks the shorter text first,
// as on main.
//
// Negative control: a title list that reads the last word whole matches neither name, and the
// shorter text then ranks picker-design.md first; seen failing so on main.
func TestTheLastWordOfANameMatchesTheStartOfANameWord(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXR")
	route := createProjectDocument(t, handler, "PFXR", "picker-and-route-design.md", "# Design\n\nNotes on the picker.\n")
	plain := createProjectDocument(t, handler, "PFXR", "picker-design.md", "# Design\n\nNotes on the picker.\n")
	refreshVocabulary(t, ctx, database)
	for _, keywordsOnly := range []bool{true, false} {
		body := prefixSearch(t, handler, "alice", url.Values{"q": {"picker-rou"}, "kind": {"document"}, "keywords_only": {strconv.FormatBool(keywordsOnly)}})
		hits := searchRowsOf(body)
		at, below := slices.Index(hits, "document "+route.ID), slices.Index(hits, "document "+plain.ID)
		if at < 0 || below < 0 || (at < below) != keywordsOnly {
			t.Errorf("keywords_only=%t: q=picker-rou answered %v; want both, %s (picker-and-route-design.md) above %s (picker-design.md) in the keystroke tier alone",
				keywordsOnly, hits, route.ID, plain.ID)
		}
	}
}

// A renamed document is found by its new name at the next search, and a word only its old name
// held no longer matches it by name: the search items worker rewrites its name on the rename. The
// search for the old word before the rename is the positive control. The old word still finds the
// document by its text, which holds its name and its slug, and its slug keeps the old name's
// words; the title list, which the name match fills, is what no longer holds it.
//
// Negative control: a name match that reads a name the rename did not rewrite holds the document
// in the title list for the old word after the rename and answers nothing for the new one; seen
// failing so on main, where neither name matches.
func TestARenamedDocumentIsFoundByItsNewName(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXN")
	document := createProjectDocument(t, handler, "PFXN", "draft-plan.md", "# Steps\n\nRollout steps.\n")
	refreshVocabulary(t, ctx, database)
	titled := func(q string) bool { return titleListHolds(t, ctx, database, q, true, document.ID) }
	found := func(q string) bool {
		body := prefixSearch(t, handler, "alice", url.Values{"q": {q}, "kind": {"document"}, "keywords_only": {"true"}})
		return searchResultOf(body, "document", document.ID) != nil
	}
	if !found("draft") || !titled("draft") {
		t.Fatalf("q=draft before the rename found no document %s named draft-plan.md, or none in its title list", document.ID)
	}
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/artifacts/"+document.ID,
		map[string]any{"name": "zephyr-rollout.md"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("rename: status=%d body=%s", response.Code, response.Body.String())
	}
	if !found("zephyr") || !found("zephyr-roll") {
		t.Errorf("after the rename to zephyr-rollout.md, q=zephyr or q=zephyr-roll found no document %s", document.ID)
	}
	if titled("draft") {
		t.Errorf("after the rename to zephyr-rollout.md, the title list of q=draft still holds the document %s, whose old name alone held draft", document.ID)
	}
}

// A prefix or name match is held to every narrowing a match in the text is held to: the reader's
// visibility, the project, author and updated_since filters, and the query's operators, which
// read no prefix. `lodest` finds lodestone-atlas.md in the public project for bob, and not
// lodestone-vault.md in the private project he is not on; alice, who owns it, finds both, the
// positive control. The project filter finds lodestone-atlas.md alone, and an author who wrote
// neither, a date after both and the quoted `"lodest"` each find neither.
//
// Negative control: title scans without searchBM25Filters (searchBM25RankedTitleScan and
// searchBM25FewTitlesScan) answer both documents to alice for the author and the date, and the test
// fails. The names statement already holds bob's search to the projects he reads
// (TestTheNamesStatementCountsTheSearchsOwnProjects), so that control leaves bob's check passing.
func TestPrefixAndNameMatchesKeepEveryNarrowing(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXO")
	createSuggestionProject(t, handler, "PFXV")
	atlas := createProjectDocument(t, handler, "PFXO", "lodestone-atlas.md", "# Charts\n\nThe charts.\n")
	vault := createProjectDocument(t, handler, "PFXV", "lodestone-vault.md", "# Charts\n\nThe charts.\n")
	seedMember(t, database, deps, "bob", "full", "")
	accessWrite(t, database, "make PFXV private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "PFXV", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "PFXV", model.ProjectPrivate, by)
		return err
	})
	refreshVocabulary(t, ctx, database)
	search := func(login string, values url.Values) []string {
		values.Set("kind", "document")
		values.Set("keywords_only", "true")
		return searchRowsOf(prefixSearch(t, handler, login, values))
	}
	atlasHit, vaultHit := "document "+atlas.ID, "document "+vault.ID
	if hits := search("alice", url.Values{"q": {"lodest"}}); !slices.Contains(hits, atlasHit) || !slices.Contains(hits, vaultHit) {
		t.Fatalf("alice: q=lodest answered %v; want both %s and %s", hits, atlas.ID, vault.ID)
	}
	if hits := search("bob", url.Values{"q": {"lodest"}}); !slices.Contains(hits, atlasHit) || slices.Contains(hits, vaultHit) {
		t.Errorf("bob: q=lodest answered %v; want %s and not %s, of a private project he is not on", hits, atlas.ID, vault.ID)
	}
	for _, values := range []url.Values{
		{"q": {"lodest"}, "author": {"bob"}},
		{"q": {"lodest"}, "updated_since": {time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}},
		{"q": {`"lodest"`}},
	} {
		if hits := search("alice", values); slices.Contains(hits, atlasHit) || slices.Contains(hits, vaultHit) {
			t.Errorf("alice: %v answered %v; want neither document", values, hits)
		}
	}
	if hits := search("alice", url.Values{"q": {"lodest"}, "project": {"PFXO"}}); !slices.Contains(hits, atlasHit) || slices.Contains(hits, vaultHit) {
		t.Errorf("alice: q=lodest in PFXO answered %v; want %s alone", hits, atlas.ID)
	}
}

// The names statement counts the names that match in the projects the search reads
// (completionProjects), as its completions read them. Whether more match than the title list keeps
// (searchNames.many) chooses the read's title scans: the few names' scan, which reads the rows by
// their ctids, or the ordered title scans, which reach a name only through a word they order by.
// Nine documents named zeppelin in PFXZ match `zep`, and so does one in PFXH, zephyrine-notes.md:
// ten names, more than the keystroke tier's page of eight, for a search of every project, which
// reads the ordered scans. A keystroke search of PFXH alone, and one by a reader who sees PFXH
// alone, as a restricted member or a full member with PFXZ private does, each count that one name
// and read it by its ctid.
//
// Negative control: the names statement that counts over every project (its project test removed)
// reads ten names for both scoped searches, and the check fails.
func TestTheNamesStatementCountsTheSearchsOwnProjects(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	createSuggestionProject(t, handler, "PFXH")
	createSuggestionProject(t, handler, "PFXZ")
	createProjectDocument(t, handler, "PFXH", "zephyrine-notes.md", "# Notes\n\nPlain text.\n")
	for n := range 9 {
		createProjectDocument(t, handler, "PFXZ", fmt.Sprintf("zeppelin-%d.md", n), "# Notes\n\nPlain text.\n")
	}
	refreshVocabulary(t, ctx, database)
	documents, _ := parseSearchKinds([]string{"document"})
	engine, err := readSearchEngine(ctx, database.Pool, "zep")
	if err != nil {
		t.Fatalf("read the query zep: %v", err)
	}
	search := func(project string, viewer model.Viewer) searchParameters {
		return searchParameters{text: "zep", kinds: documents, limit: searchDefaultLimit, keywordsOnly: true, engine: &engine,
			project: project, who: model.Actor{Kind: "user", ID: "alice"}, viewer: viewer}
	}
	if every := namesForTest(t, ctx, database.Pool, search("", everyProjectViewer), engine); !every.many {
		t.Fatalf("a keystroke search of every project for zep reads %d names and many=%t; want the ten names more than a page of %d",
			len(every.items), every.many, searchKeystrokeTitleDepth)
	}
	for name, parameters := range map[string]searchParameters{
		"a search of PFXH":             search("PFXH", everyProjectViewer),
		"a reader who sees PFXH alone": search("", model.Viewer{Person: "bob", Open: true, Sees: []string{"PFXH"}, AnyPrivate: true}),
	} {
		if names := namesForTest(t, ctx, database.Pool, parameters, engine); names.many || len(names.items) != 1 {
			t.Errorf("%s: the names statement reads %d names and many=%t for zep; want PFXH's one name, zephyrine-notes.md, read by its ctid",
				name, len(names.items), names.many)
		}
	}
}

// A search of the present records its names statement as a step of its own, `names`, ok, before
// the bm25 read, in the keystroke tier and in the whole search: the step that reads the query's
// names through the index of the names' words and the last word's completions.
//
// Negative control: a runSearch that reads the names inside the bm25 read records no names step;
// seen failing so on main, whose records hold none.
func TestASearchRecordsItsNamesStep(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createSuggestionProject(t, handler, "PFXS")
	createProjectDocument(t, handler, "PFXS", "harbour-plan.md", "# Plan\n\nThe harbour plan.\n")
	for _, keywordsOnly := range []bool{true, false} {
		body := prefixSearch(t, handler, "alice", url.Values{"q": {"harbour-pl"}, "keywords_only": {strconv.FormatBool(keywordsOnly)}})
		served.detached.Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", body.SearchID)
		steps := searchStepNames(record.Steps)
		names, read := slices.Index(steps, "names"), slices.Index(steps, searchStepBM25Read)
		if names < 0 || read < names || record.Steps[names].Outcome != searchOutcomeOK {
			t.Errorf("keywords_only=%t: the record's steps are %+v; want names, ok, before %s", keywordsOnly, record.Steps, searchStepBM25Read)
		}
	}
}
