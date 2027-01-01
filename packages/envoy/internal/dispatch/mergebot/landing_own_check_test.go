package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The staging's verdict and the landing's proof ask a staging commit for no check that Dispatch
// posts itself, and take every other check from each App that the rules name for it, the bot's own
// App included: a check missing from such an App makes the staging wait.
func TestALandingAsksForTheChecksOfTheRules(t *testing.T) {
	const otherApp int64 = 99
	for _, row := range []struct {
		name, check string
		pins        []int64
		runs        []mergebot.StagingCheck
		waits       bool
	}{
		{name: "dispatch_verification_is_not_asked_for", check: checknames.DispatchVerificationCheck},
		{name: "the_merge_window_check_is_not_asked_for", check: checknames.MergeWindowCheck},
		{name: "the_merge_order_check_is_not_asked_for", check: checknames.MergeOrderCheck},
		{name: "a_pin_to_the_bots_app_alone_is_kept", check: "extra", pins: []int64{mergewindow.MergeBotApp},
			runs: []mergebot.StagingCheck{{ID: 10, Name: "extra", App: otherApp, Status: "completed", Conclusion: "success"}}, waits: true},
		{name: "a_pin_to_the_bots_app_beside_another_is_kept", check: "extra", pins: []int64{otherApp, mergewindow.MergeBotApp},
			runs: []mergebot.StagingCheck{{ID: 10, Name: "extra", App: otherApp, Status: "completed", Conclusion: "success"}}, waits: true},
		{name: "the_bots_app_passed_it", check: "extra", pins: []int64{mergewindow.MergeBotApp},
			runs: []mergebot.StagingCheck{{ID: 10, Name: "extra", App: mergewindow.MergeBotApp, Status: "completed", Conclusion: "success"}}},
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
			g.stagingChecks = map[string][]mergebot.StagingCheck{"sha": append(runs, row.runs...)}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
			r.landSteps(t, g, 6)
			failure := landingFailure(t, r)
			if row.waits {
				if staging := r.first(t); len(g.merges()) != 0 || staging.Verdict != "" || failure != "" {
					t.Fatalf("merges = %v, staging %+v, landing failure %q; want the staging to wait for %s from the bot's App", g.merges(), staging, failure, row.check)
				}
				return
			}
			if want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}; !slices.Equal(g.merges(), want) || !landed(t, r) {
				t.Fatalf("merges = %v, landing failure %q, verdict %q; want %v", g.merges(), failure, r.first(t).Verdict, want)
			}
		})
	}
}
