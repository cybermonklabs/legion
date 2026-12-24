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

func TestBM25ReadRejectsPrivateCandidates(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	document := createProjectDocument(t, f.handler, "VAULT", projectAccessWord+" handbook", "The "+projectAccessWord+" handbook.")
	ctx := context.Background()
	refreshVocabulary(t, ctx, f.database)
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

func requireBM25ReadRejectsPrivate(t *testing.T, f projectAccessFixture, document string, viewer model.Viewer,
	text, list string, kinds []string, rankedTitle, keystroke bool, path searchBM25Path,
) {
	t.Helper()
	ctx := context.Background()
	parameters := searchParameters{text: text, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
	parameters.keywordsOnly = keystroke
	statement := parameters.kinds.statements().bm25Read[path]
	var names *searchNames
	if list == searchListTitle {
		engine, err := readSearchEngine(ctx, f.database.Pool, text)
		if err != nil {
			t.Fatalf("read %q: %v", text, err)
		}
		// Include the private names in the inputs so the control reaches the SQL owner filter.
		every := parameters
		every.viewer = everyProjectViewer
		found := namesForBM25Test(t, ctx, f.database.Pool, every, engine)
		found.many = rankedTitle
		names = &found
	}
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

// If this test fails because it is brittle, delete it.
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
