package mergebot_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// actionsApp is GitHub Actions' App, the producer of ci-ok and pr-title.
const actionsApp int64 = 15368

// cutOverRules are the rules GitHub applies to main after the cutover's write: merge-bot required
// from the bot's App alone beside CI's checks, and no merge_queue rule.
func cutOverRules() mergewindow.BranchRules {
	return mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{
		mergebot.CIOKCheck: {actionsApp}, "pr-title": {actionsApp}, mergewindow.BotCheckRunName: {mergebot.MergeBotApp}}}
}

// recordedWaits is what the group the bot records from its latest window read says it waits for.
func recordedWaits(t *testing.T, r *stagingRig) mergebot.LandingWait {
	t.Helper()
	if !mergebot.RecordGroupForTest(t.Context(), r.b, stagingRepo) {
		t.Fatalf("the bot recorded no group: logs=%s", r.logs.String())
	}
	group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil || !found || group.Mode != mergebot.ModeLand {
		t.Fatalf("the last group = %+v, %t, %v; want one the bot recorded in land mode", group, found, err)
	}
	return group.Waits
}

// Land mode posts no merge-bot check, in its landing or in its start sweep, and merges nothing
// while the rules GitHub applies to main, as the window last read them, still hold a merge_queue
// rule, do not require merge-bot, take it from another App, or are not read: the passed staging
// stays in flight, and the group the bot records says ruleset_not_cut_over. Each case's head-3
// holds a success the journal does not hold, which the start sweep posts failure on once it may.
// Once the rules are cut over, the same staging lands, and the next group waits for nothing. The
// control, with the rules cut over from the first step, lands at once.
func TestMergeBotLandMergesNothingBeforeTheRulesetRequiresMergeBot(t *testing.T) {
	cutOverBut := func(edit func(*mergewindow.BranchRules)) mergewindow.BranchRules {
		rules := cutOverRules()
		edit(&rules)
		return rules
	}
	lands := func(t *testing.T, r *stagingRig, g *landingGitHub) {
		t.Helper()
		calls := strings.Join(g.calls, "\n")
		sweep, first := slices.Index(g.calls, "post #3 head-3 failure"), slices.Index(g.calls, "merge #1 head-1")
		want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if sweep < 0 || first < sweep || !slices.Equal(g.merges(), want) || !landed(t, r) {
			t.Fatalf("with the rules cut over the bot did not sweep, then land every member: staging=%+v calls=\n%s\nlogs=%s", r.first(t), calls, r.logs.String())
		}
		if waits := recordedWaits(t, r); waits != "" {
			t.Fatalf("with the rules cut over the group says it waits for %q", waits)
		}
	}
	for _, row := range []struct {
		name  string
		rules mergewindow.BranchRules
	}{
		{"a merge_queue rule", cutOverBut(func(r *mergewindow.BranchRules) { r.MergeQueue = true })},
		{"no merge-bot", cutOverBut(func(r *mergewindow.BranchRules) { delete(r.CheckApps, mergewindow.BotCheckRunName) })},
		{"merge-bot from another App", cutOverBut(func(r *mergewindow.BranchRules) { r.CheckApps[mergewindow.BotCheckRunName] = []int64{actionsApp} })},
		{"rules not read", mergewindow.BranchRules{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.checks["head-3"] = "success"
			r.readiness.Snapshot.Rules = row.rules
			r.step(t)
			r.step(t)
			if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 {
				t.Fatalf("before the cutover the bot posted %v and merged %v", posts, merges)
			}
			if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() || landingFailure(t, r) != "" {
				t.Fatalf("the passed staging left flight: staging=%+v failure=%q logs=%s", s, landingFailure(t, r), r.logs.String())
			}
			if waits := recordedWaits(t, r); waits != mergebot.WaitsRulesetNotCutOver {
				t.Fatalf("the group says it waits for %q, want %q", waits, mergebot.WaitsRulesetNotCutOver)
			}
			r.readiness.Snapshot.Rules = cutOverRules()
			r.step(t)
			lands(t, r, g)
		})
	}
	// The rules can go back after the start sweep ran: here they are cut over while the staging's run
	// is still going, so the sweep runs and is done, and the window read that comes as the run passes
	// shows a merge_queue rule again, or no merge-bot. The passed staging stays in flight with no post
	// and no merge, at that step and the next, and lands once the rules are cut over again.
	for _, row := range []struct {
		name  string
		rules mergewindow.BranchRules
	}{
		{"a merge_queue rule back after the sweep", cutOverBut(func(r *mergewindow.BranchRules) { r.MergeQueue = true })},
		{"merge-bot gone after the sweep", cutOverBut(func(r *mergewindow.BranchRules) { delete(r.CheckApps, mergewindow.BotCheckRunName) })},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.mu.Lock()
			r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
			r.g.mu.Unlock()
			g.checks["head-3"] = "success"
			r.readiness.Snapshot.Rules = cutOverRules()
			r.step(t)
			swept := len(g.posts())
			if !slices.Equal(g.posts(), []string{"post #3 head-3 failure"}) || len(g.merges()) != 0 || r.first(t).Verdict != "" {
				t.Fatalf("setup: the start sweep did not run while the staging's run went on: staging=%+v calls=%v", r.first(t), g.calls)
			}
			r.readiness.Snapshot.Rules = row.rules
			r.g.mu.Lock()
			delete(r.g.jobs, 100)
			r.g.mu.Unlock()
			r.step(t)
			r.step(t)
			if posts, merges := g.posts()[swept:], g.merges(); len(posts) != 0 || len(merges) != 0 {
				t.Fatalf("with the rules back before the cutover the bot posted %v and merged %v", posts, merges)
			}
			if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() || landingFailure(t, r) != "" {
				t.Fatalf("the passed staging left flight: staging=%+v failure=%q logs=%s", s, landingFailure(t, r), r.logs.String())
			}
			r.readiness.Snapshot.Rules = cutOverRules()
			r.step(t)
			lands(t, r, g)
		})
	}
	t.Run("control: the rules are cut over", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.checks["head-3"] = "success"
		r.readiness.Snapshot.Rules = cutOverRules()
		r.step(t)
		lands(t, r, g)
	})
}

