//go:build testhooks

// results_ci_app_test.go holds the results read to the CI App rule: at each head, a check CI proves
// counts a run of its `ci_check` name only where the run's App is the one the head repository's CI
// checks map gives that name (cichecks.Map.AppOf): the App its `apps` names, else its `app_id`,
// else GitHub Actions, App 15368. A run of the same name by any other App proves nothing. Dispatch's
// CI record of each head holds the 143 check runs GitHub listed at af56a33c of cybermonklabs/legion
// (testdata/check-runs-two-apps.jsonl), 142 of GitHub Actions and CodeQL's of App 57789, with each
// suite of them completed and each GitHub Actions suite a pull request's run (deliverCIRuns).
package checks_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	ciOtherAppID   = 424242
	ciOtherAppSlug = "legion-review"
)

const (
	ciCodeQLRunID   = 142960497662
	ciCodeQLAppID   = 57789
	ciCodeQLAppSlug = "github-advanced-security"
)

func checkRunsFixture(t *testing.T, name string, count int) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("../../testdata", name))
	if err != nil {
		t.Fatalf("read the check runs of %s: %v", name, err)
	}
	var runs []map[string]any
	for line := range bytes.Lines(data) {
		var run map[string]any
		if err := json.Unmarshal(line, &run); err != nil {
			t.Fatalf("decode the check run %q of %s: %v", line, name, err)
		}
		runs = append(runs, run)
	}
	if len(runs) != count {
		t.Fatalf("testdata/%s holds %d check runs, want the %d GitHub listed", name, len(runs), count)
	}
	return runs
}

func twoAppsRuns(t *testing.T, more ...map[string]any) []map[string]any {
	t.Helper()
	return append(checkRunsFixture(t, "check-runs-two-apps.jsonl", 143), more...)
}

func runOfApp(id int64, name, conclusion string, app int64, slug string) map[string]any {
	run := apitest.CompletedRun(id, name, conclusion)
	run["app"] = map[string]any{"id": app, "slug": slug}
	return run
}

// TestASameNamedRunOfAnotherAppProvesNoCICheck: at a head holding the 143 runs of af56a33c, a run
// named as the check's ci_check by another App than GitHub Actions proves nothing. With no run of
// that name by GitHub Actions there, the check reads absent, and the detail names the App whose
// run the read left out. A run of that name by GitHub Actions decides the check, though the other
// App's run of it is newer and failed. Each head is decided from the record, which holds every run
// there, and GitHub is asked for no CI.
func TestASameNamedRunOfAnotherAppProvesNoCICheck(t *testing.T) {
	t.Parallel()
	handler, database, rig, github := testserver.ResultsGitHubCI(t)
	testserver.IssueInRepository(t, handler, "RESAO", "acme/widgets", "Another App's run")
	for index, test := range []struct {
		name  string
		runs  []map[string]any
		state string
		run   int64
	}{
		{"only another App's run", twoAppsRuns(t, runOfApp(990002, apitest.CiCheckRun, "success", ciOtherAppID, ciOtherAppSlug)), model.CIStateNoResult, 0},
		{"GitHub Actions' run beside another App's newer one", twoAppsRuns(t,
			apitest.CompletedRun(990001, apitest.CiCheckRun, "success"), runOfApp(990003, apitest.CiCheckRun, "failure", ciOtherAppID, ciOtherAppSlug)), model.CIStatePass, 990001},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			key := apitest.IssueOfProject(t, handler, "RESAO", test.name, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
			head := fmt.Sprintf("%040x", index+1)
			apitest.WriteHead(t, database, "acme/widgets", 100+index, head, "open", key)
			apitest.DeliverCIRuns(t, rig, "acme/widgets", head, test.runs)

			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1")
			if test.run == 0 {
				apitest.AssertCI(t, check, apitest.CiCheckRun, test.state, checkkit.CiCaseAbsentForTest, apitest.CiUnconcludedLineOf("c1", apitest.CiCheckRun, checkkit.CiCaseAbsentForTest))
				if other := fmt.Sprintf("App %d (%s)", ciOtherAppID, ciOtherAppSlug); !strings.Contains(check.CI.Detail, other) {
					t.Errorf("c1's detail %q does not name %s, the App whose run of %s the read left out", check.CI.Detail, other, apitest.CiCheckRun)
				}
				if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
				}
			} else {
				apitest.AssertCI(t, check, apitest.CiCheckRun, test.state, "success", apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, test.state, head))
				assertDerived(t, check, test.run, apitest.CiCheckRun, "success", test.state, head)
			}
			apitest.RequireNoCIReadOfGitHub(t, github, "the read of "+head)
		})
	}
}

