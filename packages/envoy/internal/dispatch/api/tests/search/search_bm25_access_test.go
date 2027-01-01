//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestBM25ReadRejectsPrivateCandidates(t *testing.T) {
	t.Parallel()
	bm25ReadRejectsPrivateCandidates(t, kindLists)
}

// TestBM25ReadRejectsPrivateCandidatesOnTheOneKeywordList reads the same candidates with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestBM25ReadRejectsPrivateCandidatesOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	bm25ReadRejectsPrivateCandidates(t, oneList)
}

func bm25ReadRejectsPrivateCandidates(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	f := testserver.SeedProjectAccess(t, true)
	document := testserver.CreateProjectDocument(t, f.Handler, "VAULT", apitest.ProjectAccessWord+" handbook", "The "+apitest.ProjectAccessWord+" handbook.")
	ctx := context.Background()
	viewer, err := access.Resolve(ctx, f.Database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	for _, tc := range []struct {
		name, text, list string
		kinds            []string
		rankedTitle      bool
	}{
		{"body", apitest.ProjectAccessWord, searchkit.SearchListKeywordForTest, []string{"issue", "document", "comment", "ask", "message"}, false},
		{"few titles", apitest.ProjectAccessWord, searchkit.SearchListTitleForTest, []string{"issue", "document"}, false},
		{"ranked titles", apitest.ProjectAccessWord, searchkit.SearchListTitleForTest, []string{"issue", "document"}, true},
		{"newest", "the -ferryboat", searchkit.SearchListKeywordForTest, []string{"issue", "document", "comment", "ask", "message"}, false},
	} {
		for path := range searchkit.SearchBM25PathsForTest {
			t.Run(fmt.Sprintf("%s on path %d", tc.name, path), func(t *testing.T) {
				requireBM25ReadRejectsPrivate(t, f, document.ID, viewer, tc.text, tc.list, tc.kinds, tc.rankedTitle, path, lists)
			})
		}
	}
}

func requireBM25ReadRejectsPrivate(t *testing.T, f testserver.ProjectAccessFixture, document string, viewer model.Viewer,
	text, list string, kinds []string, rankedTitle bool, path searchkit.SearchBM25PathForTest, lists searchkit.SearchKeywordListsForTest,
) {
	t.Helper()
	ctx := context.Background()
	parameters := onLists(t, f.Database, authorOnItsPath(*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: text, Limit: searchkit.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "bob"}, Viewer: viewer}), path, "alice"), lists)
	statement := testserver.Bm25ReadOn(parameters, path)
	if rankedTitle {
		statement = rankedTitleScansAlone(t, statement, parameters, "issue", "document")
	}
	without := bm25ReadWithoutOwnerFilter(t, statement)
	control := bm25ReadAnswerOf(t, ctx, f.Database, without, path, parameters)
	got := bm25ReadAnswerOf(t, ctx, f.Database, statement, path, parameters)
	for _, kind := range kinds {
		private := map[string]bool{}
		for _, item := range f.Items["VAULT"] {
			if strings.HasPrefix(item, kind+" ") {
				private[strings.TrimPrefix(item, kind+" ")] = true
			}
		}
		if kind == "document" {
			private[document] = true
		}
		found := false
		for i, id := range searchkit.SearchBM25ReadIdsForTest(&control) {
			if searchkit.SearchBM25ReadListsForTest(&control)[i] == list && searchkit.SearchBM25ReadKindsForTest(&control)[i] == kind && private[id] {
				found = true
			}
		}
		if !found {
			t.Errorf("control did not expose a private %s in %s", kind, list)
		}
		for i, id := range searchkit.SearchBM25ReadIdsForTest(&got) {
			if searchkit.SearchBM25ReadListsForTest(&got)[i] == list && searchkit.SearchBM25ReadKindsForTest(&got)[i] == kind && private[id] {
				t.Errorf("read exposed private %s %s in %s", kind, id, list)
			}
		}
	}
}

func TestBM25PrivateCrowdTakesNoCandidatePlace(t *testing.T) {
	t.Parallel()
	bm25PrivateCrowdTakesNoCandidatePlace(t, kindLists)
}

// TestBM25PrivateCrowdTakesNoCandidatePlaceOnTheOneKeywordList reads beside a larger crowd with
// DISPATCH_SEARCH_KEYWORD_LIST=one, once while its rows are noted as unwritten and once after the
// indexes are written out.
func TestBM25PrivateCrowdTakesNoCandidatePlaceOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	bm25PrivateCrowdTakesNoCandidatePlace(t, oneList)
}

