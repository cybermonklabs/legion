package mergebot_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The proof asks a staging commit for no check that Dispatch posts itself, and takes every other
// check from each App that the rules name for it, the bot's own App included.
func TestALandingAsksForTheChecksOfTheRules(t *testing.T) {
	const otherApp int64 = 99
	for _, row := range []struct {
		name, check string
		pins        []int64
		runs        []mergewindow.CheckRun
		approval    mergewindow.ApprovalCheck
		failed      string
	}{
		{name: "the_approval_check_is_not_asked_for", check: "approved", pins: []int64{otherApp}, approval: mergewindow.ApprovalCheck{Name: "approved", AppID: otherApp}},
		{name: "dispatch_verification_is_not_asked_for", check: checknames.DispatchVerificationCheck},
		{name: "a_pin_to_the_bots_app_alone_is_kept", check: "extra", pins: []int64{mergewindow.MergeBotApp},
			runs: []mergewindow.CheckRun{{Name: "extra", App: otherApp, Conclusion: "success"}}, failed: "extra"},
		{name: "a_pin_to_the_bots_app_beside_another_is_kept", check: "extra", pins: []int64{otherApp, mergewindow.MergeBotApp},
			runs: []mergewindow.CheckRun{{Name: "extra", App: otherApp, Conclusion: "success"}}, failed: "extra"},
		{name: "the_bots_app_passed_it", check: "extra", pins: []int64{mergewindow.MergeBotApp},
			runs: []mergewindow.CheckRun{{Name: "extra", App: mergewindow.MergeBotApp, Conclusion: "success"}}},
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
			snapshot.ApprovalCheck = row.approval
			for i := range snapshot.PullRequests {
				pr := &snapshot.PullRequests[i]
				if row.approval.Name != "" {
					pr.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: pr.Head, AppID: otherApp, ID: 1, Conclusion: "success", CompletedAt: botPassAt.Add(-time.Hour)}
				}
				pr.PassedChecks = append(slices.Clone(pr.PassedChecks), row.check)
				pr.SuccessfulChecks = append(slices.Clone(pr.SuccessfulChecks), row.check)
				pr.CheckRuns = slices.Clone(pr.CheckRuns)
				for _, app := range row.pins {
					pr.CheckRuns = append(pr.CheckRuns, mergewindow.CheckRun{Name: row.check, App: app, Conclusion: "success"})
				}
			}
			runs, statuses := passedStagingCommit()
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": append(runs, row.runs...)}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
			for range 3 {
				r.step(t)
			}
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
