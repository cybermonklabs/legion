package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestBM25ReadRejectsPrivateCandidates checks the read itself, before its page joins candidates.
// Removing the owner filter must expose each private kind in the body and newest lists and both
// named kinds in each title-scan shape; otherwise a clean result would not exercise that arm. The
// completion case is a keystroke search of the word's start, whose body list only the completion
// scans fill (searchBM25CompletionScan). Negative control: a completion scan without its filters
// exposes a private item of every kind there; seen failing so.
func TestBM25ReadRejectsPrivateCandidates(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	document := createProjectDocument(t, f.handler, "VAULT", projectAccessWord+" handbook", "The "+projectAccessWord+" handbook.")
	ctx := context.Background()
	drainSearchItems(t, ctx, f.database)
	RefreshEverySearchTermStats(ctx, f.database.Pool)
	viewer, err := access.Resolve(ctx, f.database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	for _, tc := range []struct {
		name, text, list       string
		kinds                  []string
		rankedTitle, keystroke bool
	}{
		{"body", projectAccessWord, searchListKeyword, []string{"issue", "document", "comment", "ask", "message"}, false, false},
		{"few titles", projectAccessWord, searchListTitle, []string{"issue", "document"}, false, false},
		{"ranked titles", projectAccessWord, searchListTitle, []string{"issue", "document"}, true, false},
		{"newest", "the -ferryboat", searchListKeyword, []string{"issue", "document", "comment", "ask", "message"}, false, false},
		{"completion", projectAccessWord[:6], searchListKeyword, []string{"issue", "document", "comment", "ask", "message"}, false, true},
	} {
		for path := range searchBM25Paths {
			t.Run(fmt.Sprintf("%s on path %d", tc.name, path), func(t *testing.T) {
				requireBM25ReadRejectsPrivate(t, f, document.ID, viewer, tc.text, tc.list, tc.kinds, tc.rankedTitle, tc.keystroke, path)
			})
		}
	}
}

// requireBM25ReadRejectsPrivate is one row of TestBM25ReadRejectsPrivateCandidates: the read of
// text on path, in the keystroke tier where keystroke, its ranked title scans alone where
// rankedTitle, exposes each of kinds' private items in list without its owner filter and none with
// it. The names statement counts only the names of the projects its reader sees
// (TestTheNamesStatementCountsTheSearchsOwnProjects), so a title list reads the names it answers for
// the server's viewer, VAULT's among them, and the read's owner filter is what holds them out.
func requireBM25ReadRejectsPrivate(t *testing.T, f projectAccessFixture, document string, viewer model.Viewer,
	text, list string, kinds []string, rankedTitle, keystroke bool, path searchBM25Path,
) {
	t.Helper()
	ctx := context.Background()
	parameters := searchParameters{text: text, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer,
		keywordsOnly: keystroke}
	var names *searchNames
	switch {
	case rankedTitle:
		ranked := rankedTitleScansAlone(t, ctx, f.database, parameters)
		names = &ranked
	case list == searchListTitle:
		engine, err := readSearchEngine(ctx, f.database.Pool, text)
		if err != nil {
			t.Fatalf("read %q: %v", text, err)
		}
		every := parameters
		every.viewer = everyProjectViewer
		found := namesForTest(t, ctx, f.database.Pool, every, engine)
		names = &found
	}
	statement := parameters.kinds.statements().bm25Read[path]
	without := bm25ReadWithoutOwnerFilter(t, statement)
	control := bm25ReadAnswerWith(t, ctx, f.database, without, path, parameters, names)
	got := bm25ReadAnswerWith(t, ctx, f.database, statement, path, parameters, names)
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
