//go:build testhooks

package checks_test

import (
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cichecks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// The check states settler decides ci-ok as the results route does, by the one selection
// (cichecks.Select), from Dispatch's CI record: a run's start is GitHub's started_at, which the
// record keeps as its check_run delivery gave it. So from the end of ci-ok's evidence
// (contracts.CIOKEvidenceEnd) on, a ci-ok run that began at the end or after it is absent, whatever
// its conclusion, and so is one whose delivery gave no start. A ci-ok run from before the end is
// read as before, one that began before the end and completed after it included, as is another
// job's run after the end.
// Where the head holds a run from before the end and a later one, the record keeps both and the
// earlier decides, in whichever order the two arrive, while the later one runs, and where each is a
// run of another of the two pull requests at the commit. Each run is GitHub Actions', alone in a
// suite of its own whose facts the record holds: a pull_request run whose attempt started before
// the run, so the selection counts it at the open pull request's current head.
// It fails where the selection reads a ci-ok run's completion as its start: the row "a pass from
// before the end, then a run that began before it and failed after it" then reads yes, since its
// failing run completed after the end, and every other completed run here completes when it starts.
// It fails where the selection reads the time a run's delivery was stored as its start: the rig
// stores each delivery after the end (cieventstest's clock starts an hour before the test), so each
// row that reads yes or fail by a ci-ok run reads no for no_result. And it fails where a run with no
// start proves: the row "a ci-ok success with no time" reads yes.
func TestTheSettlerReadsNoResultFromACIOKRunFromTheEvidenceEndOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	r := apitest.NewCIRecordRig(t)
	r.Attach(database.Pool)
	reader := cievents.StoreReader{Queryer: database.Pool}
	const repo = "acme/widgets"
	absent := ciStateWant{state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult, ciCase: checkkit.CiCaseAbsentForTest, proved: true}
	yes := ciStateWant{state: model.PassStandsYes, ciCase: "success", roles: []string{core.CiResultRoleForTest}, proved: true}
	fail := ciStateWant{state: model.PassStandsNo, reason: model.PassSubjectReasonFail, ciCase: "failure", proved: true}
	at := func(d time.Duration) string { return contracts.CIOKEvidenceEnd.Add(d).Format(time.RFC3339) }
	type run struct {
		number                   int
		job, conclusion, observe string
		id                       int64
		started                  string
	}
	for index, row := range []struct {
		name string
		runs []run
		prs  []int
		want ciStateWant
	}{
		{name: "a ci-ok success observed after the end", runs: []run{{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 1}}, want: absent},
		{name: "a ci-ok success observed at the end", runs: []run{{job: "ci-ok", conclusion: "success", observe: at(0), id: 1}}, want: absent},
		{name: "a ci-ok failure observed after the end", runs: []run{{job: "ci-ok", conclusion: "failure", observe: at(time.Minute), id: 1}}, want: absent},
		{name: "a ci-ok success with no time", runs: []run{{job: "ci-ok", conclusion: "success", id: 1}}, want: absent},
		{name: "a ci-ok success observed before the end", runs: []run{{job: "ci-ok", conclusion: "success", observe: at(-time.Second), id: 1}}, want: yes},
		{name: "a ci-ok failure observed before the end", runs: []run{{job: "ci-ok", conclusion: "failure", observe: at(-time.Hour), id: 1}}, want: fail},
		{name: "another job's success observed after the end", runs: []run{{job: "go-checks", conclusion: "success", observe: at(time.Hour), id: 1}}, want: yes},
		{name: "a pass from before the end, then a later plain run", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), id: 1},
			{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 2},
		}, want: yes},
		{name: "a later plain run, then the pass from before the end arriving late", runs: []run{
			{job: "ci-ok", conclusion: "failure", observe: at(time.Hour), id: 2},
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), id: 1},
		}, want: yes},
		{name: "a fail from before the end, then a later pass", runs: []run{
			{job: "ci-ok", conclusion: "failure", observe: at(-time.Hour), id: 1},
			{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 2},
		}, want: fail},
		{name: "two later runs after a pass from before the end", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), id: 1},
			{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 2},
			{job: "ci-ok", conclusion: "failure", observe: at(2 * time.Hour), id: 3},
		}, want: yes},
		{name: "two runs after the end", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 1},
			{job: "ci-ok", conclusion: "success", observe: at(2 * time.Hour), id: 2},
		}, want: absent},
		{name: "the pass from before the end on one pull request, a later run on another at the commit", prs: []int{0, 1}, runs: []run{
			{number: 0, job: "ci-ok", conclusion: "success", observe: at(-time.Hour), id: 1},
			{number: 1, job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 2},
		}, want: yes},
		{name: "a pass from before the end, then a run that began before it and failed after it", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), started: at(-time.Hour), id: 1},
			{job: "ci-ok", conclusion: "failure", observe: at(time.Minute), started: at(-time.Minute), id: 2},
		}, want: fail},
		{name: "a pass from before the end, then a later run in progress", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), started: at(-time.Hour), id: 1},
			{job: "ci-ok", observe: at(time.Hour), started: at(time.Hour), id: 2},
		}, want: yes},
	} {
		base := 600 + 10*index
		sha := apitest.CiRecordSHA(base)
		prs := []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: base})}
		if row.prs != nil {
			prs = nil
			for _, offset := range row.prs {
				prs = append(prs, *checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: base + offset}))
			}
		}
		for _, w := range row.runs {
			id := int64(base)*100 + w.id
			started, completed := any(nil), any(nil)
			switch {
			case w.started != "":
				started = w.started
			case w.observe != "":
				started = w.observe
			}
			status := "completed"
			if w.conclusion == "" && w.observe != "" {
				status = "in_progress"
			} else if w.observe != "" {
				completed = w.observe
			}
			conclusion := any(nil)
			if w.conclusion != "" {
				conclusion = w.conclusion
			}
			apitest.DeliverCIRuns(t, r, repo, sha, []map[string]any{{
				"id": id, "name": w.job, "status": status, "conclusion": conclusion, "started_at": started, "completed_at": completed,
				"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", repo, id),
				"app":      map[string]any{"id": cichecks.GitHubActionsAppID, "slug": "github-actions"},
			}})
		}
		checks := []displaymodel.CheckBlock{apitest.StateCheckBlock("k-ci", row.runs[0].job)}
		head := *checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: repo, Sha: sha, Checks: checks, PullRequests: prs})
		answers, err := delivery.CheckStatesCIAtForTest(t.Context(), reader, cievents.DispatchChecks{}, head)
		if err != nil {
			t.Fatalf("%s: the read answered %v", row.name, err)
		}
		answer, proved := answers["k-ci"]
		if got := stateOfCheck(checks[0], head, answer, proved); got.state != row.want.state || got.reason != row.want.reason ||
			got.ciCase != row.want.ciCase || got.proved != row.want.proved || !slices.Equal(got.roles, row.want.roles) {
			t.Fatalf("%s: k-ci is %+v, want %+v (the read: %+v)", row.name, got, row.want, checkkit.CheckStateCICiForTest(&answer))
		}
	}
}

