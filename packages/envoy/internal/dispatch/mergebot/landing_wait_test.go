package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testwait"
)

type waitingLanding struct {
	*stagingRig
	g       *landingGitHub
	staging uuid.UUID
	now     time.Time
}

type timedLandingStore struct {
	landingStore
	elapsed  func() time.Duration
	intents  map[int64]time.Duration
	refusals map[int64]time.Duration
}

func (s timedLandingStore) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	staging, now, ok, err := s.landingStore.InFlightStaging(ctx, repo)
	return staging, now.Add(s.elapsed()), ok, err
}

func (s timedLandingStore) IntendMerge(ctx context.Context, repo string, staging uuid.UUID, unit []mergebot.Member, main string) (int64, error) {
	id, err := s.landingStore.IntendMerge(ctx, repo, staging, unit, main)
	if _, found := s.intents[id]; err == nil && !found {
		s.intents[id] = s.elapsed()
	}
	return id, err
}

func (s timedLandingStore) RefuseMerge(ctx context.Context, id int64, kind, reason string) error {
	err := s.landingStore.RefuseMerge(ctx, id, kind, reason)
	if _, found := s.refusals[id]; err == nil && !found {
		s.refusals[id] = s.elapsed()
	}
	return err
}

func (s timedLandingStore) Merges(ctx context.Context, repo string, staging uuid.UUID) ([]mergebot.MergeAction, error) {
	merges, err := s.landingStore.Merges(ctx, repo, staging)
	for i, action := range merges {
		merges[i].IntendedAt = action.IntendedAt.Add(s.intents[action.ID])
		merges[i].RefusedAt = action.RefusedAt.Add(s.refusals[action.ID])
	}
	return merges, err
}

func setLandingDBClock(r *stagingRig, elapsed func() time.Duration) {
	timed, ok := r.b.Stagings.(timedLandingStore)
	if !ok {
		timed = timedLandingStore{
			landingStore: r.b.Stagings.(landingStore),
			intents:      map[int64]time.Duration{},
			refusals:     map[int64]time.Duration{},
		}
	}
	timed.elapsed = elapsed
	r.b.Stagings = timed
}

func newWaitingLanding(t *testing.T, size int, layers ...int) *waitingLanding {
	t.Helper()
	r, g := newLandingRigWithSize(t, size, layers...)
	return waitingLandingOn(t, r, g)
}

func waitingLandingOn(t *testing.T, r *stagingRig, g *landingGitHub) *waitingLanding {
	t.Helper()
	w := &waitingLanding{stagingRig: r, g: g, now: time.Now().UTC()}
	w.staging = w.first(t).ID
	w.b.Now = func() time.Time { return w.now }
	start := w.now
	setLandingDBClock(r, func() time.Duration { return w.now.Sub(start) })
	return w
}

func (w *waitingLanding) pull(number int) *mergewindow.PullRequest {
	pulls := w.readiness.Snapshot.PullRequests
	return &pulls[slices.IndexFunc(pulls, func(p mergewindow.PullRequest) bool { return p.Number == number })]
}

func (w *waitingLanding) stepAfter(t *testing.T, d time.Duration) {
	t.Helper()
	w.now = w.now.Add(d)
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

func (w *waitingLanding) nextGroup(t *testing.T, numbers ...int) {
	t.Helper()
	w.group.Members = slices.DeleteFunc(slices.Clone(w.first(t).Members), func(m mergebot.Member) bool { return !slices.Contains(numbers, m.Number) })
	w.recordGroup(t)
}

func (w *waitingLanding) warnings(reason string) int {
	return len(logLines(w.logs.String(), "level=WARN", "landing stands still", reason))
}

func (w *waitingLanding) requireOpen(t *testing.T, when string) {
	t.Helper()
	failure, left := landingFailureOf(t, w.stagingRig, w.staging), departures(t, w.stagingRig, w.staging)
	if failure != "" || len(left) != 0 || !w.open(t) {
		t.Fatalf("%s the landing ended: failure=%q left=%+v calls=%v\n%s", when, failure, left, w.g.calls, w.logs.String())
	}
}

func (w *waitingLanding) requireLeft(t *testing.T, number int, want string) {
	t.Helper()
	left := departures(t, w.stagingRig, w.staging)
	if len(left) != 1 || left[number].reason != mergebot.LeftNotReady || !strings.HasPrefix(left[number].test, want) {
		t.Fatalf("left %+v; want #%d alone, not ready for %q\ncalls=%v\n%s", left, number, want, w.g.calls, w.logs.String())
	}
	var others []int
	for _, m := range w.first(t).Members {
		if m.Number != number {
			others = append(others, m.Number)
		}
	}
	for range others {
		if !landed(t, w.stagingRig) {
			w.landSteps(t, w.g, 1)
		}
	}
	if failure := landingFailureOf(t, w.stagingRig, w.staging); !landed(t, w.stagingRig) || failure != "" || !slices.Equal(w.g.applied, others) || len(w.all(t)) != 1 {
		t.Fatalf("after #%d left, %v merged and %d stagings stand, failure %q; want %v merged from the one staging\ncalls=%v\n%s", number, w.g.applied, len(w.all(t)), failure, others, w.g.calls, w.logs.String())
	}
}

// TestAMemberThatALandingWaitsForLeavesAlone checks that the next group can go on
// without a waiting member before it leaves, including where GitHub answers for a peer.
func TestAMemberThatALandingWaitsForLeavesAlone(t *testing.T) {
	for _, row := range []struct {
		name   string
		hold   func(*waitingLanding)
		reason string
		member int

		unanswered bool
	}{
		{"the rules do not let the bot land", func(w *waitingLanding) {
			w.readiness.Snapshot.Rules.MergeQueue = true
		}, "the rules of the default branch do not let the merge bot land", 0, false},
		{"the start sweep cannot read the pull requests", func(w *waitingLanding) {
			w.g.listFail = true
		}, "the merge bot has not taken back every success", 0, false},
		{"the window did not judge what it reads now", func(w *waitingLanding) {
			w.readiness.Evaluation.InputFingerprint = "an earlier input"
		}, "the facts of the repository changed again after each judgment", 0, false},
		{"a later member has no GitHub facts", func(w *waitingLanding) {
			w.pull(2).GitHubReadiness = nil
		}, "Dispatch holds no GitHub facts of #2", 2, true},
		{"a later member's rank is not read", func(w *waitingLanding) {
			w.pull(2).Rank.Known = false
		}, "the delivery rank of #2 is not read", 2, false},
		{"a later member's issue is missing", func(w *waitingLanding) {
			w.pull(2).ClaimIssueMissing = true
		}, "Dispatch does not hold the issue that #2 claims", 2, false},
		{"the window still reads a member's conflicts", func(w *waitingLanding) {
			w.journalWindow()
			w.readiness.Evaluation.Admissions = slices.DeleteFunc(w.readiness.Evaluation.Admissions,
				func(a mergewindow.Admission) bool { return a.Number == 2 })
			w.readiness.Evaluation.Heads = []mergewindow.HeadVerdict{{Head: "head-2", PullRequests: []mergewindow.PullRequestVerdict{
				{Number: 2, Kind: mergewindow.NotJudged, ConflictReadPending: true}}}}
		}, "the merge window still reads whether #2 conflicts", 2, true},
		{"the window has no verdict of a member", func(w *waitingLanding) {
			w.noVerdict(2)
		}, "the merge window has no verdict of #2 at its tested head, since it has not read the revisions of the CI records", 2, false},
		{"GitHub does not answer for a member", func(w *waitingLanding) {
			delete(w.g.pulls, 1)
		}, "GitHub does not answer the merge bot's read of #1", 1, true},
		{"a step fails each time", func(w *waitingLanding) {
			w.g.failPrepare = true
		}, "a step of the landing fails each time", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			row.hold(w)
			others := slices.DeleteFunc([]int{1, 2, 3}, func(number int) bool { return number == row.member })
			if row.unanswered {
				w.nextGroup(t, others...)
			}
			w.step(t)
			w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
			if w.warnings("") != 0 {
				t.Fatalf("the bot warned before the limit:\n%s", w.logs.String())
			}
			w.stepAfter(t, time.Second)
			if row.unanswered {
				w.requireLeft(t, row.member, "no merge for 10 minutes: "+row.reason)
				return
			}
			w.stepAfter(t, mergebot.LandingWaitLimit)
			w.requireOpen(t, "after two limits, with every member in the next group,")
			if got := w.warnings(row.reason); got != 2 || len(w.g.merges()) != 0 {
				t.Fatalf("over two limits the bot warned %d times of %q and called %v, want 2 warnings and no merge:\n%s", got, row.reason, w.g.merges(), w.logs.String())
			}
			if row.member == 0 {
				return
			}
			w.nextGroup(t, others...)
			w.step(t)
			w.requireLeft(t, row.member, "no merge for 10 minutes: "+row.reason)
		})
	}
}

// A staging of one member that waits for something other than a GitHub fact leaves at the limit
// where the next group goes on without it: no other member can answer GitHub for it, and none
// needs to.
func TestALoneMemberLeavesAtTheLimitWhereTheNextGroupGoesWithoutIt(t *testing.T) {
	w := newWaitingLanding(t, 1)
	w.pull(1).Rank.Known = false
	w.step(t)
	w.group.Members = []mergebot.Member{{Number: 9, Head: "head-9"}}
	w.recordGroup(t)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "a second before the limit, with the next group going on without #1,")
	w.stepAfter(t, time.Second)
	const want = "no merge for 10 minutes: the delivery rank of #1 is not read"
	if left := departures(t, w.stagingRig, w.staging); len(left) != 1 || left[1].reason != mergebot.LeftNotReady || !strings.HasPrefix(left[1].test, want) || w.open(t) {
		t.Fatalf("at the limit left %+v, open=%t; want #1 gone, not ready for %q\ncalls=%v\n%s", left, w.open(t), want, w.g.calls, w.logs.String())
	}
	if merges := w.g.merges(); len(merges) != 0 {
		t.Fatalf("the landing called %v, want no merge", merges)
	}
}

func (w *waitingLanding) noVerdict(numbers ...int) {
	e := &w.readiness.Evaluation
	e.Admissions = slices.Clone(e.Admissions)
	for i := range e.Admissions {
		if slices.Contains(numbers, e.Admissions[i].Number) {
			e.Admissions[i].Kind = mergewindow.NotJudged
		}
	}
	for _, number := range numbers {
		e.Heads = append(e.Heads, mergewindow.HeadVerdict{Head: w.pull(number).Head, PullRequests: []mergewindow.PullRequestVerdict{
			{Number: number, Kind: mergewindow.NotJudged, Unread: []string{"the revisions of the CI records"}}}})
	}
}

// One pass of the window that could not read a fact of the whole repository has a verdict of no
// member. That is no verdict against one: the landing waits for the next pass, and nobody leaves.
func TestAPassOfTheWindowThatJudgesNobodyTakesNobodyOut(t *testing.T) {
	w := newWaitingLanding(t, 3)
	judged := w.readiness.Evaluation
	w.noVerdict(1, 2, 3)
	w.step(t)
	w.requireMerges(t, "with no verdict")
	w.requireOpen(t, "with no verdict")
	w.readiness.Evaluation = judged
	w.landSteps(t, w.g, 3)
	w.requireMerges(t, "after the next pass", "merge #1 head-1", "merge #2 head-2", "merge #3 head-3")
	if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
		t.Fatalf("the landing did not end from its one staging:\n%s", w.logs.String())
	}
}

