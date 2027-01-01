package mergebotstore_test

import (
	"reflect"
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

// TestStartStagingRefusesAHeadOrABaseOfALanding: a head counts as landed where a layer of the
// repository's merge journal holds it with a commit or as observed merged, and a base is older than
// a landing where it is the main before, or the parent of, a layer that merged. A layer that did not
// merge, and another repository's journal, count for neither. StartStaging starts no staging on
// such a base, nor one with such a head, and starts one on the landed main with heads that did not
// land.
//
// It fails where the store reads a landing from a layer that did not merge or from another
// repository, or starts a staging on main as it stood before a landing or with a landed head.
func TestStartStagingRefusesAHeadOrABaseOfALanding(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	const repo = "acme/widgets"
	if _, err := p.Exec(t.Context(), `insert into merge_bot_merges(repo,action,main_before,layers,confirmed_at) values
		($1,'success_posted','base','[{"number":1,"head":"head-1","commit":"landed-1","parent":"base"}]',now()),
		($1,'failure_posted','landed-1','[{"number":2,"head":"head-2","commit":""}]',null),
		($1,'found_done','outside-base','[{"number":5,"head":"head-5","commit":"","observed_merged":true}]',now()),
		('other/repo','success_posted','other-base','[{"number":3,"head":"head-3","commit":"other-landed","parent":"other-base"}]',now())`, repo); err != nil {
		t.Fatal(err)
	}
	candidates := []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 1, Head: "head-1b"}, {Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}, {Number: 5, Head: "head-5"}}
	landed, err := s.LandedHeads(t.Context(), repo, candidates)
	if want := map[int][]string{1: {"head-1"}, 5: {"head-5"}}; err != nil || !reflect.DeepEqual(landed, want) {
		t.Fatalf("landed heads = %v, %v; want %v", landed, err, want)
	}
	for base, want := range map[string]bool{"base": true, "outside-base": true, "landed-1": false, "other-base": false, "": false} {
		if stale, err := s.BaseBeforeLanding(t.Context(), repo, base); err != nil || stale != want {
			t.Fatalf("base %q before a landing = %t, %v; want %t", base, stale, err, want)
		}
	}
	for _, start := range []struct {
		base    string
		members []mergebot.Member
		want    bool
	}{
		{"base", []mergebot.Member{{Number: 3, Head: "head-3"}}, false},
		{"outside-base", []mergebot.Member{{Number: 3, Head: "head-3"}}, false},
		{"landed-1", []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 3, Head: "head-3"}}, false},
		{"landed-1", []mergebot.Member{{Number: 5, Head: "head-5"}}, false},
		{"landed-1", []mergebot.Member{{Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}}, true},
	} {
		g := mergebot.Staging{Repo: repo, ID: newID(t), Group: newID(t), BaseSHA: start.base, Members: start.members, StartedMode: mergebot.ModeLand}
		if ok, err := s.StartStaging(t.Context(), g, nil); err != nil || ok != start.want {
			t.Fatalf("StartStaging on %s with %+v = %t, %v; want %t", start.base, start.members, ok, err, start.want)
		}
	}
}
