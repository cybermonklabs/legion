//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
