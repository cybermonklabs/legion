package mergebot_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

type ownMergeCase struct {
	pending  bool
	conflict bool
}

func ownMergeCases() map[string]ownMergeCase {
	return map[string]ownMergeCase{
		"conflicting_and_clean":     {},
		"pending_and_clean":         {pending: true},
		"conflicting_and_conflicts": {conflict: true},
		"pending_and_conflicts":     {pending: true, conflict: true},
	}
}

func (c ownMergeCase) answer(r *stagingRig, pr *mergewindow.PullRequest) {
	o := pr.GitHubReadiness
	o.MergeChecks = nil
	if c.pending {
		o.Conflict, o.MergeabilityPending = "UNKNOWN", true
	} else {
		o.Conflict = mergewindow.MergeableConflicting
	}
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	if c.conflict {
		r.builder.conflict = &conflicts.StageConflict{Number: pr.Number, Files: []string{"shared.go"}, FileCount: 1}
	}
}

func ownMerged(r *stagingRig, number int, head, base string) bool {
	return ownMerges(r, number, head, base) > 0
}

func ownMerges(r *stagingRig, number int, head, base string) int {
	r.builder.mu.Lock()
	defer r.builder.mu.Unlock()
	n := 0
	for _, req := range r.builder.merged {
		if req.Base == base && !req.Push && slices.Equal(req.Members, []conflicts.StageMember{{Number: number, Head: head}}) {
			n++
		}
	}
	return n
}

// GitHub's answer that a member conflicts with its base can be wrong for the base its staging ends
// on: on 2027-01-01, 17 members of 8 stagings left as not_mergeable, though each head merged clean
// on main as it stood when its staging ended. A conflict result that would make a staged member
// leave, GitHub's CONFLICTING or a result GitHub has not computed at the base, counts only where
// the bot's own merge of the head on that base conflicts too: a clean merge keeps the member, and
// its other facts decide; a conflict makes it leave as not_mergeable.
//
// Fails where the staging's conclusion takes GitHub's conflict result as the fact: a member whose
// head merges clean on the base leaves, as not_mergeable or as a conflict result not read.
func TestAStagedMemberLeavesForAConflictOnlyWhereTheBotsOwnMergeConflicts(t *testing.T) {
	t.Parallel()
	for name, c := range ownMergeCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 {
				t.Fatalf("setup: the staging did not start its run: %+v", st)
			}
			pr := &r.readiness.Snapshot.PullRequests[0]
			c.answer(r, pr)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			if c.conflict {
				if got := departures(t, r, st.ID); st.Verdict != mergebot.StagingNotReady || len(got) != 1 || got[1].test != string(mergebot.LeftOutNotMergeable) {
					t.Fatalf("a member whose head conflicts with its base = %s with departures %+v; want #1 alone to leave as not_mergeable", st.Verdict, got)
				}
				return
			}
			if st.Verdict != mergebot.StagingPassed || len(departures(t, r, st.ID)) != 0 {
				t.Fatalf("a member whose head merges clean on its base = %s with departures %+v; want the staging to pass with it; %s",
					st.Verdict, departures(t, r, st.ID), r.logs.String())
			}
			if !ownMerged(r, 1, pr.Head, "base") {
				t.Fatalf("the bot kept #1 without its own merge of %s on base: %+v", pr.Head, r.builder.merged)
			}
		})
	}
}

