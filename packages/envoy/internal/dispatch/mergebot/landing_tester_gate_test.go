package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The rules of newStagingRig's snapshot (botRequired, cutOverRules) take ci-ok and pr-title from
// GitHub Actions alone, legion-verdict from any App, and merge-bot from the bot's own App alone,
// which posts it on no staging commit.
func passedStagingCommit() ([]mergewindow.CheckRun, []mergewindow.CommitStatus) {
	return []mergewindow.CheckRun{
			{Name: mergebot.CIOKCheck, App: actionsApp, Conclusion: "success"},
			{Name: "pr-title", App: actionsApp, Conclusion: "success"},
		},
		[]mergewindow.CommitStatus{{Context: "legion-verdict", State: "success"}}
}

// A group that the GitHub tester passed in land mode merges when each required check of the rules
// the bot judged with passed at the staging commit, from each App the rules take it from. A
// required check missing or failed there, or passed only by another App, merges nothing.
func TestMergeBotLandsAGroupTheGitHubTesterPassed(t *testing.T) {
	const otherApp int64 = 99
	for _, row := range []struct {
		name   string
		plant  func(runs []mergewindow.CheckRun) []mergewindow.CheckRun
		failed string
	}{
		{name: "every_required_check_passed"},
		{name: "a_required_check_missing", failed: "pr-title", plant: func(runs []mergewindow.CheckRun) []mergewindow.CheckRun {
			return slices.DeleteFunc(runs, func(run mergewindow.CheckRun) bool { return run.Name == "pr-title" })
		}},
		{name: "a_required_check_failed", failed: mergebot.CIOKCheck, plant: func(runs []mergewindow.CheckRun) []mergewindow.CheckRun {
			runs[0].Conclusion, runs[0].Failed = "failure", true
			return runs
		}},
		{name: "a_pass_from_another_app", failed: mergebot.CIOKCheck, plant: func(runs []mergewindow.CheckRun) []mergewindow.CheckRun {
			runs[0].App = otherApp
			return runs
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			runs, statuses := passedStagingCommit()
			if row.plant != nil {
				runs = row.plant(runs)
			}
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": runs}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
			for range 3 {
				r.step(t)
			}
			staging := r.first(t)
			if staging.Tester != mergebot.TesterGitHub || staging.Verdict != mergebot.StagingPassed || staging.SHA != "sha" {
				t.Fatalf("staging = %+v; want a GitHub pass of the staging commit sha", staging)
			}
			if reads := g.checksRead(); len(reads) == 0 || slices.ContainsFunc(reads, func(at string) bool { return at != staging.SHA }) {
				t.Fatalf("the landing read the required checks at %v; want them read at the staging commit %s alone", reads, staging.SHA)
			}
			if row.failed == "" {
				want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
				if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) || g.commits[g.main].Tree != "tree" {
					t.Fatalf("merges = %v, want %v on the tested tree; staging=%+v failure=%q logs=%s", got, want, r.first(t), landingFailure(t, r), r.logs.String())
				}
				return
			}
			if merges := g.merges(); len(merges) != 0 || g.main != "base" || slices.ContainsFunc(g.posts(), func(post string) bool { return strings.HasSuffix(post, " success") }) {
				t.Fatalf("merges = %v, posts = %v, main = %s; want no merge and no merge-bot success", merges, g.posts(), g.main)
			}
			if failure := landingFailure(t, r); !strings.Contains(failure, row.failed) || !strings.Contains(failure, staging.SHA) {
				t.Fatalf("landing failure = %q; want it to name the required check %s and the staging commit", failure, row.failed)
			}
		})
	}
}
