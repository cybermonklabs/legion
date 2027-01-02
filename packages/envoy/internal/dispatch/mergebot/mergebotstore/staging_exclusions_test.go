package mergebotstore_test

import (
	"fmt"
	"reflect"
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

// TestStartStagingRefusesALandedHead: a head counts as landed where a layer of the repository's
// merge journal holds it with a merge commit, GitHub's reply to the bot's merge call, or as observed
// merged, also where the merge was outside the landing. A layer that did not merge, a refused call,
// and another repository's journal count for nothing. StartStaging starts no staging with a landed
// head, in land or in stage.
//
// It fails where the store starts a staging with a head the bot landed, or reads a landing from a
// layer that did not merge or from another repository.
func TestStartStagingRefusesALandedHead(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	const repo = "acme/widgets"
	if _, err := p.Exec(t.Context(), `insert into merge_bot_merges(repo,action,main_before,layers,confirmed_at,refused_kind,refused_reason) values
		($1,'success_posted','base','[{"number":1,"head":"head-1","commit":"landed-1"}]',now(),'',''),
		($1,'failure_posted','landed-1','[{"number":2,"head":"head-2","commit":""}]',null,'',''),
		($1,'success_posted','landed-1','[{"number":6,"head":"head-6","commit":"","direct_reply":"reply-6"}]',null,'',''),
		($1,'failure_posted','main-now','[{"number":5,"head":"head-5","commit":"elsewhere","observed_merged":true}]',null,'merged_outside_landing','merged outside the landing: #5'),
		($1,'success_posted','landed-1','[{"number":11,"head":"head-11","commit":"","direct_pending":true}]',null,'github_refused','GitHub refused the merge of #11'),
		('other/repo','success_posted','other-base','[{"number":3,"head":"head-3","commit":"other-landed"}]',now(),'',''),
		('other/repo','success_posted','other-base','[{"number":12,"head":"head-12","commit":"","direct_pending":true}]',null,'','')`, repo); err != nil {
		t.Fatal(err)
	}
	candidates := []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 1, Head: "head-1b"}, {Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"},
		{Number: 5, Head: "head-5"}, {Number: 6, Head: "head-6"}, {Number: 11, Head: "head-11"}}
	landed, err := s.LandedHeads(t.Context(), repo, candidates)
	if want := map[int][]string{1: {"head-1"}, 5: {"head-5"}, 6: {"head-6"}}; err != nil || !reflect.DeepEqual(landed, want) {
		t.Fatalf("landed heads = %v, %v; want %v", landed, err, want)
	}
	start := func(mode string, members ...mergebot.Member) bool {
		t.Helper()
		g := mergebot.Staging{Repo: repo, ID: newID(t), Group: newID(t), BaseSHA: "landed-1", Members: members, StartedMode: mode}
		ok, err := s.StartStaging(t.Context(), g, nil)
		if err != nil {
			t.Fatalf("StartStaging in %s with %+v: %v", mode, members, err)
		}
		if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=clock_timestamp() where repo=$1 and id=$2`, repo, g.ID); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	free := []mergebot.Member{{Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}, {Number: 11, Head: "head-11"}}
	for _, refused := range [][]mergebot.Member{{{Number: 1, Head: "head-1"}, {Number: 3, Head: "head-3"}}, {{Number: 5, Head: "head-5"}}, {{Number: 6, Head: "head-6"}}} {
		for _, mode := range []string{mergebot.ModeLand, mergebot.ModeStage} {
			if start(mode, refused...) {
				t.Fatalf("StartStaging in %s started a staging with a landed head: %+v", mode, refused)
			}
		}
	}
	if !start(mergebot.ModeLand, free...) {
		t.Fatalf("StartStaging in land refused %+v with no landed head", free)
	}
}

// TestStartStagingStartsWithTheHeadsOfAMergeCallThatMayStillLand: a merge call of the bot that may
// still land holds no staging, also one with the call's own heads: a direct merge sent with no
// answer, a stack call with no request, and a stack request that GitHub has not settled. The
// landing of such a staging first finds out how the call ended.
//
// It fails where the store refuses a staging for a merge call that may still land, so that one
// pending stack holds back the whole group.
func TestStartStagingStartsWithTheHeadsOfAMergeCallThatMayStillLand(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	for i, call := range []struct{ name, columns, values string }{
		{"a direct merge sent with no answer", "layers", `'[{"number":7,"head":"head-7","commit":"","direct_pending":true}]'`},
		{"a stack call with no request", "layers,stack_call", `'[{"number":7,"head":"head-7","commit":""},{"number":8,"head":"head-8","commit":""}]',true`},
		{"a stack request GitHub has not settled", "layers,stack_call,stack_request", `'[{"number":7,"head":"head-7","commit":""},{"number":8,"head":"head-8","commit":""}]',true,'request-8'`},
	} {
		repo := fmt.Sprintf("acme/call-%d", i)
		if _, err := p.Exec(t.Context(), `insert into merge_bot_merges(repo,action,main_before,`+call.columns+`) values ($1,'success_posted','main-before',`+call.values+`)`, repo); err != nil {
			t.Fatal(err)
		}
		members := []mergebot.Member{{Number: 7, Head: "head-7"}, {Number: 9, Head: "head-9"}}
		ok, err := s.StartStaging(t.Context(), mergebot.Staging{Repo: repo, ID: newID(t), Group: newID(t), BaseSHA: "main-now", Members: members, StartedMode: mergebot.ModeLand}, nil)
		if err != nil || !ok {
			t.Fatalf("with %s, StartStaging in land of %+v = %t, %v; want a start", call.name, members, ok, err)
		}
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