// A landing checks each member's readiness again before it merges, on the same facts: a conflict
// result of GitHub's that the bot's own merge of the head on the base does not confirm keeps the
// member, and the landing merges it; a confirmed conflict ends the landing before any merge, with
// the member gone as not_mergeable.
//
// Fails where the landing takes GitHub's conflict result as the fact: it ends on a member whose
// head merges clean on the base.
func TestALandingMemberLeavesForAConflictOnlyWhereTheBotsOwnMergeConflicts(t *testing.T) {
	t.Parallel()
	for name, c := range ownMergeCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			i := slices.IndexFunc(r.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })
			pr := &r.readiness.Snapshot.PullRequests[i]
			c.answer(r, pr)
			r.landSteps(t, g, 4)
			st := r.first(t)
			if c.conflict {
				if got := departures(t, r, st.ID); st.Verdict != mergebot.StagingNotReady || len(g.merges()) != 0 ||
					len(got) != 1 || !strings.Contains(got[2].test, string(mergebot.LeftOutNotMergeable)) {
					t.Fatalf("a landing member whose head conflicts with its base = %s with merges %v and departures %+v; want the landing ended before any merge, #2 gone as not_mergeable",
						st.Verdict, g.merges(), got)
				}
				return
			}
			if len(g.merges()) != len(r.group.Members) || !landed(t, r) {
				t.Fatalf("a landing member whose head merges clean on its base stopped the landing: merges %v, staging %+v; %s", g.merges(), st, r.logs.String())
			}
			if !ownMerged(r, 2, pr.Head, "base") {
				t.Fatalf("the landing kept #2 without the bot's own merge of %s on base: %+v", pr.Head, r.builder.merged)
			}
		})
	}
}

// The window gives no admission to a member whose conflict result GitHub has not answered. Where
// that result is the one fact the window has not read, a clean own merge stands for it, and the
// landing merges the member. Where the window has not read other facts too, the landing waits for
// the next step, as it waits for any fact not read, and it merges the same head on the same base
// once only.
//
// Fails where a clean own merge ends the landing as "no current window admission", or where each
// step merges the same head again.
func TestALandingWaitsOrLandsWhereTheWindowGaveAPendingMemberNoAdmission(t *testing.T) {
	t.Parallel()
	for name, otherUnread := range map[string]bool{"only_its_conflict_result_unread": false, "other_facts_unread": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			s, e := &r.readiness.Snapshot, &r.readiness.Evaluation
			pr := &s.PullRequests[slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })]
			useProductionAdmission(s)
			ownMergeCase{pending: true}.answer(r, pr)
			held := windowJudges(*s, e, *pr, "base")
			if held.Unread == "" || held.Fact != mergewindow.UnreadMergeability {
				t.Fatalf("setup: the window's readiness of #2 is not its unread conflict result alone: %+v", held)
			}
			if got := answeredReadiness(*s, *pr, "base"); !got.Ready {
				t.Fatalf("setup: the window does not read #2 ready where GitHub answers MERGEABLE: %+v", got)
			}
			if otherUnread {
				v := &e.Heads[len(e.Heads)-1].PullRequests[0]
				v.Unread = append(v.Unread, "the queue of #2")
			}
			r.landSteps(t, g, 4)
			st := r.first(t)
			if otherUnread {
				if got := departures(t, r, st.ID); len(g.merges()) != 0 || len(got) != 0 || !st.EndedAt.IsZero() || ownMerges(r, 2, pr.Head, "base") != 1 {
					t.Fatalf("a landing member with other facts unread = merges %v, departures %+v, staging %+v, own merges %d; want the landing to wait with no merge and one own merge; %s",
						g.merges(), got, st, ownMerges(r, 2, pr.Head, "base"), r.logs.String())
				}
				return
			}
			if len(g.merges()) != len(r.group.Members) || !landed(t, r) || !ownMerged(r, 2, pr.Head, "base") {
				t.Fatalf("a landing member whose one unread fact is its conflict result, with a clean own merge = merges %v, staging %+v, own merged %t; want it landed; %s",
					g.merges(), st, ownMerged(r, 2, pr.Head, "base"), r.logs.String())
			}
		})
	}
}

