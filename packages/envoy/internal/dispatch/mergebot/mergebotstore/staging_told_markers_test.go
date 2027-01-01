package mergebotstore_test

import (
	"slices"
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
				if ok, err := s.EndUnknownStaging(t.Context(), st.Repo, st.ID, 1, 101, "missing failure metadata", true, mode, nil); err != nil || !ok {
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

func TestEachMemberThatGitHubsStackMergeFailureTookOutOfALandingIsToldOnce(t *testing.T) {
	t.Parallel()
	for _, told := range []bool{false, true} {
		t.Run(map[bool]string{false: "both_left_untold", true: "one_told_before_the_discard"}[told], func(t *testing.T) {
			t.Parallel()
			s, p, st := pushStaging(t)
			tell := func(want ...int) {
				t.Helper()
				left, err := s.UntoldLeft(t.Context(), st.Repo, 10)
				if err != nil {
					t.Fatal(err)
				}
				var got []int
				for _, l := range left {
					if l.Reason != mergebot.LeftRefused || l.Test != "GitHub failed the stack merge" {
						t.Errorf("#%d is to be told %q (%q); want the departure that the stack merge failure made", l.Number, l.Reason, l.Test)
					}
					got = append(got, l.Number)
					tx, err := p.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					if _, err := mergebotstore.InsertTellTx(t.Context(), tx, l, "github:1"); err != nil {
						_ = tx.Rollback(t.Context())
						t.Fatal(err)
					}
					if err := tx.Commit(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("to tell: %v; want %v", got, want)
				}
			}
			for i, m := range st.Members {
				if err := s.RecordLandingDeparture(t.Context(), mergebot.StagingLeft{Repo: st.Repo, Staging: st.ID, Number: m.Number, Head: m.Head, Reason: mergebot.LeftRefused, Test: "GitHub failed the stack merge"}); err != nil {
					t.Fatal(err)
				}
				if told && i == 0 {
					tell(m.Number)
				}
			}
			if err := s.PauseLanding(t.Context(), st.Repo, st.ID, "none merged"); err != nil {
				t.Fatal(err)
			}
			if ok, err := s.DiscardStaging(t.Context(), st.Repo, st.ID, "none merged"); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if told {
				tell(st.Members[1].Number)
			} else {
				tell(st.Members[0].Number, st.Members[1].Number)
			}
			tell()
		})
	}
}
