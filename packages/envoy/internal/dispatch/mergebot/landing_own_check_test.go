package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The proof asks a staging commit for no check that Dispatch posts itself, and takes every other
// check from each App that the rules name for it, the bot's own App included. A required check the
// rules pin to no App, and whose name no process of Dispatch or Legion posts, passes by its commit
// status alone, and fails by a failing one.
func TestALandingAsksForTheChecksOfTheRules(t *testing.T) {
	const otherApp int64 = 99
	for _, row := range []struct {
		name, check string
		pins        []int64
		runs        []mergewindow.CheckRun
		statuses    []mergewindow.CommitStatus
		failed      string
	}{
		{name: "dispatch_verification_is_not_asked_for", check: checknames.DispatchVerificationCheck},
		{name: "the_merge_window_check_is_not_asked_for", check: checknames.MergeWindowCheck},
		{name: "the_merge_order_check_is_not_asked_for", check: checknames.MergeOrderCheck},
		{name: "a_pin_to_the_bots_app_alone_is_kept", check: "extra", pins: []int64{mergewindow.MergeBotApp},
			runs: []mergewindow.CheckRun{{Name: "extra", App: otherApp, Conclusion: "success"}}, failed: "extra"},
		{name: "a_pin_to_the_bots_app_beside_another_is_kept", check: "extra", pins: []int64{otherApp, mergewindow.MergeBotApp},
			runs: []mergewindow.CheckRun{{Name: "extra", App: otherApp, Conclusion: "success"}}, failed: "extra"},
		{name: "the_bots_app_passed_it", check: "extra", pins: []int64{mergewindow.MergeBotApp},
			runs: []mergewindow.CheckRun{{Name: "extra", App: mergewindow.MergeBotApp, Conclusion: "success"}}},
		{name: "an_unpinned_check_passed_by_its_status", check: "extra",
			statuses: []mergewindow.CommitStatus{{Context: "extra", State: "success"}}},
		{name: "an_unpinned_check_failed_by_its_status", check: "extra",
			statuses: []mergewindow.CommitStatus{{Context: "extra", State: "failure"}}, failed: "extra"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			snapshot := &r.readiness.Snapshot
			snapshot.RequiredChecks = append(slices.Clone(snapshot.RequiredChecks), row.check)
			if len(row.pins) > 0 {
				snapshot.Rules.CheckApps[row.check] = row.pins
			}
			for i := range snapshot.PullRequests {
				pr := &snapshot.PullRequests[i]
				pr.PassedChecks = append(slices.Clone(pr.PassedChecks), row.check)
				pr.SuccessfulChecks = append(slices.Clone(pr.SuccessfulChecks), row.check)
				pr.CheckRuns = slices.Clone(pr.CheckRuns)
				for _, app := range row.pins {
					pr.CheckRuns = append(pr.CheckRuns, mergewindow.CheckRun{Name: row.check, App: app, Conclusion: "success"})
				}
			}
			runs, statuses := passedStagingCommit()
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": append(runs, row.runs...)}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": append(statuses, row.statuses...)}
			r.landSteps(t, g, 6)
			failure := landingFailure(t, r)
			if row.failed != "" {
				if len(g.merges()) != 0 || !strings.Contains(failure, "the required check "+row.failed+" did not pass") {
					t.Fatalf("merges = %v, landing failure %q; want no merge without %s", g.merges(), failure, row.failed)
				}
				return
			}
			if want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}; !slices.Equal(g.merges(), want) || !landed(t, r) {
				t.Fatalf("merges = %v, landing failure %q, verdict %q; want %v", g.merges(), failure, r.first(t).Verdict, want)
			}
		})
	}
}
