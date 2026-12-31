package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A member that turns draft or closes after its group passed leaves the landing as not ready, and
// the others merge in the same step: the landing does not wait for that member.
func TestMergeBotLandsTheOthersWhenAMemberStopsBeingReadyAfterThePass(t *testing.T) {
	t.Parallel()
	third := func(p mergewindow.PullRequest) bool { return p.Number == 3 }
	for _, tc := range []struct {
		name, test string
		change     func(t *testing.T, r *stagingRig, g *landingGitHub)
	}{
		{"draft", "member #3 is not ready: draft", func(t *testing.T, r *stagingRig, _ *landingGitHub) {
			r.readiness.Snapshot.PullRequests[slices.IndexFunc(r.readiness.Snapshot.PullRequests, third)].Draft = true
			if _, err := r.p.Exec(t.Context(), `update pull_request_window_facts set draft=true where repo=$1 and number=3`, stagingRepo); err != nil {
				t.Fatal(err)
			}
		}},
		{"closed", "member #3 is absent from the latest window read", func(t *testing.T, r *stagingRig, g *landingGitHub) {
			g.mu.Lock()
			g.pulls[3].closed = true
			g.mu.Unlock()
			r.readiness.Snapshot.PullRequests = slices.DeleteFunc(r.readiness.Snapshot.PullRequests, third)
			r.readiness.Evaluation.Admissions = slices.DeleteFunc(r.readiness.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == 3 })
			if _, err := r.p.Exec(t.Context(), `update pull_request_heads set state='closed' where repo=$1 and number=3`, stagingRepo); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			withLandingGit(r, g, nil)
			tc.change(t, r, g)
			r.step(t)
			requireLanded(t, r, g, "merge #1 head-1", "merge #2 head-2", "merge #4 head-4")
			d := departures(t, r, r.first(t).ID)
			if len(d) != 1 || d[3].reason != mergebot.LeftNotReady || !strings.Contains(d[3].test, tc.test) {
				t.Fatalf("departures = %+v; want #3 alone, not ready, naming %q", d, tc.test)
			}
		})
	}
}

// A member that leaves a landing as `conflict` conflicted with main as it stood then. Readiness
// keeps a head that conflicts with the current main out of a group, so once main no longer holds
// the conflicting change the member enters the next group at the same head.
func TestMergeBotStagesALandingConflictAgainOnceMainNoLongerConflicts(t *testing.T) {
	t.Parallel()
	r, g := newLandingRig(t)
	conflicting := map[int][]string{2: {"pkg/x.go"}}
	withLandingGit(r, g, conflicting)
	r.step(t)
	requireLanded(t, r, g, "merge #1 head-1", "merge #3 head-3", "merge #4 head-4")
	requireDeparture(t, r, 2, mergebot.LeftConflict, "pkg/x.go")
	landing := r.first(t).ID
	delete(conflicting, 2)
	outsidePush(g)
	r.group.Members, r.group.Size, r.group.BaseSHA = []mergebot.Member{{Number: 2, Head: "head-2"}}, 1, g.main
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if i := slices.IndexFunc(all, func(s mergebot.Staging) bool { return s.ID != landing }); i < 0 || !sameMembers(all[i].Members, r.group.Members) || all[i].BaseSHA != g.main {
		t.Fatalf("stagings = %+v; want a staging of #2 at head-2 on the new main %s after the landing that #2 left as a conflict; logs %s", all, g.main, r.logs.String())
	}
}
