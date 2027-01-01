package mergebot_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// externalCheck is a check that the rules require from an App other than GitHub Actions, such as an
// outside CI service.
const externalCheck = "external-ci"

// requireExternalCheck makes the rules of the rig's snapshot require name from app, passed at every
// member's head.
func requireExternalCheck(r *stagingRig, name string, app int64) {
	s := &r.readiness.Snapshot
	s.RequiredChecks = append(slices.Clone(s.RequiredChecks), name)
	if app != 0 {
		s.Rules.CheckApps[name] = []int64{app}
	}
	for i := range s.PullRequests {
		pr := &s.PullRequests[i]
		pr.PassedChecks = append(slices.Clone(pr.PassedChecks), name)
		pr.SuccessfulChecks = append(slices.Clone(pr.SuccessfulChecks), name)
	}
}

// testThenLand runs the rig's group in land mode: a step without the window's lease judges the
// staging, and steps with it land what passed.
func testThenLand(t *testing.T, r *stagingRig, steps int) *landingGitHub {
	t.Helper()
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	lease := r.b.WindowLease
	r.b.WindowLease = func(context.Context, func(context.Context) error) (bool, error) { return false, nil }
	r.step(t)
	r.b.WindowLease = lease
	for range steps {
		r.step(t)
	}
	return g
}

// A check that the rules require from another App passed at every member's head, and is absent at
// the staging commit. Absent there is not passed (spec R21): the group does not pass, and no member
// merges. The control requires no such check, and the group passes and merges.
func TestMergeBotARequiredCheckAbsentAtTheStagingCommitIsNoPass(t *testing.T) {
	t.Run("control_no_external_check", func(t *testing.T) {
		r := newStagingRig(t)
		g := testThenLand(t, r, 3)
		if s := r.first(t); s.Verdict != mergebot.StagingPassed || len(g.merges()) != 4 {
			t.Fatalf("staging verdict %q, merges %v; want the group passed and its four members merged", s.Verdict, g.merges())
		}
	})
	t.Run("absent_at_the_staging_commit", func(t *testing.T) {
		r := newStagingRig(t)
		requireExternalCheck(r, externalCheck, 99)
		g := testThenLand(t, r, 3)
		if s := r.first(t); s.Verdict == mergebot.StagingPassed || len(g.merges()) != 0 {
			t.Fatalf("staging verdict %q, merges %v; want no pass and no merge while %s is absent at the staging commit", s.Verdict, g.merges(), externalCheck)
		}
	})
}

func TestDiagAbsentCheck(t *testing.T) {
	for _, app := range []int64{99, 0} {
		r := newStagingRig(t)
		requireExternalCheck(r, externalCheck, app)
		g := testThenLand(t, r, 3)
		s := r.first(t)
		t.Errorf("app %d: verdict %q pushes %d merges %v landing failure %q; logs: %s", app, s.Verdict, len(s.Pushes), g.merges(), landingFailure(t, r), r.logs.String())
	}
}
