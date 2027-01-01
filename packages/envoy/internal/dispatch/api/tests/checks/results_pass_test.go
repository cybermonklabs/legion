//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAReadOfResultsLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	const commit = "9191919191919191919191919191919191919191"
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A merge with no stored base", apitest.AfterMergeChecks+
		"\n:::check{#k1 when=\"before_merge\"}\nThe work answers at its head.\n:::\n")
	other := rig.Issue(t, "The issue of the commit's pull request", apitest.AfterMergeChecks)
	rig.Record(t, issue, "k1", "tester", "pass", commit)

	open := apitest.AfterMergePull(other, 9, commit, "legion/"+other, "main", "", afterMergeT)
	open["state"], open["merged"], open["merged_at"], open["updated_at"] = "open", false, nil, afterMergeT
	rig.Github.SetCommitPulls(commit, open)
	rig.Github.SetPull(70, apitest.AfterMergePull(issue, 70, afterMergeH1, "legion/"+issue, "main", apitest.AfterMergeM, afterMergeT), 0)
	apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, "merged", issue, "")

	storetest.RequireOneTimeToGiveWay(t, rig.Database, store.IssueOwner(other), store.IssueOwner(issue), func(context.Context) error {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
		if response.Code != http.StatusOK {
			return fmt.Errorf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
		}
		return nil
	})
}

func TestACloseOfSeveralIssuesLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	parent := rig.Issue(t, "The parent that is closed", answersAtItsHead("k1"))
	child := rig.Issue(t, "Its child", answersAtItsHead("k2"))
	apitest.RequireTaken(t, "put the child under its parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch,
		"/api/v1/issues/"+child, map[string]any{"parent": parent}, "alice"), http.StatusOK)
	busy := make([]store.Owner, 0, 2)
	for index, closing := range []struct{ issue, check string }{{child, "k2"}, {parent, "k1"}} {
		commit, head := strings.Repeat(fmt.Sprint(index+7), 40), strings.Repeat(fmt.Sprint(index+1), 40)
		other := rig.Issue(t, "The issue of the commit's pull request", apitest.AfterMergeChecks)
		rig.Record(t, closing.issue, closing.check, "tester", "pass", commit)
		open := apitest.AfterMergePull(other, index+9, commit, "legion/"+other, "main", "", afterMergeT)
		open["state"], open["merged"], open["merged_at"], open["updated_at"] = "open", false, nil, afterMergeT
		rig.Github.SetCommitPulls(commit, open)
		merged, merge := 70+index, strings.Repeat(fmt.Sprint(index+3), 40)
		rig.Github.SetPull(merged, apitest.AfterMergePull(closing.issue, merged, head, "legion/"+closing.issue, "main", merge, afterMergeT), 0)
		apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", merged, head, "merged", closing.issue, "")
		rig.Record(t, closing.issue, closing.check, "tester", "pass", head)
		busy = append(busy, store.IssueOwner(other))
	}

	storetest.RequireOneTimeToGiveWay(t, rig.Database, busy[0], busy[1], func(context.Context) error {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, apitest.LegionStatusChangePath(parent),
			map[string]any{"status": "done", "include_children": true}, "alice")
		if response.Code != http.StatusOK {
			return fmt.Errorf("close %s with its child: status=%d body=%s", parent, response.Code, response.Body.String())
		}
		return nil
	})
}

func answersAtItsHead(check string) string {
	return ":::check{#" + check + " when=\"before_merge\"}\nThe work answers at its head.\n:::\n"
}
