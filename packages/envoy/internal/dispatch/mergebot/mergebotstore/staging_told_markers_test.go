package mergebotstore_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

func TestStagingToldMarkersCommitAndRollbackWithTheClaim(t *testing.T) {
	t.Parallel()
	for _, unknown := range []bool{false, true} {
		t.Run(map[bool]string{false: "departure", true: "unit_notice"}[unknown], func(t *testing.T) {
			s, p, st := pushStaging(t)
			mode := mergebot.ModeLand
			if unknown {
				mode = mergebot.ModeStage
				if ok, err := s.EndUnknownStaging(t.Context(), st.Repo, st.ID, 1, 101, "missing failure metadata", mode); err != nil || !ok {
					t.Fatal(ok, err)
				}
			} else {
				left := []mergebot.StagingLeft{{Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Run: 101, Test: "//pkg:x_test"}}
				if ok, err := s.EndStaging(t.Context(), st.Repo, st.ID, 1, 101, mergebot.StagingLeaves, left, nil, mode); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			var endedMode string
			if err := p.QueryRow(t.Context(), `select ended_mode from merge_bot_stagings where repo=$1 and id=$2`, st.Repo, st.ID).Scan(&endedMode); err != nil || endedMode != mode {
				t.Fatalf("notice ending mode = %q, want %q, %v", endedMode, mode, err)
			}
			notices, err := s.UntoldLeft(t.Context(), st.Repo, 10)
			if err != nil || len(notices) == 0 {
				t.Fatalf("untold control enumerated no notices: %+v %v", notices, err)
			}
			first := notices[0]
			tx, err := p.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if claimed, err := mergebotstore.InsertTellTx(t.Context(), tx, first, ""); err != nil || !claimed {
				_ = tx.Rollback(t.Context())
				t.Fatal(claimed, err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			again, err := s.UntoldLeft(t.Context(), st.Repo, 10)
			if err != nil || len(again) != len(notices) {
				t.Fatalf("rolled-back claim hid a notice: %+v %v", again, err)
			}
			// The ordinary insert shape remains compatible with the previous writer.
			for _, notice := range notices {
				if _, err := p.Exec(t.Context(), `insert into merge_bot_tells(repo,number,head,staging,comment_id) values($1,$2,$3,$4,'comment')`, notice.Repo, notice.Number, notice.Head, notice.Staging); err != nil {
					t.Fatal(err)
				}
			}
			final, err := s.UntoldLeft(t.Context(), st.Repo, 10)
			if err != nil || len(final) != 0 {
				t.Fatalf("committed tells stayed in the pending index: %+v %v", final, err)
			}
		})
	}
}
