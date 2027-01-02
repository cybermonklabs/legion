//go:build testhooks

package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

type windowOwnMergeRow struct {
	name, answer, want string
	oneFirst           bool
}

func stagedOnTheWindow(t *testing.T, answer string, edit func(s *mergewindow.Snapshot)) *stagingRig {
	t.Helper()
	r := newStagingRig(t)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.group.Members = r.group.Members[:1]
	r.readiness.Snapshot.PullRequests = r.readiness.Snapshot.PullRequests[:1]
	r.recordGroup(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	if st := r.first(t); st.Verdict != "" || len(st.Pushes) != 1 || len(st.Members) != 1 {
		t.Fatalf("setup: the staging of #1 did not start its run: %+v", st)
	}
	s := &r.readiness.Snapshot
	switch pr := &s.PullRequests[0]; answer {
	case "UNKNOWN":
		ownMergeCase{pending: true}.answer(r, pr)
	case mergewindow.MergeableConflicting:
		ownMergeCase{}.answer(r, pr)
	}
	s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 1, Head: s.PullRequests[0].Head}}, Takes: map[int]mergewindow.BotTake{}}
	edit(s)
	for i := range s.PullRequests {
		s.PullRequests[i].StackKnown = true
		s.Bot.Takes[s.PullRequests[i].Number] = mergewindow.BotTake{Take: true}
	}
	answers := mergewindow.Answers{}
	for _, q := range mergewindow.Needed(*s) {
		answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] =
			conflicts.Answer{Question: q, Method: conflicts.MethodVersion, Verdict: conflicts.VerdictClean}
	}
	old := r.readiness.Evaluation
	r.readiness.Evaluation = mergewindow.Evaluate(*s, answers)
	r.readiness.Evaluation.InputFingerprint = old.InputFingerprint
	r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = old.Judgement, old.PassAt
	return r
}

func windowVerdictOf(e mergewindow.Evaluation, number int) (mergewindow.PullRequestVerdict, bool) {
	for _, h := range e.Heads {
		if i := slices.IndexFunc(h.PullRequests, func(v mergewindow.PullRequestVerdict) bool { return v.Number == number }); i >= 0 {
			return h.PullRequests[i], true
		}
	}
	return mergewindow.PullRequestVerdict{}, false
}

func admitted(e mergewindow.Evaluation, number int) (mergewindow.Admission, bool) {
	i := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == number })
	if i < 0 {
		return mergewindow.Admission{}, false
	}
	return e.Admissions[i], true
}

func requireStagingEnd(t *testing.T, r *stagingRig, row windowOwnMergeRow) {
	t.Helper()
	head := r.readiness.Snapshot.PullRequests[0].Head
	before := ownMerges(r, 1, head, "base")
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	st := r.first(t)
	got := departures(t, r, st.ID)
	if row.want == "" {
		if st.Verdict != mergebot.StagingPassed || len(got) != 0 {
			t.Fatalf("GitHub answers %s: verdict %q, departures %+v; want the staging to pass with #1; %s", row.answer, st.Verdict, got, r.logs.String())
		}
	} else if st.Verdict != mergebot.StagingNotReady || len(got) != 1 || got[1].test != row.want {
		t.Fatalf("GitHub answers %s: verdict %q, departures %+v; want #1 alone to leave as %q; %s", row.answer, st.Verdict, got, row.want, r.logs.String())
	}
	want := 0
	if row.answer != mergewindow.MergeableYes {
		want = 1
	}
	if n := ownMerges(r, 1, head, "base") - before; n != want {
		t.Fatalf("GitHub answers %s: the bot merged #1 on its base %d times at the staging's end; want %d, only where GitHub's result keeps #1 out: %+v", row.answer, n, want, r.builder.merged)
	}
}

