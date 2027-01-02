package mergebot_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (w *waitingLanding) botGroup(t *testing.T) mergebot.Group {
	t.Helper()
	var now time.Time
	if err := w.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	e := &w.readiness.Evaluation
	e.Judgement, e.PassAt = storetest.Judgement(t, w.p, now), now
	w.readiness.Snapshot.BaseSHA = w.g.main
	for i := range w.readiness.Snapshot.PullRequests {
		if o := w.readiness.Snapshot.PullRequests[i].GitHubReadiness; o != nil {
			o.Base = w.g.main
			// The window's pass at the new main asks the git worker again: each answer is at it.
			mergewindowtest.SetGitClean(&w.readiness.Snapshot.PullRequests[i], w.g.main)
		}
	}
	// The window's repository row follows the push of main, as the window applies it (delivery's
	// recordWindowPush): the bot reads a member's stored facts only at the main that row holds, as
	// in landSteps and readMain.
	if _, err := w.p.Exec(t.Context(), `update merge_window_repositories set base_sha = $3, base_moved_at = clock_timestamp()
		where repo = $1 and default_branch = $2 and base_sha <> $3`, stagingRepo, w.readiness.Snapshot.DefaultBranch, w.g.main); err != nil {
		t.Fatalf("move the window's row of %s to %s: %v", stagingRepo, w.g.main, err)
	}
	w.recordWindowDecision(t, stagingRepo, e.InputFingerprint, now, e.Judgement)
	w.evaluate(t, w.b)
	if !mergebot.RecordGroupForTest(t.Context(), w.b, stagingRepo) {
		t.Fatalf("the bot recorded no group:\n%s", w.logs.String())
	}
	group, found, err := w.s.LastGroup(t.Context(), stagingRepo)
	if err != nil || !found {
		t.Fatal(err, found)
	}
	return group
}

func (w *waitingLanding) silentHeads(t *testing.T, numbers ...int) []mergebot.SilentHead {
	t.Helper()
	var members []mergebot.Member
	for _, n := range numbers {
		members = append(members, mergebot.Member{Number: n, Head: w.pull(n).Head})
	}
	heads, err := w.s.SilentHeads(t.Context(), stagingRepo, members)
	if err != nil {
		t.Fatal(err)
	}
	return heads
}

func leftOutOf(group mergebot.Group, number int) (mergebot.LeftOut, bool) {
	i := slices.IndexFunc(group.LeftOut, func(l mergebot.LeftOut) bool { return l.Number == number })
	if i < 0 {
		return mergebot.LeftOut{}, false
	}
	return group.LeftOut[i], true
}

func groupHolds(group mergebot.Group, number int) bool {
	return slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == number })
}

func changesFailFor(w *waitingLanding, silent int) {
	w.b.StagingGitHub = changeHook{landingGitHub: w.g, onChanges: func(number int) error {
		if number == silent {
			return errors.New("GitHub answered 502")
		}
		return nil
	}}
}

func (w *waitingLanding) landSilent(t *testing.T, silent int) mergebot.Group {
	t.Helper()
	var group mergebot.Group
	for minute := 1; minute <= 20 && !landed(t, w.stagingRig); minute++ {
		group = w.botGroup(t)
		w.stepAfter(t, time.Minute)
		if left := departures(t, w.stagingRig, w.staging); minute <= 9 && len(left) != 0 {
			t.Fatalf("after %d minutes, before the limit, left=%+v\n%s", minute, left, w.logs.String())
		}
	}
	if left := departures(t, w.stagingRig, w.staging); !landed(t, w.stagingRig) || len(left) != 1 || left[silent].reason != mergebot.LeftNotReady {
		t.Fatalf("after 20 minutes in which GitHub gave no fact of #%d alone, landed=%t left=%+v merges=%v warnings=%d; want it out and the others merged\n%s",
			silent, landed(t, w.stagingRig), left, w.g.merges(), w.warnings(""), w.logs.String())
	}
	return group
}

// The bot builds its own next group from the merge window's facts, in which every member's stored
// facts stay current, so that group takes the member that GitHub gives the landing no fact of.
func TestASilentMemberLeavesWithTheGroupThatTheBotBuilds(t *testing.T) {
	for _, row := range []struct {
		name   string
		silent int
		others []int
		hold   func(*waitingLanding)
		fact   string
	}{
		{"control: no stored facts of #2", 2, []int{1, 3}, func(w *waitingLanding) { w.pull(2).GitHubReadiness = nil }, ""},
		{"GitHub does not answer the read of #2", 2, []int{1, 3}, func(w *waitingLanding) { delete(w.g.pulls, 2) }, mergebot.LeftOutFactPullRequest},
		{"control: no stored facts of #1", 1, []int{2, 3}, func(w *waitingLanding) { w.pull(1).GitHubReadiness = nil }, ""},
		{"GitHub does not answer the read of #1", 1, []int{2, 3}, func(w *waitingLanding) { delete(w.g.pulls, 1) }, mergebot.LeftOutFactPullRequest},
		{"GitHub does not answer the changed files of #1", 1, []int{2, 3}, func(w *waitingLanding) { changesFailFor(w, 1) }, mergebot.LeftOutFactChangedFiles},
		{"GitHub does not answer the changed files of #2", 2, []int{1, 3}, func(w *waitingLanding) { changesFailFor(w, 2) }, mergebot.LeftOutFactChangedFiles},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			w.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 3}
			row.hold(w)
			w.landSilent(t, row.silent)
			if !slices.Equal(w.g.applied, row.others) {
				t.Fatalf("merged %v, want %v", w.g.applied, row.others)
			}
			heads := w.silentHeads(t, 1, 2, 3)
			if row.fact == "" {
				if len(heads) != 0 {
					t.Fatalf("silent heads = %+v, want none where the wait was for a stored fact", heads)
				}
				return
			}
			if len(heads) != 1 || heads[0].Number != row.silent || heads[0].Fact != row.fact {
				t.Fatalf("silent heads = %+v, want #%d's head with the fact %s", heads, row.silent, row.fact)
			}
			group := w.botGroup(t)
			if out, found := leftOutOf(group, row.silent); !found || out.Reason != mergebot.LeftOutGitHubSilent || out.Fact != row.fact {
				t.Fatalf("the next group leaves out %+v (found %t), want #%d as %s with the fact %s", out, found, row.silent, mergebot.LeftOutGitHubSilent, row.fact)
			}
		})
	}
}