// The results of a member's issue are a fact as each other one is: while the bot cannot read them, the
// landing waits, and then it goes on from its staging.
func TestALandingWaitsForIssueResultsThatItCannotRead(t *testing.T) {
	for _, row := range []struct {
		name, reason string
		err          error
	}{
		{"the read fails", "member #2 issue facts are unreadable", errors.New("the store closed the connection")},
		{"the results are not read", "member #2 is not ready: " + string(mergebot.LeftOutFactNotRead) + ": " + mergebot.LeftOutFactIssueResults, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g, _ := newIssueLandingRig(t, 3)
			w := waitingLandingOn(t, r, g)
			accepted := w.b.Results
			w.b.Results = func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				if number == 2 {
					return mergebot.IssueResults{}, row.err
				}
				return accepted(ctx, issue, head, repo, base, number)
			}
			w.step(t)
			w.stepAfter(t, mergebot.LandingWaitLimit)
			w.requireOpen(t, "after the limit")
			if w.warnings(row.reason) != 1 || len(w.g.merges()) != 0 {
				t.Fatalf("the bot called %v, and its log does not say once that it waits for %q:\n%s", w.g.merges(), row.reason, w.logs.String())
			}
			if row.err != nil && w.warnings(row.err.Error()) != 1 {
				t.Fatalf("the log does not name the error of the read:\n%s", w.logs.String())
			}
			w.b.Results = accepted
			w.landSteps(t, w.g, 3)
			if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
				t.Fatalf("the landing did not go on from its staging: calls=%v\n%s", w.g.calls, w.logs.String())
			}
		})
	}
}

// Before the limit no group takes a member out: a fact that comes back after some seconds costs no
// test run. The same landing then merges from its staging.
func TestALandingGoesOnFromItsStagingOnceTheFactIsThere(t *testing.T) {
	w := newWaitingLanding(t, 2)
	rank := &w.pull(2).Rank
	rank.Known = false
	w.step(t)
	w.nextGroup(t, 1)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "before the limit")
	w.nextGroup(t, 1, 2)
	w.stepAfter(t, 3*mergebot.LandingWaitLimit)
	w.requireOpen(t, "long after the limit, with every member in the next group,")
	rank.Known = true
	w.landSteps(t, w.g, 2)
	if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) || !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
		t.Fatalf("the landing did not go on from its tested staging: merges=%v stagings=%d", got, len(w.all(t)))
	}
}

// The staging answer says what a landing waits for once the wait is a minute old, and no longer once
// the landing goes on.
func TestALandingShowsWhatItWaitsForAfterAMinute(t *testing.T) {
	w := newWaitingLanding(t, 2)
	since := w.now
	rank := &w.pull(2).Rank
	rank.Known = false
	w.step(t)
	w.stepAfter(t, time.Minute-time.Second)
	if wait := w.first(t).LandingWait; wait != nil {
		t.Fatalf("the wait shows before it is a minute old: %+v", wait)
	}
	w.stepAfter(t, time.Second)
	wait := w.first(t).LandingWait
	if wait == nil || wait.Reason != "the delivery rank of #2 is not read" || wait.Member != 2 || !wait.Since.Equal(since) {
		t.Fatalf("after a minute the staging shows %+v, want #2's rank since %s", wait, since)
	}
	mergebot.RestartForTest(w.b)
	rank.Known = true
	w.step(t)
	if wait := w.first(t).LandingWait; wait != nil || len(w.g.merges()) != 1 {
		t.Fatalf("the landing went on with %v and still shows %+v", w.g.merges(), wait)
	}
}

// A bot that restarts goes on with the wait that it stored, so restarts do not put off the warning.
func TestALandingsWaitGoesOnAcrossARestart(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.pull(2).Rank.Known = false
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit/2)
	mergebot.RestartForTest(w.b)
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit/2-time.Second)
	if got := w.warnings(""); got != 0 {
		t.Fatalf("the bot warned %d times before the limit:\n%s", got, w.logs.String())
	}
	w.stepAfter(t, time.Second)
	group := w.first(t).Group.String()
	if got := len(logLines(w.logs.String(), "level=WARN", "landing stands still", "repo="+stagingRepo, "group="+group, "member=2", "waited=10m0s", "the delivery rank of #2 is not read")); got != 1 {
		t.Fatalf("the bot warned %d times at the limit, want once:\n%s", got, w.logs.String())
	}
}

func stagingClaimAt(t *testing.T, w *waitingLanding) time.Time {
	t.Helper()
	var at time.Time
	if err := w.p.QueryRow(t.Context(), `select coalesce((select claimed_at from merge_bot_marks where repo=$1 and kind='staging'),'epoch'::timestamptz)`,
		stagingRepo).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func claimedStep(t *testing.T, w *waitingLanding) bool {
	t.Helper()
	before := stagingClaimAt(t, w)
	w.b.Step(t.Context())
	return !stagingClaimAt(t, w).Equal(before)
}

func anotherProcessClaims(t *testing.T, w *waitingLanding, shift time.Duration) {
	t.Helper()
	if _, err := w.p.Exec(t.Context(), `update merge_bot_staging_claims set claimed_at=now()+$1::bigint*interval '1 microsecond' where repo=$2`,
		shift.Microseconds(), stagingRepo); err != nil {
		t.Fatal(err)
	}
}

func landingInClaimedSteps(t *testing.T) *waitingLanding {
	t.Helper()
	w := newWaitingLanding(t, 3)
	w.b.Intervals = mergebot.Intervals{Staging: time.Microsecond, Landing: 2 * time.Microsecond}
	delete(w.g.pulls, 1)
	deliverStagingPass(t, w.stagingRig)
	if !claimedStep(t, w) || !w.open(t) {
		t.Fatalf("setup: the bot took no first step of the landing:\n%s", w.logs.String())
	}
	w.nextGroup(t, 2, 3)
	return w
}

// Two processes can take turns at the staging steps of one repository, as beside a deploy. What one of
// them keeps in memory of a landing's wait then misses what the other saw in its steps, such as GitHub's
// answer for a member. So after another process held the staging step, a process goes on from the wait
// that the staging stored, and a member leaves only after a silence of the whole limit that this
// process saw.
func TestAProcessGoesOnFromTheStoredWaitAfterAnotherProcessHeldTheStagingStep(t *testing.T) {
	w := landingInClaimedSteps(t)
	since := w.now
	w.now = w.now.Add(time.Minute)
	if !claimedStep(t, w) {
		t.Fatal("setup: the bot did not take its second staging step")
	}
	if wait := w.first(t).LandingWait; wait == nil || wait.Member != 1 || !wait.Since.Equal(since) {
		t.Fatalf("setup: after a minute the staging shows %+v, want #1's wait since %s", wait, since)
	}
	anotherProcessClaims(t, w, time.Hour)
	w.now = w.now.Add(time.Minute)
	if claimedStep(t, w) {
		t.Fatal("setup: the bot took the staging step that another process holds")
	}
	anotherProcessClaims(t, w, -time.Hour)
	w.now = since.Add(mergebot.LandingWaitLimit)
	if !claimedStep(t, w) {
		t.Fatal("setup: the bot did not take the staging step once the other claim was old")
	}
	w.requireOpen(t, "at the limit of a silence that another process's staging steps came in,")
	if wait := w.first(t).LandingWait; wait == nil || !wait.Since.Equal(since) {
		t.Fatalf("after another process held the staging step the staging shows %+v, want the stored wait since %s", wait, since)
	}
	w.now = w.now.Add(mergebot.LandingWaitLimit)
	if !claimedStep(t, w) {
		t.Fatal("setup: the bot did not take its staging step")
	}
	w.requireLeft(t, 1, "no merge for 10 minutes: GitHub does not answer the merge bot's read of #1")
}

// A staging step that the process's own claim still holds is no step of another process: the process
// keeps what it saw of the wait, and the member leaves at the limit.
func TestAProcessKeepsItsWaitWhileItsOwnClaimHoldsTheStagingStep(t *testing.T) {
	w := landingInClaimedSteps(t)
	since, short := w.now, w.b.Intervals
	w.b.Intervals = mergebot.Intervals{Staging: time.Hour, Landing: 2 * time.Hour}
	w.now = w.now.Add(time.Minute)
	if claimedStep(t, w) {
		t.Fatal("setup: the bot took the staging step within its own claim's interval")
	}
	w.b.Intervals = short
	w.now = since.Add(mergebot.LandingWaitLimit - time.Minute)
	if !claimedStep(t, w) {
		t.Fatal("setup: the bot did not take its staging step")
	}
	w.requireOpen(t, "before the limit")
	w.now = since.Add(mergebot.LandingWaitLimit)
	if !claimedStep(t, w) {
		t.Fatal("setup: the bot did not take its staging step at the limit")
	}
	w.requireLeft(t, 1, "no merge for 10 minutes: GitHub does not answer the merge bot's read of #1")
}

// Each member that left is told once, also where none is left to merge and the staging is discarded.
func TestALandingThatEveryMemberLeftOwesNoSecondNotice(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.pull(1).Draft = true
	w.g.refuse[2] = notMergeable
	holdNewStagings(w.stagingRig)
	w.step(t)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.step(t)
	w.step(t)
	left := departures(t, w.stagingRig, w.staging)
	if w.open(t) || len(left) != 2 || !left[1].told || !left[2].told {
		t.Fatalf("setup: open=%t left=%+v\n%s", w.open(t), left, w.logs.String())
	}
	if owed, err := w.s.UntoldLeft(t.Context(), stagingRepo, 10); err != nil || len(owed) != 0 {
		t.Fatalf("the ended staging owes %+v (%v), want nothing", owed, err)
	}
}

// The error of a failed read stays in the bot's log: a member's reason goes on its issue, and a
// project's reader can miss what the error names.
func TestAMemberThatLeavesShowsNoErrorOfAFailedRead(t *testing.T) {
	w := newWaitingLanding(t, 2)
	delete(w.g.pulls, 1)
	w.step(t)
	w.nextGroup(t, 2)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	const cause = "no pull request #1"
	w.requireLeft(t, 1, "no merge for 10 minutes: GitHub does not answer the merge bot's read of #1")
	if text := departures(t, w.stagingRig, w.staging)[1].test; strings.Contains(text, cause) {
		t.Fatalf("the departure shows the error: %q", text)
	}
	if len(logLines(w.logs.String(), "level=WARN", "landing stands still", "member=1", "#1 leaves: no merge for 10 minutes", cause)) != 1 {
		t.Fatalf("the log does not name the error of the read:\n%s", w.logs.String())
	}
}

// One limit is enough for each member that the landing waits for: they leave in one step, and the
// others merge in it. A member that the next group takes stays, and the bot warns of it at that limit.
// Each member that leaves draws the warning too, once, so the alert of the landing pages for it.
func TestALandingLeavesOutEachMemberThatItWaitsForAtOneLimit(t *testing.T) {
	reason := func(number int) string { return fmt.Sprintf("the delivery rank of #%d is not read", number) }
	for _, row := range []struct {
		name            string
		next, left      []int
		merges, warning int
	}{
		{"the next group goes without them", []int{1}, []int{2, 3, 4}, 1, 0},
		{"the next group takes one of them", []int{1, 3}, []int{2}, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 4)
			for number := 2; number <= 4; number++ {
				w.pull(number).Rank.Known = false
			}
			w.step(t)
			w.nextGroup(t, row.next...)
			w.stepAfter(t, mergebot.LandingWaitLimit)
			left := departures(t, w.stagingRig, w.staging)
			stays := w.warnings(reason(3)) - w.warnings("#3 leaves")
			if got := slices.Sorted(maps.Keys(left)); !slices.Equal(got, row.left) || len(w.g.merges()) != row.merges || stays != row.warning {
				t.Fatalf("at the limit %v left, with %v merged and %d warnings for #3 to stay; want %v, %d and %d\n%s", got, w.g.merges(), stays, row.left, row.merges, row.warning, w.logs.String())
			}
			for number, d := range left {
				if want := "no merge for 10 minutes: " + reason(number); d.reason != mergebot.LeftNotReady || d.test != want {
					t.Errorf("#%d left as %q for %q, want not ready for %q", number, d.reason, d.test, want)
				}
				if got := w.warnings(fmt.Sprintf("#%d leaves: %s", number, d.test)); got != 1 {
					t.Errorf("#%d left with %d warnings that the landing stands still, want 1", number, got)
				}
			}
		})
	}
}