// Under a queue cap the window judges a member whose conflict result GitHub has not answered as
// GitHub's best answer, MERGEABLE, would leave it (mergewindow's withBestAnswers): where the cap
// gives the head no place, the member waits for the cap, and where the cap gives it the place, the
// window marks it Not judged for that result alone and frees no other head in its place. A clean
// own merge stands for MERGEABLE, so the member ends the staging as a MERGEABLE member does: it
// leaves as a wait for the cap where #2 ranks first, and passes where #1 ranks first. MERGEABLE is
// the control of each order.
//
// Fails where a clean own merge counts a cap wait as Free (the staging passes past the place #2
// took), where it gives no place to a member the cap gave one (#1 leaves as a fact not read), or
// where the window frees #2 in the place of a member whose result it has not read.
func TestUnderAQueueCapACleanOwnMergeEndsAStagingAsMergeableDoes(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	waits := string(mergebot.LeftOutWaitsForCap)
	for _, row := range []windowOwnMergeRow{
		{name: "two_first_mergeable", answer: mergewindow.MergeableYes, want: waits},
		{name: "two_first_pending_and_clean", answer: "UNKNOWN", want: waits},
		{name: "one_first_mergeable", answer: mergewindow.MergeableYes, oneFirst: true},
		{name: "one_first_pending_and_clean", answer: "UNKNOWN", oneFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := stagedOnTheWindow(t, row.answer, func(s *mergewindow.Snapshot) {
				s.QueueCap = 1
				other := readyPull(2, 1)
				if row.oneFirst {
					other = readyPull(2, 2)
					other.Rank.HasIssue = false
				}
				other.Head = "head-2"
				setStagingGitHubInputs(&other, s.BaseSHA)
				s.PullRequests = append(s.PullRequests, other)
			})
			e := r.readiness.Evaluation
			one, _ := windowVerdictOf(e, 1)
			two, twoAdmitted := admitted(e, 2)
			switch {
			case !row.oneFirst:
				if one.Kind != mergewindow.WaitsForCap || !twoAdmitted || two.Kind != mergewindow.Free {
					t.Fatalf("setup: the window judges #1 %+v and admits #2 as %+v (admitted %t); want #1 waiting for the cap and #2 Free in the one place", one, two, twoAdmitted)
				}
			case row.answer == mergewindow.MergeableYes:
				if one.Kind != mergewindow.Free || twoAdmitted && two.Kind == mergewindow.Free {
					t.Fatalf("setup: the window judges #1 %+v and admits #2 as %+v (admitted %t); want #1 Free in the one place", one, two, twoAdmitted)
				}
			default:
				if one.Kind != mergewindow.NotJudged || len(one.Unread) != 1 || len(one.Holders) != 0 || twoAdmitted && two.Kind == mergewindow.Free {
					t.Fatalf("setup: the window judges #1 %+v and admits #2 as %+v (admitted %t); want #1 Not judged for its conflict result alone and #2 not Free", one, two, twoAdmitted)
				}
			}
			requireStagingEnd(t, r, row)
		})
	}
}

// Pull requests at one head share one check, so the window gives that head no admission while one
// of them is Not judged for a fact of its own. A clean own merge stands for the member's conflict
// result and for nothing of the other pull request: where #9, at #1's head, has a review not read,
// the window admits #1 no more than it admits a MERGEABLE #1, so #1 leaves with no window admission
// where GitHub answers CONFLICTING, and as its conflict result not read where GitHub has not
// answered. GitHub's MERGEABLE is the control.
//
// Fails where a clean own merge counts #1 as Free at a head the window gave no admission for an
// unread fact of #9: the staging passes with #1.
func TestAtAHeadSharedWithAPullRequestWhoseFactIsNotReadACleanOwnMergeGivesNoAdmission(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	noAdmission := "no merge window admission at this head"
	for _, row := range []windowOwnMergeRow{
		{name: "mergeable", answer: mergewindow.MergeableYes, want: noAdmission},
		{name: "conflicting_and_clean", answer: mergewindow.MergeableConflicting, want: noAdmission},
		{name: "pending_and_clean", answer: "UNKNOWN", want: string(mergebot.LeftOutFactNotRead) + ": " + mergebot.LeftOutFactMergeable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := stagedOnTheWindow(t, row.answer, func(s *mergewindow.Snapshot) {
				twin := readyPull(9, 1)
				twin.Head = s.PullRequests[0].Head
				setStagingGitHubInputs(&twin, s.BaseSHA)
				twin.GitHubReadiness.Review = ""
				s.PullRequests = append(s.PullRequests, twin)
			})
			e := r.readiness.Evaluation
			nine, found := windowVerdictOf(e, 9)
			_, oneAdmitted := admitted(e, 1)
			if !found || nine.Kind != mergewindow.NotJudged || oneAdmitted {
				t.Fatalf("setup: the window judges #9 %+v (found %t) and admits #1 %t; want #9 Not judged and no admission at the head", nine, found, oneAdmitted)
			}
			requireStagingEnd(t, r, row)
		})
	}
}

