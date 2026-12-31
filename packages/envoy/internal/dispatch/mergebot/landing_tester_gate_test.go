package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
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
			for range 3 {
				r.step(t)
			}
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

// A landing that the staging commit's required checks failed (spec R21) holds its group: the bot
// stages the same heads on the same base no more, in its own rule or in the store's, since that
// staging would read the same checks and fail again, one CI run each time. A head that moves, or a
// base that moves, lets the group be staged again.
func TestMergeBotHoldsAGroupWhoseStagingChecksFailedUntilAHeadOrTheBaseMoves(t *testing.T) {
	for _, move := range []string{"head", "base"} {
		t.Run(move, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			runs, statuses := passedStagingCommit()
			runs[0].Conclusion, runs[0].Failed = "failure", true
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": runs}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
			for range 3 {
				r.step(t)
			}
			if failure := landingFailure(t, r); !strings.Contains(failure, mergebot.CIOKCheck) || len(g.merges()) != 0 {
				t.Fatalf("landing failure = %q, merges = %v; want the failed required check %s and no merge", failure, g.merges(), mergebot.CIOKCheck)
			}
			for range 3 {
				r.step(t)
			}
			if all := r.all(t); len(all) != 1 {
				t.Fatalf("stagings = %+v; want no second staging of the same heads on the same base", all)
			}
			held := r.first(t)
			again := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: held.BaseSHA,
				Members: held.Members, StartedMode: mergebot.ModeLand, Tester: mergebot.TesterGitHub}
			if started, err := r.s.StartStaging(t.Context(), again, nil); err != nil || started {
				t.Fatalf("the store started the same heads on the same base again: started=%t err=%v", started, err)
			}
			switch move {
			case "head":
				const fixed = "head-1-fixed"
				r.group.Members[0].Head = fixed
				r.readiness.Snapshot.PullRequests = slices.DeleteFunc(r.readiness.Snapshot.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == 1 })
				r.readiness.Evaluation.Admissions = slices.DeleteFunc(r.readiness.Evaluation.Admissions, func(a mergewindow.Admission) bool { return a.Number == 1 })
				r.g.pull[1] = mergebot.PullRequestState{Head: fixed}
				g.mu.Lock()
				g.pulls[1].head = fixed
				g.mu.Unlock()
			case "base":
				r.group.BaseSHA = "new-main"
			}
			r.recordGroup(t)
			r.step(t)
			if all := r.all(t); len(all) != 2 {
				t.Fatalf("stagings after the %s moved = %+v; want the group staged again", move, all)
			}
		})
	}
}
