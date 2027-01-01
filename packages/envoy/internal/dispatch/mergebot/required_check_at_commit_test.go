package mergebot_test

import (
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
	s.Rules.CheckApps[name] = []int64{app}
	for i := range s.PullRequests {
		pr := &s.PullRequests[i]
		pr.PassedChecks = append(slices.Clone(pr.PassedChecks), name)
		pr.SuccessfulChecks = append(slices.Clone(pr.SuccessfulChecks), name)
	}
}

// A check that the rules require from another App passed at every member's head, and is absent at
// the staging commit, whose GitHub Actions run passed. Absent there is not passed (spec R21): the
// group does not pass, and no member merges.
func TestMergeBotARequiredCheckAbsentAtTheStagingCommitIsNoPass(t *testing.T) {
	r := newStagingRig(t)
	requireExternalCheck(r, externalCheck, 99)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	for range 6 {
		r.step(t)
	}
	if s := r.first(t); s.Verdict == mergebot.StagingPassed || len(g.merges()) != 0 {
		t.Fatalf("staging verdict %q, merges %v; want no pass and no merge while %s is absent at the staging commit", s.Verdict, g.merges(), externalCheck)
	}
}
