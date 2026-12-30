//go:build testhooks

package checks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var updateResultsFixtures = flag.Bool("update-results-fixtures", false,
	"rewrite packages/contracts/fixtures/dispatch-results from the answers of TestTheResultsReadOfEachCodeState, TestTheResultsReadOfEachLiveState and TestTheResultsReadOfAPartMergedFirst")

var resultsFixtureDir = filepath.Join("../../..", "..", "..", "..", "contracts", "fixtures", "dispatch-results")

func TestTheResultsReadOfEachCodeState(t *testing.T) {
	t.Parallel()
	const codeCheck = ":::check{#k5 when=\"after_merge\"}\nProduction answers at the merged commit.\n:::\n"
	merged := func(t *testing.T, rig *testserver.AfterMergeRig) string {
		t.Helper()
		issue := rig.Issue(t, "A merged change", codeCheck)
		mergedSeventy(t, rig, issue, "main", apitest.AfterMergeM)
		rig.Github.Carry("main", apitest.AfterMergeC0, apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
		rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
		return issue
	}
	for _, tc := range []struct {
		name, check, answer, reason string
		build                       func(t *testing.T, rig *testserver.AfterMergeRig) string
	}{
		{name: "code-pass", check: "k5", answer: "yes", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := merged(t, rig)
			rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
			return issue
		}},
		{name: "code-fail", check: "k5", answer: "no", reason: "fail", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := merged(t, rig)
			rig.Record(t, issue, "k5", "tester", "fail", apitest.AfterMergeC1)
			return issue
		}},
		{name: "code-pass-then-newer-fail", check: "k5", answer: "no", reason: "fail", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := merged(t, rig)
			rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
			rig.Record(t, issue, "k5", "tester", "fail", apitest.AfterMergeC2)
			return issue
		}},
		{name: "code-pass-and-fail", check: "k5", answer: "unknown", reason: "pass_and_fail", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := merged(t, rig)
			rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
			rig.Record(t, issue, "k5", "reviewer", "fail", apitest.AfterMergeC1)
			return issue
		}},
		{name: "code-fail-then-recovery", check: "k5", answer: "yes", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := merged(t, rig)
			fail := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob",
				apitest.ResultBody("k5", "fail", apitest.AfterMergeC1, map[string]any{"run_branch": "main", "failed": 1}))
			pass := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob",
				apitest.ResultBody("k5", "pass", apitest.AfterMergeC1, map[string]any{"run_branch": "main"}))
			annotateTestResult(t, rig.Handler, pass.ID, fail.ID)
			return issue
		}},
		{name: "code-no-result", check: "k5", answer: "no", reason: "no_result", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := merged(t, rig)
			rig.Settle(t, issue)
			return issue
		}},
		{name: "code-no-merge", check: "k5", answer: "no", reason: "no_result", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			return rig.Issue(t, "A change with no merge", codeCheck)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := tc.build(t, rig)
			holdResultsFixture(t, tc.name, wantResultsAnswer(t, rig.Handler, issue, "", tc.check, tc.answer, tc.reason))
		})
	}
	t.Run("issue-with-a-backlog-child", func(t *testing.T) {
		t.Parallel()
		rig := testserver.NewAfterMergeRig(t)
		issue := rig.Issue(t, "A parent", codeCheck)
		child := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.AfterMergeProject, "title": "A child", "spec": "A spec\n", "parent": issue, "force": true}, "alice")
		if child.Code != http.StatusCreated {
			t.Fatalf("create the child of %s: status=%d body=%s", issue, child.Code, child.Body.String())
		}
		childKey := apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, child).Key
		if moved := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+childKey, map[string]any{"status": "backlog"}, "alice"); moved.Code != http.StatusOK {
			t.Fatalf("move %s to backlog: status=%d body=%s", childKey, moved.Code, moved.Body.String())
		}
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+issue, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", issue, response.Code, response.Body.String())
		}
		var read struct {
			Children []struct {
				Status string `json:"status"`
			} `json:"children"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil || len(read.Children) != 1 || read.Children[0].Status != "backlog" {
			t.Fatalf("the read of %s lists the children %+v (%v), want one in backlog: %s", issue, read.Children, err, response.Body.String())
		}
		holdResultsFixture(t, "issue-with-a-backlog-child", response.Body.Bytes())
	})
	t.Run("code-linked-merge-only", func(t *testing.T) {
		t.Parallel()
		const (
			toolsMerge = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
			toolsHead  = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
		)
		linked := &apitest.LinkedGitHub{
			Held:  map[string][]string{"acme/tools": {toolsMerge, toolsHead}, "acme/widgets": {}},
			Pulls: map[string]string{"acme/tools#9": "merged"},
			Merged: map[string]apitest.LinkedMerge{"acme/tools#9": {Title: "The work in a second repository", HeadRef: "work", HeadSHA: toolsHead,
				Base: "main", MergeCommit: toolsMerge, MergedAt: "2026-11-20T12:00:00Z"}},
			Branches: map[string][]string{"acme/tools:main": {toolsMerge}},
		}
		handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
		issue := testserver.IssueInRepository(t, handler, apitest.AfterMergeProject, "acme/widgets", "Work merged in the second repository").Key
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeAndDefaultChecks)
		apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/9")
		apitest.WriteKnownMergeOnBase(t, database, "acme/tools", 9, toolsHead, "", "main", toolsMerge)
		apitest.SeedAfterMergeMain(t, database, "acme/widgets")
		apitest.SeedAfterMergeMain(t, database, "acme/tools", toolsMerge)
		testserver.RecordAfterMerge(t, handler, issue, "k4", "tester", "pass", toolsMerge)
		holdResultsFixture(t, "code-linked-merge-only", wantResultsAnswer(t, handler, issue, "", "k4", "yes", ""))
	})
	integration := func(t *testing.T, landed bool) (*testserver.AfterMergeRig, string) {
		t.Helper()
		const (
			branch = "legion/ACME-0"
			m1     = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
			m2     = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
			f5     = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
			onMain = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
		)
		rig := testserver.NewAfterMergeRig(t)
		issue := rig.Issue(t, "Work on an integration branch", apitest.AfterMergeChecks)
		rig.Github.Carry(branch, m1, f5)
		rig.Github.Carry("main", m2, onMain)
		rig.Github.Hold(m1, f5, m2, onMain)
		rig.Github.Hold(m2, onMain)
		mergedSeventy(t, rig, issue, branch, m1)
		if landed {
			mergedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
			if err := delivery.UpsertPullRequestHead(context.Background(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: "acme/widgets", Number: 5, HeadSHA: f5, HeadRef: branch, BaseRef: "main", State: "merged",
				Title: "Land the integration branch", URL: "https://github.com/acme/widgets/pull/5", MergedAt: &mergedAt, MergeCommitSHA: m2,
			})); err != nil {
				t.Fatalf("store the merge of #5: %v", err)
			}
		}
		rig.Record(t, issue, "k6", "tester", "pass", onMain)
		return rig, issue
	}
	t.Run("default-branch-merged-elsewhere-not-landed", func(t *testing.T) {
		t.Parallel()
		rig, issue := integration(t, false)
		holdResultsFixture(t, "default-branch-merged-elsewhere-not-landed", wantResultsAnswer(t, rig.Handler, issue, "", "k6", "no", "no_result"))
	})
	t.Run("default-branch-merged-elsewhere-landed", func(t *testing.T) {
		t.Parallel()
		rig, issue := integration(t, true)
		holdResultsFixture(t, "default-branch-merged-elsewhere-landed", wantResultsAnswer(t, rig.Handler, issue, "", "k6", "yes", ""))
	})
	beforeMerge := func(t *testing.T, verdict string) (*testserver.AfterMergeRig, string, string) {
		t.Helper()
		rig := testserver.NewAfterMergeRig(t)
		issue := rig.Issue(t, "A change with a second pull request", ":::check{#k1 when=\"before_merge\"}\nThe change answers at its head.\n:::\n")
		apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 101, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
		apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 102, apitest.NewHeadCommit, "open", issue, "main")
		result := ""
		if verdict != "" {
			result = rig.Record(t, issue, "k1", "tester", verdict, apitest.HeadCommit)
		}
		return rig, issue, result
	}
	t.Run("before-merge-second-pull-request-open", func(t *testing.T) {
		t.Parallel()
		rig, issue, _ := beforeMerge(t, "pass")
		holdResultsFixture(t, "before-merge-second-pull-request-open", wantResultsAnswer(t, rig.Handler, issue, "", "k1", "no", ""))
		holdResultsFixture(t, "before-merge-at-first-head", wantResultsAnswer(t, rig.Handler, issue, "?at="+apitest.HeadCommit, "k1", "yes", ""))
	})
	for _, tc := range []struct{ name, verdict, reason string }{
		{name: "before-merge-fail", verdict: "fail", reason: "fail"},
		{name: "before-merge-no-result", reason: "no_result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, issue, result := beforeMerge(t, tc.verdict)
			open := wantResultsAnswer(t, rig.Handler, issue, "", "k1", "no", "")
			atHead := wantResultsAnswer(t, rig.Handler, issue, "?at="+apitest.HeadCommit, "k1", "no", tc.reason)
			var read apitest.IssueResults
			if err := json.Unmarshal(atHead, &read); err != nil || len(read.Checks) != 1 {
				t.Fatalf("decode the read at %s: %v (%d checks): %s", apitest.HeadCommit, err, len(read.Checks), atHead)
			}
			wantResults, wantCommit := []string(nil), ""
			if result != "" {
				wantResults, wantCommit = []string{result}, apitest.HeadCommit
			}
			if stands := apitest.CheckOf(t, read, "k1").PassStands; !slices.Equal(stands.Results, wantResults) || stands.Commit != wantCommit {
				t.Fatalf("the read at %s names the results %q at %q, want %q at %q: %s", apitest.HeadCommit, stands.Results, stands.Commit, wantResults, wantCommit, atHead)
			}
			holdResultsFixture(t, tc.name+"-second-pull-request-open", open)
			holdResultsFixture(t, tc.name+"-at-first-head", atHead)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheResultsReadOfAPartMergedFirst(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHeadRuleRig(t)
	if w := apitest.UploadVerification(t, rig.Handler, rig.Issue, apitest.CiCheckBlock("part", `branches="`+partRef+`"`)); w.Code != http.StatusCreated {
		t.Fatalf("write verification.md: status %d: %s", w.Code, w.Body)
	}
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, nil)
	testserver.RecordStored(t, rig.Handler, rig.Issue, "part", ciJobCommit)
	partMerged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	writeBranchCheckHead(t, rig, 1, partRef, ciJobCommit, &partMerged)
	wholeMerged := partMerged.Add(time.Hour)
	writeBranchCheckHead(t, rig, 2, wholeIssueRef, finalHead, &wholeMerged)
	holdResultsFixture(t, "before-merge-part-merged-first", wantResultsAnswer(t, rig.Handler, rig.Issue, "", "part", "yes", ""))
}

func TestTheResultsReadOfEachLiveState(t *testing.T) {
	t.Parallel()
	liveCheck := func(program string) string {
		named := ""
		if program != "" {
			named = fmt.Sprintf(" program=%q", program)
		}
		return fmt.Sprintf(":::check{#live when=\"after_merge\" subject=\"production\"%s}\nThe running program answers.\n:::\n", named)
	}
	live := func(t *testing.T, rig *testserver.AfterMergeRig, program string) string {
		t.Helper()
		issue := rig.Issue(t, "A running program", liveCheck(program))
		apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 101, apitest.HeadCommit, issue, "main", apitest.AfterMergeM)
		rig.Github.Carry("main", apitest.AfterMergeC0, apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
		rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
		rig.Record(t, issue, "live", "tester", "pass", apitest.AfterMergeC1)
		return issue
	}
	for _, tc := range []struct {
		name, check, answer, reason string
		build                       func(t *testing.T, rig *testserver.AfterMergeRig) string
	}{
		{name: "live-no-deploy", check: "live", answer: "unknown", reason: "no_deploy", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			return live(t, rig, "renderer")
		}},
		{name: "live-no-result-from-deploy", check: "live", answer: "unknown", reason: "no_result_from_deploy", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := live(t, rig, "renderer")
			apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
			return issue
		}},
		{name: "live-program-not-named", check: "live", answer: "unknown", reason: "program_not_named", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := live(t, rig, "")
			apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC1), http.StatusCreated)
			apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("worker", apitest.AfterMergeC1), http.StatusCreated)
			return issue
		}},
		{name: "live-deploy-not-merged", check: "live", answer: "unknown", reason: "deploy_not_merged", build: func(t *testing.T, rig *testserver.AfterMergeRig) string {
			issue := live(t, rig, "renderer")
			apitest.PostDeploy(t, rig.Handler, apitest.DeployBody("renderer", apitest.AfterMergeC0), http.StatusCreated)
			return issue
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewAfterMergeRig(t)
			issue := tc.build(t, rig)
			rig.Settle(t, issue)
			holdResultsFixture(t, tc.name, wantResultsAnswer(t, rig.Handler, issue, "", tc.check, tc.answer, tc.reason))
		})
	}
}

func wantResultsAnswer(t *testing.T, handler http.Handler, issue, query, check, answer, reason string) []byte {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s%s: status=%d body=%s", issue, query, response.Code, response.Body.String())
	}
	if stands := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), check).PassStands; stands.Answer != answer || stands.Reason != reason {
		t.Fatalf("%s of %s%s does not answer %s (reason %q): %s", check, issue, query, answer, reason, response.Body.String())
	}
	return response.Body.Bytes()
}

func holdResultsFixture(t *testing.T, name string, answer []byte) {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(answer, &decoded); err != nil {
		t.Fatalf("decode the answer of %s: %v", name, err)
	}
	ids, times := map[string]string{}, []time.Time{}
	collectFixtureTimes(decoded, &times)
	slices.SortFunc(times, time.Time.Compare)
	times = slices.CompactFunc(times, time.Time.Equal)
	stable := placeFixtureValues(decoded, ids, times)
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(stable); err != nil {
		t.Fatalf("encode the fixture %s: %v", name, err)
	}
	path := filepath.Join(resultsFixtureDir, name+".json")
	if *updateResultsFixtures {
		if err := os.MkdirAll(resultsFixtureDir, 0o755); err != nil {
			t.Fatalf("make %s: %v", resultsFixtureDir, err)
		}
		if err := os.WriteFile(path, written.Bytes(), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (run with -update-results-fixtures to write it)", path, err)
	}
	if !bytes.Equal(held, written.Bytes()) {
		t.Fatalf("%s is not this Dispatch's answer; run with -update-results-fixtures.\nheld:\n%s\nanswered:\n%s", path, held, written.Bytes())
	}
}

func collectFixtureTimes(value any, times *[]time.Time) {
	switch value := value.(type) {
	case map[string]any:
		for _, member := range value {
			collectFixtureTimes(member, times)
		}
	case []any:
		for _, element := range value {
			collectFixtureTimes(element, times)
		}
	case string:
		if at, ok := apitest.ResultsFixtureTime(value); ok {
			*times = append(*times, at)
		}
	}
}

func placeFixtureValues(value any, ids map[string]string, times []time.Time) any {
	switch value := value.(type) {
	case map[string]any:
		placed := make(map[string]any, len(value))
		for _, key := range slices.Sorted(maps.Keys(value)) {
			placed[key] = placeFixtureValues(value[key], ids, times)
		}
		return placed
	case []any:
		placed := make([]any, len(value))
		for index, element := range value {
			placed[index] = placeFixtureValues(element, ids, times)
		}
		return placed
	case string:
		if fixtureUUID.MatchString(value) {
			if _, held := ids[value]; !held {
				ids[value] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(ids)+1)
			}
			return ids[value]
		}
		if at, ok := apitest.ResultsFixtureTime(value); ok {
			rank := slices.IndexFunc(times, at.Equal)
			return time.Date(2026, 1, 1, 0, 0, rank, 0, time.UTC).Format(time.RFC3339)
		}
		return value
	default:
		return value
	}
}
