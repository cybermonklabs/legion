package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The rules of newStagingRig's snapshot (botRequired, cutOverRules) take ci-ok and pr-title from
// GitHub Actions alone, review-status from any App, and merge-bot from the bot's own App alone,
// which posts it on no staging commit.
func passedStagingCommit() ([]mergebot.StagingCheck, []mergewindow.CommitStatus) {
	return []mergebot.StagingCheck{
			{ID: 1, Name: mergebot.CIOKCheck, App: actionsApp, Status: "completed", Conclusion: "success"},
			{ID: 2, Name: "pr-title", App: actionsApp, Status: "completed", Conclusion: "success"},
		},
		[]mergewindow.CommitStatus{{Context: "review-status", State: "success"}}
}

// checksAfterThePass answers, at each read of the staging commit's checks, the passed checks while
// the newest staging has no verdict, and after's checks once it has one: the staging's verdict
// reads the first, and the landing's proof, which reads the checks again in the same step, the
// second. A nil after answers the passed checks alone.
func (r *stagingRig) checksAfterThePass(t *testing.T, g *landingGitHub, after func() ([]mergebot.StagingCheck, []mergewindow.CommitStatus)) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checksHook = func(string) ([]mergebot.StagingCheck, []mergewindow.CommitStatus) {
		if all := r.all(t); after != nil && len(all) > 0 && all[len(all)-1].Verdict != "" {
			return after()
		}
		return passedStagingCommit()
	}
}

