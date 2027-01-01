//go:build testhooks

package issuelists_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issuelist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func writeListingPlanWorld(t *testing.T, handler http.Handler, database *store.Store, settle func(), project, other string, count int) (asof.Cut, cutBulkTemplate) {
	t.Helper()
	for _, key := range []string{project, other} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": "A listing at a cut, planned " + key}, "alice")
	}
	parentA := apitest.CreateAtCutIssue(t, handler, project, "A parent", nil)
	parentB := apitest.CreateAtCutIssue(t, handler, project, "Another parent", nil)
	apitest.CreateAtCutIssue(t, handler, project, "A child of the first parent", map[string]any{"parent": parentA})
	apitest.CreateAtCutIssue(t, handler, project, "A child of the second parent", map[string]any{"parent": parentB})
	moved := apitest.CreateAtCutIssue(t, handler, project, "A child moved to the second parent before the cut", map[string]any{"parent": parentA})
	closed := apitest.CreateAtCutIssue(t, handler, project, "A closed child of the first parent", map[string]any{"parent": parentA})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+moved, map[string]any{"parent": parentB}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice")
	cut := apitest.CutAfterSettling(t, database, settle)
	template := readCutBulkTemplate(t, database)
	for _, key := range []string{project, other} {
		writeListingPlanBulk(t, database, template, cut, key, 1001, count)
	}
	vacuumCutTables(t, database)
	return cut, template
}

func writeListingPlanBulk(t *testing.T, database *store.Store, template cutBulkTemplate, cut asof.Cut, project string, first, count int) {
	t.Helper()
	cutBulk{project: project, first: first, count: count, title: `'A bulk issue ' || n`, states: []cutBulkState{{
		at: cut.Literal() + ` - interval '3 hours'`, parent: groupParent(project, first), blocked: nextBlocker(project, first, first+count-1),
	}}}.Write(t, database, template)
}

func atMostMains(tb testing.TB, name string, head, main float64) {
	tb.Helper()
	if limit := main*1.005 + 10; head > limit {
		tb.Errorf("%s read %.0f shared blocks at the cut, want at most %.0f: main's text read %.0f", name, head, limit, main)
	}
}

// If this test fails because it is brittle, delete it.
func TestNoListingTextAtACutReadsMoreThanMains(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project, other = "AOLR", "AOLQ"
	cut, _ := writeListingPlanWorld(t, handler, database, settle, project, other, 1500)
	byRank := issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank})
	mainUnpaged := mainListingAtCut(issues.IssueListProjectFilterForTest, issues.IssueListOrderForTest, false)
	texts := []struct {
		name, text, main string
		args             []any
	}{
		{"the page of one project", issues.ListingTextsPagedAtCutForTest(&issues.ListingTextsV1ForTest), mainListingAtCut(issues.IssueListProjectFilterForTest, issues.IssueListOrderForTest, true), listingAtCutPageArgs(project, 50, 0)},
		{"the page of every project", issues.ListingTextsPagedAtCutForTest(&issues.ListingTextsV1ForTest), mainListingAtCut(issues.IssueListProjectFilterForTest, issues.IssueListOrderForTest, true), listingAtCutPageArgs("", 50, 0)},
		{"the page of one project in the board order", issues.ListingTextsPagedAtCutForTest(&issues.RankProjectListingsV1ForTest), mainListingAtCut(`(i.project_key = $1::text)`, byRank, true), listingAtCutPageArgs(project, 50, 0)},
		{"the page of every project in the board order", issues.ListingTextsPagedAtCutForTest(&issues.RankListingsV1ForTest), mainListingAtCut(`($1::text = '')`, byRank, true), listingAtCutPageArgs("", 50, 0)},
	}
	for _, text := range texts {
		head, main, headArgs := apitest.BoundAtCut(t, text.text, cut), apitest.BoundAtCut(t, text.main, cut), withListingCut(text.args, cut)
		answer := atCutListingRows(t, database, head, headArgs)
		requireSameAnswers(t, text.name+" at the cut", answer, atCutListingRows(t, database, main, text.args))
		if len(answer) == 0 {
			t.Errorf("%s answered no rows at the cut: the fixture did not reach the comparison", text.name)
		}
		headBlocks, _ := apitest.SharedBlocks(t, database, head, headArgs...)
		mainBlocks, _ := apitest.SharedBlocks(t, database, main, text.args...)
		t.Logf("%s: %d rows, %.0f shared blocks, main's text %.0f", text.name, len(answer), headBlocks, mainBlocks)
		atMostMains(t, text.name, headBlocks, mainBlocks)
	}

	unpaged := listingAtCutPageArgs("", 0, 0)[:issues.IssueListFiltersParametersForTest]
	lateral := strings.Replace(mainUnpaged, mainListingProgressGrouped, issuekit.IssueProgressLateralAtCutForTest, 1)
	if lateral == mainUnpaged {
		t.Fatal("the control found no grouped read in main's unpaged listing at a cut to put the lateral in")
	}
	control, main := apitest.BoundAtCut(t, lateral, cut), apitest.BoundAtCut(t, mainUnpaged, cut)
	requireSameAnswers(t, "the control at the cut", atCutListingRows(t, database, control, unpaged), atCutListingRows(t, database, main, unpaged))
	controlBlocks, _ := apitest.SharedBlocks(t, database, control, unpaged...)
	mainBlocks, _ := apitest.SharedBlocks(t, database, main, unpaged...)
	explaintest.RequireControlFails(t, "the unpaged listing of every project with the lateral", "the control",
		"a listing text that reads no more than main's from one that probes each row's candidates",
		fmt.Appendf(nil, "the control read %.0f shared blocks, main's text %.0f", controlBlocks, mainBlocks),
		func(tb testing.TB) {
			atMostMains(tb, "the unpaged listing of every project with the lateral", controlBlocks, mainBlocks)
		})
}