func TestTheSettlerReadsNoResultFromACIOKRunFromTheEvidenceEndOnInLegacyMode(t *testing.T) {
	t.Parallel()
	r := apitest.NewListenerCIRig(t)
	const owner, repo = "acme", "widgets"
	absent := ciStateWant{state: model.PassStandsNo, reason: model.PassSubjectReasonNoResult, ciCase: checkkit.CiCaseAbsentForTest, proved: true}
	yes := ciStateWant{state: model.PassStandsYes, ciCase: "success", roles: []string{core.CiResultRoleForTest}, proved: true}
	fail := ciStateWant{state: model.PassStandsNo, reason: model.PassSubjectReasonFail, ciCase: "failure", proved: true}
	at := func(d time.Duration) string { return contracts.CIOKEvidenceEnd.Add(d).Format(time.RFC3339) }
	type run struct {
		number                   int
		job, conclusion, observe string
		id                       uint64
		started                  string
	}
	for index, row := range []struct {
		name string
		runs []run
		prs  []int
		want ciStateWant
	}{
		{name: "a ci-ok success observed after the end", runs: []run{{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 1}}, want: absent},
		{name: "a ci-ok success observed at the end", runs: []run{{job: "ci-ok", conclusion: "success", observe: at(0), id: 1}}, want: absent},
		{name: "a ci-ok failure observed after the end", runs: []run{{job: "ci-ok", conclusion: "failure", observe: at(time.Minute), id: 1}}, want: absent},
		{name: "a ci-ok success with no time", runs: []run{{job: "ci-ok", conclusion: "success", id: 1}}, want: absent},
		{name: "a ci-ok success observed before the end", runs: []run{{job: "ci-ok", conclusion: "success", observe: at(-time.Second), id: 1}}, want: yes},
		{name: "a ci-ok failure observed before the end", runs: []run{{job: "ci-ok", conclusion: "failure", observe: at(-time.Hour), id: 1}}, want: fail},
		{name: "another job's success observed after the end", runs: []run{{job: "go-checks", conclusion: "success", observe: at(time.Hour), id: 1}}, want: yes},
		{name: "a pass from before the end, then a later plain run", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), id: 1},
			{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 2},
		}, want: yes},
		{name: "a later plain run, then the pass from before the end arriving late", runs: []run{
			{job: "ci-ok", conclusion: "failure", observe: at(time.Hour), id: 2},
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), id: 1},
		}, want: yes},
		{name: "a fail from before the end, then a later pass", runs: []run{
			{job: "ci-ok", conclusion: "failure", observe: at(-time.Hour), id: 1},
			{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 2},
		}, want: fail},
		{name: "two later runs after a pass from before the end", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), id: 1},
			{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 2},
			{job: "ci-ok", conclusion: "failure", observe: at(2 * time.Hour), id: 3},
		}, want: yes},
		{name: "two runs after the end", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 1},
			{job: "ci-ok", conclusion: "success", observe: at(2 * time.Hour), id: 2},
		}, want: absent},
		{name: "the pass from before the end on one pull request, a later run on another at the commit", prs: []int{0, 1}, runs: []run{
			{number: 0, job: "ci-ok", conclusion: "success", observe: at(-time.Hour), id: 1},
			{number: 1, job: "ci-ok", conclusion: "success", observe: at(time.Hour), id: 2},
		}, want: yes},
		{name: "a pass from before the end, then a run that began before it and failed after it", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), started: at(-time.Hour), id: 1},
			{job: "ci-ok", conclusion: "failure", observe: at(time.Minute), started: at(-time.Minute), id: 2},
		}, want: fail},
		{name: "a pass from before the end, then a later run in progress", runs: []run{
			{job: "ci-ok", conclusion: "success", observe: at(-time.Hour), started: at(-time.Hour), id: 1},
			{job: "ci-ok", observe: at(time.Hour), started: at(time.Hour), id: 2},
		}, want: yes},
	} {
		base := 600 + 10*index
		sha := apitest.CiRecordSHA(base)
		prs := []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: base})}
		if row.prs != nil {
			prs = nil
			for _, offset := range row.prs {
				prs = append(prs, *checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: base + offset}))
			}
		}
		for _, w := range row.runs {
			status := "completed"
			if w.conclusion == "" && w.observe != "" {
				status = "in_progress"
			}
			number := base + w.number
			id := uint64(base)*100 + w.id
			if _, err := r.Store.Record(testnats.Context(t), contracts.CIObservation{Owner: owner, Repo: repo, Number: strconv.Itoa(number),
				SHA: sha, CheckName: contracts.CheckNameKey(w.job), CheckRunID: id,
				URL:    fmt.Sprintf("https://github.com/%s/%s/runs/%d", owner, repo, id),
				Status: status, Conclusion: w.conclusion, ObservedAt: w.observe, StartedAt: w.started,
				AppID: contracts.GithubActionsAppID, SuiteID: strconv.FormatUint(id, 10)}); err != nil {
				t.Fatalf("%s: record run %d: %v", row.name, w.id, err)
			}
			r.WorkflowRun(owner, repo, number, sha, id, apitest.CiWorkflowPath, "pull_request", id, 1, apitest.CiAttemptStartedAt)
		}
		checks := []displaymodel.CheckBlock{apitest.StateCheckBlock("k-ci", row.runs[0].job)}
		head := *checkkit.NewCheckStateHeadForTest(checkkit.CheckStateHeadFieldsForTest{Repo: owner + "/" + repo, Sha: sha, Checks: checks, PullRequests: prs})
		answers, _, _, err := delivery.CheckStatesListenerCIAtForTest(t.Context(), r.Reader, head)
		if err != nil {
			t.Fatalf("%s: the read answered %v", row.name, err)
		}
		answer, proved := answers["k-ci"]
		if got := stateOfCheck(checks[0], head, answer, proved); got.state != row.want.state || got.reason != row.want.reason ||
			got.ciCase != row.want.ciCase || got.proved != row.want.proved || !slices.Equal(got.roles, row.want.roles) {
			t.Fatalf("%s: k-ci is %+v, want %+v (the read: %+v)", row.name, got, row.want, checkkit.CheckStateCICiForTest(&answer))
		}
	}
}
