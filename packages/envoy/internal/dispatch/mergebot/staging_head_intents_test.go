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

func TestMergeBotHeadIntentsUseTheModeAtStagingEnd(t *testing.T) {
	for _, startMode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		for _, endMode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
			t.Run(startMode+"_to_"+endMode, func(t *testing.T) {
				r := newStagingRig(t)
				r.b.Modes[stagingRepo] = startMode
				r.g.noRuns = true
				r.step(t)
				if s := r.first(t); s.Verdict != "" {
					t.Fatalf("control ended before mode switch: %+v", s)
				}
				r.b.Modes[stagingRepo] = endMode
				r.g.noRuns = false
				r.step(t)
				s := r.first(t)
				if s.Verdict != mergebot.StagingPassed {
					t.Fatalf("staging did not pass: %+v", s)
				}
				if _, err := r.s.NewMergeGroups(t.Context(), stagingRepo, 64); err != nil {
					t.Fatal(err)
				}
				checks, _, err := r.s.UnfinishedTreeChecks(t.Context(), stagingRepo, 64)
				if err != nil {
					t.Fatal(err)
				}
				want := 0
				if endMode == mergebot.ModeLand {
					want = len(s.Members)
				}
				if len(checks) != want {
					t.Fatalf("staging started %s and ended %s created %d head intents, want %d", startMode, endMode, len(checks), want)
				}
			})
		}
	}
}