// A group that the GitHub tester passed in land mode merges when each required check of the rules
// the bot judged with passed at the staging commit, read again by the landing, from each App the
// rules take it from, and at least one of them ended with success (spec R21): neutral and skipped
// pass. A required check missing or still running there, or passed only by another App, makes the
// landing wait, and the group merges once the check ends. A failed check, one with no result, or a
// commit where no required check ended with success merges nothing and fails the landing.
func TestMergeBotLandsAGroupTheGitHubTesterPassed(t *testing.T) {
	const otherApp int64 = 99
	type commit struct {
		runs     []mergebot.StagingCheck
		statuses []mergewindow.CommitStatus
	}
	for _, row := range []struct {
		name   string
		plant  func(c *commit)
		failed string
		waits  bool
	}{
		{name: "every_required_check_passed"},
		{name: "a_required_check_skipped_or_neutral", plant: func(c *commit) {
			c.runs[1].Conclusion = "skipped"
			c.runs = append(c.runs, mergebot.StagingCheck{ID: 3, Name: "review-status", App: otherApp, Status: "completed", Conclusion: "neutral"})
		}},
		{name: "a_required_check_missing", waits: true, plant: func(c *commit) {
			c.runs = slices.DeleteFunc(c.runs, func(run mergebot.StagingCheck) bool { return run.Name == "pr-title" })
		}},
		{name: "a_required_check_failed", failed: mergebot.CIOKCheck, plant: func(c *commit) {
			c.runs[0].Conclusion = "failure"
		}},
		{name: "a_required_check_with_no_result", failed: "pr-title", plant: func(c *commit) {
			c.runs[1].Conclusion = "cancelled"
		}},
		{name: "a_required_check_running", waits: true, plant: func(c *commit) {
			c.runs[1].Status, c.runs[1].Conclusion = "in_progress", ""
		}},
		{name: "a_pass_from_another_app", waits: true, plant: func(c *commit) {
			c.runs[0].App = otherApp
		}},
		{name: "a_status_pending", waits: true, plant: func(c *commit) {
			c.statuses[0].State = "pending"
		}},
		{name: "no_required_check_ended_with_success", failed: "success", plant: func(c *commit) {
			c.runs[0].Conclusion, c.runs[1].Conclusion = "skipped", "neutral"
			c.runs = append(c.runs, mergebot.StagingCheck{ID: 3, Name: "review-status", App: otherApp, Status: "completed", Conclusion: "neutral"})
			c.statuses = nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			after := func() ([]mergebot.StagingCheck, []mergewindow.CommitStatus) {
				var at commit
				at.runs, at.statuses = passedStagingCommit()
				if row.plant != nil {
					row.plant(&at)
				}
				return at.runs, at.statuses
			}
			steps := func(n int) {
				t.Helper()
				for range n {
					r.checksAfterThePass(t, g, after)
					r.landSteps(t, g, 1)
				}
			}
			steps(6)
			if staging := r.first(t); staging.Tester != mergebot.TesterGitHub || staging.StartedMode != mergebot.ModeLand {
				t.Fatalf("staging = %+v; want a GitHub staging started in land mode", staging)
			}
			if reads := g.checksRead(); len(reads) == 0 || slices.ContainsFunc(reads, func(at string) bool { return at != "sha" }) {
				t.Fatalf("the bot read the required checks at %v; want them read at the staging commit sha alone", reads)
			}
			want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
			if row.waits {
				staging := r.first(t)
				if merges := g.merges(); len(merges) != 0 || g.main != "base" || staging.Verdict != mergebot.StagingPassed || !staging.EndedAt.IsZero() || landingFailure(t, r) != "" {
					t.Fatalf("merges = %v, staging = %+v, landing failure %q; want a passed staging that waits to land", merges, staging, landingFailure(t, r))
				}
				// The check ends, and the landing that waited for it merges the group.
				after = nil
				steps(6)
			}
			if row.failed == "" {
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

// A group that the GitHub tester passed on its checks where the bot never saw the push's run (the
// listing named none) has no run to name: each squash goes with a Train-Member trailer for each
// member it lands and no Train-Run trailer, and the bot confirms each squash it sent so, also where
// GitHub's reply to the first merge was lost, and for a stack's one merge of its layers.
func TestMergeBotLandsAGroupTheGitHubTesterPassedWithNoRun(t *testing.T) {
	for _, row := range []struct {
		name   string
		lost   bool
		layers []int
	}{
		{name: "answered"},
		{name: "first_reply_lost", lost: true},
		{name: "stack", layers: []int{2, 3}},
		{name: "stack_reply_lost", lost: true, layers: []int{2, 3}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r, stackLayers(t, r, row.layers...)...)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			r.g.noRuns = true
			switch {
			case row.lost && len(row.layers) > 0:
				g.loseStack = true
			case row.lost:
				g.lose[1] = true
			}
			for range 8 {
				r.checksAfterThePass(t, g, nil)
				r.landSteps(t, g, 1)
			}
			s := r.first(t)
			if s.Tester != mergebot.TesterGitHub || len(s.Pushes) != 1 || s.Pushes[0].Run != 0 {
				t.Fatalf("staging = %+v; want a GitHub staging whose one push has no run", s)
			}
			if !landed(t, r) || len(g.applied) != 4 || g.commits[g.main].Tree != "tree" {
				t.Fatalf("staging = %+v, merges %v, applied %v, landing failure %q; want the four members landed on the tested tree", s, g.merges(), g.applied, landingFailure(t, r))
			}
			if len(g.messages) == 0 || slices.ContainsFunc(g.messages, func(message string) bool {
				return strings.Contains(message, "Train-Run") || !strings.Contains(message, "Train-Member: #")
			}) {
				t.Fatalf("squash messages = %q; want Train-Member trailers and no Train-Run trailer for a push with no run", g.messages)
			}
		})
	}
}

// A person who squashes a member at its tested head while the landing waits for a check merges
// outside the landing, also where the staging passed with no run: the bot stops the landing and
// confirms no squash. The bot tells its own squash by the Train trailers that it writes, which name
// each member at its tested head where the push has no run to name, and a person's squash has none.
func TestMergeBotTakesNoSquashOfAPersonAtTheTestedHeadForItsOwn(t *testing.T) {
	for _, row := range []struct {
		name  string
		noRun bool
	}{{name: "a_push_with_a_run"}, {name: "a_push_with_no_run", noRun: true}} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			r.g.noRuns = row.noRun
			running := func() ([]mergebot.StagingCheck, []mergewindow.CommitStatus) {
				runs, statuses := passedStagingCommit()
				runs[1].Status, runs[1].Conclusion = "in_progress", ""
				return runs, statuses
			}
			for range 6 {
				r.checksAfterThePass(t, g, running)
				r.landSteps(t, g, 1)
			}
			s := r.first(t)
			if s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 1 || (s.Pushes[0].Run == 0) != row.noRun || len(g.merges()) != 0 {
				t.Fatalf("staging = %+v, merges %v; want a passed staging that waits to land, its push with no run: %t", s, g.merges(), row.noRun)
			}
			g.mergeOutside(1)
			for range 6 {
				r.checksAfterThePass(t, g, nil)
				r.landSteps(t, g, 1)
			}
			rows, err := r.s.Merges(t.Context(), stagingRepo, s.ID)
			if err != nil || landed(t, r) || len(g.merges()) != 0 || !slices.Equal(g.applied, []int{1}) || !strings.Contains(landingFailure(t, r), noTrailers) ||
				slices.ContainsFunc(rows, func(a mergebot.MergeAction) bool { return !a.ConfirmedAt.IsZero() }) {
				t.Fatalf("rows = %+v, err %v, merges %v, applied %v, landing failure %q; want the squash of #1 outside the landing refused, and no merge", rows, err, g.merges(), g.applied, landingFailure(t, r))
			}
		})
	}
}
