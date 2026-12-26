package mergebot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type pauseAfterStagingCompletion struct{ mergebot.StagingStore }

func (s pauseAfterStagingCompletion) RecordStagingCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	ok, err := s.StagingStore.RecordStagingCompletion(ctx, repo, id, n, run)
	if err == nil && ok {
		return true, errors.New("test process stopped after recording completion")
	}
	return ok, err
}
func TestStagingPauseAfterCompletionDoesNotDiscardAGreenResult(t *testing.T) {
	t.Parallel()
	for _, pause := range []bool{false, true} {
		t.Run(map[bool]string{false: "control_no_pause", true: "completed_31_minutes_ago"}[pause], func(t *testing.T) {
			r := newStagingRig(t)
			r.b.Stagings = pauseAfterStagingCompletion{r.s}
			r.step(t)
			s := stagingForTimeout(t, r)
			if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() {
				t.Fatalf("pause boundary was not reached: %+v", s)
			}
			if pause {
				if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '31 minutes' where staging=$1`, s.ID); err != nil {
					t.Fatal(err)
				}
			}
			r.b = &mergebot.Bot{Modes: r.b.Modes, Store: r.s, Stagings: r.s, StagingConfig: legionStagingConfig, StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Teller: r.b.Teller, Now: func() time.Time { t.Fatal("resume read the pod clock"); return time.Time{} }}
			r.step(t)
			if got := stagingForTimeout(t, r); got.Verdict != mergebot.StagingPassed {
				t.Fatalf("a ready completed result was discarded after a pause: %+v", got)
			}
		})
	}
}
func TestStagingOldBuildOrPushProceedsWhenTheWorkerRecovers(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"build", "first_push"} {
		t.Run(phase, func(t *testing.T) {
			r := newStagingRig(t)
			suffix := ""
			if phase == "first_push" {
				suffix = "/1"
			}
			r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: errors.New("worker unavailable"), refSuffix: suffix}
			r.step(t)
			s := stagingForTimeout(t, r)
			if s.Verdict != "" {
				t.Fatal("young failed work ended before its bound")
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes' where id=$1`, s.ID); err != nil {
				t.Fatal(err)
			}
			r.b.Builder = r.builder
			r.step(t)
			if got := stagingForTimeout(t, r); got.Verdict != mergebot.StagingPassed {
				t.Fatalf("available work was discarded before trying it: %+v", got)
			}
		})
	}
}