// The same rule holds on the merge window's own verdicts, not only on an admission given by hand:
// the window gives no admission to a pull request whose conflict result GitHub has not answered
// (Not judged, waiting for that result) or answers CONFLICTING, so a staged member's clean own merge
// must stand for that admission too. GitHub's MERGEABLE is the control: no own merge, and the
// member stays.
//
// Fails where a member whose head merges clean on its base leaves because the window gave it no
// admission ("no merge window admission at this head"), or where a real conflict keeps it.
func TestAStagedMemberOfTheWindowLeavesForAConflictOnlyWhereTheBotsOwnMergeConflicts(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	type row struct {
		mode, answer string
		conflict     bool
	}
	var cases []row
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		cases = append(cases, row{mode: mode, answer: mergewindow.MergeableYes})
		for _, answer := range []string{"UNKNOWN", mergewindow.MergeableConflicting} {
			cases = append(cases, row{mode: mode, answer: answer}, row{mode: mode, answer: answer, conflict: true})
		}
	}
	for _, c := range cases {
		name := c.mode + "_" + c.answer + "_clean"
		if c.conflict {
			name = c.mode + "_" + c.answer + "_conflicts"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newBotWindow(t, c.mode)
			w.h.Clock = clocktest.New(w.h.Clock.Now().UTC().Truncate(time.Microsecond))
			w.h.Evaluator.Clock = w.h.Clock
			w.bot.Now = w.h.Clock.Now
			const repo = mergewindowtest.Repo
			builder := &stagingBuilder{runs: &stagingPushRuns{}}
			reads := &stagingReads{builder: builder, jobs: map[int64][]mergebot.RunJob{100: {{Name: "shard", Status: "in_progress"}}}}
			w.bot.Stagings, w.bot.StagingGitHub = w.store, reads
			w.bot.Builder, w.bot.Tokens = builder, &stagingTokens{}
			w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store}
			w.h.Pass()
			w.bot.Step(t.Context())
			staged, _, active, err := w.store.InFlightStaging(t.Context(), repo)
			if err != nil || !active || len(staged.Pushes) != 1 || len(staged.Members) != 1 {
				t.Fatalf("setup: the staging did not start with #1: %+v, active=%t: %v", staged, active, err)
			}
			w.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = c.answer })
			w.h.Reconcile()
			w.h.Pass()
			builder.mu.Lock()
			before := len(builder.merged)
			if c.conflict {
				builder.conflict = &conflicts.StageConflict{Number: 1, Files: []string{"p.txt"}, FileCount: 1}
			}
			builder.mu.Unlock()
			reads.jobs[100] = greenStagingJobs()
			for range 3 {
				w.bot.Step(t.Context())
				mergebot.StagingStepForTest(t.Context(), w.bot, repo)
			}
			got, found, err := w.store.Staging(t.Context(), repo, staged.ID)
			if err != nil || !found {
				t.Fatalf("read the staging: found %t: %v", found, err)
			}
			left := map[int]string{}
			rows, err := w.h.Store.Pool.Query(t.Context(), `select number, test from merge_bot_staging_left where repo = $1 and staging = $2`, repo, staged.ID)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var number int
				var test string
				if err := rows.Scan(&number, &test); err != nil {
					t.Fatal(err)
				}
				left[number] = test
			}
			rows.Close()
			builder.mu.Lock()
			own := slices.ContainsFunc(builder.merged[before:], func(req conflicts.StageRequest) bool {
				return !req.Push && slices.Equal(req.Members, []conflicts.StageMember{{Number: 1, Head: w.head}})
			})
			builder.mu.Unlock()
			switch {
			case c.conflict:
				if got.Verdict != mergebot.StagingNotReady || len(left) != 1 || left[1] != string(mergebot.LeftOutNotMergeable) || !own {
					t.Fatalf("GitHub answers %s and the bot's own merge conflicts: verdict %q, left %v, own merge %t; want #1 to leave as not_mergeable after the bot's own merge",
						c.answer, got.Verdict, left, own)
				}
			case got.Verdict != mergebot.StagingPassed || len(left) != 0:
				t.Fatalf("GitHub answers %s and the bot's own merge is clean: verdict %q, left %v, own merge %t; want the staging to pass with #1",
					c.answer, got.Verdict, left, own)
			case c.answer != mergewindow.MergeableYes && !own:
				t.Fatalf("GitHub answers %s: the staging passed without the bot's own merge of #1", c.answer)
			}
		})
	}
}