func TestASilentHeadComesBackOnceGitHubAnswersForIt(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 3}
	pull := w.g.pulls[1]
	delete(w.g.pulls, 1)
	w.landSilent(t, 1)
	if group := w.botGroup(t); groupHolds(group, 1) {
		t.Fatalf("while GitHub gives no answer for #1, the group holds it: %+v", group)
	}
	if heads := w.silentHeads(t, 1); len(heads) != 1 {
		t.Fatalf("silent heads = %+v, want #1's head kept while GitHub gives no answer", heads)
	}
	w.g.pulls[1] = pull
	if group := w.botGroup(t); !groupHolds(group, 1) {
		t.Fatalf("once GitHub answers for #1, the group leaves it out: %+v", group.LeftOut)
	}
	if heads := w.silentHeads(t, 1); len(heads) != 0 {
		t.Fatalf("silent heads = %+v, want none once GitHub answered", heads)
	}
}

// What a process keeps in memory of a landing's wait goes with it. The stored head does not, so
// neither a restart nor another process waits for that head again while GitHub gives no answer.
func TestNoGroupAfterARestartTakesAHeadThatGitHubGaveNoAnswerFor(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 3}
	delete(w.g.pulls, 1)
	w.landSilent(t, 1)
	mergebot.RestartForTest(w.b)
	group := w.botGroup(t)
	if out, found := leftOutOf(group, 1); !found || out.Reason != mergebot.LeftOutGitHubSilent || out.Fact != mergebot.LeftOutFactPullRequest {
		t.Fatalf("after a restart the group leaves out %+v (found %t), want #1 as %s", out, found, mergebot.LeftOutGitHubSilent)
	}
	for range 3 {
		w.botGroup(t)
		w.stepAfter(t, time.Minute)
	}
	for _, s := range w.all(t) {
		if s.ID != w.staging && slices.ContainsFunc(s.Members, func(m mergebot.Member) bool { return m.Number == 1 }) {
			t.Fatalf("staging %s after the restart holds #1, which GitHub still gives no answer for: %+v", s.ID, s.Members)
		}
	}
}

func TestMergeBotBuildLeavesOutASilentHead(t *testing.T) {
	t.Parallel()
	silent := func(number int, head string) map[int]mergebot.SilentHead {
		return map[int]mergebot.SilentHead{number: {Number: number, Head: head, Fact: mergebot.LeftOutFactPullRequest}}
	}
	t.Run("at its head", func(t *testing.T) {
		in := botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 2)}, 2)
		in.Silent = silent(1, botHead(1))
		got := mergebot.Build(in)
		if !slices.Equal(botMembers(got), []int{2}) || len(got.LeftOut) != 1 || got.LeftOut[0].Reason != mergebot.LeftOutGitHubSilent ||
			got.LeftOut[0].Fact != mergebot.LeftOutFactPullRequest || got.LeftOut[0].Head != botHead(1) || !got.LeftOut[0].NamesKnown {
			t.Fatalf("members %v, left out %+v; want #2 alone and #1 left out as silent for its pull request", botMembers(got), got.LeftOut)
		}
	})
	t.Run("at another head", func(t *testing.T) {
		in := botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 2)}, 2)
		in.Silent = silent(1, "an earlier head")
		if got := mergebot.Build(in); !slices.Equal(botMembers(got), []int{1, 2}) {
			t.Fatalf("members %v, left out %+v; want both: a new head is not silent", botMembers(got), got.LeftOut)
		}
	})
	t.Run("a lower layer", func(t *testing.T) {
		in := botInput(githubStack(1, 2), 4)
		in.Silent = silent(1, botHead(1))
		got := mergebot.Build(in)
		lower, _ := leftOutOf(got, 1)
		upper, _ := leftOutOf(got, 2)
		if len(got.Members) != 0 || lower.Reason != mergebot.LeftOutGitHubSilent || upper.Reason != mergebot.LeftOutWaitsForLayer || upper.Behind != 1 {
			t.Fatalf("members %v, left out %+v; want the silent layer out and the layer above waiting for it", botMembers(got), got.LeftOut)
		}
	})
}