// Land mode posts no merge-bot check and merges nothing where its writes post as an App other than
// MergeBotApp, though the rules are cut over: GitHub takes merge-bot from MergeBotApp alone, so
// each merge would be refused and the group would fail and be staged again without end. The bot
// warns once for each App it finds, not at each step, and again when the App changes. The passed
// staging stays in flight, and lands once the writes are MergeBotApp's.
func TestMergeBotLandMergesNothingAsAnotherApp(t *testing.T) {
	const otherApp int64 = 99
	r, g := newLandingRig(t)
	warned := func(app int64) int { return strings.Count(r.logs.String(), fmt.Sprintf(" app=%d rules_app=", app)) }
	g.checks["head-3"] = "success"
	g.app = actionsApp
	r.step(t)
	r.step(t)
	r.step(t)
	if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 {
		t.Fatalf("with writes of App %d the bot posted %v and merged %v", actionsApp, posts, merges)
	}
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() || landingFailure(t, r) != "" {
		t.Fatalf("the passed staging left flight: staging=%+v failure=%q logs=%s", s, landingFailure(t, r), r.logs.String())
	}
	if n := warned(actionsApp); n != 1 {
		t.Fatalf("over three steps with writes of App %d the bot warned %d times, want once: logs=%s", actionsApp, n, r.logs.String())
	}
	g.app = otherApp
	r.step(t)
	g.app = actionsApp
	r.step(t)
	if a, b := warned(actionsApp), warned(otherApp); a != 2 || b != 1 || len(g.posts()) != 0 || len(g.merges()) != 0 {
		t.Fatalf("as the App changed to %d and back the bot warned %d and %d times, want 2 and 1, posted %v and merged %v: logs=%s",
			otherApp, a, b, g.posts(), g.merges(), r.logs.String())
	}
	g.app = mergebot.MergeBotApp
	r.step(t)
	want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
	if !slices.Equal(g.merges(), want) || !slices.Contains(g.posts(), "post #3 head-3 failure") || !landed(t, r) {
		t.Fatalf("with writes of MergeBotApp the bot did not sweep, then land every member: staging=%+v calls=%v", r.first(t), g.calls)
	}
}