// A pull request whose own run holds a fact that was not read keeps its own verdict at a head it
// shares, and once another pull request there is ready, the head's admissions read, in its place,
// the verdict of the head's top subjects (mergewindow's combineHead). Here #9, at #1's head, has its
// queue place unread under the bot's own head checks, and its head's ci-ok still runs, so it is not
// ready: with no queue cap the window admits a MERGEABLE #1 though #9 is Not judged. A clean own
// merge stands for #1's conflict result, so #1 then ends the staging as a MERGEABLE #1 does: the
// staging passes. Under a queue cap, the cap gives no place to a head whose check fails for such a
// pull request, so a MERGEABLE #1 has no admission, and a clean own merge gives #1 none either.
// Where #9's own delivery rank is owed too (subject_too), a fact of its own subject, #9's verdict
// stays in the head's admissions, so a MERGEABLE #1 has no admission with no cap either, and a
// clean own merge gives #1 none. GitHub's MERGEABLE is the control of each.
//
// Fails where a clean own merge refuses #1 for #9's own verdict with no queue cap (#1 leaves), or
// counts #1 as Free where the head has no admission for it: under a cap that gives the head no
// place, or beside #9's unread rank (the staging passes).
func TestAtAHeadSharedWithAPullRequestThatKeepsItsOwnRunACleanOwnMergeEndsAsMergeableDoes(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, row := range []struct {
		windowOwnMergeRow
		capped, subjectToo bool
	}{
		{windowOwnMergeRow: windowOwnMergeRow{name: "no_cap_mergeable", answer: mergewindow.MergeableYes}},
		{windowOwnMergeRow: windowOwnMergeRow{name: "no_cap_conflicting_and_clean", answer: mergewindow.MergeableConflicting}},
		{windowOwnMergeRow: windowOwnMergeRow{name: "no_cap_pending_and_clean", answer: "UNKNOWN"}},
		{windowOwnMergeRow: windowOwnMergeRow{name: "cap_mergeable", answer: mergewindow.MergeableYes}, capped: true},
		{windowOwnMergeRow: windowOwnMergeRow{name: "cap_conflicting_and_clean", answer: mergewindow.MergeableConflicting}, capped: true},
		{windowOwnMergeRow: windowOwnMergeRow{name: "cap_pending_and_clean", answer: "UNKNOWN"}, capped: true},
		{windowOwnMergeRow: windowOwnMergeRow{name: "subject_too_mergeable", answer: mergewindow.MergeableYes}, subjectToo: true},
		{windowOwnMergeRow: windowOwnMergeRow{name: "subject_too_conflicting_and_clean", answer: mergewindow.MergeableConflicting}, subjectToo: true},
		{windowOwnMergeRow: windowOwnMergeRow{name: "subject_too_pending_and_clean", answer: "UNKNOWN"}, subjectToo: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := stagedOnTheWindow(t, row.answer, func(s *mergewindow.Snapshot) {
				useProductionAdmission(s)
				if row.capped {
					s.QueueCap = 1
				}
				twin := readyPull(9, 1)
				twin.Head = s.PullRequests[0].Head
				setStagingGitHubInputs(&twin, s.BaseSHA)
				twin.Unread = []string{mergewindow.UnreadQueue}
				o := twin.GitHubReadiness
				o.MergeChecks.Contexts = append(o.MergeChecks.Contexts, mergewindow.GitHubCheckEvidence{
					Name: "ci-ok", App: mergewindowtest.RequiredCheckApp, Run: 2, State: "COMPLETED", Conclusion: "SUCCESS",
				})
				o.HeadChecks.Contexts[0].State, o.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
				if row.subjectToo {
					twin.Rank.Known = false
				}
				s.PullRequests = append(s.PullRequests, twin)
			})
			e := r.readiness.Evaluation
			nine, found := windowVerdictOf(e, 9)
			one, _ := windowVerdictOf(e, 1)
			a, oneAdmitted := admitted(e, 1)
			free := oneAdmitted && a.Kind == mergewindow.Free
			held := row.capped || row.subjectToo
			var want string
			switch {
			case !found || nine.Kind != mergewindow.NotJudged:
				want = "#9 Not judged"
			case row.answer == mergewindow.MergeableYes && free == held:
				want = "a MERGEABLE #1 Free only with no queue cap and no unread rank of #9"
			case row.answer != mergewindow.MergeableYes && free:
				want = "no Free admission of #1 while GitHub's result keeps it out"
			case row.answer == "UNKNOWN" && !row.capped && (one.Kind != mergewindow.NotJudged || len(one.Unread) != 1 || len(one.Holders) != 0):
				want = "#1 Not judged for its conflict result alone"
			}
			if want != "" {
				t.Fatalf("setup: the window judges #9 %+v (found %t) and #1 %+v, and admits #1 as %+v (admitted %t); want %s", nine, found, one, a, oneAdmitted, want)
			}
			if !held {
				requireStagingEnd(t, r, row.windowOwnMergeRow)
				return
			}
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			if st := r.first(t); st.Verdict == mergebot.StagingPassed {
				t.Fatalf("GitHub answers %s where the head has no admission for a MERGEABLE #1: the staging passed with #1; want no pass, as with a MERGEABLE #1; %s", row.answer, r.logs.String())
			}
		})
	}
}
