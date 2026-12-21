package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestBM25ReadRejectsPrivateCandidates checks the read itself, before its page joins candidates.
// Removing the owner filter must expose each private kind in the body and newest lists and both
// named kinds in each title-scan shape; otherwise a clean result would not exercise that arm.
func TestBM25ReadRejectsPrivateCandidates(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	document := createProjectDocument(t, f.handler, "VAULT", projectAccessWord+" handbook", "The "+projectAccessWord+" handbook.")
	ctx := context.Background()
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	for _, tc := range []struct {
		name, text, list string
		kinds            []string
		rankedTitle      bool
	}{
		{"body", projectAccessWord, searchListKeyword, []string{"issue", "document", "comment", "ask", "message"}, false},
		{"few titles", projectAccessWord, searchListTitle, []string{"issue", "document"}, false},
		{"ranked titles", projectAccessWord, searchListTitle, []string{"issue", "document"}, true},
		{"newest", "the -ferryboat", searchListKeyword, []string{"issue", "document", "comment", "ask", "message"}, false},
	} {
		for path := range searchBM25Paths {
			t.Run(fmt.Sprintf("%s on path %d", tc.name, path), func(t *testing.T) {
				requireBM25ReadRejectsPrivate(t, f, document.ID, viewer, tc.text, tc.list, tc.kinds, tc.rankedTitle, path)
			})
		}
	}
}

