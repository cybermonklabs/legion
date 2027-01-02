//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAReadOfResultsLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	const commit = "9191919191919191919191919191919191919191"
	for name, read := range map[string]func(context.Context, *testing.T, *testserver.AfterMergeRig, string) error{
		"the results": func(_ context.Context, t *testing.T, rig *testserver.AfterMergeRig, issue string) error {
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
			if response.Code != http.StatusOK {
				return fmt.Errorf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
			}
			return nil
		},
		"the lines": func(ctx context.Context, _ *testing.T, rig *testserver.AfterMergeRig, issue string) error {
			_, err := checkkit.Of(rig.Served.Server).ReadChecks(ctx, checkkit.ChecksAsk{Issue: issue})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "A merge with no stored base", apitest.AfterMergeChecks+
				"\n:::check{#k1 when=\"before_merge\"}\nThe work answers at its head.\n:::\n")
			rig.Record(t, issue, "k1", "tester", "pass", commit)
			other := openPullOfAnotherIssue(t, rig, 9, commit)
			rig.Github.SetPull(70, apitest.AfterMergePull(issue, 70, afterMergeH1, "legion/"+issue, "main", apitest.AfterMergeM, afterMergeT), 0)
			apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, "merged", issue, "")

			testserver.AwaitSettledDocuments(t, rig.Database)
			storetest.RequireOneTimeToGiveWay(t, rig.Database, store.IssueOwner(other), store.IssueOwner(issue), func(ctx context.Context) error {
				return read(ctx, t, rig, issue)
			})
		})
	}
}

func TestACloseOfSeveralIssuesLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name, method, state string
		path                func(key string) string
	}{
		{"a status change", http.MethodPost, "status", apitest.LegionStatusChangePath},
		{"a state write", http.MethodPut, "state", apitest.IssueStatePath},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			parent := rig.Issue(t, "The parent that is closed", answersAtItsHead("k1"))
			child := rig.Issue(t, "Its child", answersAtItsHead("k2"))
			apitest.RequireTaken(t, "put the child under its parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
				"/api/v2/issues/"+child, map[string]any{"parent": parent}, "alice"), http.StatusOK)
			busy := make([]store.Owner, 0, 2)
			for index, closing := range []struct{ issue, check string }{{child, "k2"}, {parent, "k1"}} {
				commit, head := strings.Repeat(fmt.Sprint(index+7), 40), strings.Repeat(fmt.Sprint(index+1), 40)
				rig.Record(t, closing.issue, closing.check, "tester", "pass", commit)
				other := openPullOfAnotherIssue(t, rig, index+9, commit)
				merged, merge := 70+index, strings.Repeat(fmt.Sprint(index+3), 40)
				rig.Github.SetPull(merged, apitest.AfterMergePull(closing.issue, merged, head, "legion/"+closing.issue, "main", merge, afterMergeT), 0)
				apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", merged, head, "merged", closing.issue, "")
				rig.Record(t, closing.issue, closing.check, "tester", "pass", head)
				busy = append(busy, store.IssueOwner(other))
			}

			testserver.AwaitSettledDocuments(t, rig.Database)
			storetest.RequireOneTimeToGiveWay(t, rig.Database, busy[0], busy[1], func(context.Context) error {
				response := apitest.DispatchRequest(t, rig.Handler, route.method, route.path(parent),
					map[string]any{route.state: "done", "include_children": true}, "alice")
				if response.Code != http.StatusOK {
					return fmt.Errorf("close %s with its child: status=%d body=%s", parent, response.Code, response.Body.String())
				}
				return nil
			})
		})
	}
}

func openPullOfAnotherIssue(t *testing.T, rig *testserver.AfterMergeRig, number int, commit string) string {
	t.Helper()
	other := rig.Issue(t, "The issue of the commit's pull request", apitest.AfterMergeChecks)
	open := apitest.AfterMergePull(other, number, commit, "legion/"+other, "main", "", afterMergeT)
	open["state"], open["merged"], open["merged_at"], open["updated_at"] = "open", false, nil, afterMergeT
	rig.Github.SetCommitPulls(commit, open)
	return other
}

func answersAtItsHead(check string) string {
	return ":::check{#" + check + " when=\"before_merge\"}\nThe work answers at its head.\n:::\n"
}
