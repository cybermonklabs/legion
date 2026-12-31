package mergebot_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type waitingLanding struct {
	*stagingRig
	g       *landingGitHub
	staging uuid.UUID
	now     time.Time
}

func newWaitingLanding(t *testing.T, size int, layers ...int) *waitingLanding {
	t.Helper()
	w := &waitingLanding{now: time.Now().UTC()}
	w.stagingRig, w.g = newLandingRigWithSize(t, size, layers...)
	w.staging = w.first(t).ID
	w.b.Now = func() time.Time { return w.now }
	return w
}

func (w *waitingLanding) pull(number int) *mergewindow.PullRequest {
	pulls := w.readiness.Snapshot.PullRequests
	return &pulls[slices.IndexFunc(pulls, func(p mergewindow.PullRequest) bool { return p.Number == number })]
}

func (w *waitingLanding) answers() {
	for i := range w.readiness.Snapshot.PullRequests {
		if o := w.readiness.Snapshot.PullRequests[i].GitHubReadiness; o != nil {
			o.ReadAt = w.now
		}
	}
}

func (w *waitingLanding) stepAfter(t *testing.T, d time.Duration) {
	t.Helper()
	w.now = w.now.Add(d)
	w.step(t)
}

func (w *waitingLanding) answeredStepAfter(t *testing.T, d time.Duration) {
	t.Helper()
	w.now = w.now.Add(d)
	w.answers()
	w.step(t)
}

func (w *waitingLanding) open(t *testing.T) bool {
	t.Helper()
	s, _, open, err := w.s.InFlightStaging(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	return open && s.ID == w.staging
}

func (w *waitingLanding) cooling(t *testing.T) []int {
	t.Helper()
	members := w.first(t).Members
	cooldowns, err := w.s.StagingMemberCooldowns(t.Context(), stagingRepo, members)
	if err != nil {
		t.Fatal(err)
	}
	var cooling []int
	for _, m := range members {
		if cooldowns[m.Number].Active {
			cooling = append(cooling, m.Number)
		}
	}
	return cooling
}

// Whatever a landing waits for, it waits LandingWaitLimit without a merge and no longer. A wait for
// one member ends the landing for that member alone, which waits the first cooldown, so the next
// group goes on without it. Any other wait ends the whole landing, and all its members wait.
func TestALandingEndsWhatItWaitsForAtTheLimit(t *testing.T) {
	for _, row := range []struct {
		name   string
		hold   func(*waitingLanding)
		reason string
		member int
	}{
		{"the rules do not let the bot land", func(w *waitingLanding) {
			w.readiness.Snapshot.Rules.MergeQueue = true
		}, "the rules of the default branch do not let the merge bot land", 0},
		{"the start sweep cannot read the pull requests", func(w *waitingLanding) {
			w.g.listFail = true
		}, "the merge bot has not taken back every success", 0},
		{"the window did not judge what it reads now", func(w *waitingLanding) {
			w.readiness.Evaluation.InputFingerprint = "an earlier input"
		}, "the facts of the repository changed again after each judgment", 0},
		{"a later member has no GitHub facts", func(w *waitingLanding) {
			w.pull(2).GitHubReadiness = nil
		}, "Dispatch holds no GitHub facts of #2", 2},
		{"a later member's rank is not read", func(w *waitingLanding) {
			w.pull(2).Rank.Known = false
		}, "the delivery rank of #2 is not read", 2},
		{"a later member's issue is missing", func(w *waitingLanding) {
			w.pull(2).ClaimIssueMissing = true
		}, "Dispatch does not hold the issue that #2 claims", 2},
		{"the window still reads a member's conflicts", func(w *waitingLanding) {
			w.readiness.Evaluation.Admissions = slices.DeleteFunc(w.readiness.Evaluation.Admissions,
				func(a mergewindow.Admission) bool { return a.Number == 2 })
			w.readiness.Evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-2", PullRequests: []mergewindow.PullRequestVerdict{
				{Number: 2, Kind: mergewindow.NotJudged, ConflictReadPending: true}}}}
		}, "the merge window still reads whether #2 conflicts", 2},
		{"GitHub does not answer for a member", func(w *waitingLanding) {
			delete(w.g.pulls, 1)
		}, "GitHub does not answer the merge bot's read of #1", 1},
		{"a step fails each time", func(w *waitingLanding) {
			w.g.failPrepare = true
		}, "a step of the landing fails each time", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			row.hold(w)
			w.step(t)
			w.answeredStepAfter(t, mergebot.LandingWaitLimit-time.Second)
			if failure := landingFailureOf(t, w.stagingRig, w.staging); failure != "" || !w.open(t) {
				t.Fatalf("a landing that waits less than the limit ended: %q", failure)
			}
			w.stepAfter(t, time.Second)
			want := "no merge for 10 minutes: " + row.reason
			if failure := landingFailureOf(t, w.stagingRig, w.staging); !strings.HasPrefix(failure, want) || len(w.g.merges()) != 0 {
				t.Fatalf("at the limit the landing says %q, want %q with no merge: %v\n%s", failure, want, w.g.calls, w.logs.String())
			}
			if w.open(t) {
				t.Fatalf("the ended landing still holds the repository: %v", w.g.calls)
			}
			left, cooling := departures(t, w.stagingRig, w.staging), w.cooling(t)
			if row.member == 0 {
				if len(left) != 0 || !slices.Equal(cooling, []int{1, 2, 3}) {
					t.Fatalf("a wait for no member left %+v and cools %v, want no departure and all three", left, cooling)
				}
				return
			}
			if len(left) != 1 || left[row.member].reason != mergebot.LeftNotReady || !strings.HasPrefix(left[row.member].test, want) ||
				!slices.Equal(cooling, []int{row.member}) {
				t.Fatalf("a wait for #%d left %+v and cools %v, want that member alone", row.member, left, cooling)
			}
		})
	}
}