func TestALandingGivesANewlyWaitingMemberItsOwnLimit(t *testing.T) {
	w := newWaitingLanding(t, 3)
	const reason = "no merge for 10 minutes: git has not merged the tested head of #1 into main"
	w.pull(2).Rank.Known = false
	w.nextGroup(t, 3)
	w.step(t)
	w.builder.changeFails = 1
	w.stepAfter(t, mergebot.LandingWaitLimit)

	requireOnlyRankDeparture := func(when string) {
		t.Helper()
		left := departures(t, w.stagingRig, w.staging)
		if len(left) != 1 || left[2].reason != mergebot.LeftNotReady || !w.open(t) || len(w.g.merges()) != 0 {
			t.Fatalf("%s departures=%+v, calls=%v; want only #2 to leave while #1 waits for git:\n%s", when, left, w.g.merges(), w.logs.String())
		}
	}
	requireOnlyRankDeparture("when #1 first waits")
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	requireOnlyRankDeparture("one second before #1's limit")
	w.stepAfter(t, time.Second)
	left := departures(t, w.stagingRig, w.staging)
	if len(left) != 2 || left[1].reason != mergebot.LeftNotReady || left[1].test != reason || left[2].reason != mergebot.LeftNotReady {
		t.Fatalf("at #1's limit departures=%+v, want #1 to leave after #2 for %q:\n%s", left, reason, w.logs.String())
	}
	if !landed(t, w.stagingRig) {
		w.landSteps(t, w.g, 1)
	}
	w.requireMerges(t, "after both departures", "merge #3 head-3")
	if !landed(t, w.stagingRig) || len(w.all(t)) != 1 {
		t.Fatalf("the landing did not end from its original staging:\n%s", w.logs.String())
	}
}

func TestALandingRestartsTheWaitOfAMemberThatBecameReady(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.pull(2).Rank.Known = false
	w.pull(3).Rank.Known = false
	w.nextGroup(t, 1, 3)
	w.step(t)
	w.pull(2).Rank.Known = true
	w.stepAfter(t, mergebot.LandingWaitLimit/2)
	w.pull(2).Rank.Known = false
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit/2)
	w.requireOpen(t, "at the first limit, after #2's rank was read")
	w.stepAfter(t, mergebot.LandingWaitLimit/2-time.Second)
	w.requireOpen(t, "one second before #2's new limit")
	w.stepAfter(t, time.Second)
	left := departures(t, w.stagingRig, w.staging)
	if len(left) != 1 || left[2].reason != mergebot.LeftNotReady || !w.open(t) {
		t.Fatalf("at #2's new limit departures=%+v, want #2 alone:\n%s", left, w.logs.String())
	}
}

// While GitHub answers for no member, none leaves: the fault is not one member's.
func TestALandingWaitsForEachMemberWhileGitHubAnswersNone(t *testing.T) {
	w := newWaitingLanding(t, 3)
	pulls := maps.Clone(w.g.pulls)
	clear(w.g.pulls)
	w.nextGroup(t, 2, 3)
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.requireOpen(t, "while GitHub answers for nobody")
	if got := w.warnings("GitHub does not answer the merge bot's read of #1"); got != 1 {
		t.Fatalf("the bot warned %d times, want once:\n%s", got, w.logs.String())
	}
	maps.Copy(w.g.pulls, pulls)
	w.landSteps(t, w.g, 3)
	if !landed(t, w.stagingRig) || len(w.g.merges()) != 3 {
		t.Fatalf("the landing did not go on once GitHub answered: %v\n%s", w.g.merges(), w.logs.String())
	}
}

func TestALandingKeepsItsMembersDuringAGitHubOutageEvenWithANextGroup(t *testing.T) {
	w := newWaitingLanding(t, 3)
	clear(w.g.pulls)
	w.step(t)
	w.nextGroup(t, 2, 3)
	w.stepAfter(t, 10*time.Minute)
	w.requireOpen(t, "when the next group omits #1 but GitHub answers nobody")
	if got := w.warnings("GitHub does not answer the merge bot's read of #1"); got != 1 {
		t.Fatalf("warned %d times, want one warning", got)
	}
}

// A fact that Dispatch stores comes from the window's reads, so the window's next group says whether
// the bot can go on without the member: while that group takes it, the landing keeps it.
func TestALandingKeepsAMemberWithoutStoredFactsWhileTheNextGroupTakesIt(t *testing.T) {
	w := newWaitingLanding(t, 3)
	const reason = "Dispatch holds no GitHub facts of #1"
	w.pull(1).GitHubReadiness = nil
	w.nextGroup(t, 1, 2)
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.requireOpen(t, "at the limit when the next group still takes #1")
	if got := w.warnings(reason); got != 1 || len(w.g.merges()) != 0 {
		t.Fatalf("at the limit the bot warned %d times and called %v, want one warning and no merge:\n%s", got, w.g.merges(), w.logs.String())
	}
	w.nextGroup(t, 2, 3)
	w.step(t)
	w.requireLeft(t, 1, "no merge for 10 minutes: "+reason)
}

func TestALandingKeepsGitHubSilenceAcrossARepositoryWait(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.pull(1).GitHubReadiness = nil
	w.nextGroup(t, 2, 3)
	w.step(t)

	w.readiness.Snapshot.Rules.MergeQueue = true
	w.stepAfter(t, mergebot.LandingWaitLimit/2)
	if wait := w.first(t).LandingWait; wait == nil || wait.Member != 0 || !strings.Contains(wait.Reason, "the rules of the default branch") {
		t.Fatalf("at halfway the landing shows %+v, want a repository wait on the default branch rules", wait)
	}
	w.readiness.Snapshot.Rules.MergeQueue = false
	w.stepAfter(t, mergebot.LandingWaitLimit/2-time.Second)
	w.requireOpen(t, "one second before the GitHub wait limit")
	w.stepAfter(t, time.Second)
	w.requireLeft(t, 1, "no merge for 10 minutes: Dispatch holds no GitHub facts of #1")
}

func TestALandingTimesOutASilentLayerAndItsUpperLayers(t *testing.T) {
	w := newWaitingLanding(t, 3, 1, 2)
	delete(w.g.pulls, 1)
	w.nextGroup(t, 3)
	w.step(t)
	w.stepAfter(t, 10*time.Minute)
	left := departures(t, w.stagingRig, w.staging)
	if len(left) != 2 || left[1].reason != mergebot.LeftNotReady || left[2].reason != mergebot.LeftLayerBelow {
		t.Fatalf("departures = %+v, want #1 to time out and #2 to leave with it", left)
	}
	if !landed(t, w.stagingRig) || !slices.Equal(w.g.applied, []int{3}) || len(w.all(t)) != 1 {
		t.Fatalf("#3 did not land on its original staging: merged %v", w.g.applied)
	}
}

func TestALandingsLastMemberTimesOutWhenAFormerMemberAnswers(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.step(t)
	w.pull(2).GitHubReadiness = nil
	w.readiness.Snapshot.PullRequests = slices.DeleteFunc(w.readiness.Snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })
	w.landSteps(t, w.g, 1)
	w.group.BaseSHA, w.group.Members = w.g.main, []mergebot.Member{{Number: 3, Head: "head-3"}}
	w.recordGroup(t)
	w.stepAfter(t, 10*time.Minute)
	left := departures(t, w.stagingRig, w.staging)
	if !landed(t, w.stagingRig) || len(left) != 1 || left[2].reason != mergebot.LeftNotReady || !slices.Equal(w.g.applied, []int{1}) {
		t.Fatalf("after #1 merged, last member did not time out: departures=%+v merges=%v\n%s", left, w.g.applied, w.logs.String())
	}
}

type lostMergeWithUnreadPull struct{ *landingGitHub }

func (g lostMergeWithUnreadPull) SquashMerge(ctx context.Context, repo string, number int, head, message string, workflows bool) (string, error) {
	g.fail[number] = true
	_, err := g.landingGitHub.SquashMerge(ctx, repo, number, head, message, workflows)
	delete(g.pulls, number)
	return "", err
}

func TestALandingRecordsTheMemberOfAJoinedWait(t *testing.T) {
	w := newWaitingLanding(t, 1)
	w.g.failPrepare = true
	w.step(t)
	w.g.failPrepare = false
	w.b.Writes = lostMergeWithUnreadPull{w.g}
	w.stepAfter(t, time.Minute)
	wait := w.first(t).LandingWait
	if wait == nil || wait.Member != 1 || !strings.Contains(wait.Reason, "GitHub gave no answer to the merge call of #1") {
		t.Fatalf("joined wait = %+v, want no merge answer for member #1", wait)
	}
}

func TestALandingDoesNotUsePodClockSkewToRetryAnUnansweredCall(t *testing.T) {
	w := newWaitingLanding(t, 1)
	w.g.fail[1] = true
	w.step(t)
	w.requireMerges(t, "after the first call", "merge #1 head-1")
	mergebot.RestartForTest(w.b)
	w.b.Now = func() time.Time { return w.now.Add(91 * time.Second) }
	w.step(t)
	w.requireMerges(t, "immediately after restart with the pod clock ahead", "merge #1 head-1")
}

func TestALandingDoesNotUsePodClockSkewToRetryARefusedCall(t *testing.T) {
	w := newWaitingLanding(t, 1)
	w.g.refuse[1] = notMergeable
	w.step(t)
	w.requireMerges(t, "after the first call", "merge #1 head-1")
	mergebot.RestartForTest(w.b)
	w.b.Now = func() time.Time { return w.now.Add(91 * time.Second) }
	w.step(t)
	w.requireMerges(t, "immediately after restart with the pod clock ahead", "merge #1 head-1")
}

// GitHub can answer each read of a pull request and still not give one fact of it. A member that lacks a fact
// which GitHub gives for another member leaves at the limit. While GitHub gives that fact for no member,
// nobody leaves.
func TestAMemberLeavesForAFactThatGitHubGivesForAnotherAlone(t *testing.T) {
	for _, row := range []struct {
		name, reason string
		hold         func(*waitingLanding, ...int)
	}{
		{"the review decision", "member #1 is not ready: " + string(mergebot.LeftOutFactNotRead) + ": " + mergebot.LeftOutFactReviews, func(w *waitingLanding, numbers ...int) {
			for _, number := range numbers {
				o := *w.pull(number).GitHubReadiness
				o.Review = ""
				w.pull(number).GitHubReadiness = &o
			}
		}},
		{"every fact", "Dispatch holds no GitHub facts of #1", func(w *waitingLanding, numbers ...int) {
			for _, number := range numbers {
				w.pull(number).GitHubReadiness = nil
			}
		}},
		{"the changed files", "GitHub does not answer the merge bot's read of #1", func(w *waitingLanding, numbers ...int) {
			w.b.StagingGitHub = changeHook{landingGitHub: w.g, onChanges: func(number int) error {
				if slices.Contains(numbers, number) {
					return errors.New("GitHub answered 502")
				}
				return nil
			}}
		}},
	} {
		t.Run(row.name+" of one", func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			row.hold(w, 1)
			w.nextGroup(t, 2, 3)
			w.step(t)
			w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
			w.requireOpen(t, "before the limit")
			w.stepAfter(t, time.Second)
			w.requireLeft(t, 1, "no merge for 10 minutes: "+row.reason)
		})
		t.Run(row.name+" of all", func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			kept := slices.Clone(w.readiness.Snapshot.PullRequests)
			row.hold(w, 1, 2, 3)
			w.nextGroup(t, 2, 3)
			w.step(t)
			for range 3 {
				w.stepAfter(t, mergebot.LandingWaitLimit)
			}
			w.requireOpen(t, "while GitHub gives the fact for nobody")
			if got := w.warnings(row.reason); got != 3 || len(w.g.merges()) != 0 {
				t.Fatalf("over three limits the bot warned %d times of %q and called %v, want 3 warnings and no merge:\n%s", got, row.reason, w.g.merges(), w.logs.String())
			}
			w.readiness.Snapshot.PullRequests, w.b.StagingGitHub = kept, w.g
			w.landSteps(t, w.g, 3)
			if !landed(t, w.stagingRig) || len(w.g.applied) != 3 {
				t.Fatalf("the landing did not go on once GitHub gave the fact: %v\n%s", w.g.calls, w.logs.String())
			}
		})
	}
}