func useProductionAdmission(s *mergewindow.Snapshot) {
	app := s.Producer.DispatchApp
	s.Producer, s.Admission, s.BotRoute = mergebot.CheckProducer(), mergewindow.RequireHeadCIOK, true
	s.Producer.DispatchApp = app
}

func windowJudges(s mergewindow.Snapshot, e *mergewindow.Evaluation, pr mergewindow.PullRequest, base string) mergewindow.Readiness {
	held := mergewindow.AdmissionReadiness(s, pr, base)
	e.Admissions = slices.DeleteFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == pr.Number })
	e.Heads = slices.DeleteFunc(e.Heads, func(h mergewindow.HeadVerdict) bool { return h.Head == pr.Head })
	v := mergewindow.PullRequestVerdict{Number: pr.Number, Kind: mergewindow.Free}
	switch {
	case held.Ready:
		e.Admissions = append(e.Admissions, mergewindow.Admission{Number: pr.Number, Head: pr.Head, Kind: mergewindow.Free})
	case held.Unread != "":
		v.Kind, v.Unread = mergewindow.NotJudged, []string{held.Unread}
	}
	e.Heads = append(e.Heads, mergewindow.HeadVerdict{Head: pr.Head, PullRequests: []mergewindow.PullRequestVerdict{v}})
	return held
}

func answeredReadiness(s mergewindow.Snapshot, pr mergewindow.PullRequest, base string) mergewindow.Readiness {
	o := *pr.GitHubReadiness
	o.Conflict, o.MergeabilityPending, o.MergeChecks = mergewindow.MergeableYes, false, &mergewindow.GitHubReadinessChecks{Commit: "unanswered"}
	pr.GitHubReadiness = &o
	return mergewindow.AdmissionReadiness(s, pr, base)
}

// A clean own merge stands for MERGEABLE, so a member that GitHub answers CONFLICTING and whose
// head merges clean on its base is judged as a MERGEABLE member is: where a fact of it is not read
// for a moment, here its head checks after a new check event, the landing waits for that fact, and
// merges the member once it is read. The window gives such a member no admission and judges it
// Free, since its conflict result, not the unread checks, keeps it out. GitHub's MERGEABLE is the
// control: the landing waits the same way, with no own merge.
//
// Fails where the landing ends on the CONFLICTING member ("no current window admission") while
// the MERGEABLE member waits.
func TestALandingWaitsForAFactNotReadOfAMemberWhoseOwnMergeIsClean(t *testing.T) {
	t.Parallel()
	for name, conflicting := range map[string]bool{"mergeable": false, "conflicting": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			s, e := &r.readiness.Snapshot, &r.readiness.Evaluation
			pr := &s.PullRequests[slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })]
			useProductionAdmission(s)
			if conflicting {
				ownMergeCase{}.answer(r, pr)
			}
			checks := pr.GitHubReadiness.HeadChecks
			pr.GitHubReadiness.HeadChecks = nil
			held := windowJudges(*s, e, *pr, "base")
			if answered := answeredReadiness(*s, *pr, "base"); answered.Fact != mergewindow.UnreadChecks ||
				conflicting && (held.Ready || held.Unread != "") || !conflicting && held.Fact != mergewindow.UnreadChecks {
				t.Fatalf("setup: the window reads #2 as %+v and, answered MERGEABLE, as %+v; want its head checks unread, behind its conflict result where GitHub answers CONFLICTING",
					held, answered)
			}
			r.landSteps(t, g, 4)
			st := r.first(t)
			own := ownMerges(r, 2, pr.Head, "base")
			if got := departures(t, r, st.ID); len(g.merges()) != 0 || len(got) != 0 || !st.EndedAt.IsZero() || own != map[bool]int{false: 0, true: 1}[conflicting] {
				t.Fatalf("a landing member whose head checks are not read = merges %v, departures %+v, staging %+v, own merges %d; want the landing to wait with no merge; %s",
					g.merges(), got, st, own, r.logs.String())
			}
			pr.GitHubReadiness.HeadChecks = checks
			windowJudges(*s, e, *pr, "base")
			r.landSteps(t, g, 4)
			if len(g.merges()) != len(r.group.Members) || !landed(t, r) || ownMerges(r, 2, pr.Head, "base") != own {
				t.Fatalf("once its head checks are read = merges %v, staging %+v, own merges %d; want it landed, with no second own merge; %s",
					g.merges(), r.first(t), ownMerges(r, 2, pr.Head, "base"), r.logs.String())
			}
		})
	}
}

