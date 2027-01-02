//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestThePullRequestsThatTheTextOfACheckRunNames(t *testing.T) {
	t.Parallel()
	const own = "acme/widgets"
	for text, want := range map[string][]string{
		"2 tests failed in 7 s":                             nil,
		"The step 12 of 40 took 3.5 minutes":                nil,
		"issues: 12, warnings: 7":                           nil,
		"it&#39;s red":                                      nil,
		"conflicts with #7":                                 {own + "#7"},
		"conflicts with (#7), #8":                           {own + "#7", own + "#8"},
		"blocked by acme/infra#7":                           {"acme/infra#7"},
		"see &#35;7":                                        {own + "#7"},
		"PR 7 broke it":                                     {own + "#7"},
		"PRs 7, 8 and 9 broke it":                           {own + "#7", own + "#8", own + "#9"},
		"PR&nbsp;7 broke it":                                {own + "#7"},
		"PR=7":                                              {own + "#7"},
		"PR_NUMBER=7":                                       {own + "#7"},
		"pr/7 broke it":                                     {own + "#7"},
		"gh pr checkout 7":                                  {own + "#7"},
		"gh pr merge --squash 7":                            {own + "#7"},
		"_acme/infra#7_ broke it":                           {"acme/infra#7"},
		"CI for this PR\n2 tests failed":                    nil,
		"Pull request **7** broke it":                       {own + "#7"},
		"after pull request number 7":                       {own + "#7"},
		"GH-7 broke it":                                     {own + "#7"},
		"gh-readonly-queue/main/pr-7-0123abc":               {own + "#7"},
		"refs/pull/7/head":                                  {own + "#7"},
		"remotes/origin/pull/7/head":                        {"remotes/origin#7", own + "#7"},
		"https://github.com/acme/infra/pull/7":              {"acme/infra#7"},
		"https://github.com/acme/infra/pull/7/files#diff-1": {"acme/infra#7"},
		"https://github.com/acme/infra/issues/7":            {"acme/infra#7"},
		"[it](http://www.github.com/acme/infra.git/pull/007.diff)":            {"acme/infra#7"},
		"https://github.com:443//acme/infra//pull/7":                          {"acme/infra#7"},
		"https://api.github.com/repos/acme/infra/pulls/7":                     {"acme/infra#7"},
		"https://github.com/acme/infra/pull/%37":                              {"acme/infra#7"},
		"to=https%253A%252F%252Fgithub.com%252Facme%252Finfra%252Fpull%252F7": {"acme/infra#7"},
		"#99999999999999999999 and #2147483648 and #0":                        nil,
	} {
		var named []string
		pulls, _ := checkkit.ItemsNamedForTest(text, own)
		for _, pull := range pulls {
			named = append(named, fmt.Sprintf("%s#%d", pull.Repo, pull.Number))
		}
		if !slices.Equal(named, want) {
			t.Errorf("%q names %v, want %v", text, named, want)
		}
	}
	for _, text := range []string{"Merge legion%2Finfra-7", "_INFRA-7_ broke it"} {
		if _, keys := checkkit.ItemsNamedForTest(text, own); !slices.Equal(keys, []string{"INFRA-7"}) {
			t.Errorf("%q names the issues %v, want INFRA-7", text, keys)
		}
	}
}

func observedRun(id int, said string, runes int) string {
	lines := []string{"conclusion: failure"}
	if said != "" {
		lines = append(lines, text.HeadRunes(said, runes))
	}
	return strings.Join(append(lines, apitest.CiRunURL(int64(id))), "\n")
}

func observedIn(t *testing.T, body []byte) string {
	t.Helper()
	type check struct {
		Results []struct{ Observed string }
	}
	var answer struct{ Checks, Items []check }
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("read the answer: %v: %s", err, body)
	}
	checks := append(answer.Checks, answer.Items...)
	if len(checks) != 1 || len(checks[0].Results) != 1 {
		t.Fatalf("the answer holds %d checks, want one with one result: %s", len(checks), body)
	}
	return checks[0].Results[0].Observed
}

