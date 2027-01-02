package mergebot_test

import (
	"testing"
)

func TestRVGitHubLandsRecordOnMovedMain_IntentOfAnotherBranch(t *testing.T) {
	requireDatabaseInCI(t)
	for _, members := range []int{1, 2} {
		for _, other := range []bool{false, true} {
			name := map[int]string{1: "one_member", 2: "two_members"}[members] + map[bool]string{false: "_main", true: "_release"}[other]
			t.Run(name, func(t *testing.T) {
				r, g, records, finish := testerBuildStaging(t)
				r.group.Members = r.group.Members[:members]
				g.members = members
				r.recordGroup(t)
				g.onMerge = func() {
					if g.applied[len(g.applied)-1] != members {
						return
					}
					g.onMerge = nil
					if other {
						g.pulls[members].base = "release"
					}
				}
				r.step(t)
				started := r.first(t)
				finish(started, testerBuildFailure(testerUnrelatedTarget, "z/z.go"))
				for range 4 {
					r.step(t)
				}
				intents, err := r.s.MainBuildIntents(t.Context(), stagingRepo, started.ID)
				if err != nil {
					t.Fatal(err)
				}
				commits := []string{}
				for _, i := range intents {
					commits = append(commits, i.MainCommit)
				}
				rows, err := r.s.Merges(t.Context(), stagingRepo, started.ID)
				if err != nil {
					t.Fatal(err)
				}
				kinds := []string{}
				for _, a := range rows {
					kinds = append(kinds, a.Action+"/"+a.RefusedKind)
				}
				t.Logf("merges=%v journal=%v failure=%q discarded=%v; squash of #1=%s, of the last=%s (base %s); main build intents=%v; writes=%d",
					g.merges(), kinds, landingFailure(t, r), discarded(t, r), g.pulls[1].mergeCommit, g.pulls[members].mergeCommit, g.pulls[members].base, commits, len(records.writes))
				if other {
					for _, c := range commits {
						if c == g.pulls[members].mergeCommit {
							t.Errorf("the main build is owed at %s, which merged into release", c)
						}
					}
				}
			})
		}
	}
}
