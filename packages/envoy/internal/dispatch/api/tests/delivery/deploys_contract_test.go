//go:build testhooks

package delivery_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestALiveCheckCountsOnlyTheDeployOfTheProgramItNames(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A named program", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
	unnamed := rig.Issue(t, "An unnamed program", ":::check{#live when=\"after_merge\" subject=\"production\"}\nThe program answers.\n:::\n")
	for index, key := range []string{issue, unnamed} {
		apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 200+index, apitest.HeadCommit, key, "main", apitest.AfterMergeM)
	}
	rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2, apitest.AfterMergeC0)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2, apitest.AfterMergeC0)
	apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
	worker := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("worker", apitest.AfterMergeC2), http.StatusCreated)
	wrong := rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
	read := apitest.ReadLiveCheck(t, rig.Handler, issue, "")
	apitest.RequireLiveDecision(t, "another program's commit", read, "unknown", "no_result_from_deploy", "", &worker)
	apitest.RequireNotCounted(t, read, wrong, "it names a commit that the current deploy of the program this check reads does not run")
	rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC2)
	apitest.RequireLiveDecision(t, "the named program's result", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC2, &worker)
	apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC0), http.StatusCreated)
	apitest.RequireLiveDecision(t, "another program's deploy changes nothing", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC2, &worker)
	rig.Record(t, unnamed, "live", "tester", "pass", apitest.AfterMergeC2)
	read = apitest.ReadLiveCheck(t, rig.Handler, unnamed, "")
	apitest.RequireLiveDecision(t, "two programs and no name", read, "unknown", "program_not_named", "", nil)
	if read.PassStands.Deploy != nil {
		t.Fatalf("an unnamed program chose a deploy: %+v", read.PassStands.Deploy)
	}
	fail := rig.Record(t, issue, "live", "reviewer", "fail", apitest.AfterMergeC2)
	read = apitest.ReadLiveCheck(t, rig.Handler, issue, "")
	apitest.RequireLiveDecision(t, "the newest live result is a fail", read, "no", "fail", apitest.AfterMergeC2, &worker)
	if !slices.Equal(read.PassStands.Results, []string{fail}) {
		t.Fatalf("the live fail is decided by %v, want %s", read.PassStands.Results, fail)
	}
	pass := rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC2)
	read = apitest.ReadLiveCheck(t, rig.Handler, issue, "")
	apitest.RequireLiveDecision(t, "the newest live pass ends the failure", read, "yes", "", apitest.AfterMergeC2, &worker)
	if !slices.Equal(read.PassStands.Results, []string{pass}) {
		t.Fatalf("the live pass is decided by %v, want %s", read.PassStands.Results, pass)
	}
}

func TestAnUnnamedLiveCheckReadsTheOnlyProgram(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "One program", ":::check{#live when=\"after_merge\" subject=\"graph\"}\nThe graph answers.\n:::\n")
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 300, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1)
	deploy := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("worker", apitest.AfterMergeC1), http.StatusCreated)
	rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
	apitest.RequireLiveDecision(t, "the only program is unambiguous", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC1, &deploy)
}

func TestARecordedDeployWakesEachOpenIssueThatHoldsALiveResult(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	var issues []string
	for index, attributes := range []string{
		`subject="production"`, `subject="code"`, `subject="graph" program="renderer"`,
		`subject="production"`, `subject="production"`, `subject="graph" program="worker"`,
	} {
		issues = append(issues, rig.Issue(t, fmt.Sprintf("Event recipient %d", index+1), ":::check{#live when=\"after_merge\" "+attributes+"}\nThe system answers.\n:::\n"))
	}
	for index, issue := range issues {
		if index != 4 {
			rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
		}
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `update issues set status = 'done', closed_at = now() where key = $1`, issues[3]); err != nil {
		t.Fatal(err)
	}
	apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
	if _, err := delivery.FanOutDeploys(context.Background(), rig.Database.Pool, events.NewBroker()); err != nil {
		t.Fatalf("fan the deploy out: %v", err)
	}
	rows, err := rig.Database.Pool.Query(context.Background(), `select issue_key from events where type = 'deploy.recorded' order by issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var recipients []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			t.Fatal(err)
		}
		recipients = append(recipients, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recipients, []string{issues[0], issues[2]}) {
		t.Fatalf("deploy recipients = %v, want only %s and %s", recipients, issues[0], issues[2])
	}
}

func TestARecordedDeployWakesTheIssueWhoseDocumentNamesItsProgramBeforeAnyResult(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	waiting := rig.Issue(t, "A first live result", ":::check{#live program=\"renderer\" when=\"after_merge\" subject=\"production\"}\nThe renderer answers.\n:::\n")
	unmerged := rig.Issue(t, "No merge yet", ":::check{#live program=\"renderer\" when=\"after_merge\" subject=\"production\"}\nThe renderer answers.\n:::\n")
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 400, apitest.HeadCommit, waiting, "main", apitest.AfterMergeC1)
	apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
	if _, err := delivery.FanOutDeploys(context.Background(), rig.Database.Pool, events.NewBroker()); err != nil {
		t.Fatalf("fan the deploy out: %v", err)
	}
	var recipients []string
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select coalesce(array_agg(issue_key order by issue_key), '{}') from events where type = 'deploy.recorded'`).Scan(&recipients); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recipients, []string{waiting}) {
		t.Fatalf("deploy recipients = %v, want %s alone: %s has no merged pull request", recipients, waiting, unmerged)
	}
}

func TestADeployWriteRefusesAProjectScopedTokenBeforeItsBody(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-project-scoped-token-that-may-not-record-a-deploy"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	refused := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/deploys", token, map[string]any{"program": false}))
	if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.ProjectScopeDeployment.Name() {
		t.Fatalf("project scope must precede invalid body parsing: %d %s", refused.Code, refused.Body)
	}
	var count int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from deploys`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the refused scope wrote %d deploys, %v", count, err)
	}
}

func TestADeployRouteRefusesACommitGitHubSaysTheRepositoryDoesNotHold(t *testing.T) {
	t.Parallel()
	options := testserver.ResultsGitHubOptions(t, map[string]bool{"acme/widgets": true}, map[string]bool{apitest.AfterMergeC1: true}, "main",
		func(string, string) (int, string) { return http.StatusOK, "ahead" })
	handler, database, _ := testserver.NewTestServer(t, options)
	refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/deploys", apitest.DeployBody("worker", apitest.AfterMergeC2), "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "DEPLOY_COMMIT_UNKNOWN") {
		t.Fatalf("an absent commit: %d %s", refused.Code, refused.Body)
	}
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from deploys`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the absent commit wrote %d deploys, %v", count, err)
	}
	apitest.PostDeploy(t, handler, apitest.DeployBody("worker", apitest.AfterMergeC1), http.StatusCreated)
}

func TestADeployedCommitBeforeTheMergeCannotDecideALiveCheck(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "The deployed commit predates the merge", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 400, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
	rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC0, apitest.AfterMergeC1)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1)
	before := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("worker", apitest.AfterMergeC0), http.StatusCreated)
	rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC0)
	apitest.RequireLiveDecision(t, "a current build that does not hold the merge", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "unknown", "deploy_not_merged", "", &before)
	after := apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("worker", apitest.AfterMergeC1), http.StatusCreated)
	rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
	apitest.RequireLiveDecision(t, "a result of a build that holds the merge", apitest.ReadLiveCheck(t, rig.Handler, issue, ""), "yes", "", apitest.AfterMergeC1, &after)
}