// The error of a failed step stays in the bot's log: the reason goes on the pull requests, where
// anyone can read it.
func TestALandingsEndShowsNoErrorOnThePullRequests(t *testing.T) {
	w := newWaitingLanding(t, 1)
	w.g.failPrepare = true
	w.step(t)
	w.answeredStepAfter(t, mergebot.LandingWaitLimit)
	const cause = "token was not minted"
	if w.open(t) || strings.Contains(w.g.text("head-1"), cause) || !strings.Contains(w.g.text("head-1"), "no merge for 10 minutes") {
		t.Fatalf("the pull request shows %q", w.g.text("head-1"))
	}
	if len(logLines(w.logs.String(), "a landing waits past its limit and ends", cause)) != 1 {
		t.Fatalf("the log does not name the error of the landing it ends:\n%s", w.logs.String())
	}
}

// While GitHub answers for no pull request at all, to end a landing would only lose its test: it
// stays open and warns once per limit. The first answer for another pull request ends it.
func TestALandingStaysOpenWhileGitHubAnswersForNoPullRequest(t *testing.T) {
	w := newWaitingLanding(t, 2)
	held := w.pull(2).GitHubReadiness
	w.pull(2).GitHubReadiness = nil
	w.step(t)
	warned := func() int {
		return len(logLines(w.logs.String(), "level=WARN", "a landing waits past its limit and stays open", "Dispatch holds no GitHub facts of #2"))
	}
	for i := range 3 {
		w.stepAfter(t, mergebot.LandingWaitLimit)
		w.stepAfter(t, time.Second)
		if !w.open(t) || landingFailureOf(t, w.stagingRig, w.staging) != "" || warned() != i+1 {
			t.Fatalf("after %d limits: open=%t, %d warnings, want %d", i+1, w.open(t), warned(), i+1)
		}
	}
	w.pull(2).GitHubReadiness = held
	w.landSteps(t, w.g, 2)
	if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) || !landed(t, w.stagingRig) {
		t.Fatalf("GitHub's answer did not let the landing go on: %v", got)
	}
}

// Each merge starts the limit again.
func TestALandingsLimitCountsFromItsLastMerge(t *testing.T) {
	w := newWaitingLanding(t, 3)
	rank := &w.pull(1).Rank
	rank.Known = false
	w.step(t)
	w.now = w.now.Add(mergebot.LandingWaitLimit - time.Second)
	rank.Known = true
	w.step(t)
	if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("setup: the first member did not land: %v", got)
	}
	w.answeredStepAfter(t, mergebot.LandingWaitLimit-time.Second)
	if !w.open(t) {
		t.Fatalf("a landing ended %v after its last merge: %q", mergebot.LandingWaitLimit-time.Second, landingFailureOf(t, w.stagingRig, w.staging))
	}
	w.stepAfter(t, time.Second)
	want := "no merge for 10 minutes: the merge window has not judged the default branch at " + w.g.main
	if failure := landingFailureOf(t, w.stagingRig, w.staging); failure != want || w.open(t) {
		t.Fatalf("at the limit after the merge the landing says %q, want %q", failure, want)
	}
}

