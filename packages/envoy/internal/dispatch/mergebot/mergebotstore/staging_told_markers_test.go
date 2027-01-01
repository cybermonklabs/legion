package mergebotstore_test

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// TestATryRowKeepsItsNoticeUntoldUntilItsToldAtIsSet checks a row of merge_bot_tells that
// records a try: the claim of a write and a failed try leave the notice to tell, and the trigger
// marks it told when an update sets told_at.
func TestATryRowKeepsItsNoticeUntoldUntilItsToldAtIsSet(t *testing.T) {
	t.Parallel()
	for _, unknown := range []bool{false, true} {
		t.Run(map[bool]string{false: "departure", true: "unit_notice"}[unknown], func(t *testing.T) {
			t.Parallel()
			s, p, notice := endedNotice(t, unknown)
			inTx(t, p, func(tx pgx.Tx) {
				if claimed, _, err := mergebotstore.ClaimTellPostTx(t.Context(), tx, notice, time.Now(), time.Minute); err != nil || !claimed {
					t.Fatalf("ClaimTellPostTx = %t, %v; want the write claimed", claimed, err)
				}
			})
			var attempted, untold, noComment bool
			if err := p.QueryRow(t.Context(), `select attempted_at is not null, told_at is null, comment_id is null from merge_bot_tells
				where repo=$1 and number=$2 and head=$3 and staging=$4`, notice.Repo, notice.Number, notice.Head, notice.Staging).Scan(&attempted, &untold, &noComment); err != nil || !attempted || !untold || !noComment {
				t.Fatalf("after the claim of a write merge_bot_tells holds a write time: %t, no told_at: %t, no comment: %t (%v); want a try row", attempted, untold, noComment, err)
			}
			if !noticeUntold(t, s, p, notice) {
				t.Fatal("the try row told the notice; want it still to tell")
			}
			inTx(t, p, func(tx pgx.Tx) {
				if err := mergebotstore.RecordTellFailureTx(t.Context(), tx, notice, time.Now(), "status 502"); err != nil {
					t.Fatal(err)
				}
			})
			if !noticeUntold(t, s, p, notice) {
				t.Fatal("the failed try told the notice; want it still to tell")
			}
			if _, err := p.Exec(t.Context(), `update merge_bot_tells set told_at=clock_timestamp() where repo=$1 and number=$2 and head=$3 and staging=$4`,
				notice.Repo, notice.Number, notice.Head, notice.Staging); err != nil {
				t.Fatal(err)
			}
			if noticeUntold(t, s, p, notice) {
				t.Fatal("the update that set told_at left the notice to tell; want its trigger to mark it told")
			}
			inTx(t, p, func(tx pgx.Tx) {
				if told, err := mergebotstore.InsertTellTx(t.Context(), tx, notice, "github:1"); err != nil || told {
					t.Fatalf("InsertTellTx over a told row = %t, %v; want false", told, err)
				}
			})
		})
	}
}

// TestTheReleaseBeforeReadsATryRowAsToldAndThisReleaseTellsIt runs the insert of a tell of the
// release before this one, which has no try rows, over a try row: it inserts nothing, so that
// release reads the departure as told and writes no comment, and this release tells it.
func TestTheReleaseBeforeReadsATryRowAsToldAndThisReleaseTellsIt(t *testing.T) {
	t.Parallel()
	s, p, notice := endedNotice(t, false)
	inTx(t, p, func(tx pgx.Tx) {
		if claimed, _, err := mergebotstore.ClaimTellPostTx(t.Context(), tx, notice, time.Now(), time.Minute); err != nil || !claimed {
			t.Fatalf("ClaimTellPostTx = %t, %v; want the write claimed", claimed, err)
		}
	})
	tag, err := p.Exec(t.Context(), `insert into merge_bot_tells (repo, number, head, staging, comment_id)
		values ($1, $2, $3, $4, nullif($5, ''))
		on conflict (repo, number, head, staging) do nothing`, notice.Repo, notice.Number, notice.Head, notice.Staging, "github:9")
	if err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("the release before's insert of a tell over a try row = %d rows, %v; want none", tag.RowsAffected(), err)
	}
	if !noticeUntold(t, s, p, notice) {
		t.Fatal("the release before's insert over a try row told the departure; want it still to tell")
	}
	inTx(t, p, func(tx pgx.Tx) {
		if told, err := mergebotstore.InsertTellTx(t.Context(), tx, notice, "github:10"); err != nil || !told {
			t.Fatalf("InsertTellTx over a try row = %t, %v; want the departure told", told, err)
		}
	})
	var comment string
	if err := p.QueryRow(t.Context(), `select coalesce(comment_id,'') from merge_bot_tells where repo=$1 and number=$2 and head=$3 and staging=$4 and told_at is not null`,
		notice.Repo, notice.Number, notice.Head, notice.Staging).Scan(&comment); err != nil || comment != "github:10" {
		t.Fatalf("the told row holds comment %q (%v); want github:10", comment, err)
	}
	if noticeUntold(t, s, p, notice) {
		t.Fatal("InsertTellTx left the departure to tell; want it told")
	}
}