// TestALegacySameNamedRunOfAnotherAppProvesNoCICheck: the App rule holds on the listener's record
// that legacy mode reads. At a head holding the 143 runs of af56a33c, a run named as the check's
// ci_check by another App than GitHub Actions proves nothing. With no run of that name by GitHub
// Actions there, the check reads absent, and the detail names the App whose run the read left out.
// A run of that name by GitHub Actions decides the check, though the other App's run of it is newer
// and failed. Each head is read in the two pages GitHub lists its runs in.
func TestALegacySameNamedRunOfAnotherAppProvesNoCICheck(t *testing.T) {
	t.Parallel()
	handler, database, fake := resultsGitHubCheckRuns(t)
	testserver.IssueInRepository(t, handler, "RESAO", "acme/widgets", "Another App's run")
	for index, test := range []struct {
		name  string
		runs  []map[string]any
		state string
		run   int64
	}{
		{"only another App's run", twoAppsRuns(t, runOfApp(990002, apitest.CiCheckRun, "success", ciOtherAppID, ciOtherAppSlug)), model.CIStateNoResult, 0},
		{"GitHub Actions' run beside another App's newer one", twoAppsRuns(t,
			apitest.CompletedRun(990001, apitest.CiCheckRun, "success"), runOfApp(990003, apitest.CiCheckRun, "failure", ciOtherAppID, ciOtherAppSlug)), model.CIStatePass, 990001},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			key := apitest.IssueOfProject(t, handler, "RESAO", test.name, apitest.CiCheckBlock("c1", apitest.CiCheckKept))
			head := fmt.Sprintf("%040x", index+1)
			apitest.WriteHead(t, database, "acme/widgets", 100+index, head, "open", key)
			fake.Set(head, test.runs...)
			fake.Deliver(t, 100+index, head)

			check := apitest.CheckOf(t, apitest.ReadResults(t, handler, key), "c1")
			if test.run == 0 {
				apitest.AssertCI(t, check, apitest.CiCheckRun, test.state, checkkit.CiCaseAbsentForTest, apitest.CiUnconcludedLineOf("c1", apitest.CiCheckRun, checkkit.CiCaseAbsentForTest))
				if other := fmt.Sprintf("App %d (%s)", ciOtherAppID, ciOtherAppSlug); !strings.Contains(check.CI.Detail, other) {
					t.Errorf("c1's detail %q does not name %s, the App whose run of %s the read left out", check.CI.Detail, other, apitest.CiCheckRun)
				}
				if len(check.Results) != 0 || check.PassStands.Answer != model.PassStandsNo {
					t.Errorf("c1 holds %+v and pass_stands %+v, want no result and no pass", check.Results, check.PassStands)
				}
			} else {
				apitest.AssertCI(t, check, apitest.CiCheckRun, test.state, "success", apitest.CiVerdictLineOf("c1", apitest.CiCheckRun, test.state, head))
				assertDerived(t, check, test.run, apitest.CiCheckRun, "success", test.state, head)
			}
			if pages := fake.Reads(head); pages != 2 {
				t.Errorf("the read asked for %d pages of %s's check runs, want the 2 GitHub lists them in", pages, head)
			}
		})
	}
}