// A member that closed while the landing waits leaves at once, not at the limit.
func TestALandingLeavesOutAMemberThatClosed(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.readiness.Snapshot.PullRequests = slices.DeleteFunc(w.readiness.Snapshot.PullRequests,
		func(p mergewindow.PullRequest) bool { return p.Number == 2 })
	w.step(t)
	if left := departures(t, w.stagingRig, w.staging); len(left) != 1 || left[2].reason != mergebot.LeftNotReady || w.open(t) {
		t.Fatalf("a closed member did not leave alone at once: %+v, open=%t, failure=%q", left, w.open(t), landingFailureOf(t, w.stagingRig, w.staging))
	}
}

// A failed landing whose failure cannot be posted on a head holds the repository no longer than the
// limit, counted from its failure.
func TestAFailedLandingEndsWhereItsFailureCannotBePosted(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.g.failPostFor["failure"] = true
	w.readiness.Snapshot.PullRequests = w.readiness.Snapshot.PullRequests[:1]
	w.step(t)
	failure := landingFailureOf(t, w.stagingRig, w.staging)
	if failure == "" || !w.open(t) {
		t.Fatalf("setup: the landing did not fail and stay open: %q", failure)
	}
	w.answeredStepAfter(t, mergebot.LandingWaitLimit-time.Second)
	if !w.open(t) {
		t.Fatal("the failed landing ended before the limit")
	}
	w.stepAfter(t, time.Second)
	if w.open(t) || landingFailureOf(t, w.stagingRig, w.staging) != failure {
		t.Fatalf("the failed landing is still open or lost its reason: %q", landingFailureOf(t, w.stagingRig, w.staging))
	}
}

// In land mode the bot starts no staging while it could not land it: while the rules refuse it, or
// while its start sweep is not done. It warns once per limit.
func TestMergeBotStartsNoStagingThatItCouldNotLand(t *testing.T) {
	for name, hold := range map[string]struct {
		set   func(*stagingRig, *landingGitHub, bool)
		words string
	}{
		"rules": {func(r *stagingRig, _ *landingGitHub, on bool) { r.readiness.Snapshot.Rules.MergeQueue = on }, "the rules of the default branch do not let"},
		"sweep": {func(_ *stagingRig, g *landingGitHub, on bool) { g.listFail = on }, "the merge bot has not taken back every success"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			useBuildTesterForLanding(t, r)
			now := time.Now().UTC()
			r.b.Now = func() time.Time { return now }
			hold.set(r, g, true)
			for range 3 {
				r.step(t)
				now = now.Add(mergebot.LandingWaitLimit)
			}
			if all := r.all(t); len(all) != 0 {
				t.Fatalf("the bot started %d stagings that it could not land", len(all))
			}
			if got := len(logLines(r.logs.String(), "level=WARN", "it starts no staging that it could not land", hold.words)); got != 2 {
				t.Fatalf("over two limits the bot warned %d times:\n%s", got, r.logs.String())
			}
			hold.set(r, g, false)
			r.step(t)
			if all := r.all(t); len(all) != 1 {
				t.Fatalf("control: once it can land, the bot started %d stagings, want 1:\n%s", len(all), r.logs.String())
			}
		})
	}
}

// A mode that lets the bot do nothing leaves a passed landing open, and the bot says so once per limit.
func TestMergeBotWarnsOfALandingThatItsModeLeavesOpen(t *testing.T) {
	w := newWaitingLanding(t, 1)
	warned := func() int {
		return len(logLines(w.logs.String(), "level=WARN", "a landing stays open while the mode", w.staging.String()))
	}
	mergebot.WarnInactiveLandingsForTest(t.Context(), w.b)
	if warned() != 0 {
		t.Fatal("control: in land mode the bot warned")
	}
	for i, mode := range []string{mergebot.ModeOff, mergebot.ModePrint} {
		w.b.Modes[stagingRepo] = mode
		w.now = w.now.Add(mergebot.LandingWaitLimit)
		mergebot.WarnInactiveLandingsForTest(t.Context(), w.b)
		mergebot.WarnInactiveLandingsForTest(t.Context(), w.b)
		if warned() != i+1 {
			t.Fatalf("in mode %s the bot warned %d times in all, want %d", mode, warned(), i+1)
		}
	}
}