// GitHub must not have answered for a member for the whole limit. One failed read after a long wait for
// something else takes nobody out.
func TestOneUnansweredReadAfterALongWaitTakesNobodyOut(t *testing.T) {
	for name, hold := range map[string]func(*waitingLanding, bool){
		"for the rules":             func(w *waitingLanding, on bool) { w.readiness.Snapshot.Rules.MergeQueue = on },
		"for a fact of that member": func(w *waitingLanding, on bool) { w.pull(1).Rank.Known = !on },
		"for another fact that GitHub gives for nobody": func(w *waitingLanding, on bool) {
			for _, number := range []int{1, 2, 3} {
				o := *w.pull(number).GitHubReadiness
				o.Review = "APPROVED"
				if on {
					o.Review = ""
				}
				w.pull(number).GitHubReadiness = &o
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			hold(w, true)
			w.step(t)
			w.stepAfter(t, mergebot.LandingWaitLimit+time.Minute)
			w.requireOpen(t, "after the earlier wait")
			hold(w, false)
			w.nextGroup(t, 2, 3)
			pull := w.g.pulls[1]
			delete(w.g.pulls, 1)
			w.stepAfter(t, time.Second)
			w.requireOpen(t, "after one failed read")
			w.g.pulls[1] = pull
			w.landSteps(t, w.g, 3)
			if !landed(t, w.stagingRig) || len(w.g.applied) != 3 {
				t.Fatalf("the landing did not go on: %v\n%s", w.g.calls, w.logs.String())
			}
		})
	}
}

// While a landing is open the bot takes its steps sooner than it does for a test run, since each merge
// waits for one. Once the landing ended, the longer pause holds again. The test moves the bot's own
// claim back by the pause, and the bot's memory of that claim with it, so the claim stays the bot's.
func TestTheBotStepsALandingSoonerThanATestRun(t *testing.T) {
	w := newWaitingLanding(t, 1)
	w.pull(1).Rank.Known = false
	holdNewStagings(w.stagingRig)
	deliverStagingPass(t, w.stagingRig)
	stepsAfter := func(pause time.Duration) bool {
		t.Helper()
		tag, err := w.p.Exec(t.Context(), `update merge_bot_staging_claims set claimed_at=now()-$1::bigint*interval '1 microsecond' where repo=$2`,
			pause.Microseconds(), stagingRepo)
		if err != nil {
			t.Fatal(err)
		}
		if tag.RowsAffected() == 1 {
			mergebot.StagingClaimForTest(w.b, stagingRepo, stagingClaimAt(t, w))
		}
		w.b.Step(t.Context())
		var claimed bool
		if err := w.p.QueryRow(t.Context(), `select claimed_at > now()-interval '5 seconds' from merge_bot_staging_claims where repo=$1`, stagingRepo).Scan(&claimed); err != nil {
			t.Fatal(err)
		}
		return claimed
	}
	if !stepsAfter(mergebot.StagingInterval) || !w.open(t) {
		t.Fatalf("setup: the bot took no first step of the landing:\n%s", w.logs.String())
	}
	if stepsAfter(mergebot.LandingInterval/2-6*time.Second) || !stepsAfter(mergebot.LandingInterval/2) {
		t.Fatal("while the landing is open the bot does not step at half its landing interval")
	}
	w.pull(1).Rank.Known = true
	w.landSteps(t, w.g, 2)
	if !landed(t, w.stagingRig) {
		t.Fatalf("setup: the landing did not end:\n%s", w.logs.String())
	}
	if stepsAfter(mergebot.LandingInterval / 2) {
		t.Fatal("the bot keeps the pace of a landing after it ended")
	}
}

// Between two wakes the bot's loop ticks at the landing interval while a landing is open.
func TestTheBotsLoopTicksForAnOpenLanding(t *testing.T) {
	w := newWaitingLanding(t, 1)
	w.pull(1).Rank.Known = false
	holdNewStagings(w.stagingRig)
	w.b.Intervals = mergebot.Intervals{Step: time.Hour, Staging: time.Microsecond, Landing: 10 * time.Millisecond}
	var passes atomic.Int32
	lease := w.b.WindowLease
	w.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
		passes.Add(1)
		return lease(ctx, fn)
	}
	deliverStagingPass(t, w.stagingRig)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		w.b.Run(ctx)
	}()
	testwait.Until(t, "five steps of the landing after one wake", func() (int32, bool) {
		n := passes.Load()
		return n, n >= 10
	})
	cancel()
	<-stopped
}

// The start sweep takes the window's lease, which a pass of the window holds while its judgment wakes
// the bot. Where the sweep found the lease held, the bot tries again at the landing's pace, so the
// first staging in land mode waits neither a staging interval nor a step interval for a try that no
// pass holds up. A sweep that took the lease and could not read GitHub keeps both intervals: the bot
// asks a GitHub that does not answer no more often.
func TestTheBotTriesItsStartSweepAgainSoonAfterTheWindowHeldItsLease(t *testing.T) {
	for name, tc := range map[string]struct {
		held     int32
		listFail bool
	}{
		"lease free":        {},
		"lease held once":   {held: 1},
		"lease held thrice": {held: 3},
		"list not read":     {listFail: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			g.listFail = tc.listFail
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			useBuildTesterForLanding(t, r)
			landing := 10 * time.Millisecond
			r.b.Intervals = mergebot.Intervals{Step: time.Hour, Staging: time.Hour, Landing: landing}
			r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: len(r.group.Members)}
			var held, passes atomic.Int32
			held.Store(tc.held)
			lease := r.b.WindowLease
			r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
				if held.Add(-1) >= 0 {
					return false, nil
				}
				passes.Add(1)
				return lease(ctx, fn)
			}
			r.evaluate(t, r.b)
			deliverStagingPass(t, r)
			ctx, cancel := context.WithCancel(t.Context())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				r.b.Run(ctx)
			}()
			stop := sync.OnceFunc(func() {
				cancel()
				<-stopped
			})
			defer stop()
			if tc.listFail {
				testwait.Until(t, "the start sweep's first pass under the lease", func() (int32, bool) {
					n := passes.Load()
					return n, n >= 1
				})
				time.Sleep(30 * landing)
				n, all := passes.Load(), r.all(t)
				stop()
				if n != 1 || len(all) != 0 {
					t.Fatalf("after a sweep that could not read GitHub the bot took the lease %d times and started %d stagings, want once and none:\n%s", n, len(all), r.logs.String())
				}
				return
			}
			testwait.Until(t, "the first staging after the window let go of its lease", func() (int, bool) {
				n := len(r.all(t))
				return n, n == 1
			})
			stop()
			if n := passes.Load(); n != 1 || held.Load() >= 0 {
				t.Fatalf("the sweep took the lease %d times, with %d misses left; want once, after every miss:\n%s", n, held.Load()+1, r.logs.String())
			}
		})
	}
}

// Each member that GitHub did not answer for over the whole limit leaves in one step. One whose reads
// began to fail later stays until its own limit.
func TestEachMemberThatGitHubDidNotAnswerForLeavesInOneStep(t *testing.T) {
	w := newWaitingLanding(t, 4)
	delete(w.g.pulls, 1)
	delete(w.g.pulls, 2)
	w.nextGroup(t, 4)
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "before the limit")
	later := w.g.pulls[3]
	delete(w.g.pulls, 3)
	w.stepAfter(t, time.Second)
	if left := departures(t, w.stagingRig, w.staging); len(left) != 2 || left[1].reason != mergebot.LeftNotReady || left[2].reason != mergebot.LeftNotReady {
		t.Fatalf("at the limit %+v left, want #1 and #2\n%s", left, w.logs.String())
	}
	w.g.pulls[3] = later
	w.landSteps(t, w.g, 2)
	if !landed(t, w.stagingRig) || !slices.Equal(w.g.applied, []int{3, 4}) {
		t.Fatalf("the others did not merge: %v\n%s", w.g.calls, w.logs.String())
	}
}

// TestTheLastMemberLeavesWhereGitHubAnswersTheMembersThatMerged checks that merged peers
// supply the needed GitHub answer when the next group goes on without the silent member.
func TestTheLastMemberLeavesWhereGitHubAnswersTheMembersThatMerged(t *testing.T) {
	const reason = "GitHub does not answer the merge bot's read of #3"
	for _, row := range []struct {
		name   string
		after  func(*waitingLanding)
		leaves bool
	}{
		{"GitHub answers the members that merged", func(*waitingLanding) {}, true},
		{"GitHub answers no member", func(w *waitingLanding) { clear(w.g.pulls) }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			delete(w.g.pulls, 3)
			for range 4 {
				if len(w.g.applied) < 2 {
					w.landSteps(t, w.g, 1)
				}
			}
			if !slices.Equal(w.g.applied, []int{1, 2}) {
				t.Fatalf("setup: %v merged, want #1 and #2\n%s", w.g.applied, w.logs.String())
			}
			row.after(w)
			w.landSteps(t, w.g, 1)
			w.group.BaseSHA, w.group.Members = w.g.main, []mergebot.Member{{Number: 4, Head: "head-4"}}
			w.recordGroup(t)
			w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
			w.requireOpen(t, "before the limit")
			w.stepAfter(t, time.Second)
			group := w.first(t).Group.String()
			leaves := logLines(w.logs.String(), "level=WARN", "landing stands still", "repo="+stagingRepo, "staging="+w.staging.String(), "group="+group,
				"member=3", "waited=10m0s", "since=", "#3 leaves: no merge for 10 minutes: "+reason)
			if !row.leaves {
				w.requireOpen(t, "while GitHub answers for no member")
				if len(leaves) != 0 || w.warnings(reason) != 1 {
					t.Fatalf("the bot warned %d times that #3 leaves and %d times of %q, want 0 and 1:\n%s", len(leaves), w.warnings(reason), reason, w.logs.String())
				}
				return
			}
			left := departures(t, w.stagingRig, w.staging)
			if d, found := left[3]; len(left) != 1 || !found || d.reason != mergebot.LeftNotReady || d.test != "no merge for 10 minutes: "+reason || len(leaves) != 1 || w.warnings(reason) != 1 {
				t.Fatalf("at the limit %+v left and the bot warned %d times that #3 leaves, %d times of %q; want #3 alone, not ready, and one warning\n%s",
					left, len(leaves), w.warnings(reason), reason, w.logs.String())
			}
			w.step(t)
			if !landed(t, w.stagingRig) || !slices.Equal(w.g.applied, []int{1, 2}) {
				t.Fatalf("the landing did not end with #1 and #2 merged once #3 left: %v\n%s", w.g.applied, w.logs.String())
			}
		})
	}
}

// A member that gave a fact half a minute ago was not silent for 10 minutes, also where the bot did not
// ask for it in between. It stays, whichever of two members the landing waited for in that step.
func TestAMemberWhoseFactCameBackOnceBeginsItsSilenceAgain(t *testing.T) {
	review := func(w *waitingLanding, number int, lacks bool) {
		o := *w.pull(number).GitHubReadiness
		o.Review = "APPROVED"
		if lacks {
			o.Review = ""
		}
		w.pull(number).GitHubReadiness = &o
	}
	pulls := map[int]*landingPull{}
	read := func(w *waitingLanding, number int, lacks bool) {
		if lacks {
			pulls[number] = w.g.pulls[number]
			delete(w.g.pulls, number)
			return
		}
		w.g.pulls[number] = pulls[number]
	}
	for _, row := range []struct {
		name          string
		lacks         func(*waitingLanding, int, bool)
		stack         []int
		silent, other int
	}{
		{"a stored fact of the first member", review, nil, 1, 2},
		{"a stored fact of the second member", review, nil, 2, 1},
		{"a read of the lower layer", read, []int{1, 2}, 1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := newWaitingLanding(t, 3, row.stack...)
			w.nextGroup(t, 3)
			row.lacks(w, row.silent, true)
			w.step(t)
			for range 9 {
				w.stepAfter(t, time.Minute)
			}
			row.lacks(w, row.silent, false)
			row.lacks(w, row.other, true)
			w.stepAfter(t, 30*time.Second)
			row.lacks(w, row.other, false)
			row.lacks(w, row.silent, true)
			w.stepAfter(t, 30*time.Second)
			w.requireOpen(t, "after 10 minutes in which the fact came back once")
		})
	}
}