// A clean own merge stands for the conflict result GitHub has not given, and no more: a member
// whose head merges clean on its base and whose required check failed leaves for that check, at a
// staging's end and in a landing, as a MERGEABLE member does. The window judges such a member Not
// judged, with its conflict result unread, and gives it no admission.
//
// Fails where the result GitHub has not given hides the failed check: the member leaves as
// fact_not_read: mergeable at a staging's end, or the landing waits for GitHub.
func TestAMemberWhoseOwnMergeIsCleanLeavesForItsFailedCheckNotForAResultGitHubHasNotGiven(t *testing.T) {
	t.Parallel()
	const check = "legion-verdict"
	want := string(mergebot.LeftOutCheckNotPassed) + ": " + check
	fail := func(t *testing.T, r *stagingRig, pr *mergewindow.PullRequest, pending bool) {
		t.Helper()
		s := &r.readiness.Snapshot
		useProductionAdmission(s)
		if pending {
			ownMergeCase{pending: true}.answer(r, pr)
		}
		observedCheck(pr, check).Conclusion = "FAILURE"
		held := windowJudges(*s, &r.readiness.Evaluation, *pr, "base")
		if answered := answeredReadiness(*s, *pr, "base"); answered.Ready || answered.Failed != check ||
			pending && held.Fact != mergewindow.UnreadMergeability || !pending && (held.Ready || held.Failed != check) {
			t.Fatalf("setup: the window reads #%d as %+v and, answered MERGEABLE, as %+v; want its failed check, behind its unread conflict result where GitHub has not answered",
				pr.Number, held, answered)
		}
	}
	for name, pending := range map[string]bool{"mergeable": false, "pending": true} {
		t.Run("staging_end_"+name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 {
				t.Fatalf("setup: the staging did not start its run: %+v", st)
			}
			pr := &r.readiness.Snapshot.PullRequests[0]
			fail(t, r, pr, pending)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			if got := departures(t, r, st.ID); st.Verdict != mergebot.StagingNotReady || len(got) != 1 || got[1].test != want {
				t.Fatalf("a staged member whose %s failed = %s with departures %+v; want #1 alone to leave as %s; %s", check, st.Verdict, got, want, r.logs.String())
			}
			if ownMerged(r, 1, pr.Head, "base") != pending {
				t.Fatalf("the bot's own merge of #1 = %t; want it only where GitHub has not answered: %+v", !pending, r.builder.merged)
			}
		})
		t.Run("landing_"+name, func(t *testing.T) {
			t.Parallel()
			r, g := newLandingRig(t)
			s := &r.readiness.Snapshot
			pr := &s.PullRequests[slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 2 })]
			fail(t, r, pr, pending)
			r.landSteps(t, g, 4)
			st := r.first(t)
			if got := departures(t, r, st.ID); st.Verdict != mergebot.StagingNotReady || len(g.merges()) != 0 || len(got) != 1 || !strings.Contains(got[2].test, want) {
				t.Fatalf("a landing member whose %s failed = %s with merges %v and departures %+v; want the landing ended before any merge, #2 gone as %s; %s",
					check, st.Verdict, g.merges(), got, want, r.logs.String())
			}
			if ownMerged(r, 2, pr.Head, "base") != pending {
				t.Fatalf("the bot's own merge of #2 = %t; want it only where GitHub has not answered: %+v", !pending, r.builder.merged)
			}
		})
	}
}

