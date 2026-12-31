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
// the bot judged with passed at the staging commit, from each App the rules take it from, and at
// least one of them ended with success (spec R21): neutral and skipped pass. A required check
// missing, failed or still running there, or passed only by another App, merges nothing, and so
// does a commit where no required check ended with success.
func TestMergeBotLandsAGroupTheGitHubTesterPassed(t *testing.T) {
	const otherApp int64 = 99
	type commit struct {
		runs     []mergewindow.CheckRun
		statuses []mergewindow.CommitStatus
	}
	for _, row := range []struct {
		name   string
		plant  func(c *commit)
		failed string
	}{
		{name: "every_required_check_passed"},
		{name: "a_required_check_skipped_or_neutral", plant: func(c *commit) {
			c.runs[1].Conclusion = "skipped"
			c.runs = append(c.runs, mergewindow.CheckRun{Name: "legion-verdict", App: otherApp, Conclusion: "neutral"})
		}},
		{name: "a_required_check_missing", failed: "pr-title", plant: func(c *commit) {
			c.runs = slices.DeleteFunc(c.runs, func(run mergewindow.CheckRun) bool { return run.Name == "pr-title" })
		}},
		{name: "a_required_check_failed", failed: mergebot.CIOKCheck, plant: func(c *commit) {
			c.runs[0].Conclusion, c.runs[0].Failed = "failure", true
		}},
		{name: "a_required_check_running", failed: "pr-title", plant: func(c *commit) {
			c.runs[1].Conclusion, c.runs[1].Running = "", true
		}},
		{name: "a_pass_from_another_app", failed: mergebot.CIOKCheck, plant: func(c *commit) {
			c.runs[0].App = otherApp
		}},
		{name: "a_status_pending", failed: "legion-verdict", plant: func(c *commit) {
			c.statuses[0].State = "pending"
		}},
		{name: "no_required_check_ended_with_success", failed: "success", plant: func(c *commit) {
			c.runs[0].Conclusion, c.runs[1].Conclusion = "skipped", "neutral"
			c.runs = append(c.runs, mergewindow.CheckRun{Name: "legion-verdict", App: otherApp, Conclusion: "neutral"})
			c.statuses = nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			var at commit
			at.runs, at.statuses = passedStagingCommit()
			if row.plant != nil {
				row.plant(&at)
			}
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": at.runs}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": at.statuses}
			// Two steps start and judge the staging; then the landing merges one unit a step, once
			// the window has read the base that the unit before it made (landSteps).
			r.landSteps(t, g, 6)
			if staging := r.first(t); staging.Tester != mergebot.TesterGitHub || staging.StartedMode != mergebot.ModeLand || staging.EndedMode != mergebot.ModeLand {
				t.Fatalf("staging = %+v; want a GitHub staging that started and ended in land mode", staging)
			}
			if reads := g.checksRead(); len(reads) == 0 || slices.ContainsFunc(reads, func(at string) bool { return at != "sha" }) {
				t.Fatalf("the landing read the required checks at %v; want them read at the staging commit sha alone", reads)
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
			if failure := landingFailure(t, r); !strings.Contains(failure, row.failed) || !strings.Contains(failure, "staging commit sha") {
				t.Fatalf("landing failure = %q; want it to name the required check %s and the staging commit", failure, row.failed)
			}
		})
	}
}