// requireBM25ReadRejectsPrivate is one row of TestBM25ReadRejectsPrivateCandidates: the read of
// text on path, its ranked title scans alone where rankedTitle, exposes each of kinds' private
// items in list without its owner filter and none with it.
func requireBM25ReadRejectsPrivate(t *testing.T, f projectAccessFixture, document string, viewer model.Viewer,
	text, list string, kinds []string, rankedTitle bool, path searchBM25Path,
) {
	t.Helper()
	ctx := context.Background()
	parameters := searchParameters{text: text, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
	statement := parameters.kinds.statements().bm25Read[path]
	if rankedTitle {
		statement = rankedTitleScansAlone(t, statement, parameters)
	}
	without := bm25ReadWithoutOwnerFilter(t, statement)
	control := bm25ReadAnswerOf(t, ctx, f.database, without, path, parameters)
	got := bm25ReadAnswerOf(t, ctx, f.database, statement, path, parameters)
	for _, kind := range kinds {
		private := map[string]bool{}
		for _, item := range f.items["VAULT"] {
			if strings.HasPrefix(item, kind+" ") {
				private[strings.TrimPrefix(item, kind+" ")] = true
			}
		}
		if kind == "document" {
			private[document] = true
		}
		found := false
		for i, id := range control.ids {
			if control.lists[i] == list && control.kinds[i] == kind && private[id] {
				found = true
			}
		}
		if !found {
			t.Errorf("control did not expose a private %s in %s", kind, list)
		}
		for i, id := range got.ids {
			if got.lists[i] == list && got.kinds[i] == kind && private[id] {
				t.Errorf("read exposed private %s %s in %s", kind, id, list)
			}
		}
	}
}

// Private candidates must not use places in a ranked or newest list before access is checked.
// The unfiltered control fills that list with a private crowd and loses OPEN's comment.
func TestBM25PrivateCrowdTakesNoCandidatePlace(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	ctx := context.Background()
	var publicComment string
	for _, item := range f.items["OPEN"] {
		if id, ok := strings.CutPrefix(item, "comment "); ok {
			publicComment = id
			break
		}
	}
	if publicComment == "" {
		t.Fatal("fixture has no public comment")
	}
	for i := range contracts.SearchKindDepth + 1 {
		searchComment(t, f.handler, "VAULT-1", "alice", fmt.Sprintf("%s%d", strings.Repeat(projectAccessWord+" ", 20), i))
	}
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	kinds, _ := parseSearchKinds([]string{"comment"})
	for _, query := range []string{projectAccessWord, "the -ferryboat"} {
		for path := range searchBM25Paths {
			t.Run(fmt.Sprintf("%s on path %d", query, path), func(t *testing.T) {
				parameters := searchParameters{text: query, kinds: kinds, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
				statement := parameters.kinds.statements().bm25Read[path]
				requirePublicCommentKept(t, ctx, f, statement, path, parameters, publicComment)
			})
		}
	}
}

// requirePublicCommentKept is one row of TestBM25PrivateCrowdTakesNoCandidatePlace: statement, a
// read on path, without its owner filter loses publicComment to the private crowd, and with it
// keeps it.
func requirePublicCommentKept(t *testing.T, ctx context.Context, f projectAccessFixture, statement string, path searchBM25Path,
	parameters searchParameters, publicComment string) {
	t.Helper()
	without := bm25ReadWithoutOwnerFilter(t, statement)
	control := bm25ReadAnswerOf(t, ctx, f.database, without, path, parameters)
	got := bm25ReadAnswerOf(t, ctx, f.database, statement, path, parameters)
	contains := func(read searchBM25Read) bool {
		for i, id := range read.ids {
			if read.lists[i] == searchListKeyword && read.kinds[i] == "comment" && id == publicComment {
				return true
			}
		}
		return false
	}
	if contains(control) {
		t.Fatal("unfiltered control still found OPEN's comment; the crowd did not fill the list")
	}
	if !contains(got) {
		t.Fatal("private candidates displaced OPEN's comment")
	}
}

// TestBM25NamedKeyChecksAccess exercises the named-key branch without a read candidate. Its
// control removes that branch's access predicate and must expose the private issue.
func TestBM25NamedKeyChecksAccess(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	ctx := context.Background()
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	p := searchParameters{text: "VAULT-1", ownKeys: []string{"VAULT-1"}, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
	statement := p.kinds.statements().keyword
	predicate := searchOneProject.ofReadable("i.project_key")
	if !strings.Contains(statement, predicate) {
		t.Fatal("named-key statement has no access predicate for the control to remove")
	}
	// The page binds the count statement's answer (searchBM25Totals); what it counts is no part of
	// the access test, so the read and the count are those of a read that found nothing.
	var counted int64
	arguments := searchBM25StatementArguments(searchQueryArguments(ctx, p), searchBM25Read{matched: &counted})
	control := readStatementAnswer(t, ctx, f.database, strings.Replace(statement, predicate, "true", 1), arguments, nil)
	if !slices.Contains(control.items, "issue/VAULT-1") {
		t.Fatalf("control did not expose VAULT-1: %v", control.items)
	}
	got := readStatementAnswer(t, ctx, f.database, statement, arguments, nil)
	if slices.Contains(got.items, "issue/VAULT-1") {
		t.Errorf("named-key arm exposed VAULT-1: %v", got.items)
	}
}

// A key in a longer query that names an issue the reader may not see changes nothing of the
// answer: the issue arm narrows the issues a query names by the reader's access (searchBM25Legs),
// so bob's answer to the key of VAULT's issue beside a word holds no VAULT item, and his keystroke
// answer is the keyword statement's answer to the same words with no key read at all. alice, who
// may read VAULT, is the control: the same query lists VAULT-1 first for her, so the key is read.
func TestSearchKeyOfAnIssueTheReaderMayNotSeeChangesNothing(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	ctx := context.Background()
	query := "VAULT-1 " + projectAccessWord
	search := func(t *testing.T, login, suffix string) displaymodel.SearchResponse {
		t.Helper()
		response := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/search?"+url.Values{"q": {query}}.Encode()+suffix, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s searches %q: status=%d body=%s", login, query, response.Code, response.Body.String())
		}
		return decodeBody[displaymodel.SearchResponse](t, response)
	}
	for _, mode := range []struct{ name, suffix string }{{"full search", ""}, {"keywords_only", "&keywords_only=true"}} {
		t.Run(mode.name, func(t *testing.T) {
			if alice := search(t, "alice", mode.suffix); len(alice.Results) == 0 || alice.Results[0].Kind != "issue" ||
				alice.Results[0].ID != "VAULT-1" || alice.Results[0].Rank < searchOwnKeyLead {
				t.Fatalf("alice's answer = %v, want VAULT-1 first by the lead of an issue the query names, or bob's answer below decides nothing",
					searchRowsOf(alice))
			}
			// bob's answer holds OPEN's issue, which holds the word, so an empty answer fails here
			// rather than passing the check for VAULT's items, and no row of it has the lead.
			answer := search(t, "bob", mode.suffix)
			bob := searchRowsOf(answer)
			if !slices.Contains(bob, "issue OPEN-1") {
				t.Fatalf("bob's answer = %v, want OPEN-1, which holds %s", bob, projectAccessWord)
			}
			for index, row := range bob {
				if slices.Contains(f.items["VAULT"], row) || answer.Results[index].Rank >= searchOwnKeyLead {
					t.Fatalf("bob's answer = %v, want no VAULT item and no row at the lead of a named issue, and %s at %v is one",
						bob, row, answer.Results[index].Rank)
				}
			}
		})
	}

	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	engine, err := readSearchEngine(ctx, f.database.Pool, query)
	if err != nil {
		t.Fatal(err)
	}
	missing, err := f.served.prepareSearchOfThePresent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	unnamed, err := f.served.runKeywordSearch(ctx, searchParameters{text: query, limit: searchDefaultLimit, keywordsOnly: true,
		who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer, engine: &engine, missingIndexes: missing}, searchStatementBound)
	if err != nil {
		t.Fatal(err)
	}
	if len(unnamed.Results) == 0 {
		t.Fatalf("the words alone answer bob nothing, so the comparison decides nothing")
	}
	named := search(t, "bob", "&keywords_only=true")
	if named.Total != unnamed.Total || named.Reachable != unnamed.Reachable || len(named.Results) != len(unnamed.Results) {
		t.Fatalf("bob's answer: %d results, total %d, reachable %d; the words with no key read: %d, %d, %d",
			len(named.Results), named.Total, named.Reachable, len(unnamed.Results), unnamed.Total, unnamed.Reachable)
	}
	for index, result := range named.Results {
		if want := unnamed.Results[index]; result.Kind != want.Kind || result.ID != want.ID || result.Rank != want.Rank {
			t.Fatalf("bob's result %d is the %s %s at %v; the words with no key read answer the %s %s at %v",
				index, result.Kind, result.ID, result.Rank, want.Kind, want.ID, want.Rank)
		}
	}
}
