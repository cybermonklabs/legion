//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func TestAGraphCheckReadsTheCurrentDeployAsProductionDoes(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{"production", "graph"} {
		t.Run(subject, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "A running program", fmt.Sprintf(":::check{#live when=\"after_merge\" subject=%q program=\"renderer\"}\nThe running program answers.\n:::\n", subject))
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 101, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
			rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC0, apitest.AfterMergeC1, apitest.AfterMergeC2)
			rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
			before := rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
			apitest.RequireLiveDecision(t, "without a recorded deploy", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "unknown", "no_deploy", "", nil)
			first := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
			read := apitest.ReadLiveCheck(t, rig.Handler, issue, "")
			apitest.RequireLiveDecision(t, "a result predating the deploy", read, "unknown", "no_result_from_deploy", "", &first)
			apitest.RequireNotCounted(t, read, before, "it was recorded before the current deploy of the program this check reads")
			pass := rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
			apitest.RequireLiveDecision(t, "a result after the deploy", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC1, &first)
			later := apitest.DeployBody("renderer", apitest.AfterMergeC1)
			later["deployed_at"] = first.DeployedAt.Add(time.Minute)
			same := apitest.PostDeploy(t, rig.Handler, later, http.StatusOK)
			if !same.DeployedAt.Equal(first.DeployedAt) {
				t.Fatalf("an unchanged commit moved deployed_at from %s to %s", first.DeployedAt, same.DeployedAt)
			}
			apitest.RequireLiveDecision(t, "the same deploy still counts its result", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC1, &first)
			if err := delivery.RecordCommitOnBranch(t.Context(), rig.Database.Pool, "acme/widgets", "main", apitest.AfterMergeC2, true, "", time.Now()); err != nil {
				t.Fatal(err)
			}
			second := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC2), http.StatusCreated)
			read = apitest.ReadLiveCheck(t, rig.Handler, issue, "")
			apitest.RequireLiveDecision(t, "a new commit excludes the old deploy", read, "unknown", "no_result_from_deploy", "", &second)
			apitest.RequireNotCounted(t, read, pass, "it names a commit that the current deploy of the program this check reads does not run")
			rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC2)
			apitest.RequireLiveDecision(t, "the new deploy has its own result", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC2, &second)
			historical := apitest.ReadLiveCheck(t, rig.Handler, issue, "?at="+apitest.AfterMergeC1)
			apitest.RequireLiveDecision(t, "a named historical read ignores the current deploy", historical, "yes", "", apitest.AfterMergeC1, nil)
			if historical.PassStands.Deploy != nil {
				t.Fatalf("a named historical read serves a current deploy: %+v", historical.PassStands.Deploy)
			}
			rollback := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
			read = apitest.ReadLiveCheck(t, rig.Handler, issue, "")
			apitest.RequireLiveDecision(t, "a rollback starts a new observation interval", read, "unknown", "no_result_from_deploy", "", &rollback)
			apitest.RequireNotCounted(t, read, pass, "it was recorded before the current deploy of the program this check reads")
			rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
			apitest.RequireLiveDecision(t, "the rollback has its own result", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC1, &rollback)
		})
	}
}