// The bot sends a merge call once more before a member leaves for it, also where the landing waited for
// something else for the whole limit and the next group goes without that member.
func TestAMemberStaysForItsSecondCallAfterALongWaitForSomethingElse(t *testing.T) {
	for _, row := range []struct {
		name, left string
		hold       func(*landingGitHub)
		unanswered bool
	}{
		{"GitHub refuses the calls", "GitHub refused the merge of #1", func(g *landingGitHub) { g.refuse[1] = notMergeable }, false},
		{"GitHub does not answer the calls", "no merge for 10 minutes: GitHub gave no answer to the merge call of #1", func(g *landingGitHub) { g.fail[1] = true }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			w.readiness.Snapshot.Rules.MergeQueue = true
			w.step(t)
			w.nextGroup(t, 2, 3)
			w.stepAfter(t, mergebot.LandingWaitLimit+time.Minute)
			w.readiness.Snapshot.Rules.MergeQueue = false
			row.hold(w.g)
			w.step(t)
			w.requireOpen(t, "after the first merge call")
			if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("setup: the bot made the calls %v, want the first one of #1\n%s", got, w.logs.String())
			}
			row.hold(w.g)
			w.stepAfter(t, mergebot.MergeCallWait)
			w.step(t)
			if got := w.g.merges(); len(got) < 2 || got[1] != "merge #1 head-1" {
				t.Fatalf("the bot made the calls %v, want a second one of #1\n%s", got, w.logs.String())
			}
			if row.unanswered {
				w.requireOpen(t, "after the second unanswered call")
				row.hold(w.g)
				w.stepAfter(t, mergebot.LandingWaitLimit-mergebot.MergeCallWait-time.Second)
				w.requireOpen(t, "one second before #1's own limit")
				w.stepAfter(t, time.Second)
			}
			w.requireLeft(t, 1, row.left)
		})
	}
}

// A merge that the journal holds needs no second answer of GitHub. The landing counts it and goes on.
func TestAMergeThatTheJournalHoldsCountsWhileGitHubDoesNotAnswer(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.g.autoMerge[1] = true
	w.step(t)
	delete(w.g.pulls, 1)
	for range 12 {
		w.stepAfter(t, time.Minute)
	}
	w.requireOpen(t, "while GitHub does not answer for a member that merged")
	w.landSteps(t, w.g, 3)
	if !landed(t, w.stagingRig) || len(departures(t, w.stagingRig, w.staging)) != 0 || !slices.Equal(w.g.applied, []int{1, 2, 3}) {
		t.Fatalf("the landing did not go on after the merge that it holds: applied=%v left=%+v calls=%v\n%s",
			w.g.applied, departures(t, w.stagingRig, w.staging), w.g.calls, w.logs.String())
	}
}

// A member whose merge the journal holds does not leave at the limit. GitHub does not answer #1's merge
// calls for 10 minutes while the next group goes without #1; then GitHub merges #1 and its answer is
// lost. The journal records that merge, so #1 stays, and the landing counts it and goes on.
func TestAMemberWhoseMergeTheJournalHoldsDoesNotLeave(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.nextGroup(t, 2, 3)
	w.g.fail[1] = true
	w.step(t)
	for _, backoff := range []time.Duration{time.Minute, 2 * time.Minute} {
		w.g.fail[1] = true
		w.stepAfter(t, backoff)
	}
	w.requireMerges(t, "after three unanswered calls", "merge #1 head-1", "merge #1 head-1", "merge #1 head-1")
	w.requireOpen(t, "while GitHub does not answer the merge calls of #1")
	calls := len(w.g.merges())
	w.g.lose[1] = true
	w.stepAfter(t, 7*time.Minute)
	if got := w.g.merges(); len(got) != calls+1 || got[calls] != "merge #1 head-1" || !slices.Equal(w.g.applied, []int{1}) {
		t.Fatalf("setup: at the limit the bot made the calls %v after %d and merged %v, want one more call that merges #1\n%s", got, calls, w.g.applied, w.logs.String())
	}
	if left := departures(t, w.stagingRig, w.staging); len(left) != 0 {
		t.Fatalf("#1 left although the journal holds its merge: %+v\ncalls=%v\n%s", left, w.g.calls, w.logs.String())
	}
	w.landSteps(t, w.g, 3)
	if !landed(t, w.stagingRig) || len(departures(t, w.stagingRig, w.staging)) != 0 || !slices.Equal(w.g.applied, []int{1, 2, 3}) {
		t.Fatalf("the landing did not count the merge that it holds: applied=%v left=%+v calls=%v\n%s",
			w.g.applied, departures(t, w.stagingRig, w.staging), w.g.calls, w.logs.String())
	}
}

type stackCallsThatFail struct {
	*landingGitHub
	sent *int
}

func (g stackCallsThatFail) MergeStack(ctx context.Context, repo string, top int, head, message string, workflows bool) (string, error) {
	switch *g.sent++; *g.sent {
	case 1:
		return "", &mergebot.MergeNotSent{Reason: "no route to the proxy"}
	case 2:
		return "", &mergebot.MergeRefusal{Reason: notMergeable}
	}
	return g.landingGitHub.MergeStack(ctx, repo, top, head, message, workflows)
}

// The minute before the second call of a refused stack counts from the refusal, not from an earlier call
// that did not reach GitHub.
func TestARefusedStackWaitsItsMinuteAfterACallThatWasNotSent(t *testing.T) {
	w := newWaitingLanding(t, 2, 1, 2)
	sent := 0
	w.b.Writes = stackCallsThatFail{w.g, &sent}
	w.step(t)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.step(t)
	if sent != 2 {
		t.Fatalf("the bot sent %d stack calls, want the one that did not reach GitHub and the one that GitHub refused: %v\n%s", sent, w.g.calls, w.logs.String())
	}
	w.stepAfter(t, mergebot.MergeCallWait)
	if sent != 3 {
		t.Fatalf("a minute after the refusal the bot had sent %d stack calls, want 3: %v\n%s", sent, w.g.calls, w.logs.String())
	}
}

type hangingRead struct {
	*landingGitHub
	hangs, frees int
	freed        func()
	free         chan struct{}

	mu     sync.Mutex
	limits []time.Duration
}

func (h *hangingRead) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	if err := ctx.Err(); err != nil {
		return mergebot.PullRequestState{}, err
	}
	if number == h.frees {
		h.freed()
	}
	if number != h.hangs {
		return h.landingGitHub.PullRequest(ctx, repo, number)
	}
	if deadline, ok := ctx.Deadline(); ok {
		h.mu.Lock()
		h.limits = append(h.limits, time.Until(deadline))
		h.mu.Unlock()
	}
	select {
	case <-ctx.Done():
	case <-h.free:
	}
	return mergebot.PullRequestState{}, context.DeadlineExceeded
}

// A read that GitHub does not answer at all holds back no answer for another member. Both members that
// GitHub does not answer for leave at the limit, and the one that it answers for merges.
func TestAReadThatHangsHidesNoAnswerForAnotherMember(t *testing.T) {
	w := newWaitingLanding(t, 3)
	delete(w.g.pulls, 1)
	free := make(chan struct{})
	reads := &hangingRead{landingGitHub: w.g, hangs: 2, frees: 3, free: free, freed: sync.OnceFunc(func() { close(free) })}
	w.b.StagingGitHub = reads
	w.nextGroup(t, 3)
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	if left := departures(t, w.stagingRig, w.staging); len(left) != 2 || left[1].reason != mergebot.LeftNotReady || left[2].reason != mergebot.LeftNotReady {
		t.Fatalf("at the limit %+v left, want #1 and #2\n%s", left, w.logs.String())
	}
	if len(reads.limits) == 0 || reads.limits[0] > mergebot.GitHubAskLimit {
		t.Fatalf("the reads that hang had the limits %v, want first one of at most %s", reads.limits, mergebot.GitHubAskLimit)
	}
	if !landed(t, w.stagingRig) {
		w.landSteps(t, w.g, 1)
	}
	if !landed(t, w.stagingRig) || !slices.Equal(w.g.applied, []int{3}) {
		t.Fatalf("the member that GitHub answers for did not merge: %v\n%s", w.g.calls, w.logs.String())
	}
}

// A question about the stored facts of a member reads its issue's results on the connections that also
// serve Dispatch's pages. So the bot asks for at most 8 members at once, and still for each of them.
func TestALandingAsksForTheStoredFactsOfFewMembersAtOnce(t *testing.T) {
	r, g, _ := newIssueLandingRig(t, 12)
	w := waitingLandingOn(t, r, g)
	o := *w.pull(1).GitHubReadiness
	o.Review = ""
	w.pull(1).GitHubReadiness = &o
	var running, asked atomic.Int32
	crowded := make(chan struct{})
	crowd := sync.OnceFunc(func() { close(crowded) })
	w.b.Results = func(ctx context.Context, _, _, _, _ string, _ int) (mergebot.IssueResults, error) {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= mergebot.GitHubAskLimit {
			asked.Add(1)
			if running.Add(1) > 8 {
				crowd()
			}
			select {
			case <-crowded:
			case <-time.After(100 * time.Millisecond):
			}
			running.Add(-1)
		}
		return acceptedIssueResults(), nil
	}
	w.step(t)
	w.requireOpen(t, "after one step")
	select {
	case <-crowded:
		t.Fatal("the bot read the issue results of more than 8 members at once")
	default:
	}
	if got := asked.Load(); got != 11 {
		t.Fatalf("the bot asked for the stored facts of %d members, want each of the other 11\n%s", got, w.logs.String())
	}
}