func TestAMemberThatLeftAStalledLandingIsToldItsDepartureAlone(t *testing.T) {
	t.Parallel()
	for _, told := range []bool{false, true} {
		t.Run(map[bool]string{false: "both_left_untold", true: "one_told_before_the_stall"}[told], func(t *testing.T) {
			t.Parallel()
			s, p, st := pushStaging(t)
			untold := func() []mergebot.StagingLeft {
				t.Helper()
				left, err := s.UntoldLeft(t.Context(), st.Repo, 10)
				if err != nil {
					t.Fatal(err)
				}
				return left
			}
			tell := func(want ...int) {
				t.Helper()
				var got []int
				for _, l := range untold() {
					if l.Reason != mergebot.LeftRefused {
						t.Errorf("#%d is to be told %q; want the departure GitHub's refusal made", l.Number, l.Reason)
					}
					got = append(got, l.Number)
					inTx(t, p, func(tx pgx.Tx) {
						if _, err := mergebotstore.InsertTellTx(t.Context(), tx, l, "github:1"); err != nil {
							t.Fatal(err)
						}
					})
				}
				if !slices.Equal(got, want) {
					t.Fatalf("to tell: %v; want %v", got, want)
				}
			}
			for i, m := range st.Members {
				if err := s.RecordLandingDeparture(t.Context(), []mergebot.StagingLeft{{Repo: st.Repo, Staging: st.ID, Number: m.Number, Head: m.Head, Reason: mergebot.LeftRefused, Test: "a rule"}}...); err != nil {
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

func endedNotice(t *testing.T, unknown bool) (*mergebotstore.Store, *store.Pool, mergebot.StagingLeft) {
	t.Helper()
	s, p, st := pushStaging(t)
	if unknown {
		if ok, err := s.EndUnknownStaging(t.Context(), st.Repo, st.ID, 1, 101, "missing failure metadata", true, mergebot.ModeStage, nil); err != nil || !ok {
			t.Fatal(ok, err)
		}
	} else {
		left := []mergebot.StagingLeft{{Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Run: 101, Test: "//pkg:x_test"}}
		if ok, err := s.EndStaging(t.Context(), st.Repo, st.ID, 1, 101, mergebot.StagingLeaves, left, nil, mergebot.ModeLand); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	notices, err := s.UntoldLeft(t.Context(), st.Repo, 10)
	if err != nil || len(notices) == 0 {
		t.Fatalf("the ended staging left no notice to tell: %+v %v", notices, err)
	}
	return s, p, notices[0]
}

func inTx(t *testing.T, p *store.Pool, write func(pgx.Tx)) {
	t.Helper()
	tx, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	write(tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func noticeUntold(t *testing.T, s *mergebotstore.Store, p *store.Pool, notice mergebot.StagingLeft) bool {
	t.Helper()
	var marked bool
	if err := p.QueryRow(t.Context(), `select exists(select from merge_bot_staging_left where repo=$1 and staging=$2 and number=$3 and head=$4 and told_at is not null)
		or exists(select from merge_bot_stagings where repo=$1 and id=$2 and $3::int=any(told_members))`, notice.Repo, notice.Staging, notice.Number, notice.Head).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	untold, err := s.UntoldLeft(t.Context(), notice.Repo, 10)
	if err != nil {
		t.Fatal(err)
	}
	listed := slices.ContainsFunc(untold, func(l mergebot.StagingLeft) bool {
		return l.Staging == notice.Staging && l.Number == notice.Number && l.Head == notice.Head
	})
	if listed == marked {
		t.Fatalf("notice #%d in %s is listed to tell: %t, and its marker says told: %t; want the two to agree", notice.Number, notice.Staging, listed, marked)
	}
	return listed
}
