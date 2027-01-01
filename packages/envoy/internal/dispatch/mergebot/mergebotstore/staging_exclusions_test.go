package mergebotstore_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestExcludedHeadsReadOnlyCurrentCandidatesWithoutExpiringOldFailures(t *testing.T) {
	t.Parallel()
	s, p, st := pushStaging(t)
	left := []mergebot.StagingLeft{{Number: 1, Head: "head-1", Reason: mergebot.LeftOwnFailure, Run: 101, Test: "//pkg:x_test"}}
	if ok, err := s.EndStaging(t.Context(), st.Repo, st.ID, 1, 101, mergebot.StagingLeaves, left, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=now()-interval '2 days' where repo=$1 and id=$2`, st.Repo, st.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) select $1,$2,n,'unrelated-'||n,'','own_failure',101,'//other:test' from generate_series(100,1099)n`, st.Repo, st.ID); err != nil {
		t.Fatal(err)
	}
	excluded, err := s.ExcludedHeads(t.Context(), st.Repo, []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "current-2"}})
	if err != nil || len(excluded) != 1 || len(excluded[1]) != 1 || excluded[1][0] != "head-1" {
		t.Fatalf("old unchanged failure expired or unrelated history was read: %+v %v", excluded, err)
	}
	changed, err := s.ExcludedHeads(t.Context(), st.Repo, []mergebot.Member{{Number: 1, Head: "new-head"}})
	if err != nil || len(changed) != 0 {
		t.Fatalf("a changed head inherited the old exclusion: %+v %v", changed, err)
	}
}

// A conflict among a staging's members, which ends that staging `conflict`, keeps the head out. A
// conflict the landing finds is one with main as it stood then, which readiness reads again, so
// that departure keeps no head out.
func TestExcludedHeadsKeepAStagingsConflictOutButNotALandingsConflict(t *testing.T) {
	t.Parallel()
	candidate := []mergebot.Member{{Number: 2, Head: "head-2"}}
	staged, _, st := stagingFixture(t)
	left := mergebot.StagingLeft{Repo: st.Repo, Staging: st.ID, Number: 2, Head: "head-2", Reason: mergebot.LeftConflict, Test: "pkg/x.go"}
	if ok, err := staged.EndStaging(t.Context(), st.Repo, st.ID, 0, 0, mergebot.StagingConflict, []mergebot.StagingLeft{left}, nil, mergebot.ModeLand); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if excluded, err := staged.ExcludedHeads(t.Context(), st.Repo, candidate); err != nil || !slices.Equal(excluded[2], []string{"head-2"}) {
		t.Fatalf("after a staging's conflict, excluded = %+v, %v; want head-2 kept out", excluded, err)
	}
	landing, _, passed := passedStaging(t)
	left.Staging = passed.ID
	if err := landing.RecordLandingDeparture(t.Context(), []mergebot.StagingLeft{left}...); err != nil {
		t.Fatal(err)
	}
	if excluded, err := landing.ExcludedHeads(t.Context(), passed.Repo, candidate); err != nil || len(excluded) != 0 {
		t.Fatalf("after a landing's conflict, excluded = %+v, %v; want no head kept out", excluded, err)
	}
}
