package mergebotstore_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"testing"
	"time"
)

func TestInfrastructureNoticesUseTheRecordedRetryDeadline(t *testing.T) {
	t.Parallel()
	for _, verdict := range []mergebot.StagingVerdict{mergebot.StagingStalled, mergebot.StagingCancelledThrice} {
		t.Run(string(verdict), func(t *testing.T) {
			s, _, st := pushStaging(t)
			if verdict == mergebot.StagingStalled {
				if ok, err := s.EndStalledStaging(t.Context(), st.Repo, st.ID, 1, 101, "worker unavailable"); err != nil || !ok {
					t.Fatal(ok, err)
				}
			} else {
				var left []mergebot.StagingLeft
				for _, m := range st.Members {
					left = append(left, mergebot.StagingLeft{Number: m.Number, Head: m.Head, Reason: mergebot.LeftCancelledThrice, Run: 101, Test: "shard"})
				}
				if ok, err := s.EndStaging(t.Context(), st.Repo, st.ID, 1, 101, verdict, left, nil); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			ended, ok, err := s.LastEndedStaging(t.Context(), st.Repo)
			if err != nil || !ok {
				t.Fatal(ok, err)
			}
			notices, err := s.UntoldLeft(t.Context(), st.Repo, 10)
			if err != nil || len(notices) != len(st.Members) {
				t.Fatalf("pending infrastructure notices = %+v %v", notices, err)
			}
			for _, notice := range notices {
				if !notice.RetryAfter.Equal(ended.EndedAt.Add(30 * time.Minute)) {
					t.Fatalf("notice deadline did not come from its ending: %+v, end %v", notice, ended.EndedAt)
				}
			}
		})
	}
}