type movingBase struct {
	*stagingReads
	mu    sync.Mutex
	main  string
	trees map[string]string
}

func (g *movingBase) move(main, tree string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.main, g.trees[main] = main, tree
}

func (g *movingBase) BranchHead(_ context.Context, _ string, branch string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if branch != botBranch {
		return "", fmt.Errorf("read branch %q", branch)
	}
	return g.main, nil
}

func (g *movingBase) Commit(_ context.Context, _ string, sha string) (mergebot.Commit, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	tree, ok := g.trees[sha]
	if !ok {
		return mergebot.Commit{}, fmt.Errorf("no commit %s", sha)
	}
	return mergebot.Commit{Tree: tree}, nil
}

// The bot's own merge answers for the commit it merged on. Where its base branch moved from that
// commit while the bot merged, a conflict there says nothing of the base the member goes to now:
// the member neither leaves nor stays, the staging waits, and once the window reads the new base,
// the bot merges on it and the member leaves where that merge conflicts too. A branch still at that
// commit, or at a commit with its tree, is the control: the member leaves at once.
//
// Fails where a member leaves as not_mergeable for a conflict on a commit its base branch has left.
func TestAMemberLeavesForTheBotsOwnConflictOnlyWhileItsBaseBranchStaysOnThatCommit(t *testing.T) {
	t.Parallel()
	notMergeable := string(mergebot.LeftOutNotMergeable)
	for name, tree := range map[string]string{"base_stays": "", "moved_to_the_same_tree": "base-tree", "moved": "new-tree"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			branch := &movingBase{stagingReads: r.g, main: "base", trees: map[string]string{"base": "base-tree"}}
			r.b.StagingGitHub = branch
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 {
				t.Fatalf("setup: the staging did not start its run: %+v", st)
			}
			pr := &r.readiness.Snapshot.PullRequests[0]
			ownMergeCase{conflict: true}.answer(r, pr)
			if tree != "" {
				branch.move("base-2", tree)
			}
			before := ownMerges(r, 1, pr.Head, "base")
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			st := r.first(t)
			got := departures(t, r, st.ID)
			if ownMerges(r, 1, pr.Head, "base") != before+1 {
				t.Fatalf("the bot did not merge #1 on base at the staging's end: %+v", r.builder.merged)
			}
			if tree != "new-tree" {
				if st.Verdict != mergebot.StagingNotReady || len(got) != 1 || got[1].test != notMergeable {
					t.Fatalf("a conflict on the commit %s points at = %s with departures %+v; want #1 alone to leave as not_mergeable; %s", botBranch, st.Verdict, got, r.logs.String())
				}
				return
			}
			if st.Verdict != "" || !st.EndedAt.IsZero() || len(got) != 0 {
				t.Fatalf("a conflict on a commit %s left = %s with departures %+v; want the staging to wait with #1; %s", botBranch, st.Verdict, got, r.logs.String())
			}
			s := &r.readiness.Snapshot
			s.BaseSHA = "base-2"
			for i := range s.PullRequests {
				setStagingGitHubInputs(&s.PullRequests[i], "base-2")
			}
			ownMergeCase{conflict: true}.answer(r, pr)
			r.step(t)
			st = r.first(t)
			if got := departures(t, r, st.ID); st.Verdict != mergebot.StagingNotReady || len(got) != 1 || got[1].test != notMergeable || !ownMerged(r, 1, pr.Head, "base-2") {
				t.Fatalf("with the window at the new base = %s with departures %+v, own merge on base-2 %t; want #1 to leave as not_mergeable after the bot's own merge on base-2; %s",
					st.Verdict, got, ownMerged(r, 1, pr.Head, "base-2"), r.logs.String())
			}
		})
	}
}