func TestALandingGivesLaterPeerProbesAFullDeadline(t *testing.T) {
	r, g, _ := newIssueLandingRig(t, 12)
	w := waitingLandingOn(t, r, g)
	o := *w.pull(1).GitHubReadiness
	o.Review = ""
	w.pull(1).GitHubReadiness = &o
	var mu sync.Mutex
	var firstDeadline time.Time
	var asked, renewed int
	firstBatch := make(chan struct{})
	w.b.Results = func(ctx context.Context, _, _, _, _ string, _ int) (mergebot.IssueResults, error) {
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= mergebot.GitHubAskLimit {
			mu.Lock()
			asked++
			first := asked <= 8
			if first && deadline.After(firstDeadline) {
				firstDeadline = deadline
			}
			if asked == 8 {
				close(firstBatch)
			}
			if !first && deadline.After(firstDeadline) {
				renewed++
			}
			mu.Unlock()
			if first {
				select {
				case <-firstBatch:
				case <-ctx.Done():
					return mergebot.IssueResults{}, ctx.Err()
				}
			}
		}
		return acceptedIssueResults(), nil
	}
	w.step(t)
	if renewed != 3 {
		t.Fatalf("%d later peer probes received new deadlines, want 3 out of %d probes", renewed, asked)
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
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	reason := "the merge window has not judged the default branch at " + w.g.main
	if got := w.warnings(""); got != 0 {
		t.Fatalf("the bot warned %d times less than the limit after the last merge:\n%s", got, w.logs.String())
	}
	w.stepAfter(t, time.Second)
	if w.warnings(reason) != 1 || !w.open(t) {
		t.Fatalf("at the limit after the merge the bot did not warn of %q:\n%s", reason, w.logs.String())
	}
}

// A member that closed while the landing waits leaves at once, not at the limit.
func TestALandingLeavesOutAMemberThatClosed(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.readiness.Snapshot.PullRequests = slices.DeleteFunc(w.readiness.Snapshot.PullRequests,
		func(p mergewindow.PullRequest) bool { return p.Number == 2 })
	w.step(t)
	w.requireLeft(t, 2, "member #2 is not among the open pull requests")
}

// A failed landing whose failure cannot be posted on a head holds the repository no longer than the
// limit, counted from its failure.
func TestAFailedLandingEndsWhereItsFailureCannotBePosted(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.g.failPostFor["failure"] = true
	w.g.mu.Lock()
	w.g.pulls[1].head = "pushed-after-the-test"
	w.g.mu.Unlock()
	w.g.mergeOutside(1)
	w.step(t)
	failure := landingFailureOf(t, w.stagingRig, w.staging)
	if failure == "" || !w.open(t) {
		t.Fatalf("setup: the landing did not fail and stay open: %q", failure)
	}
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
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
			if got := len(logLines(r.logs.String(), "level=WARN", "landing stands still", "no staging starts", hold.words)); got != 2 {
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
		return len(logLines(w.logs.String(), "level=WARN", "landing stands still", "a passed staging is open", w.staging.String()))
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

type movingWindowInput struct {
	landingStore
	r     *stagingRig
	moves *atomic.Int64
	still *atomic.Bool
}

func (s movingWindowInput) StagingWindowInput(ctx context.Context, repo string) (string, error) {
	if !s.still.Load() {
		if _, err := s.r.p.Exec(ctx, `update merge_window_passes set pending=$2 where repo=$1`, repo, fmt.Sprintf("moved-input-%d", s.moves.Add(1))); err != nil {
			return "", err
		}
	}
	return s.landingStore.StagingWindowInput(ctx, repo)
}

func (w *waitingLanding) moveWindowInput() movingWindowInput {
	moving := movingWindowInput{landingStore: w.b.Stagings.(landingStore), r: w.stagingRig, moves: &atomic.Int64{}, still: &atomic.Bool{}}
	w.b.Stagings = moving
	return moving
}

func (s movingWindowInput) stop(t *testing.T) {
	t.Helper()
	s.still.Store(true)
	if _, err := s.r.p.Exec(t.Context(), `update merge_window_passes set pending='' where repo=$1`, stagingRepo); err != nil {
		t.Fatal(err)
	}
}

func (w *waitingLanding) landAll(t *testing.T) {
	t.Helper()
	for range 4 {
		if landed(t, w.stagingRig) {
			return
		}
		w.landSteps(t, w.g, 1)
	}
}

// A landing merges at the window's rate: it takes the evaluation it holds as current when the
// window began to read that evaluation's facts at or after the staging's passed verdict, both in
// database time (Evaluation.InputReadAt, Staging.TestedAt), although the window's recorded input
// moves on before each read of it. The guards still compare each member's facts, issue, CI records,
// rules and base with what that evaluation judged. An evaluation read before the verdict, or one with
// no read time (from a window of an earlier build), still needs the window's recorded input; the
// control shows that the same landing then merges once the input stops moving.
func TestALandingMergesWhileTheWindowsInputMovesOn(t *testing.T) {
	for _, row := range []struct {
		name   string
		readAt func(tested time.Time) time.Time
		merges bool
	}{
		{"read at the verdict", func(tested time.Time) time.Time { return tested }, true},
		{"read after the verdict", func(tested time.Time) time.Time { return tested.Add(time.Second) }, true},
		{"read before the verdict", func(tested time.Time) time.Time { return tested.Add(-time.Microsecond) }, false},
		{"no read time", func(time.Time) time.Time { return time.Time{} }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			tested := w.first(t).TestedAt
			if tested.IsZero() {
				t.Fatal("control: the passed staging has no verdict time")
			}
			w.readiness.Evaluation.InputReadAt = row.readAt(tested)
			w.judgeFree(1, 2)
			moving := w.moveWindowInput()
			w.journalWindow()
			if _, err := w.p.Exec(t.Context(), `update merge_window_passes set pending='a-later-input' where repo=$1`, stagingRepo); err != nil {
				t.Fatal(err)
			}
			w.landAll(t)
			if !row.merges {
				w.requireMerges(t, fmt.Sprintf("with an evaluation read at %v, before the verdict at %v or with no read time, and the window's input moving", w.readiness.Evaluation.InputReadAt, tested))
				w.requireOpen(t, "while the window's input moves")
				moving.stop(t)
				w.landAll(t)
			}
			if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) || !landed(t, w.stagingRig) {
				t.Fatalf("with an evaluation read at %v, the verdict at %v, and the window's input moved %d times, the landing called %v and landed=%t; want both members merged\n%s",
					w.readiness.Evaluation.InputReadAt, tested, moving.moves.Load(), got, landed(t, w.stagingRig), w.logs.String())
			}
		})
	}
}

func (w *waitingLanding) conflictReadPending(numbers ...int) {
	w.windowReads(numbers, mergewindow.PullRequestVerdict{Kind: mergewindow.NotJudged, ConflictReadPending: true})
}

func (w *waitingLanding) peerReadPending(numbers ...int) {
	w.windowReads(numbers, mergewindow.PullRequestVerdict{Kind: mergewindow.NotJudged, PeerReadUntil: w.now.Add(mergewindow.GitHubReadBound)})
}

func (w *waitingLanding) windowReads(numbers []int, verdict mergewindow.PullRequestVerdict) {
	e := &w.readiness.Evaluation
	e.Admissions = slices.DeleteFunc(slices.Clone(e.Admissions), func(a mergewindow.Admission) bool { return slices.Contains(numbers, a.Number) })
	for _, number := range numbers {
		v := verdict
		v.Number = number
		e.Heads = append(e.Heads, mergewindow.HeadVerdict{Head: w.pull(number).Head, PullRequests: []mergewindow.PullRequestVerdict{v}})
	}
}

func (w *waitingLanding) judgeFree(numbers ...int) {
	e := &w.readiness.Evaluation
	for _, number := range numbers {
		e.Heads = append(e.Heads, mergewindow.HeadVerdict{Head: w.pull(number).Head, PullRequests: []mergewindow.PullRequestVerdict{
			{Number: number, Kind: mergewindow.Free}}})
	}
}

type windowJournal struct {
	landingStore
	w     *waitingLanding
	later map[int]mergewindow.JournalDecision
}

func (s windowJournal) WindowDecisions(ctx context.Context, repo string, numbers []int) (map[int]mergewindow.JournalDecision, error) {
	decisions := mergewindow.JournalDecisions(s.w.readiness.Snapshot, s.w.readiness.Evaluation)
	maps.Copy(decisions, s.later)
	if _, err := s.w.p.Exec(ctx, `delete from merge_window_decisions where repo=$1`, repo); err != nil {
		return nil, err
	}
	for number, d := range decisions {
		if d.Verdict == "" {
			continue
		}
		if _, err := s.w.p.Exec(ctx, `insert into merge_window_decisions (repo,number,head,verdict,mergeable,admission,conflict_read_pending)
			values ($1,$2,$3,$4,$5,$6,$7)`, repo, number, d.Head, d.Verdict, d.Mergeable, d.Admission, d.ConflictReadPending); err != nil {
			return nil, err
		}
	}
	if _, err := s.w.p.Exec(ctx, `update merge_window_decision_inputs set admission_decided_at=decided_at where repo=$1`, repo); err != nil {
		return nil, err
	}
	return s.landingStore.WindowDecisions(ctx, repo, numbers)
}

func (w *waitingLanding) journalWindow() windowJournal {
	journal := windowJournal{landingStore: w.b.Stagings.(landingStore), w: w, later: map[int]mergewindow.JournalDecision{}}
	w.b.Stagings = journal
	return journal
}

type r6Landing struct {
	*waitingLanding
	journal windowJournal
	judged  mergewindow.Evaluation
}

func newR6Landing(t *testing.T, pending func(*waitingLanding)) r6Landing {
	t.Helper()
	w := newWaitingLanding(t, 3)
	r := r6Landing{waitingLanding: w, journal: w.journalWindow(), judged: w.readiness.Evaluation}
	r.judged.Admissions, r.judged.Heads = slices.Clone(r.judged.Admissions), slices.Clone(r.judged.Heads)
	pending(w)
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "before the limit,")
	return r
}

func conflictPending(numbers ...int) func(*waitingLanding) {
	return func(w *waitingLanding) { w.conflictReadPending(numbers...) }
}

// Spec R6: a member whose readiness fact GitHub has not answered for 10 minutes leaves, as a member
// that conflicts with the new main does, if GitHub answers the other members. The merge window waits
// for the conflict worker's answer with no bound of its own, so the landing bounds it: the member
// leaves at LandingWaitLimit, also while the last recorded group takes every member.
func TestAMemberWhoseConflictTheWindowStillReadsLeavesAtTheLimit(t *testing.T) {
	t.Parallel()
	r := newR6Landing(t, conflictPending(2))
	r.stepAfter(t, time.Second)
	if left := departures(t, r.stagingRig, r.staging); len(left) == 0 {
		t.Fatalf("after %s with the window still reading #2's conflicts and #1 and #3 answered, nobody left, and the landing called %v\n%s",
			mergebot.LandingWaitLimit, r.g.merges(), r.logs.String())
	}
	r.requireLeft(t, 2, "no merge for 10 minutes: the merge window still reads whether #2 conflicts")
}

// The control of spec R6: where the window reads the conflicts of every member, no member is
// answered, and nobody leaves, also after two limits.
func TestNoMemberLeavesWhereTheWindowReadsTheConflictsOfEveryMember(t *testing.T) {
	t.Parallel()
	r := newR6Landing(t, conflictPending(1, 2, 3))
	r.stepAfter(t, time.Second)
	r.stepAfter(t, mergebot.LandingWaitLimit)
	r.requireOpen(t, "after two limits, with no member answered,")
	r.requireMerges(t, "with no member answered")
}

// A member whose conflict answer a later judgment has stays at the limit, and merges with the
// others once the bot holds that answer: where a later evaluation answers it, where a later pass of
// the other replica has the answer in the decision journal, and where that pass has the answer but
// still does not judge the member for another fact, its rank.
func TestAMemberWhoseConflictALaterJudgmentAnswersStaysAtTheLimit(t *testing.T) {
	for _, row := range []struct {
		name   string
		answer func(*testing.T, r6Landing)
	}{
		{"a later evaluation answers it", func(_ *testing.T, r r6Landing) { r.readiness.Evaluation = r.judged }},
		{"a later pass of the other replica answers it", func(t *testing.T, r r6Landing) {
			later := mergewindow.JournalDecisions(r.readiness.Snapshot, r.readiness.Evaluation)[2]
			if later.Verdict != "unread" {
				t.Fatalf("control: the evaluation decides %+v of #2, want unread", later)
			}
			later.Verdict = "free"
			r.journal.later[2] = later
		}},
		{"a later pass answers it but reads its rank as unread", func(t *testing.T, r r6Landing) {
			held := mergewindow.JournalDecisions(r.readiness.Snapshot, r.readiness.Evaluation)[2]
			e := r.readiness.Evaluation
			e.Heads = slices.Clone(e.Heads)
			for i, h := range e.Heads {
				h.PullRequests = slices.Clone(h.PullRequests)
				for j, v := range h.PullRequests {
					if v.Number == 2 {
						h.PullRequests[j].ConflictReadPending, h.PullRequests[j].Unread = false, []string{"the delivery rank of #2"}
					}
				}
				e.Heads[i] = h
			}
			later := mergewindow.JournalDecisions(r.readiness.Snapshot, e)[2]
			if held.Verdict != "unread" || later.Head != held.Head || later.Verdict != held.Verdict || later.Mergeable != held.Mergeable {
				t.Fatalf("control: the evaluation decides %+v of #2 and the later pass %+v; want the same head, verdict unread and conflict result", held, later)
			}
			r.journal.later[2] = later
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newR6Landing(t, conflictPending(2))
			row.answer(t, r)
			r.stepAfter(t, time.Second)
			if left := departures(t, r.stagingRig, r.staging); len(left) != 0 {
				t.Fatalf("a member answered at the limit left: %+v\n%s", left, r.logs.String())
			}
			delete(r.journal.later, 2)
			r.readiness.Evaluation = r.judged
			r.landAll(t)
			r.requireMerges(t, "once a later evaluation answers #2", "merge #1 head-1", "merge #2 head-2", "merge #3 head-3")
		})
	}
}

// Where a later pass no longer reads a member that answered as ready, the member whose conflict
// answer is pending stays at the limit until the bot holds that pass, and then leaves.
func TestAMemberStaysWhileALaterPassNoLongerReadsAnAnsweredMember(t *testing.T) {
	t.Parallel()
	r := newR6Landing(t, conflictPending(2))
	r.journal.later[1] = mergewindow.JournalDecision{Head: "head-1", Verdict: "unread"}
	r.stepAfter(t, time.Second)
	if left := departures(t, r.stagingRig, r.staging); len(left) != 0 {
		t.Fatalf("#2 left while a later pass reads answered #1 as unread: %+v\n%s", left, r.logs.String())
	}
	delete(r.journal.later, 1)
	r.step(t)
	r.requireLeft(t, 2, "no merge for 10 minutes: the merge window still reads whether #2 conflicts")
}

