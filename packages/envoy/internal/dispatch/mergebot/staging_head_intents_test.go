package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotPassedStagingHeadIntentsKeepTheMemberAndTestedCommit(t *testing.T) {
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.step(t)
	staged := r.first(t)
	if staged.Verdict != mergebot.StagingPassed {
		t.Fatalf("staging = %+v; want a passed staging", staged)
	}
	// Discovery owns these intents, including when a prior staging step has finished.
	if _, err := r.s.NewMergeGroups(t.Context(), stagingRepo, 64); err != nil {
		t.Fatal(err)
	}
	checks, _, err := r.s.UnfinishedTreeChecks(t.Context(), stagingRepo, 64)
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) != len(staged.Members) {
		t.Fatalf("head intents = %d; want %d", len(checks), len(staged.Members))
	}
	for _, member := range staged.Members {
		found := false
		for _, check := range checks {
			if check.HeadSHA != member.Head {
				continue
			}
			found = true
			if check.Kind != "head" || check.Number != member.Number || check.BaseSHA != staged.SHA || check.Staging != staged.ID {
				t.Errorf("head intent for member #%d = %+v; want member %d and tested commit %s", member.Number, check, member.Number, staged.SHA)
			}
		}
		if !found {
			t.Errorf("no head intent for member #%d", member.Number)
		}
	}
}
