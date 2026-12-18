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
		t.Run(tc.name, func(t *testing.T) {
			parameters := searchParameters{text: tc.text, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer,
				keywordsOnly: tc.keystroke}
			if tc.rankedTitle {
				parameters = rankedTitleScansAlone(t, ctx, f.database, parameters)
			}
			statement := parameters.kinds.statements().bm25Read
			without := bm25ReadWithoutOwnerFilter(t, statement)
			control := bm25ReadAnswerOf(t, ctx, f.database, without, parameters)
			got := bm25ReadAnswerOf(t, ctx, f.database, statement, parameters)
			for _, kind := range tc.kinds {
				private := map[string]bool{}
				for _, item := range f.items["VAULT"] {
					if strings.HasPrefix(item, kind+" ") {
						private[strings.TrimPrefix(item, kind+" ")] = true
					}
				}
				if kind == "document" {
					private[document.ID] = true
				}
				found := false
				for i, id := range control.ids {
					if control.lists[i] == tc.list && control.kinds[i] == kind && private[id] {
						found = true
					}
				}
				if !found {
					t.Errorf("control did not expose a private %s in %s", kind, tc.list)
				}
				for i, id := range got.ids {
					if got.lists[i] == tc.list && got.kinds[i] == kind && private[id] {
						t.Errorf("read exposed private %s %s in %s", kind, id, tc.list)
					}
				}
			}
		})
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
		t.Run(query, func(t *testing.T) {
			parameters := searchParameters{text: query, kinds: kinds, who: model.Actor{Kind: "user", ID: "bob"}, viewer: viewer}
			statement := parameters.kinds.statements().bm25Read
			without := bm25ReadWithoutOwnerFilter(t, statement)
			control := bm25ReadAnswerOf(t, ctx, f.database, without, parameters)
			got := bm25ReadAnswerOf(t, ctx, f.database, statement, parameters)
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
		})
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
