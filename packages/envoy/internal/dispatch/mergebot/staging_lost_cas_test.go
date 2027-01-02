package mergebot_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type competingStagingBuild struct {
	mergebot.StagingStore
	inject, committed bool
	stallAttempts     int
}

func (s *competingStagingBuild) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string, left ...mergebot.StagingLeft) (bool, error) {
	if s.inject && !s.committed {
		ok, err := s.StagingStore.RecordStagingBuild(ctx, repo, id, sha, tree, commits, left...)
		if err != nil || !ok {
			return ok, err
		}
		s.committed = true
	}
	return s.StagingStore.RecordStagingBuild(ctx, repo, id, sha, tree, commits, left...)
}

func (s *competingStagingBuild) EndStalledStaging(ctx context.Context, repo string, id uuid.UUID, expected mergebot.StagingProgress, reason, mode string, issues map[int]string) (bool, error) {
	s.stallAttempts++
	return s.StagingStore.EndStalledStaging(ctx, repo, id, expected, reason, mode, issues)
}

func TestLostBuildCASPreservesTheOtherPodsProgress(t *testing.T) {
	t.Parallel()
	for _, competing := range []bool{false, true} {
		t.Run(map[bool]string{false: "control_ready_build_after_pause", true: "other_pod_wins_build_cas"}[competing], func(t *testing.T) {
			r := newStagingRig(t)
			r.g.noRuns = true
			stage := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: r.group.Members}
			if ok, err := r.s.StartStaging(t.Context(), stage, nil); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes' where id=$1`, stage.ID); err != nil {
				t.Fatal(err)
			}
			store := &competingStagingBuild{StagingStore: r.s, inject: competing}
			r.b.Stagings = store
			r.step(t)
			got := stagingForTimeout(t, r)
			t.Logf("competing_build_committed=%v sha=%q pushes=%d verdict=%q", store.committed, got.SHA, len(got.Pushes), got.Verdict)
			if competing && !store.committed {
				t.Fatal("the competing real build write was not exercised")
			}
			if got.SHA != "sha" || got.Verdict != "" {
				t.Fatalf("a lost build CAS discarded persisted progress: %+v", got)
			}
			if store.stallAttempts != 0 {
				t.Fatalf("a lost conditional write issued %d obsolete stall attempts", store.stallAttempts)
			}
			r.step(t)
			got = stagingForTimeout(t, r)
			if len(got.Pushes) != 1 || got.Pushes[0].Reason != mergebot.PushFirst || got.Pushes[0].SentAt.IsZero() || got.Verdict != "" {
				t.Fatalf("the next step did not resume the other pod's build: %+v", got)
			}
		})
	}
}
