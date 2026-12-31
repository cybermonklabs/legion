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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestBM25ReadRejectsPrivateCandidates(t *testing.T) {
	t.Parallel()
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
		{"body", apitest.ProjectAccessWord, core.SearchListKeywordForTest, []string{"issue", "document", "comment", "ask", "message"}, false},
		{"few titles", apitest.ProjectAccessWord, core.SearchListTitleForTest, []string{"issue", "document"}, false},
		{"ranked titles", apitest.ProjectAccessWord, core.SearchListTitleForTest, []string{"issue", "document"}, true},
		{"newest", "the -ferryboat", core.SearchListKeywordForTest, []string{"issue", "document", "comment", "ask", "message"}, false},
	} {
		for path := range core.SearchBM25PathsForTest {
			t.Run(fmt.Sprintf("%s on path %d", tc.name, path), func(t *testing.T) {
				requireBM25ReadRejectsPrivate(t, f, document.ID, viewer, tc.text, tc.list, tc.kinds, tc.rankedTitle, path)
			})
		}
	}
}

func requireBM25ReadRejectsPrivate(t *testing.T, f testserver.ProjectAccessFixture, document string, viewer model.Viewer,
	text, list string, kinds []string, rankedTitle bool, path core.SearchBM25PathForTest,
) {
	t.Helper()
	ctx := context.Background()
	parameters := authorOnItsPath(*core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: text, Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "bob"}, Viewer: viewer}), path, "alice")
	statement := core.SearchStatementsBm25ReadForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters))))[path]
	if rankedTitle {
		statement = rankedTitleScansAlone(t, statement, parameters)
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
		for i, id := range core.SearchBM25ReadIdsForTest(&control) {
			if core.SearchBM25ReadListsForTest(&control)[i] == list && core.SearchBM25ReadKindsForTest(&control)[i] == kind && private[id] {
				found = true
			}
		}
		if !found {
			t.Errorf("control did not expose a private %s in %s", kind, list)
		}
		for i, id := range core.SearchBM25ReadIdsForTest(&got) {
			if core.SearchBM25ReadListsForTest(&got)[i] == list && core.SearchBM25ReadKindsForTest(&got)[i] == kind && private[id] {
				t.Errorf("read exposed private %s %s in %s", kind, id, list)
			}
		}
	}
}

func TestBM25PrivateCrowdTakesNoCandidatePlace(t *testing.T) {
	t.Parallel()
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
	for i := range contracts.SearchKindDepth + 1 {
		apitest.SearchComment(t, f.Handler, "VAULT-1", "alice", fmt.Sprintf("%s%d", strings.Repeat(apitest.ProjectAccessWord+" ", 20), i))
	}
	viewer, err := access.Resolve(ctx, f.Database.Pool, model.BrowserActor("bob"))
	if err != nil {
		t.Fatalf("resolve bob: %v", err)
	}
	kinds, _ := search.ParseSearchKindsForTest([]string{"comment"})
	for _, query := range []string{apitest.ProjectAccessWord, "the -ferryboat"} {
		for path := range core.SearchBM25PathsForTest {
			t.Run(fmt.Sprintf("%s on path %d", query, path), func(t *testing.T) {
				parameters := authorOnItsPath(*core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: query, Kinds: kinds, Who: model.Actor{Kind: "user", ID: "bob"}, Viewer: viewer}), path, "alice")
				statement := core.SearchStatementsBm25ReadForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters))))[path]
				requirePublicCommentKept(t, ctx, f, statement, path, parameters, publicComment)
			})
		}
	}
}

func requirePublicCommentKept(t *testing.T, ctx context.Context, f testserver.ProjectAccessFixture, statement string, path core.SearchBM25PathForTest,
	parameters core.SearchParametersForTest, publicComment string) {
	t.Helper()
	without := bm25ReadWithoutOwnerFilter(t, statement)
	control := bm25ReadAnswerOf(t, ctx, f.Database, without, path, parameters)
	got := bm25ReadAnswerOf(t, ctx, f.Database, statement, path, parameters)
	contains := func(read core.SearchBM25ReadForTest) bool {
		for i, id := range core.SearchBM25ReadIdsForTest(&read) {
			if core.SearchBM25ReadListsForTest(&read)[i] == core.SearchListKeywordForTest && core.SearchBM25ReadKindsForTest(&read)[i] == "comment" && id == publicComment {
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
	p := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "VAULT-1", OwnKeys: []string{"VAULT-1"}, Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "bob"}, Viewer: viewer})
	statement := core.SearchStatementsKeywordForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&p))))
	predicate := core.SearchProjectScopeOfReadableForTest(core.SearchOneProjectForTest, "i.project_key")
	if !strings.Contains(statement, predicate) {
		t.Fatal("named-key statement has no access predicate for the control to remove")
	}
	var counted int64
	arguments := core.SearchBM25StatementArgumentsForTest(core.SearchQueryArgumentsForTest(ctx, p), *core.NewSearchBM25ReadForTest(core.SearchBM25ReadFieldsForTest{Matched: &counted}), true)
	control := apitest.ReadStatementAnswer(t, ctx, f.Database, strings.Replace(statement, predicate, "true", 1), arguments, nil)
	if !slices.Contains(control.Items, "issue/VAULT-1") {
		t.Fatalf("control did not expose VAULT-1: %v", control.Items)
	}
	got := apitest.ReadStatementAnswer(t, ctx, f.Database, statement, arguments, nil)
	if slices.Contains(got.Items, "issue/VAULT-1") {
		t.Errorf("named-key arm exposed VAULT-1: %v", got.Items)
	}
}