func bm25PrivateCrowdTakesNoCandidatePlace(t *testing.T, lists searchkit.SearchKeywordListsForTest) {
	t.Helper()
	crowd, states := contracts.SearchKindDepth+1, []string{"as they were saved"}
	if lists == oneList {
		crowd, states = searchkit.SearchKeywordListMatches+1, append(states, "written out")
	}
	f := testserver.SeedProjectAccess(t, true)
	ctx := context.Background()
	var publicComment string
	for _, item := range f.Items["OPEN"] {
		if id, ok := strings.CutPrefix(item, "comment "); ok {
			publicComment = id
			break
		}
	}
	if publicComment == "" {
		t.Fatal("fixture has no public comment")
	}
	for i := range crowd {
		apitest.SearchComment(t, f.Handler, "VAULT-1", "alice", fmt.Sprintf("%s%d", strings.Repeat(apitest.ProjectAccessWord+" ", 20), i))
	}
	viewer, err := access.Resolve(ctx, f.Database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	kinds, _ := search.ParseSearchKindsForTest([]string{"comment"})
	apitest.DrainSearchItems(t, ctx, f.Database)
	for _, state := range states {
		if state == "written out" {
			spillSearchIndexes(t, f.Database)
		}
		for _, query := range []string{apitest.ProjectAccessWord, "the -ferryboat"} {
			for path := range searchkit.SearchBM25PathsForTest {
				t.Run(fmt.Sprintf("%s on path %d, the rows %s", query, path, state), func(t *testing.T) {
					parameters := onLists(t, f.Database, authorOnItsPath(*searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: query, Kinds: kinds, Who: model.Actor{Kind: "user", ID: "bob"}, Viewer: viewer}), path, "alice"), lists)
					statement := testserver.Bm25ReadOn(parameters, path)
					requirePublicCommentKept(t, ctx, f, statement, path, parameters, publicComment)
				})
			}
		}
	}
}

func requirePublicCommentKept(t *testing.T, ctx context.Context, f testserver.ProjectAccessFixture, statement string, path searchkit.SearchBM25PathForTest,
	parameters searchkit.SearchParametersForTest, publicComment string) {
	t.Helper()
	without := bm25ReadWithoutOwnerFilter(t, statement)
	control := bm25ReadAnswerOf(t, ctx, f.Database, without, path, parameters)
	got := bm25ReadAnswerOf(t, ctx, f.Database, statement, path, parameters)
	contains := func(read searchkit.SearchBM25ReadForTest) bool {
		for i, id := range searchkit.SearchBM25ReadIdsForTest(&read) {
			if searchkit.SearchBM25ReadListsForTest(&read)[i] == searchkit.SearchListKeywordForTest && searchkit.SearchBM25ReadKindsForTest(&read)[i] == "comment" && id == publicComment {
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
	f := testserver.SeedProjectAccess(t, true)
	ctx := context.Background()
	viewer, err := access.Resolve(ctx, f.Database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	p := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "VAULT-1", OwnKeys: []string{"VAULT-1"}, Limit: searchkit.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "bob"}, Viewer: viewer})
	for _, lists := range []searchkit.SearchKeywordListsForTest{kindLists, oneList} {
		requireNamedKeyChecksAccess(t, ctx, f, p, searchkit.SearchStatementsKeywordForTest(searchkit.SearchKindsStatementsOfForTest((*searchkit.SearchParametersKindsForTest(&p)), lists)))
	}
}

func requireNamedKeyChecksAccess(t *testing.T, ctx context.Context, f testserver.ProjectAccessFixture, p searchkit.SearchParametersForTest, statement string) {
	t.Helper()
	predicate := searchkit.SearchProjectScopeOfReadableForTest(searchkit.SearchOneProjectForTest, "i.project_key")
	if !strings.Contains(statement, predicate) {
		t.Fatal("named-key statement has no access predicate for the control to remove")
	}
	var counted int64
	arguments := searchkit.SearchBM25StatementArgumentsForTest(searchkit.SearchQueryArgumentsForTest(ctx, p), *searchkit.NewSearchBM25ReadForTest(core.SearchBM25ReadFieldsForTest{Matched: &counted}), true)
	control := apitest.ReadStatementAnswer(t, ctx, f.Database, strings.Replace(statement, predicate, "true", 1), arguments, nil)
	if !slices.Contains(control.Items, "issue/VAULT-1") {
		t.Fatalf("control did not expose VAULT-1: %v", control.Items)
	}
	got := apitest.ReadStatementAnswer(t, ctx, f.Database, statement, arguments, nil)
	if slices.Contains(got.Items, "issue/VAULT-1") {
		t.Errorf("named-key arm exposed VAULT-1: %v", got.Items)
	}
}
