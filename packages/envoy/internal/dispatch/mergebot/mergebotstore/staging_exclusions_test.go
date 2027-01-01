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
// repository's merge journal holds it with a merge commit, GitHub's reply to the bot's merge call,
// or as observed merged. A base counts as a main before a landing where it is the main before a
// merge since the last drain that is confirmed or that GitHub answered. A merge outside the
// landing, a layer that did not merge, a merge call in doubt, a landing before a drain, and another
// repository's journal make no such base. StartStaging starts no staging on such a base, nor one
// with a landed head, nor a land staging with a head whose merge call is in doubt, and starts one
// on the landed main with heads that did not land, one on the main that a merge outside the
// landing made, and a stage staging with a head whose merge call is in doubt.
//
// It fails where the store reads a landing from a layer that did not merge, from a merge outside
// the landing, from before a drain, or from another repository, or starts a staging on main as it
// stood before a landing, with a landed head, or in land with a head whose merge GitHub may still
// make.
func TestStartStagingRefusesAHeadOrABaseOfALanding(t *testing.T) {
	t.Parallel()
	s, p := openStore(t)
	const repo = "acme/widgets"
	for _, insert := range []string{
		`insert into merge_bot_merges(repo,action,main_before,layers,confirmed_at) values
			($1,'success_posted','drained-base','[{"number":10,"head":"head-10","commit":"landed-10"}]',now())`,
		`insert into merge_bot_merges(repo,action,drain_id) values ($1,'drained','drain-1')`,
		`insert into merge_bot_merges(repo,action,main_before,layers,confirmed_at,refused_kind,refused_reason,stack_call,stack_request) values
			($1,'success_posted','base','[{"number":1,"head":"head-1","commit":"landed-1"}]',now(),'','',false,''),
			($1,'failure_posted','landed-1','[{"number":2,"head":"head-2","commit":""}]',null,'','',false,''),
			($1,'success_posted','direct-base','[{"number":6,"head":"head-6","commit":"","direct_reply":"reply-6"}]',null,'','',false,''),
			($1,'failure_posted','main-now','[{"number":5,"head":"head-5","commit":"elsewhere","observed_merged":true}]',null,'merged_outside_landing','merged outside the landing: #5',false,''),
			($1,'success_posted','doubt-base','[{"number":7,"head":"head-7","commit":"","direct_pending":true}]',null,'','',false,''),
			($1,'success_posted','doubt-base','[{"number":8,"head":"head-8","commit":""}]',null,'','',true,''),
			($1,'success_posted','doubt-base','[{"number":9,"head":"head-9","commit":""}]',null,'','',false,'request-9'),
			($1,'success_posted','doubt-base','[{"number":11,"head":"head-11","commit":"","direct_pending":true}]',null,'github_refused','GitHub refused the merge of #11',false,''),
			('other/repo','success_posted','other-base','[{"number":3,"head":"head-3","commit":"other-landed"}]',now(),'','',false,'')`,
	} {
		if _, err := p.Exec(t.Context(), insert, repo); err != nil {
			t.Fatal(err)
		}
	}
	candidates := []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 1, Head: "head-1b"}, {Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"},
		{Number: 5, Head: "head-5"}, {Number: 6, Head: "head-6"}, {Number: 7, Head: "head-7"}, {Number: 10, Head: "head-10"}}
	landed, err := s.LandedHeads(t.Context(), repo, candidates)
	if want := map[int][]string{1: {"head-1"}, 5: {"head-5"}, 6: {"head-6"}, 10: {"head-10"}}; err != nil || !reflect.DeepEqual(landed, want) {
		t.Fatalf("landed heads = %v, %v; want %v", landed, err, want)
	}
	for base, want := range map[string]bool{"base": true, "direct-base": true, "landed-1": false, "main-now": false, "doubt-base": false, "drained-base": false, "other-base": false, "": false} {
		if stale, err := s.BaseBeforeLanding(t.Context(), repo, base); err != nil || stale != want {
			t.Fatalf("base %q before a landing = %t, %v; want %t", base, stale, err, want)
		}
	}
	for _, start := range []struct {
		base    string
		mode    string
		members []mergebot.Member
		want    bool
	}{
		{"base", mergebot.ModeLand, []mergebot.Member{{Number: 3, Head: "head-3"}}, false},
		{"direct-base", mergebot.ModeLand, []mergebot.Member{{Number: 3, Head: "head-3"}}, false},
		{"landed-1", mergebot.ModeLand, []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 3, Head: "head-3"}}, false},
		{"landed-1", mergebot.ModeLand, []mergebot.Member{{Number: 5, Head: "head-5"}}, false},
		{"landed-1", mergebot.ModeStage, []mergebot.Member{{Number: 6, Head: "head-6"}}, false},
		{"landed-1", mergebot.ModeLand, []mergebot.Member{{Number: 7, Head: "head-7"}}, false},
		{"landed-1", mergebot.ModeLand, []mergebot.Member{{Number: 8, Head: "head-8"}}, false},
		{"landed-1", mergebot.ModeLand, []mergebot.Member{{Number: 9, Head: "head-9"}}, false},
		{"landed-1", mergebot.ModeStage, []mergebot.Member{{Number: 7, Head: "head-7"}, {Number: 8, Head: "head-8"}, {Number: 9, Head: "head-9"}}, true},
		{"landed-1", mergebot.ModeLand, []mergebot.Member{{Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}, {Number: 11, Head: "head-11"}}, true},
		{"main-now", mergebot.ModeLand, []mergebot.Member{{Number: 2, Head: "head-2"}, {Number: 10, Head: "head-10b"}}, true},
		{"drained-base", mergebot.ModeLand, []mergebot.Member{{Number: 2, Head: "head-2"}}, true},
	} {
		g := mergebot.Staging{Repo: repo, ID: newID(t), Group: newID(t), BaseSHA: start.base, Members: start.members, StartedMode: start.mode}
		if ok, err := s.StartStaging(t.Context(), g, nil); err != nil || ok != start.want {
			t.Fatalf("StartStaging in %s on %s with %+v = %t, %v; want %t", start.mode, start.base, start.members, ok, err, start.want)
		}
		if _, err := p.Exec(t.Context(), `update merge_bot_stagings set ended_at=clock_timestamp() where repo=$1 and id=$2`, repo, g.ID); err != nil {
			t.Fatal(err)
		}
	}
}