// A read of another pull request's facts, which the window's GitHubReadBound ends, takes nobody out
// at the landing's limit.
func TestAReadOfAnotherPullRequestsFactsTakesNobodyOutAtTheLimit(t *testing.T) {
	t.Parallel()
	r := newR6Landing(t, func(w *waitingLanding) { w.peerReadPending(2) })
	r.stepAfter(t, time.Second)
	r.requireOpen(t, "at the limit, with the window's own read bound 5 minutes away and every member in the last group,")
	r.requireMerges(t, "while the window reads another pull request's facts for #2")
}

// Where the others answered at the last ask but the evaluation the bot holds at the limit reads
// them as pending, nobody leaves.
func TestNobodyLeavesWhereTheOthersStopAnsweringAfterTheLastAsk(t *testing.T) {
	t.Parallel()
	r := newR6Landing(t, conflictPending(1))
	r.conflictReadPending(2, 3)
	r.stepAfter(t, time.Second)
	r.requireOpen(t, "at the limit of #1, with #2 and #3 answered at the last ask a second ago and pending now,")
	r.requireMerges(t, "with no member answered now")
}

// A member keeps a time of its own for the conflict worker's answer: where it waited first for a
// GitHub fact that Dispatch stores, it still waits the whole limit for the answer before it leaves.
func TestAMemberWaitsTheWholeLimitForItsConflictAnswerAfterAnotherFact(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.journalWindow()
	github := w.pull(2).GitHubReadiness
	w.pull(2).GitHubReadiness = nil
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Minute)
	w.requireOpen(t, "while #2 waits for its stored facts and the last group takes it,")
	w.pull(2).GitHubReadiness = github
	w.conflictReadPending(2)
	w.step(t)
	w.stepAfter(t, time.Minute)
	w.requireOpen(t, "at the limit of #2's first wait, a minute into its wait for the conflict answer,")
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Minute-time.Second)
	w.requireOpen(t, "a second before the limit of #2's wait for the conflict answer,")
	w.stepAfter(t, time.Second)
	w.requireLeft(t, 2, "no merge for 10 minutes: the merge window still reads whether #2 conflicts")
}

// The other way round: a member that the landing found waiting for its conflict answer while it
// waited for another member's stored facts has not waited for a stored fact of its own. Where it
// then lacks one, it waits the whole limit for it, even where the next group goes without it.
func TestAMemberWaitsTheWholeLimitForAStoredFactAfterItsConflictAnswer(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.journalWindow()
	github := w.pull(2).GitHubReadiness
	w.pull(2).GitHubReadiness = nil
	w.conflictReadPending(1)
	judged := w.readiness.Evaluation
	w.step(t)
	w.stepAfter(t, mergebot.LandingWaitLimit)
	w.requireOpen(t, "while #2 waits for its stored facts and the last group takes it,")
	w.pull(2).GitHubReadiness = github
	w.pull(1).GitHubReadiness = nil
	w.readiness.Evaluation.Heads = slices.DeleteFunc(slices.Clone(judged.Heads), func(h mergewindow.HeadVerdict) bool { return h.Head == w.pull(1).Head })
	w.readiness.Evaluation.Admissions = append(slices.Clone(w.readiness.Evaluation.Admissions), mergewindow.Admission{Number: 1, Head: w.pull(1).Head, Kind: mergewindow.Free})
	w.nextGroup(t, 2, 3)
	w.stepAfter(t, time.Second)
	w.requireOpen(t, "as #1 starts to lack its stored facts, with the next group going on without it,")
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "a second before the limit of #1's wait for its stored facts,")
	w.stepAfter(t, time.Second)
	w.requireLeft(t, 1, "no merge for 10 minutes: Dispatch holds no GitHub facts of #1")
}

// A landing asks the other members for the fact that a member waits for at most once a minute, a
// fact that Dispatch stores or the conflict worker's answer included: a member's readiness read
// reads GitHub too, and where no other member is open the landing reads a merged member's pull
// request from GitHub instead.
func TestALandingAsksTheOtherMembersAtMostOnceAMinute(t *testing.T) {
	w := newWaitingLanding(t, 2)
	w.landSteps(t, w.g, 1)
	if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("control: the first step called %v, want the merge of #1 alone\n%s", got, w.logs.String())
	}
	w.journalWindow()
	w.conflictReadPending(2)
	var reads atomic.Int64
	w.g.onPullRead = func(number int) {
		if number == 1 {
			reads.Add(1)
		}
	}
	w.landSteps(t, w.g, 1)
	for range 4 {
		w.stepAfter(t, 10*time.Second)
	}
	if got := reads.Load(); got != 1 {
		t.Fatalf("over 40 seconds of waits for #2's conflict answer the landing read merged #1 %d times, want once\n%s", got, w.logs.String())
	}
	w.stepAfter(t, time.Minute)
	if got := reads.Load(); got != 2 {
		t.Fatalf("a minute later the landing had read merged #1 %d times, want twice\n%s", got, w.logs.String())
	}
	github := w.pull(2).GitHubReadiness
	for i := range 4 {
		if i%2 == 0 {
			w.pull(2).GitHubReadiness = nil
		} else {
			w.pull(2).GitHubReadiness = github
		}
		w.stepAfter(t, 10*time.Second)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("over 40 seconds in which #2 waited for its stored facts and its conflict answer in turn, the landing had read merged #1 %d times, want still twice\n%s", got, w.logs.String())
	}
	w.requireOpen(t, "before #2's limit,")
}

// A landing that takes the evaluation it holds by its read time, while the window's input moves on,
// still stops where a later pass of either replica decides otherwise of a member than that
// evaluation: the decision journal (merge_window_decisions) holds the last pass's decision of each
// pull request. A pass that reads the repository as unread after GitHubReadBound records a member
// that the bot holds as Free as unread; a pass that reads a new head records that head; a pass that
// no longer judges the member records no decision of it; a pass that gives the member's place under
// the queue cap to another pull request records the same head, verdict and conflict result. The
// landing merges nothing, and says why, until the journal again records what the evaluation
// decides. The control: a later pass that decides the same lets the landing merge while the input
// moves on.
func TestALandingWaitsWhereALaterPassDecidesOtherwiseOfAMember(t *testing.T) {
	for _, row := range []struct {
		name  string
		later func(*testing.T, *waitingLanding, mergewindow.JournalDecision) mergewindow.JournalDecision
	}{
		{"a later pass reads the repository as unread", func(_ *testing.T, _ *waitingLanding, d mergewindow.JournalDecision) mergewindow.JournalDecision {
			return mergewindow.JournalDecision{Head: d.Head, Verdict: "unread"}
		}},
		{"a later pass reads another head", func(_ *testing.T, _ *waitingLanding, d mergewindow.JournalDecision) mergewindow.JournalDecision {
			d.Head = "head-2-pushed"
			return d
		}},
		{"a later pass records no decision of the member", func(*testing.T, *waitingLanding, mergewindow.JournalDecision) mergewindow.JournalDecision {
			return mergewindow.JournalDecision{}
		}},
		{"a later pass gives the member's place under the queue cap to another pull request", func(t *testing.T, w *waitingLanding, d mergewindow.JournalDecision) mergewindow.JournalDecision {
			e := w.readiness.Evaluation
			e.Admissions = slices.Clone(e.Admissions)
			i := slices.IndexFunc(e.Admissions, func(a mergewindow.Admission) bool { return a.Number == 2 && a.Head == d.Head })
			if i < 0 || e.Admissions[i].Kind != mergewindow.Free {
				t.Fatalf("control: the evaluation admits %+v, want #2 free at %s", e.Admissions, d.Head)
			}
			e.Admissions[i].Kind = mergewindow.WaitsForCap
			later := mergewindow.JournalDecisions(w.readiness.Snapshot, e)[2]
			if later.Head != d.Head || later.Verdict != d.Verdict || later.Mergeable != d.Mergeable {
				t.Fatalf("control: the later pass records %+v of #2 and the evaluation %+v; want the same head, verdict and conflict result", later, d)
			}
			return later
		}},
		{"a later pass decides the same", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			tested := w.first(t).TestedAt
			if tested.IsZero() {
				t.Fatal("control: the passed staging has no verdict time")
			}
			w.readiness.Evaluation.InputReadAt = tested
			w.judgeFree(1, 2)
			moving := w.moveWindowInput()
			journal := w.journalWindow()
			judged := mergewindow.JournalDecisions(w.readiness.Snapshot, w.readiness.Evaluation)
			if judged[2].Verdict != "free" || judged[2].Head != "head-2" {
				t.Fatalf("control: the evaluation decides %+v of #2, want free at head-2", judged[2])
			}
			if row.later != nil {
				journal.later[2] = row.later(t, w, judged[2])
				w.landAll(t)
				w.requireMerges(t, "while a later pass decides otherwise of #2")
				w.stepAfter(t, time.Minute)
				w.requireOpen(t, "while a later pass decides otherwise of #2")
				if wait := w.first(t).LandingWait; wait == nil || !strings.Contains(wait.Reason, "a later pass of the merge window decides otherwise of #2") {
					t.Fatalf("after a minute the landing shows %+v, want the wait for a later pass's decision of #2\n%s", wait, w.logs.String())
				}
				delete(journal.later, 2)
			}
			w.landAll(t)
			if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) || !landed(t, w.stagingRig) {
				t.Fatalf("with the journal recording what the evaluation decides and the window's input moved %d times, the landing called %v and landed=%t; want both members merged\n%s",
					moving.moves.Load(), got, landed(t, w.stagingRig), w.logs.String())
			}
		})
	}
}

// A member that the window does not judge only because GitHub gives no conflict result can land,
// as git decides its conflict; the decision journal records it as unread. When main moves, GitHub
// can give no conflict result for every member at once. A later pass of the other replica that
// does not judge the members for another cause records the same head, verdict and conflict result
// of each: a pass that cannot read the merge bot's facts, or one that lacks another fact of each
// member as well. The landing must still tell that pass from the one whose evaluation it holds,
// and wait until the journal records that evaluation again. The control of each row: the later
// pass records the same head, verdict and conflict result, and once the journal records the
// evaluation that the bot holds, both members merge.
func TestALandingWaitsWhereALaterPassReadsEachMemberUnreadForAnotherCause(t *testing.T) {
	for _, row := range []struct {
		name   string
		unread func(number int) []string
		bot    bool
	}{
		{"the merge bot's facts unread", func(int) []string { return []string{"the merge bot's facts of " + stagingRepo} }, true},
		{"another fact of each member unread", func(number int) []string {
			return []string{fmt.Sprintf("GitHub's conflict result for #%d", number), fmt.Sprintf("the delivery rank of #%d", number)}
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 2)
			tested := w.first(t).TestedAt
			if tested.IsZero() {
				t.Fatal("control: the passed staging has no verdict time")
			}
			w.readiness.Evaluation.InputReadAt = tested
			w.noConflictResult(1, 2)
			moving := w.moveWindowInput()
			journal := w.journalWindow()
			judged := mergewindow.JournalDecisions(w.readiness.Snapshot, w.readiness.Evaluation)
			snapshot, unread := w.readiness.Snapshot, w.readiness.Evaluation
			if row.bot {
				bot := mergewindow.BotFacts{}
				if snapshot.Bot != nil {
					bot = *snapshot.Bot
				}
				bot.Unread = "the merge bot's facts of " + stagingRepo
				snapshot.Bot = &bot
			}
			unread.Heads = slices.Clone(unread.Heads)
			for i, h := range unread.Heads {
				h.PullRequests = slices.Clone(h.PullRequests)
				for j := range h.PullRequests {
					h.PullRequests[j].Unread = row.unread(h.PullRequests[j].Number)
				}
				unread.Heads[i] = h
			}
			later := mergewindow.JournalDecisions(snapshot, unread)
			for _, number := range []int{1, 2} {
				j, l := judged[number], later[number]
				if j.Verdict != "unread" || l.Head != j.Head || l.Verdict != j.Verdict || l.Mergeable != j.Mergeable {
					t.Fatalf("control: the evaluation decides %+v of #%d and the later pass %+v; want the same head, verdict unread and conflict result", j, number, l)
				}
				journal.later[number] = l
			}
			w.landAll(t)
			w.requireMerges(t, "while a later pass reads each member as unread for another cause")
			w.stepAfter(t, time.Minute)
			w.requireOpen(t, "while a later pass reads each member as unread for another cause")
			if wait := w.first(t).LandingWait; wait == nil || !strings.Contains(wait.Reason, "a later pass of the merge window decides otherwise of #") {
				t.Fatalf("after a minute the landing shows %+v, want the wait for a later pass's decision\n%s", wait, w.logs.String())
			}
			delete(journal.later, 1)
			delete(journal.later, 2)
			w.landAll(t)
			if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2"}) || !landed(t, w.stagingRig) {
				t.Fatalf("with the journal recording what the evaluation decides and the window's input moved %d times, the landing called %v and landed=%t; want both members merged\n%s",
					moving.moves.Load(), got, landed(t, w.stagingRig), w.logs.String())
			}
		})
	}
}

