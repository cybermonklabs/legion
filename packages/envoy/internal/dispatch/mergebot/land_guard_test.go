package mergebot_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

const actionsApp int64 = 15368

func cutOverRules() mergewindow.BranchRules {
	return mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{
		mergebot.CIOKCheck: {actionsApp}, "pr-title": {actionsApp}, checknames.MergeBotCheck: {mergewindow.MergeBotApp}}}
}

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

// Land mode posts no merge-bot success and merges nothing while the rules GitHub applies to main, as
// the window last read them, still hold a merge_queue rule, do not require merge-bot, take it from
// another App, allow no squash merge, or are not read: the passed staging stays in flight, and the
// group the bot records says ruleset_not_cut_over. Its start sweep does not wait for those rules:
// each case's head-3 holds a success the journal does not hold, which the sweep takes back (posts
// failure on) at the first step. Once the rules are cut over, the same staging lands, and the next
// group waits for nothing. The control, with the rules cut over from the first step, lands with
// fresh observations at each base.
//
// Fails where the bot posts or merges before the cutover, or where its start sweep waits for the
// cutover, so a success no merge holds stands.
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
		{"no merge-bot", cutOverBut(func(r *mergewindow.BranchRules) { delete(r.CheckApps, checknames.MergeBotCheck) })},
		{"merge-bot from another App", cutOverBut(func(r *mergewindow.BranchRules) { r.CheckApps[checknames.MergeBotCheck] = []int64{actionsApp} })},
		{"merge-bot from both this App and another", cutOverBut(func(r *mergewindow.BranchRules) {
			r.CheckApps[checknames.MergeBotCheck] = []int64{mergewindow.MergeBotApp, actionsApp}
		})},
		{"merge methods without squash", cutOverBut(func(r *mergewindow.BranchRules) { r.MergeMethods = []string{"merge", "rebase"} })},
		{"rules not read", mergewindow.BranchRules{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.checks["head-3"] = "success"
			r.readiness.Snapshot.Rules = row.rules
			if slices.Contains(row.rules.CheckApps[checknames.MergeBotCheck], actionsApp) {
				for i := range r.readiness.Snapshot.PullRequests {
					pr := &r.readiness.Snapshot.PullRequests[i]
					pr.CheckRuns = append(pr.CheckRuns, mergewindow.CheckRun{Name: checknames.MergeBotCheck, Conclusion: "success", App: actionsApp})
				}
			}
			r.step(t)
			r.step(t)
			if posts, merges := g.posts(), g.merges(); !slices.Equal(posts, []string{"post #3 head-3 failure"}) || len(merges) != 0 {
				t.Fatalf("before the cutover the bot posted %v and merged %v; want the sweep's failure on head-3 alone and no merge", posts, merges)
			}
			if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() || landingFailure(t, r) != "" {
				t.Fatalf("the passed staging left flight: staging=%+v failure=%q logs=%s", s, landingFailure(t, r), r.logs.String())
			}
			if waits := recordedWaits(t, r); waits != mergebot.WaitsRulesetNotCutOver {
				t.Fatalf("the group says it waits for %q, want %q", waits, mergebot.WaitsRulesetNotCutOver)
			}
			r.readiness.Snapshot.Rules = cutOverRules()
			r.landSteps(t, g, 4)
			lands(t, r, g)
		})
	}
	for _, row := range []struct {
		name  string
		rules mergewindow.BranchRules
	}{
		{"a merge_queue rule back after the sweep", cutOverBut(func(r *mergewindow.BranchRules) { r.MergeQueue = true })},
		{"merge-bot gone after the sweep", cutOverBut(func(r *mergewindow.BranchRules) { delete(r.CheckApps, checknames.MergeBotCheck) })},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			finish := useBuildTesterForLanding(t, r)
			g.checks["head-3"] = "success"
			r.readiness.Snapshot.Rules = cutOverRules()
			r.step(t)
			swept := len(g.posts())
			if !slices.Equal(g.posts(), []string{"post #3 head-3 failure"}) || len(g.merges()) != 0 || r.first(t).Verdict != "" {
				t.Fatalf("setup: the start sweep did not run while the staging's run went on: staging=%+v calls=%v", r.first(t), g.calls)
			}
			r.readiness.Snapshot.Rules = row.rules
			finish(r.first(t), nil)
			r.step(t)
			if posts, merges := g.posts()[swept:], g.merges(); len(posts) != 0 || len(merges) != 0 {
				t.Fatalf("with the rules back before the cutover the bot posted %v and merged %v", posts, merges)
			}
			if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() || landingFailure(t, r) != "" {
				t.Fatalf("the passed staging left flight: staging=%+v failure=%q logs=%s", s, landingFailure(t, r), r.logs.String())
			}
			r.readiness.Snapshot.Rules = cutOverRules()
			r.landSteps(t, g, 4)
			lands(t, r, g)
		})
	}
	t.Run("control: the rules are cut over", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.checks["head-3"] = "success"
		r.readiness.Snapshot.Rules = cutOverRules()
		r.landSteps(t, g, 4)
		lands(t, r, g)
	})
}

// The bot starts no group while the window judged without the rules of the default branch. Once
// the window judges under read rules, the same group starts. Fails where the bot builds a staging
// on rules it does not know.
func TestMergeBotStartsNoGroupWithTheRulesUnread(t *testing.T) {
	r := newStagingRig(t)
	r.readiness.Snapshot.Rules = mergewindow.BranchRules{}
	r.step(t)
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("with the rules unread the bot started %d stagings: %+v", len(all), all)
	}
	if !strings.Contains(r.logs.String(), "the window judged without the rules of the default branch") {
		t.Fatalf("the bot did not say why it started no group: %s", r.logs.String())
	}
	r.readiness.Snapshot.Rules = cutOverRules()
	r.step(t)
	if all := r.all(t); len(all) != 1 {
		t.Fatalf("with the rules read the bot started %d stagings, want one: logs=%s", len(all), r.logs.String())
	}
}
