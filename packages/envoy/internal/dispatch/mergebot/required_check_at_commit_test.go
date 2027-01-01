package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// externalCheck is a check that the rules require from any App, such as an outside CI service,
// which the Actions run of a staging push does not post.
const externalCheck = "external-ci"

// requireExternalCheck makes the rules of the rig's snapshot require name, passed at every member's
// head.
func requireExternalCheck(r *stagingRig, name string) {
	s := &r.readiness.Snapshot
	s.RequiredChecks = append(slices.Clone(s.RequiredChecks), name)
	for i := range s.PullRequests {
		pr := &s.PullRequests[i]
		pr.PassedChecks = append(slices.Clone(pr.PassedChecks), name)
		pr.SuccessfulChecks = append(slices.Clone(pr.SuccessfulChecks), name)
	}
}

// testThenLand runs the rig's group in land mode: a step without the window's lease judges the
// staging, and steps with it land what passed, one member a step, with readiness read again at
// each new main (landSteps).
func testThenLand(t *testing.T, r *stagingRig, steps int) *landingGitHub {
	t.Helper()
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	lease := r.b.WindowLease
	r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	r.step(t)
	r.b.WindowLease = lease
	r.landSteps(t, g, steps)
	return g
}

// A check that the rules require passed at every member's head, and is absent at the staging
// commit, whose GitHub Actions run passed. Absent there is not passed (spec R21): the group waits
// for it, never passes and merges nothing, and after both waits (CheckWait) the run has no result,
// naming the check, and the bot tests the same commit again. The control has the check passed at the
// staging commit, and the group passes and its four members merge.
func TestMergeBotARequiredCheckAbsentAtTheStagingCommitIsNoPass(t *testing.T) {
	t.Run("control_passed_at_the_staging_commit", func(t *testing.T) {
		r := newStagingRig(t)
		requireExternalCheck(r, externalCheck)
		r.atStagingCommit(append(passingChecks(), check(9, externalCheck, otherCheckApp, "success")), verdictStatus)
		g := testThenLand(t, r, 6)
		if s := r.first(t); s.Verdict != mergebot.StagingPassed || len(g.merges()) != 4 {
			t.Fatalf("staging = %+v, merges %v; want the group passed and its four members merged", s, g.merges())
		}
	})
	t.Run("absent_at_the_staging_commit", func(t *testing.T) {
		r := newStagingRig(t)
		requireExternalCheck(r, externalCheck)
		r.atStagingCommit(passingChecks(), verdictStatus)
		g := testThenLand(t, r, 6)
		s := r.first(t)
		if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() || len(g.merges()) != 0 {
			t.Fatalf("staging = %+v, merges %v; want a completed run that waits for %s, and no merge", s, g.merges(), externalCheck)
		}
		r.ageCompletion(t, s, 21)
		for range 3 {
			r.step(t)
		}
		if s = r.first(t); s.Verdict == mergebot.StagingPassed || len(s.Pushes) < 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel ||
			s.Cancels[externalCheck] != 1 || len(g.merges()) != 0 {
			t.Fatalf("staging = %+v, merges %v; want no result naming %s after both waits, the same commit tested again, and no merge", s, g.merges(), externalCheck)
		}
	})
}
