//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func TestEachReaderKnowsTheEarlierCommitsOfAPullRequest(t *testing.T) {
	t.Parallel()
	const repo, number = apitest.MarksOwnRepo, 70
	r := testserver.NewCarryRig(t, apitest.TwoChecks)
	owed := func(commit string) bool {
		t.Helper()
		r.Exec(t, `delete from check_states_owed`)
		r.Exec(t, `select check_states_owe_commit($1, $2)`, repo, commit)
		return apitest.CountRows(t, r.Database, `select count(*) from check_states_owed where issue_key = $1`, apitest.CarryIssue) != 0
	}
	for _, step := range []struct {
		name     string
		write    apitest.HeadWrite
		current  string
		replaced []string
		owes     bool
		moved    bool
	}{
		{"the first push", apitest.PushOf(apitest.FormerA, apitest.FormerB, 10), apitest.FormerB, []string{apitest.FormerA}, true, true},
		{"the second push", apitest.PushOf(apitest.FormerB, apitest.FormerC, 20), apitest.FormerC, []string{apitest.FormerA, apitest.FormerB}, true, true},
		{"the close", apitest.PrEventOf("closed", apitest.FormerC, 30), apitest.FormerC, nil, false, false},
		{"the new opening", apitest.PrEventOf("reopened", apitest.FormerC, 40), apitest.FormerC, nil, false, false},
		{"a push of the new open time", apitest.PushOf(apitest.FormerC, apitest.FormerD, 50), apitest.FormerD, []string{apitest.FormerC}, true, true},
		{"the merge", apitest.PrEventOf("merged", apitest.FormerD, 60), apitest.FormerD, []string{apitest.FormerC}, false, false},
	} {
		r.WriteHead(t, repo, number, apitest.CarryIssue, step.write)
		replaced := map[string]bool{}
		for _, commit := range step.replaced {
			replaced[commit] = true
		}
		for _, commit := range []string{apitest.FormerA, apitest.FormerB, apitest.FormerC} {
			if commit == step.current {
				continue
			}
			shared, err := delivery.NewAttributor().SharedPullRequestHeadRepo(t.Context(), r.Database.Pool, apitest.CarryIssue, commit, step.current)
			if err != nil || (shared == repo) != replaced[commit] {
				t.Errorf("after %s, %.7s and %.7s share the repository %q (%v), want one: %t", step.name, commit, step.current, shared, err, replaced[commit])
			}
			if got, want := owed(commit), step.owes && replaced[commit]; got != want {
				t.Errorf("after %s, a CI run at %.7s owes the checks of the issue: %t, want %t", step.name, commit, got, want)
			}
		}
		moved, err := mergebotstore.New(r.Database.Pool).TopHeadMovedAfter(t.Context(), repo, number, step.current, apitest.FormerSecond(0))
		if err != nil || moved != step.moved {
			t.Errorf("after %s, the merge bot says that the head moved: %t (%v), want %t", step.name, moved, err, step.moved)
		}
	}
}

func TestARequestReadsTheEarlierCommitsUnderItsOwnLogin(t *testing.T) {
	t.Parallel()
	r := testserver.NewCarryRig(t, apitest.TwoChecks)
	r.CarrySourceResult(t, apitest.FormerA, "pass")
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	r.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerB, apitest.FormerC, 20))
	const dryRun = "/api/v2/issues/" + apitest.CarryIssue + "/result-carries/dry-run"
	requests := testserver.RoutesOnRequests(t, r.Database, r.Served,
		"GET /api/v1/issues/{key}/results", "POST /api/v1/issues/{key}/result-carries", "POST /api/v2/issues/{key}/result-carries/dry-run")
	apitest.RequireTaken(t, "try a carry between an earlier and the present commit",
		apitest.BearerRequest(t, requests, http.MethodPost, dryRun, carryBody(apitest.FormerA, apitest.FormerC)), http.StatusOK)
	apitest.RequireTaken(t, "carry between two earlier commits",
		apitest.BearerRequest(t, requests, http.MethodPost, carryWritePath, carryBody(apitest.FormerA, apitest.FormerB)), http.StatusCreated)
	for _, commit := range []string{apitest.FormerA, apitest.FormerB, apitest.FormerC} {
		path := carryPath + "?at=" + commit
		owner, request := apitest.BearerRequest(t, r.Handler, http.MethodGet, path, nil), apitest.BearerRequest(t, requests, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "read the results at "+commit, request, http.StatusOK)
		if request.Body.String() != owner.Body.String() {
			t.Errorf("at %.7s a request reads the results\n%s\nand the owner\n%s", commit, request.Body, owner.Body)
		}
	}

	r.Exec(t, `alter table pull_request_heads enable row level security`)
	r.Exec(t, `create policy no_pull_request on pull_request_heads as restrictive for select to dispatch_app using (false)`)
	apitest.RequireRefused(t, apitest.BearerRequest(t, requests, http.MethodPost, dryRun, carryBody(apitest.FormerA, apitest.FormerC)),
		http.StatusConflict, "CARRY_SOURCE_NOT_IN_PULL_REQUEST")
}
