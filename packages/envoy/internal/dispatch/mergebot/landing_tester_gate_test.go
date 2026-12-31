package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotRedGroupGitHubVerdictCannotAuthorizeMerges(t *testing.T) {
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.NewStagingTester = mergebot.TesterGitHub
	r.step(t)
	r.step(t)
	staging := r.first(t)
	if staging.Tester != mergebot.TesterGitHub || staging.Verdict != mergebot.StagingPassed {
		t.Fatalf("staging has tester %q and verdict %q, want a recorded GitHub pass", staging.Tester, staging.Verdict)
	}
	if calls := g.merges(); len(calls) != 0 {
		t.Fatalf("GitHub's test result authorized merges: %v", calls)
	}
}
