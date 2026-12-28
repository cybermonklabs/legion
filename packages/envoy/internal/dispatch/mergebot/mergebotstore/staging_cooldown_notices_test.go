package mergebotstore_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestInfrastructureNoticesUseTheRecordedRetryDeadline(t *testing.T) {
	t.Parallel()
	for _, verdict := range []mergebot.StagingVerdict{mergebot.StagingStalled, mergebot.StagingCancelledThrice} {
		t.Run(string(verdict), func(t *testing.T) {
			s, p, st := pushStaging(t)
			if verdict == mergebot.StagingStalled {
				snapshot, _, active, err := s.InFlightStaging(t.Context(), st.Repo)
				if err != nil || !active {
					t.Fatal(active, err)
				}
				if ok, err := s.EndStalledStaging(t.Context(), st.Repo, st.ID, snapshot.Progress(), "worker unavailable", mergebot.ModeLand); err != nil || !ok {
					t.Fatal(ok, err)
				}
			} else {
				var left []mergebot.StagingLeft
				for _, m := range st.Members {
					left = append(left, mergebot.StagingLeft{Number: m.Number, Head: m.Head, Reason: mergebot.LeftCancelledThrice, Run: 101, Test: "shard"})
				}
				if ok, err := s.EndStaging(t.Context(), st.Repo, st.ID, 1, 101, verdict, left, nil, mergebot.ModeLand); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			var endedMode string
			if err := p.QueryRow(t.Context(), `select ended_mode from merge_bot_stagings where repo=$1 and id=$2`, st.Repo, st.ID).Scan(&endedMode); err != nil || endedMode != mergebot.ModeLand {
				t.Fatalf("infrastructure ending mode = %q, %v", endedMode, err)
			}
			ended, ok, err := s.Staging(t.Context(), st.Repo, st.ID)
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
