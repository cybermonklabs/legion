package mergewindow_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The own CI cutover reads the job that the deployment configures (ENVOY_MERGE_BOT_OWN_CI_JOB), here
// verify beside the default ci. With no job configured there is no own CI, so no cutover.
const cutoverRepo, ownCIJob = "cybermonklabs/legion", "verify"

func TestOwnCIAfterCutoverAsksForTheConfiguredJob(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repo, job string
		required        []string
		want            bool
	}{
		{"the rules left the configured job out", cutoverRepo, ownCIJob, []string{"title"}, true},
		{"the rules still require the configured job", cutoverRepo, ownCIJob, []string{"title", ownCIJob}, false},
		{"the rules require a check named ci, which is not the configured job", cutoverRepo, ownCIJob, []string{"title", "ci"}, true},
		{"default job left out", cutoverRepo, "ci", []string{"title"}, true},
		{"default job required", cutoverRepo, "ci", []string{"title", "ci"}, false},
		{"no own CI job configured", cutoverRepo, "", []string{"title"}, false},
		{"control: another repository", "acme/widgets", ownCIJob, []string{"title"}, false},
	} {
		if got := mergewindow.OwnCIAfterCutover(row.repo, row.required, row.job); got != row.want {
			t.Errorf("%s: OwnCIAfterCutover(%s, %v, %q) = %t, want %t", row.name, row.repo, row.required, row.job, got, row.want)
		}
	}
}

func TestWaitingOwnCINamesTheConfiguredJob(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		job  string
		runs []mergewindow.CheckRun
		want mergewindow.RunningCheck
	}{
		{"the configured job runs", ownCIJob, []mergewindow.CheckRun{{Name: ownCIJob, App: holderActions, Running: true}},
			mergewindow.RunningCheck{Name: ownCIJob}},
		{"another Actions run shows the configured job's CI", ownCIJob, []mergewindow.CheckRun{{Name: "lint", App: holderActions, Running: true}},
			mergewindow.RunningCheck{Name: ownCIJob, Evidence: "lint"}},
		{"a run named ci is evidence only, not the configured job", ownCIJob, []mergewindow.CheckRun{{Name: "ci", App: holderActions, Running: true}},
			mergewindow.RunningCheck{Name: ownCIJob, Evidence: "ci"}},
		{"the configured job failed", ownCIJob, []mergewindow.CheckRun{{Name: ownCIJob, App: holderActions, Conclusion: "failure"}, {Name: "ci", App: holderActions, Running: true}},
			mergewindow.RunningCheck{}},
		{"default job runs", "ci", []mergewindow.CheckRun{{Name: "ci", App: holderActions, Running: true}},
			mergewindow.RunningCheck{Name: "ci"}},
		{"control: the configured job of another App", ownCIJob, []mergewindow.CheckRun{{Name: ownCIJob, App: holderActions + 1, Running: true}},
			mergewindow.RunningCheck{}},
	} {
		if got := mergewindow.WaitingOwnCI(mergewindow.PullRequest{CheckRuns: row.runs}, row.job); got != row.want {
			t.Errorf("%s: WaitingOwnCI = %+v, want %+v", row.name, got, row.want)
		}
	}
}

func TestRequiredCheckStartedAtTimesTheConfiguredJob(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	// Completed runs, so that only the run of the job, not a running Actions run, can start the wait.
	reads := mergewindow.CheckReads{}.Add([]mergewindow.CheckRun{{Name: "ci", App: holderActions, Conclusion: "success"}}, nil, t0)
	reads = reads.Add([]mergewindow.CheckRun{{Name: ownCIJob, App: holderActions, Conclusion: "success"}}, nil, t0.Add(time.Minute))
	title := map[string][]int64{"title": {17}}
	for _, row := range []struct {
		name     string
		repo     string
		job      string
		required []string
		want     time.Time
		started  bool
	}{
		{"the configured job's run starts the wait", cutoverRepo, ownCIJob, []string{"title"}, t0.Add(time.Minute), true},
		{"the rules require a check named ci: the configured job still starts it", cutoverRepo, ownCIJob, []string{"title", "ci"}, t0.Add(time.Minute), true},
		{"default job", cutoverRepo, "ci", []string{"title"}, t0, true},
		{"no own CI job configured", cutoverRepo, "", []string{"title"}, time.Time{}, false},
		{"control: another repository", "acme/widgets", ownCIJob, []string{"title"}, time.Time{}, false},
	} {
		apps := title
		if len(row.required) > 1 {
			apps = map[string][]int64{"title": {17}, "ci": {holderActions + 1}}
		}
		if start, started := mergewindow.RequiredCheckStartedAt(row.repo, reads, row.required, apps, row.job); started != row.started || !start.Equal(row.want) {
			t.Errorf("%s: RequiredCheckStartedAt = %s, %t; want %s, %t", row.name, start, started, row.want, row.started)
		}
	}
}