// TestTheMapsAppIsTheCIAppOfItsRepository: a run counts for a name only where it is by the App
// the CI checks map in force for the head's repository gives that name. At a head holding the 143
// runs of af56a33c, a check naming CodeQL reads absent while the repository holds no map, naming
// App 57789, whose run the read left out. Once a map names App 57789 for CodeQL in apps, that
// App's run proves the check, with that App's slug as its actor, and the check naming go-test
// still counts GitHub Actions' run. A later map in force whose app_id names App 4242 makes 4242
// the CI App of every name its apps does not name: the check naming go-test is then decided by
// 4242's run, which failed, and the one naming CodeQL still by App 57789's.
func TestTheMapsAppIsTheCIAppOfItsRepository(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESAM", "acme/widgets", "The map's App")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
		apitest.CiCheckBlock("q1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="CodeQL"`))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	const ciAppID, ciAppSlug = 4242, "acme-ci"
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, twoAppsRuns(t, apitest.CompletedRun(990001, apitest.CiCheckRun, "success"), runOfApp(990002, apitest.CiCheckRun, "failure", ciAppID, ciAppSlug)))

	read := apitest.ReadResults(t, handler, issue.Key)
	codeQL := apitest.CheckOf(t, read, "q1")
	apitest.AssertCI(t, codeQL, "CodeQL", model.CIStateNoResult, checkkit.CiCaseAbsentForTest, apitest.CiUnconcludedLineOf("q1", "CodeQL", checkkit.CiCaseAbsentForTest))
	if app := fmt.Sprintf("App %d (%s)", ciCodeQLAppID, ciCodeQLAppSlug); !strings.Contains(codeQL.CI.Detail, app) {
		t.Errorf("with no map, q1's detail %q does not name %s, the App whose CodeQL run the read left out", codeQL.CI.Detail, app)
	}
	assertDerived(t, apitest.CheckOf(t, read, "c1"), 990001, apitest.CiCheckRun, "success", model.CIStatePass, apitest.HeadCommit)

	apitest.StoreCIChecksMap(t, database, "acme/widgets", "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", nil, map[string]int64{"CodeQL": ciCodeQLAppID}, nil)
	read = apitest.ReadResults(t, handler, issue.Key)
	assertAppsResult(t, apitest.CheckOf(t, read, "q1"), ciCodeQLRunID, "CodeQL", model.CIStatePass, ciCodeQLAppSlug)
	assertDerived(t, apitest.CheckOf(t, read, "c1"), 990001, apitest.CiCheckRun, "success", model.CIStatePass, apitest.HeadCommit)

	apitest.StoreCIChecksMap(t, database, "acme/widgets", "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2", new(int64(ciAppID)), map[string]int64{"CodeQL": ciCodeQLAppID}, nil)
	read = apitest.ReadResults(t, handler, issue.Key)
	assertAppsResult(t, apitest.CheckOf(t, read, "q1"), ciCodeQLRunID, "CodeQL", model.CIStatePass, ciCodeQLAppSlug)
	assertAppsResult(t, apitest.CheckOf(t, read, "c1"), 990002, apitest.CiCheckRun, model.CIStateFail, ciAppSlug)
}

func assertAppsResult(t *testing.T, check displaymodel.CheckBlock, id int64, run, state, slug string) {
	t.Helper()
	want := fmt.Sprintf("ci-run:%d", id)
	if check.CI == nil || check.CI.State != state || check.CI.Result != want {
		t.Fatalf("check %s's ci = %+v, want %s from the result %s", check.BlockID, check.CI, state, want)
	}
	if len(check.Results) != 1 {
		t.Fatalf("check %s holds %+v, want the one result derived from run %d", check.BlockID, check.Results, id)
	}
	result := check.Results[0]
	if result.ID != want || result.Run != run || result.Verdict != state || result.CommitSHA != apitest.HeadCommit ||
		result.Actor.Kind != checkkit.CiResultActorKindForTest || result.Actor.ID != slug {
		t.Fatalf("check %s's derived result = %+v, want %s, run %s's %s at %s by the App %s", check.BlockID, result, want, run, state, apitest.HeadCommit, slug)
	}
}