func TestTheTextOfACheckRunNamesNoHiddenItem(t *testing.T) {
	t.Parallel()
	const repo, upstream, hiddenPull, seenPull, hiddenUpstream = "acme/widgets", "acme-upstream/widgets", 900, 901, 910
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	record := apitest.NewCIRecordRig(t)
	options.CiRecord = record
	rig := testserver.NewPrivateProjectRig(t, options)
	testserver.ProbeGitHubOf(t, rig.Served, repo)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, repo)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "The hidden work", nil)
	seen := rig.Issue(t, apitest.BrokerTestProject, "The open work", nil)
	apitest.WriteHead(t, rig.Database, repo, hiddenPull, fmt.Sprintf("%040x", hiddenPull), "open", hidden)
	apitest.WriteHead(t, rig.Database, upstream, hiddenUpstream, fmt.Sprintf("%040x", hiddenUpstream), "open", hidden)
	apitest.WriteHead(t, rig.Database, repo, seenPull, fmt.Sprintf("%040x", seenPull), "open", seen)

	rows := []struct {
		name, title, summary string
		seed                 func(t *testing.T, number int, head string)
		first                string
		forked, withheld     bool
	}{
		{name: "a text that names nothing", title: "2 tests failed", summary: "TestTheHiddenWork is red in UTF-8"},
		{name: "a text that names a pull request of the reader's", title: "Conflict", summary: fmt.Sprintf("conflicts with #%d", seenPull)},
		{name: "a text that names a pull request that Dispatch does not know", title: "Conflict", summary: "conflicts with #99999"},
		{name: "a title with a hidden number", title: fmt.Sprintf("Conflict with #%d", hiddenPull), withheld: true},
		{name: "a summary with a hidden number", title: "Conflict", summary: fmt.Sprintf("PR %d touches the same file", hiddenPull), withheld: true},
		{name: "a hidden address", title: "Conflict", summary: fmt.Sprintf("See https://github.com/%s/pull/%d/files", repo, hiddenPull), withheld: true},
		{name: "a hidden number behind the end of the shown text", title: "Conflict", first: "TestLogin timed out",
			summary: strings.Repeat("é", checkkit.CiObservedOutputRunesForTest/2) + fmt.Sprintf("\n#%d", hiddenPull), withheld: true},
		{name: "the key of a hidden issue", title: "Merge " + hidden, withheld: true},
		{name: "a branch with a key of the hidden project that no issue has", title: "Merge legion/" + strings.ToLower(apitest.PrivateTestProject) + "-4711", withheld: true},
		{name: "the own pull request, which a hidden issue names too", title: "2 tests failed", withheld: true,
			seed: func(t *testing.T, number int, _ string) {
				apitest.SeedExec(t, rig.Database, "the pull request's title", `update pull_request_heads set title = $2 where number = $1`, number, hidden+": both")
			}},
		{name: "the commit of a merge group", title: "2 tests failed", withheld: true,
			seed: func(t *testing.T, _ int, head string) {
				apitest.SeedExec(t, rig.Database, "the merge group", `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
					values ($1, $2, 'gh-readonly-queue/main/pr', 'base')`, repo, head)
			}},
		{name: "the commit of a merge group that only its run names", title: "2 tests failed", withheld: true,
			seed: func(t *testing.T, number int, head string) {
				suite := int64(8000 + number)
				record.WorkflowRun(repo, head, suite, apitest.CiWorkflowPath, "merge_group", suite, 1, apitest.CiSuiteStartedAt)
			}},
		{name: "the commit of a staging", title: "2 tests failed", withheld: true,
			seed: func(t *testing.T, _ int, head string) {
				apitest.SeedExec(t, rig.Database, "the run of the staging", `update ci_workflow_runs set event = 'push', head_branch = $2 where head_sha = $1`,
					head, "automation/merge-bot/0198c0de-0000-7000-8000-000000000001/1")
			}},
		{name: "the second of two jobs, which names nothing", title: "2 tests failed", first: "TestLogin timed out"},
		{name: "the second of two jobs, which names a hidden number", title: fmt.Sprintf("Conflict with #%d", hiddenPull), first: "TestLogin timed out", withheld: true},
		{name: "a pull request that is read through a fork", title: "2 tests failed", forked: true},
		{name: "a pull request that is read through a fork, where the fork has a hidden one with its number", title: "2 tests failed", forked: true,
			seed: func(t *testing.T, number int, _ string) {
				apitest.WriteHead(t, rig.Database, repo, number, fmt.Sprintf("%040x", 5000+number), "open", hidden)
			}},
		{name: "a hidden number of the repository whose fork it is read through", title: fmt.Sprintf("Conflict with #%d", hiddenUpstream), forked: true, withheld: true},
		{name: "a hidden number of the fork that the pull request is read through", title: fmt.Sprintf("Conflict with #%d", hiddenPull), forked: true, withheld: true},
	}
	storeCIJobMap(t, rig.Database, ciMapUnit, ciMapRace)
	issues := make([]string, len(rows))
	for i, row := range rows {
		number, head := 100+i, fmt.Sprintf("%040x", 100+i)
		issues[i] = rig.Issue(t, apitest.BrokerTestProject, row.name, nil)
		job, runs := "runme", []map[string]any{apitest.CompletedRun(int64(7000+i), "runme", "failure")}
		if row.first != "" {
			job, runs = ciMapOldJob, []map[string]any{apitest.CompletedRun(int64(7100+i), ciMapUnit, "failure"), apitest.CompletedRun(int64(7000+i), ciMapRace, "failure")}
			runs[0]["output"] = map[string]any{"title": row.first}
		}
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issues[i], "verification.md",
			apitest.CiCheckBlock("k1", `negative_control="Make the fixture fail." ci_check="`+job+`"`))
		if row.forked {
			apitest.WriteHead(t, rig.Database, upstream, number, head, "open", issues[i])
			apitest.SeedExec(t, rig.Database, "the fork that it is read through", `update pull_request_heads set read_via = $1 where repo = $2 and number = $3`, repo, upstream, number)
		} else {
			apitest.WriteHead(t, rig.Database, repo, number, head, "open", issues[i])
		}
		runs[len(runs)-1]["output"] = map[string]any{"title": row.title, "summary": row.summary}
		apitest.DeliverCIRuns(t, record, repo, head, runs)
		if row.seed != nil {
			row.seed(t, number, head)
		}
	}
	testserver.AwaitSettledDocuments(t, rig.Database)
	rig.MakePrivate(t)

	routes := []string{"GET /api/v1/issues/{key}/results", "GET /api/v2/issues/{key}/checks"}
	for rules, handler := range map[string]http.Handler{
		"with the row rules off": rig.Handler, "with the row rules on": testserver.RoutesOnRequests(t, rig.Database, rig.Served, routes...),
	} {
		for i, row := range rows {
			for _, route := range append(routes, routes[0]+"?at={head}", routes[1]+"?at={head}") {
				path := strings.NewReplacer("GET ", "", "{key}", issues[i], "{head}", fmt.Sprintf("%040x", 100+i)).Replace(route)
				for _, login := range []string{apitest.BrokerTestPerson, apitest.UnlistedPerson} {
					answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
					apitest.RequireTaken(t, login+" reads "+path, answer, http.StatusOK)
					said := strings.TrimSuffix(row.title+"\n"+row.summary, "\n")
					if row.withheld && login != apitest.BrokerTestPerson {
						said = ""
					}
					want := observedRun(7000+i, said, checkkit.CiObservedOutputRunesForTest)
					if row.first != "" {
						const share = checkkit.CiObservedOutputRunesForTest / 2
						want = "CI run " + ciMapUnit + "\n" + observedRun(7100+i, row.first, share) + "\n\nCI run " + ciMapRace + "\n" + observedRun(7000+i, said, share)
					}
					if got := observedIn(t, answer.Body.Bytes()); got != want {
						t.Errorf("%s, %s: %s of %s observes\n%s\nwant\n%s", row.name, rules, route, login, got, want)
					}
				}
			}
		}
	}
}