// A member's silence ends where the landing finds it ready. A member that waited for the conflict
// worker's answer, and that the landing then found ready at each step while it waited for the
// window's input, waits the whole limit for the answer when it lacks it again. The control: it
// still leaves at the limit of that new wait.
func TestAMemberFoundReadyWaitsTheWholeLimitWhenItLacksItsConflictAnswerAgain(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.readiness.Evaluation.InputReadAt = time.Time{}
	answered := w.readiness.Evaluation
	answered.Admissions, answered.Heads = slices.Clone(answered.Admissions), slices.Clone(answered.Heads)
	moving := w.moveWindowInput()
	moving.stop(t)
	w.journalWindow()
	w.conflictReadPending(2)
	pending := w.readiness.Evaluation
	w.step(t)
	w.stepAfter(t, 5*time.Minute)
	w.requireOpen(t, "while #2 waits for its conflict answer,")
	w.readiness.Evaluation = answered
	moving.still.Store(false)
	for range 5 {
		w.stepAfter(t, time.Minute)
	}
	w.requireMerges(t, "while the window's input moves on")
	w.requireOpen(t, "while the landing waits for the window's input with #2 answered,")
	moving.stop(t)
	w.readiness.Evaluation = pending
	w.stepAfter(t, time.Second)
	w.requireOpen(t, "as #2 lacks its conflict answer again, more than 10 minutes after it first lacked it,")
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "a second before the limit of #2's new wait,")
	w.stepAfter(t, time.Second)
	w.requireLeft(t, 2, "no merge for 10 minutes: the merge window still reads whether #2 conflicts")
}

func (w *waitingLanding) unreadPullRequest(number int) func() {
	w.g.mu.Lock()
	defer w.g.mu.Unlock()
	pull := w.g.pulls[number]
	delete(w.g.pulls, number)
	return func() {
		w.g.mu.Lock()
		defer w.g.mu.Unlock()
		w.g.pulls[number] = pull
	}
}

// Spec R6 beside another member's waits: a member whose conflict answer the window still reads
// leaves at the limit, also where another member now and then in that time lacks its pull request,
// as GitHub does not answer the read of it, lacks the GitHub facts that Dispatch stores, or has an
// unread rank, a fact that Dispatch judges, so that it waits for no GitHub fact. Each kind of fact
// keeps its own times, and a wait for no GitHub fact forgets only the times of its own member, so
// another member's wait does not start the member's wait again.
func TestAMemberLeavesAtTheLimitWhileAnotherMemberWaitsNowAndThen(t *testing.T) {
	for _, row := range []struct {
		name  string
		lacks func(*testing.T, *waitingLanding) func()
	}{
		{"GitHub does not answer the read of the other member", func(_ *testing.T, w *waitingLanding) func() { return w.unreadPullRequest(1) }},
		{"Dispatch holds no GitHub facts of the other member", func(_ *testing.T, w *waitingLanding) func() {
			github := w.pull(1).GitHubReadiness
			w.pull(1).GitHubReadiness = nil
			return func() { w.pull(1).GitHubReadiness = github }
		}},
		{"the rank of the other member is unread", func(_ *testing.T, w *waitingLanding) func() {
			known := w.pull(1).Rank.Known
			w.pull(1).Rank.Known = false
			return func() { w.pull(1).Rank.Known = known }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWaitingLanding(t, 3)
			w.journalWindow()
			w.conflictReadPending(2)
			w.step(t)
			for i := range 4 {
				restore := func() {}
				if i%2 == 0 {
					restore = row.lacks(t, w)
				}
				w.stepAfter(t, 2*time.Minute)
				w.requireOpen(t, fmt.Sprintf("%d minutes into #2's wait, with #1 waiting now and then,", 2*(i+1)))
				restore()
			}
			w.stepAfter(t, 2*time.Minute-time.Second)
			w.requireOpen(t, "a second before the limit of #2's wait,")
			w.stepAfter(t, time.Second)
			w.requireLeft(t, 2, "no merge for 10 minutes: the merge window still reads whether #2 conflicts")
		})
	}
}

// A member's time is for the one kind of fact that it waits for. A member that waited for its
// conflict answer, then for its pull request, as GitHub did not answer the read of it, waits the
// whole limit for the answer when it lacks it again.
func TestAMemberWaitsTheWholeLimitForItsConflictAnswerAgainAfterAnotherFactOfItsOwn(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.journalWindow()
	w.conflictReadPending(1)
	w.step(t)
	w.stepAfter(t, 6*time.Minute)
	w.requireOpen(t, "6 minutes into #1's wait for its conflict answer,")
	restore := w.unreadPullRequest(1)
	w.stepAfter(t, time.Minute)
	w.requireOpen(t, "while GitHub does not answer the read of #1,")
	restore()
	w.step(t)
	w.stepAfter(t, 3*time.Minute)
	w.requireOpen(t, "10 minutes after #1 first lacked its conflict answer, 3 minutes into its second wait for it,")
	w.stepAfter(t, mergebot.LandingWaitLimit-3*time.Minute-time.Second)
	w.requireOpen(t, "a second before the limit of #1's second wait,")
	w.stepAfter(t, time.Second)
	w.requireLeft(t, 1, "no merge for 10 minutes: the merge window still reads whether #1 conflicts")
}

// A member's silence ends where the landing reads the fact itself: a member whose pull request
// GitHub answered at each step for 11 minutes, while the landing waited for a fact of the whole
// repository, does not leave at the next failed read of it.
func TestAnAnsweredReadEndsTheSilenceOfAMemberBesideARepositoryWait(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.journalWindow()
	restore := w.unreadPullRequest(1)
	w.step(t)
	restore()
	w.readiness.Snapshot.Unread = "the merge queue"
	for range 11 {
		w.stepAfter(t, time.Minute)
	}
	w.requireOpen(t, "while GitHub answers the read of #1 at each step,")
	w.unreadPullRequest(1)
	w.stepAfter(t, time.Second)
	w.requireOpen(t, "at the second failed read of #1, 11 minutes after the first, with 11 answered reads between,")
}

// A member whose changed files GitHub answered at each step for 11 minutes, while the landing
// waited for a fact of the whole repository, does not leave at the next failed read of them.
func TestAnAnsweredReadEndsTheSilenceOfAMembersChangedFilesBesideARepositoryWait(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.journalWindow()
	github := w.b.StagingGitHub
	changesFailFor(w, 1)
	w.step(t)
	w.b.StagingGitHub = github
	w.readiness.Snapshot.Unread = "the merge queue"
	for range 11 {
		w.stepAfter(t, time.Minute)
	}
	w.requireOpen(t, "while GitHub answers the read of the changed files of #1 at each step,")
	changesFailFor(w, 1)
	w.stepAfter(t, time.Second)
	w.requireOpen(t, "at the second failed read of the changed files of #1, 11 minutes after the first, with 11 answered reads between,")
}

// An upper layer whose pull request GitHub answered at each step for 11 minutes, while the first
// layer waited for its conflict answer, does not leave at the next failed read of it.
func TestAnAnsweredReadEndsTheSilenceOfAnUpperLayerBesideAnotherLayersWait(t *testing.T) {
	w := newWaitingLanding(t, 3, 1, 2)
	w.journalWindow()
	restore := w.unreadPullRequest(2)
	w.step(t)
	restore()
	w.conflictReadPending(1, 2, 3)
	for range 11 {
		w.stepAfter(t, time.Minute)
	}
	w.requireOpen(t, "while GitHub answers the read of #2 at each step and no conflict answer comes,")
	w.unreadPullRequest(2)
	w.stepAfter(t, time.Second)
	w.requireOpen(t, "at the second failed read of #2, 11 minutes after the first, with 11 answered reads between,")
}

type layerBaseHook struct {
	*landingGitHub
	hidden int
}

func (h layerBaseHook) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	pull, err := h.landingGitHub.PullRequest(ctx, repo, number)
	if number == h.hidden {
		pull.BaseSHA = ""
	}
	return pull, err
}

func (w *waitingLanding) hideLayerBase(number int) func() {
	github := w.b.StagingGitHub
	w.b.StagingGitHub = layerBaseHook{landingGitHub: w.g, hidden: number}
	return func() { w.b.StagingGitHub = github }
}

// An upper layer whose base GitHub showed at each step for 11 minutes, while the landing waited for
// the merge window to judge main after the first merge, does not leave at the next read that lacks
// the base, and leaves at the limit of that new wait.
func TestAShownLayerBaseEndsTheSilenceOfAnUpperLayerWhileMainWaitsForTheWindow(t *testing.T) {
	const silent = "GitHub does not show the tested head of #2 as the base of #3"
	w := newWaitingLanding(t, 3, 2, 3)
	restore := w.hideLayerBase(3)
	w.step(t)
	if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("setup: #1 did not land alone: %v\n%s", got, w.logs.String())
	}
	w.stepAfter(t, time.Minute)
	if wait := w.first(t).LandingWait; wait == nil || wait.Member != 3 || !strings.Contains(wait.Reason, silent) {
		t.Fatalf("setup: after a minute the landing shows %+v, want #3's wait for its base\n%s", wait, w.logs.String())
	}
	restore()
	for range 11 {
		w.stepAfter(t, time.Minute)
	}
	w.requireOpen(t, "while GitHub shows the base of #3 at each step and the window has not judged main,")
	if wait := w.first(t).LandingWait; wait == nil || wait.Member != 0 || !strings.Contains(wait.Reason, "the merge window has not judged the default branch at") {
		t.Fatalf("setup: the landing shows %+v, want its wait for the window to judge main\n%s", wait, w.logs.String())
	}
	w.hideLayerBase(3)
	w.stepAfter(t, time.Second)
	w.requireOpen(t, "at the second read that lacks the base of #3, 12 minutes after the first, with 11 reads that show it between,")
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "a second before the limit of #3's new wait,")
	w.stepAfter(t, time.Second)
	if left := departures(t, w.stagingRig, w.staging); len(left) != 1 || left[3].reason != mergebot.LeftNotReady || !strings.HasPrefix(left[3].test, "no merge for 10 minutes: "+silent) {
		t.Fatalf("at the limit of #3's new wait, left %+v; want #3 alone, not ready for its base\n%s", left, w.logs.String())
	}
}

// A member that had its conflict answer for 9 minutes, while it waited for its rank behind another
// member, waits the whole limit when it lacks the answer again.
func TestAConflictAnswerEndsTheSilenceOfAMemberThatWaitsBehindAnother(t *testing.T) {
	w := newWaitingLanding(t, 3)
	w.journalWindow()
	answered := w.readiness.Evaluation
	answered.Admissions, answered.Heads = slices.Clone(answered.Admissions), slices.Clone(answered.Heads)
	w.conflictReadPending(1, 2)
	w.step(t)
	w.readiness.Evaluation = answered
	github := w.pull(1).GitHubReadiness
	w.pull(1).GitHubReadiness = nil
	w.pull(2).Rank.Known = false
	for range 9 {
		w.stepAfter(t, time.Minute)
	}
	w.requireOpen(t, "while the conflict answer of #2 is there and its rank is not,")
	w.pull(1).GitHubReadiness = github
	w.pull(2).Rank.Known = true
	w.conflictReadPending(2)
	w.stepAfter(t, time.Minute)
	w.requireOpen(t, "as #2 lacks its conflict answer again, after 9 minutes with it,")
	w.stepAfter(t, mergebot.LandingWaitLimit-time.Second)
	w.requireOpen(t, "a second before the limit of #2's new wait,")
	w.stepAfter(t, time.Second)
	w.requireLeft(t, 2, "no merge for 10 minutes: the merge window still reads whether #2 conflicts")
}
