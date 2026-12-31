package mergewindow_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func factWaitRig(t *testing.T) *verdictRig {
	t.Helper()
	r := newVerdictRig(t)
	r.h.Clock = clocktest.New(r.h.Clock.Now().UTC().Truncate(time.Microsecond))
	r.h.Evaluator.Clock = r.h.Clock
	return r
}

func (r *verdictRig) later(d time.Duration) time.Time {
	r.h.Clock.Advance(d)
	r.h.Exec(`update merge_window_repositories set read_at = $1`, r.h.Clock.Now())
	return r.h.Pass()
}

func (r *verdictRig) requireNoRun(t *testing.T, step, head string) {
	t.Helper()
	if run, ok := r.h.GitHub.LatestCheckRun(head); ok {
		t.Fatalf("%s: the head has the check run %+v, want none", step, run)
	}
}

func (r *verdictRig) requireRun(t *testing.T, step, head, conclusion, title string) mergewindowtest.PostedCheckRun {
	t.Helper()
	run, ok := r.h.GitHub.LatestCheckRun(head)
	if !ok || run.Conclusion != conclusion || !strings.HasPrefix(run.Title, title) {
		t.Fatalf("%s: the head's check run is %+v (posted %t), want %s titled %q", step, run, ok, conclusion, title)
	}
	return run
}

func (r *verdictRig) requireNotJudged(t *testing.T, step string, n int, fact string) {
	t.Helper()
	if v, ok := r.verdict(t, n); !ok || v.Kind != mergewindow.NotJudged || len(v.Unread) == 0 || !strings.HasPrefix(v.Unread[0], fact) {
		t.Fatalf("%s: #%d's verdict is %+v (judged %t), want Not judged on %q", step, n, v, ok, fact)
	}
}

// A fact Dispatch has not read writes nothing to the check run until it has been missing for
// GitHubReadBound: a head with no check run gets none, a posted one stays, and the pass asks to run
// again at the moment the fact reaches the bound. Then the window posts Not judged. It holds for
// the pull request's own fact, the conflict worker's answer and the merge bot's facts here, and for
// another pull request's in TestTheBoundCountsForEachFactAlone.
//
// Fails where only a peer's fact waits: the window posts Not judged in the first pass.
func TestAMissingFactPostsNotJudgedOnlyAfterTheBound(t *testing.T) {
	t.Parallel()
	const bound = mergewindow.GitHubReadBound

	t.Run("the pull request's own fact, at a head with no check run", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
		r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
		r.h.Approve(1, head)
		start := r.h.Clock.Now()
		r.h.Pass()
		r.requireNotJudged(t, "the first pass", 1, "the required checks of #1")
		r.requireNoRun(t, "the first pass", head)
		if due := r.later(bound - time.Second); due.IsZero() || due.After(start.Add(bound)) {
			t.Errorf("the pass a second before the bound asks to run again at %s, want no later than %s, when the fact reaches it", due, start.Add(bound))
		}
		r.requireNoRun(t, "a second before the bound", head)
		r.later(time.Second)
		r.requireRun(t, "at the bound", head, "failure", "Not judged: #1 waits for its required checks")
	})

	t.Run("the pull request's own fact, read in time", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
		r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
		r.h.Approve(1, head)
		r.h.Pass()
		r.h.Settle(1, head)
		r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
		r.pass(true)
		r.requireRun(t, "once its checks are read", head, "success", freeTitle(1))
		if posted := r.h.Posted(); len(posted) != 1 {
			t.Errorf("the window posted %+v, want the success alone", posted)
		}
	})

	t.Run("the merge bot's facts, at a head with a check run", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		head := r.open(1, "ACME-1", true, "s.txt")
		r.pass(true)
		before := r.requireRun(t, "the first pass", head, "success", freeTitle(1))
		r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
		r.later(time.Second)
		r.requireNotJudged(t, "with the bot's facts unread", 1, "the merge bot's groups")
		if after := r.requireRun(t, "with the bot's facts unread", head, "success", freeTitle(1)); after.ID != before.ID {
			t.Errorf("the check run changed from %+v to %+v", before, after)
		}
		r.later(bound)
		r.requireRun(t, "at the bound", head, "failure", "Not judged: #1 waits for the merge bot's groups")
	})

	t.Run("the conflict worker's answer", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		r.issue("ACME-2", "ACME", 2, "0020")
		worker := r.h.Evaluator.Worker
		down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
		t.Cleanup(down.Close)
		r.h.Evaluator.Worker = conflicts.NewClient(down.URL, down.Client())
		top := r.open(1, "ACME-1", true, "s.txt")
		low := r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		r.requireRun(t, "with the worker down", top, "success", freeTitle(1))
		r.requireNotJudged(t, "with the worker down", 2, "the conflict of #2 with #1")
		r.requireNoRun(t, "with the worker down", low)
		r.later(bound)
		r.requireRun(t, "with the worker down for the bound", low, "failure", "Not judged: #2 waits for its conflict with #1")
		r.h.Evaluator.Worker = worker
		r.later(time.Minute)
		r.requireRun(t, "with the worker back", low, "failure", "Held by #1")
	})
}

// The bound counts for each fact, not for each head. On a busy repository a different peer has
// just been pushed at each pass, so a head can lack one fact or another for as long as pushes come,
// while no fact is missing for long.
//
// Fails where the bound counts from the head's first missing fact: the third push posts Not judged.
func TestTheBoundCountsForEachFactAlone(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 3, "0050")
	subject := r.open(1, "ACME-1", true, "s.txt")
	opened := map[int]string{}
	for n := 2; n <= 5; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		r.issue(key, "ACME", 1, fmt.Sprintf("001%d", n))
		opened[n] = r.open(n, key, true, fmt.Sprintf("other%d.txt", n))
	}
	r.pass(true)
	before := r.requireRun(t, "the first pass", subject, "success", freeTitle(1))

	for n := 2; n <= 5; n++ {
		if n > 2 {
			apart := r.h.Commit(opened[n-1], "leaves the subject's file again", map[string]string{fmt.Sprintf("other%d.txt", n-1): "again\n"})
			r.h.Push(n-1, apart)
			r.h.Settle(n-1, apart)
			r.h.Approve(n-1, apart)
		}
		r.h.PushUnread(n, r.h.Commit(opened[n], "edits the subject's file", map[string]string{"s.txt": "peer\n"}))
		r.h.Pass()
		r.requireNotJudged(t, fmt.Sprintf("the push of #%d", n), 1, fmt.Sprintf("the GitHub facts of #%d", n))
		r.later(10 * time.Minute)
		if after := r.requireRun(t, fmt.Sprintf("ten minutes after the push of #%d", n), subject, "success", freeTitle(1)); after.ID != before.ID {
			t.Fatalf("the push of #%d changed the check run from %+v to %+v", n, before, after)
		}
	}
	r.later(mergewindow.GitHubReadBound - 10*time.Minute)
	r.requireRun(t, "one fact missing for the bound", subject, "failure", "Not judged: #1 waits for whether #5 holds it; the GitHub facts of #5")
}

func missingFactRig(t *testing.T) (*verdictRig, *heldLabels) {
	t.Helper()
	r := factWaitRig(t)
	labels := &heldLabels{h: r.h}
	r.h.Evaluator.CIGate, r.h.Evaluator.Labels = []string{mergewindowtest.Repo}, labels
	return r, labels
}

// TestMergeWindowMissingFact: Dispatch lacks a fact that a decision needs, here the checks of a
// new head of another pull request. A push delivers that head; then each case moves the clock and
// delivers no event.
//
//   - kept_until_15_minutes: #1 holds #2, and #1 is pushed with its checks unread. Until the fact
//     has been missing for GitHubReadBound (15 minutes), the fake GitHub takes no write to #2's
//     check run, and its merge-window:held label gets no write. A pass that another wake
//     runs comes 67 seconds after the push, off the evaluator's own five-minute steps. Then each
//     pass runs at the moment the pass before it asks for, as the evaluator's loop runs them, and
//     the first pass at or after the bound runs at the bound: there the check says "Not judged"
//     and names the fact, and the label goes. Fails where the check or the label changes before
//     the bound, or where no pass is asked for at the bound.
//   - times_do_not_add: the checks of #2 are missing for ten minutes, then read, and the checks
//     of #3 are missing for ten minutes more. The check of #1 stays. It says "Not judged" once the
//     checks of #3 alone have been missing for the bound. Fails where the wait adds the times of
//     the two facts.
//   - only_where_needed: #3 conflicts with neither #1 nor #2, so it does not need #1's checks.
//     #2's posted "Held by #1" stays until the bound and then changes, and #3's check run and
//     label stay as they are. Fails where a pull request that does not need the fact changes.
//   - bot_takes_nothing_on_kept_check: #1's passing check stays while whether #2 holds it is not
//     read, and the group the merge bot builds from the pass (mergebot.Build) does not hold #1.
//     The control is the pass before #2's push, whose group holds #1.
func TestMergeWindowMissingFact(t *testing.T) {
	t.Parallel()
	const bound = mergewindow.GitHubReadBound
	held := "Not judged: #2 waits for whether #1 holds it; the checks of #1"
	type postedRun struct {
		run    mergewindowtest.PostedCheckRun
		writes int
	}
	writes := func(r *verdictRig, head string) int {
		n := 0
		for _, p := range r.h.GitHub.Posted() {
			if p.Head == head {
				n++
			}
		}
		return n
	}
	posted := func(t *testing.T, r *verdictRig, step, head, conclusion, title string) postedRun {
		t.Helper()
		return postedRun{r.requireRun(t, step, head, conclusion, title), writes(r, head)}
	}
	keeps := func(t *testing.T, r *verdictRig, step, head string, before postedRun) {
		t.Helper()
		after := r.requireRun(t, step, head, before.run.Conclusion, before.run.Title)
		if after != before.run || writes(r, head) != before.writes {
			t.Fatalf("%s: the check run is %+v after %d writes to the head, want %+v after %d", step, after, writes(r, head), before.run, before.writes)
		}
	}

	t.Run("kept_until_15_minutes", func(t *testing.T) {
		t.Parallel()
		r, labels := missingFactRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		holder := r.open(1, "ACME-1", true, "s.txt")
		lower := r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		r.requireHeld(t, "the first pass", 2, 1)
		requireWrites(t, "the first pass", labels, "add "+mergewindowtest.Repo+" #2")
		before := posted(t, r, "the first pass", lower, "failure", "Held by #1")
		r.h.PushUnread(1, r.h.Commit(holder, "#1 edits s.txt again", map[string]string{"s.txt": "#1 again\n"}))
		start := r.h.Clock.Now()
		r.h.Pass()
		r.requireNotJudged(t, "the push of #1", 2, "the checks of #1")
		keeps(t, r, "the push of #1", lower, before)
		requireWrites(t, "the push of #1", labels)
		due := r.later(67 * time.Second)
		keeps(t, r, "a pass that another wake runs", lower, before)
		requireWrites(t, "a pass that another wake runs", labels)
		for passes := 1; ; passes++ {
			now := r.h.Clock.Now()
			if passes > 100 || !due.After(now) || due.After(start.Add(bound)) && now.Before(start.Add(bound)) {
				t.Fatalf("pass %d at %s asks for the next pass at %s; want a later moment, and none past %s, when the fact reaches the bound",
					passes, now, due, start.Add(bound))
			}
			due = r.later(due.Sub(now))
			step := fmt.Sprintf("the pass asked for at %s", r.h.Clock.Now().Sub(start))
			if r.h.Clock.Now().Before(start.Add(bound)) {
				keeps(t, r, step, lower, before)
				requireWrites(t, step, labels)
				continue
			}
			r.requireRun(t, step, lower, "failure", held)
			requireWrites(t, step, labels, "remove "+mergewindowtest.Repo+" #2")
			break
		}
	})

	t.Run("times_do_not_add", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 3, "0050")
		subject := r.open(1, "ACME-1", true, "s.txt")
		opened := map[int]string{}
		for n := 2; n <= 3; n++ {
			key := fmt.Sprintf("ACME-%d", n)
			r.issue(key, "ACME", 1, fmt.Sprintf("001%d", n))
			opened[n] = r.open(n, key, true, fmt.Sprintf("other%d.txt", n))
		}
		r.pass(true)
		before := posted(t, r, "the first pass", subject, "success", freeTitle(1))
		r.h.PushUnread(2, r.h.Commit(opened[2], "edits the subject's file", map[string]string{"s.txt": "peer\n"}))
		r.h.Pass()
		r.requireNotJudged(t, "the push of #2", 1, "the checks of #2")
		r.later(10 * time.Minute)
		keeps(t, r, "the checks of #2 missing for ten minutes", subject, before)
		apart := r.h.Commit(opened[2], "leaves the subject's file again", map[string]string{"other2.txt": "again\n"})
		r.h.Push(2, apart)
		r.h.Settle(2, apart)
		r.h.Approve(2, apart)
		r.h.PushUnread(3, r.h.Commit(opened[3], "edits the subject's file", map[string]string{"s.txt": "peer\n"}))
		r.h.Pass()
		r.requireNotJudged(t, "the push of #3", 1, "the checks of #3")
		r.later(10 * time.Minute)
		keeps(t, r, "twenty minutes of missing facts, ten of each", subject, before)
		r.later(bound - 10*time.Minute)
		r.requireRun(t, "the checks of #3 missing for the bound", subject, "failure", "Not judged: #1 waits for whether #3 holds it; the checks of #3")
	})

	t.Run("only_where_needed", func(t *testing.T) {
		t.Parallel()
		r, labels := missingFactRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.issue("ACME-3", "ACME", 3, "T")
		holder := r.open(1, "ACME-1", true, "s.txt")
		lower := r.open(2, "ACME-2", true, "s.txt")
		other := r.open(3, "ACME-3", true, "t.txt")
		r.pass(true)
		r.requireHeld(t, "the first pass", 2, 1)
		r.requireFree(t, "the first pass", 3)
		requireWrites(t, "the first pass", labels, "add "+mergewindowtest.Repo+" #2")
		heldBefore := posted(t, r, "the first pass", lower, "failure", "Held by #1")
		before := posted(t, r, "the first pass", other, "success", freeTitle(3))
		r.h.PushUnread(1, r.h.Commit(holder, "#1 edits s.txt again", map[string]string{"s.txt": "#1 again\n"}))
		r.h.Pass()
		r.requireNotJudged(t, "the push of #1", 2, "the checks of #1")
		keeps(t, r, "the push of #1", lower, heldBefore)
		keeps(t, r, "the push of #1", other, before)
		r.later(bound)
		r.requireRun(t, "at the bound", lower, "failure", held)
		r.requireFree(t, "at the bound", 3)
		keeps(t, r, "at the bound", other, before)
		requireWrites(t, "at the bound", labels, "remove "+mergewindowtest.Repo+" #2")
	})

	t.Run("bot_takes_nothing_on_kept_check", func(t *testing.T) {
		t.Parallel()
		r := factWaitRig(t)
		r.issue("ACME-1", "ACME", 2, "M")
		r.issue("ACME-2", "ACME", 1, "A")
		subject := r.open(1, "ACME-1", true, "s.txt")
		peer := r.open(2, "ACME-2", true, "t.txt")
		r.pass(true)
		before := posted(t, r, "the first pass", subject, "success", freeTitle(1))
		takes := func(step string) bool {
			t.Helper()
			e, s := r.last(t)
			if !slices.ContainsFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 }) {
				t.Fatalf("%s: the pass's snapshot holds no #1", step)
			}
			g := mergebot.Build(mergebot.Input{Repo: s.Repo, Now: r.h.Clock.Now(), Mode: mergebot.ModePrint, Snapshot: s, Evaluation: e,
				Results: map[int]mergebot.IssueResults{1: {Read: true}, 2: {Read: true}}, Size: 4})
			return slices.ContainsFunc(g.Members, func(m mergebot.Member) bool { return m.Number == 1 })
		}
		if !takes("the first pass") {
			t.Fatal("the control: the merge bot's group does not hold #1 at its passing check before any fact is missing")
		}
		r.h.PushUnread(2, r.h.Commit(peer, "#2 edits s.txt", map[string]string{"s.txt": "#2\n"}))
		r.h.Pass()
		r.requireNotJudged(t, "the push of #2", 1, "the checks of #2")
		for _, step := range []string{"the push of #2", "a second before the bound"} {
			if step == "a second before the bound" {
				r.later(bound - time.Second)
			}
			keeps(t, r, step, subject, before)
			if takes(step) {
				t.Fatalf("%s: the merge bot's group holds #1 on its kept check, though whether #2 holds it is not read", step)
			}
		}
	})
}

// The time a fact has been missing from is the repository's, not a process's: replicas take the
// passes in turn, and a worker restarts at each deploy.
//
// Fails where each process keeps its own times: the second replica posts nothing at the bound, and
// the first one posts Not judged for a fact that was missing for a moment, long after it last was.
func TestTheBoundCountsAcrossReplicas(t *testing.T) {
	t.Parallel()
	const bound = mergewindow.GitHubReadBound
	twoReplicas := func(t *testing.T) (r *verdictRig, first, second *mergewindow.Evaluator, head string) {
		r = factWaitRig(t)
		r.issue("ACME-1", "ACME", 1, "0010")
		head = r.open(1, "ACME-1", true, "s.txt")
		r.pass(true)
		r.requireRun(t, "the first pass", head, "success", freeTitle(1))
		first = r.h.Evaluator
		second = replica(first)
		second.Bot, second.ClaimRepos, second.OnEvaluation = first.Bot, first.ClaimRepos, first.OnEvaluation
		first.Bot = botWithNoFacts{first.Bot}
		return r, first, second, head
	}

	t.Run("a fact one replica found missing reaches the bound in the other's pass", func(t *testing.T) {
		t.Parallel()
		r, first, second, head := twoReplicas(t)
		second.Bot = first.Bot
		r.later(time.Second)
		r.requireNotJudged(t, "the first replica's pass", 1, "the merge bot's groups")
		r.h.Evaluator = second
		r.later(bound - time.Second)
		r.requireRun(t, "the second replica's pass a second before the bound", head, "success", freeTitle(1))
		r.later(time.Second)
		r.requireRun(t, "the second replica's pass at the bound", head, "failure", "Not judged: #1 waits for the merge bot's groups")
	})

	t.Run("a fact the other replica read counts afresh", func(t *testing.T) {
		t.Parallel()
		r, first, second, head := twoReplicas(t)
		r.later(time.Second)
		r.requireNotJudged(t, "the first replica's pass", 1, "the merge bot's groups")
		r.h.Evaluator = second
		r.later(5 * time.Minute)
		r.requireFree(t, "the second replica's pass", 1)
		r.h.Evaluator = first
		r.later(bound)
		r.requireNotJudged(t, "the first replica's next pass", 1, "the merge bot's groups")
		r.requireRun(t, "the first replica's next pass", head, "success", freeTitle(1))
	})
}

// A pass that cannot read the merge bot's facts need not name the facts missing before it, so their
// times go on.
//
// Fails where that pass drops them: the required checks of #1 count from the pass after it, and nothing is
// posted at the bound.
func TestAPassWithoutTheBotsFactsKeepsTheOtherTimes(t *testing.T) {
	t.Parallel()
	const bound = mergewindow.GitHubReadBound
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
	r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
	r.h.Approve(1, head)
	r.h.Pass()
	r.requireNotJudged(t, "the first pass", 1, "the required checks of #1")
	bot := r.h.Evaluator.Bot
	r.h.Evaluator.Bot = botWithNoFacts{bot}
	r.later(10 * time.Minute)
	r.requireNotJudged(t, "with the bot's facts unread", 1, "the merge bot's groups")
	r.h.Evaluator.Bot = bot
	r.later(time.Minute)
	r.requireNotJudged(t, "with the bot's facts read again", 1, "the required checks of #1")
	r.requireNoRun(t, "with the bot's facts read again", head)
	r.later(bound - 11*time.Minute)
	r.requireRun(t, "at the bound", head, "failure", "Not judged: #1 waits for its required checks")
}

// A pass that cannot read the merge bot's facts names other facts than those where a pull request
// lacks more facts than a replay takes, and each of them has the bound from that pass too.
//
// Fails where that pass records the bot's fact alone: the others have no time, count as missing for
// ever, and #9's success becomes Not judged at once.
func TestAPassWithoutTheBotsFactsWaitsForTheOtherFactsItNames(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-9", "ACME", 1, "0090")
	head := r.open(9, "ACME-9", true, "s.txt")
	r.pass(true)
	r.requireRun(t, "alone", head, "success", freeTitle(9))
	for n := 1; n <= 5; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		r.issue(key, "ACME", 1, fmt.Sprintf("00%d0", n))
		peer := r.h.Commit(r.base, fmt.Sprintf("#%d edits s.txt", n), map[string]string{"s.txt": fmt.Sprintf("#%d\n", n)})
		r.h.OpenLinked(n, key, peer, fmt.Sprintf("b%d", n), "main")
		r.h.Approve(n, peer)
	}
	r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
	r.later(time.Second)
	r.requireNotJudged(t, "with five peers and the bot's facts unread", 9, "the required checks of #1")
	r.requireRun(t, "with five peers and the bot's facts unread", head, "success", freeTitle(9))
	r.later(mergewindow.GitHubReadBound)
	r.requireRun(t, "at the bound", head, "failure", "Not judged: #9 waits for the required checks of #1")
}

// A hold the worker confirmed is posted at once and named, also while another conflict question of
// the pull request has no answer. The verdict stays Not judged, since what reads a hold's holders
// takes them as the whole list.
//
// Fails where the unanswered question makes the head wait: #3's success stays.
func TestAKnownHoldIsPostedWhileAnotherQuestionHasNoAnswer(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	files := map[int]string{1: "s.txt", 2: "t.txt", 3: "s.txt t.txt"}
	head := map[int]string{}
	for n := 1; n <= 3; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		r.issue(key, "ACME", n, fmt.Sprintf("00%d0", n))
		head[n] = r.open(n, key, n == 3, strings.Fields(files[n])...)
	}
	r.pass(true)
	r.requireRun(t, "before #1 and #2 are approved", head[3], "success", freeTitle(3))

	worker := r.h.Evaluator.Worker
	r.h.Evaluator.Worker = workerWithoutAnswersOn(t, worker, head[2])
	r.h.Approve(1, head[1])
	r.h.Approve(2, head[2])
	r.later(time.Second)
	r.requireNotJudged(t, "with no answer about #2", 3, "the conflict of #3 with #2")
	run := r.requireRun(t, "with no answer about #2", head[3], "failure", "Held by #1")
	if run.Title != "Held by #1" || !strings.Contains(run.Summary, "#1 merges first") || !strings.Contains(run.Summary, "Not read yet: the conflict of #3 with #2") {
		t.Errorf("the check run is %+v, want it to name #1 as the holder and the question with no answer", run)
	}
	r.h.Evaluator.Worker = worker
	r.later(time.Minute)
	r.requireHeld(t, "with every answer", 3, 1, 2)
	r.requireRun(t, "with every answer", head[3], "failure", "Held by #1, #2")
}

// The check run names a holder of a pull request that is Not judged only where nothing unread can lift
// the hold: a pull request above it in its stack can lend it a higher rank once its facts are read,
// and another at its head can free the head.
func TestOnlyAHoldNoUnreadFactCanLiftIsNamed(t *testing.T) {
	t.Parallel()
	codeOwnersUnread := unreadChecks
	unreadPeers := func(peers int, with ...func(*mergewindow.PullRequest)) []mergewindow.PullRequest {
		prs := []mergewindow.PullRequest{pull(1, issueAt("ACME", 5)), pull(3, issueAt("ACME", 90), with...)}
		for n := 10; n < 10+peers; n++ {
			prs = append(prs, pull(n, issueAt("ACME", n), codeOwnersUnread))
		}
		return prs
	}
	unreadPeerEdges := []edge{{headOf(3), headOf(1)}}
	for n := 10; n < 20; n++ {
		unreadPeerEdges = append(unreadPeerEdges, edge{headOf(3), headOf(n)})
	}
	for _, row := range []struct {
		name       string
		prs        []mergewindow.PullRequest
		edges      []edge
		unanswered []edge
		subject    int
		title      string
	}{
		{"alone at its head, one question unanswered",
			[]mergewindow.PullRequest{pull(1, issueAt("ACME", 5)), pull(2, issueAt("ACME", 6)), pull(3, issueAt("ACME", 90))},
			[]edge{{headOf(3), headOf(1)}}, []edge{{headOf(3), headOf(2)}}, 3, "Held by #1"},
		{"a layer below an upper layer with an unread fact",
			[]mergewindow.PullRequest{pull(21, issueAt("ACME", 40), layerOf(9, "main")), pull(22, issueAt("ACME", 5), layerOf(9, "b21"), codeOwnersUnread),
				pull(23, issueAt("ACME", 20)), pull(24, issueAt("ACME", 21))},
			[]edge{{headOf(21), headOf(23)}}, []edge{{headOf(21), headOf(24)}}, 21, "Not judged: "},
		{"a layer above a lower layer with an unread fact",
			[]mergewindow.PullRequest{pull(20, issueAt("ACME", 5)), pull(30, issueAt("ACME", 10), layerOf(7, "main"), codeOwnersUnread), pull(31, issueAt("ACME", 10), layerOf(7, "b30"))},
			[]edge{{headOf(30), headOf(20)}}, []edge{{headOf(31), headOf(20)}}, 31, "Not judged: "},
		{"a stack whose facts are all read",
			[]mergewindow.PullRequest{pull(20, issueAt("ACME", 5)), pull(30, issueAt("ACME", 10), layerOf(7, "main")), pull(31, issueAt("ACME", 10), layerOf(7, "b30"))},
			[]edge{{headOf(30), headOf(20)}}, []edge{{headOf(31), headOf(20)}}, 31, "Held by #20"},
		{"a head another pull request shares",
			[]mergewindow.PullRequest{pull(20, issueAt("ACME", 5)), pull(30, issueAt("ACME", 10), layerOf(7, "main")), pull(31, issueAt("ACME", 10), layerOf(7, "b30")),
				pull(33, issueAt("ACME", 10), atHead(headOf(31)))},
			[]edge{{headOf(30), headOf(20)}}, []edge{{headOf(31), headOf(20)}}, 31, "Not judged: "},
		{"more unread peers than a replay takes", unreadPeers(5), unreadPeerEdges, nil, 3, "Held by #1"},
		{"more unread peers than a replay takes, below an upper layer with an unread fact",
			append(unreadPeers(5, layerOf(9, "main")), pull(4, issueAt("ACME", 1), layerOf(9, "b3"), codeOwnersUnread)), unreadPeerEdges, nil, 3, "Not judged: "},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(row.prs...)
			given := answer(s, row.edges...)
			for key, a := range given {
				if slices.Contains(row.unanswered, edge{key.Head, key.Protected}) {
					given[key] = deadlineError(a.Question)
				}
			}
			h, v := verdictOf(t, mergewindow.Evaluate(s, given).Heads, row.subject)
			if v.Kind != mergewindow.NotJudged || h.Conclusion != "failure" || !strings.HasPrefix(h.Title, row.title) {
				t.Fatalf("#%d is kind %d in %+v, want Not judged in a failure titled %q", row.subject, v.Kind, h, row.title)
			}
			if v.Named != nil {
				t.Errorf("#%d's partial hold names %v; want unknown names for its copied holder and unread text", row.subject, v.Named)
			}
		})
	}
}

// Times of before a stop count for nothing after it: with the window off for an hour, nothing says
// that a fact missing on both sides of the hour was missing in it.
//
// Fails where the stored times have no end: the first pass after the stop posts Not judged.
func TestTheTimesOfBeforeAStopAreDropped(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.open(1, "ACME-1", true, "s.txt")
	r.pass(true)
	r.later(2 * time.Hour)
	r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
	r.later(time.Second)
	r.requireNotJudged(t, "before the stop", 1, "the merge bot's groups")
	r.later(time.Hour)
	r.requireNotJudged(t, "after the stop", 1, "the merge bot's groups")
	r.requireRun(t, "after the stop", head, "success", freeTitle(1))
	r.later(mergewindow.GitHubReadBound)
	r.requireRun(t, "at the bound after the stop", head, "failure", "Not judged: #1 waits for the merge bot's groups")
}

// A pass that cannot read the stored times posts nothing it is not sure of, has the
// repository judged again in a minute, and leaves the times as they were for the next pass that can.
//
// Fails without that minute: the input is complete until the facts, counted from the failed pass,
// reach the bound, so the pass a minute later judges nothing.
func TestAPassThatCannotReadTheTimesRunsAgainInAMinute(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
	r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
	r.h.Approve(1, head)
	r.h.Pass()
	r.requireNotJudged(t, "the first pass", 1, "the required checks of #1")
	r.h.Exec(`alter table merge_window_passes rename column missing_facts to missing_facts_away`)
	r.later(mergewindow.GitHubReadBound)
	r.requireNoRun(t, "without the times", head)
	r.h.Exec(`alter table merge_window_passes rename column missing_facts_away to missing_facts`)
	r.later(time.Minute)
	r.requireRun(t, "with the times again", head, "failure", "Not judged: #1 waits for its required checks")
}

// A pass that cannot write the stored times has the repository judged again in a minute too, and a
// fact first missed in it counts from that next pass.
//
// Fails without that minute: the next pass that judges the repository is the one at the bound, so
// the fact counts from there and nothing is posted.
func TestAPassThatCannotWriteTheTimesRunsAgainInAMinute(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
	r.h.OpenLinked(1, "ACME-1", head, "b1", "main")
	r.h.Approve(1, head)
	r.h.Exec(`create function refuse_missing_facts() returns trigger language plpgsql as $$ begin raise exception 'the column takes no write'; end $$`)
	r.h.Exec(`create trigger refuse_missing_facts before update of missing_facts on merge_window_passes for each row execute function refuse_missing_facts()`)
	r.h.Pass()
	r.requireNotJudged(t, "the pass that cannot write", 1, "the required checks of #1")
	r.requireNoRun(t, "the pass that cannot write", head)
	r.h.Exec(`drop trigger refuse_missing_facts on merge_window_passes`)
	r.later(time.Minute)
	r.requireNoRun(t, "a minute later", head)
	r.later(mergewindow.GitHubReadBound)
	r.requireRun(t, "a bound after that", head, "failure", "Not judged: #1 waits for its required checks")
}

func workerWithoutAnswersOn(t *testing.T, worker *conflicts.Client, protected string) *conflicts.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var asked conflicts.Request
		if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
			t.Errorf("read the request to the conflict worker: %v", err)
		}
		res, err := worker.Conflicts(req.Context(), asked)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		for k, a := range res.Answers {
			if a.Question.Protected == protected {
				res.Answers[k] = deadlineError(a.Question)
			}
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(server.Close)
	return conflicts.NewClient(server.URL, server.Client())
}

// Where a ruleset requires the window's check, a missing fact is posted at once: a success left
// standing there would let GitHub merge.
func TestARequiredCheckDoesNotWaitForAFact(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.open(1, "ACME-1", true, "s.txt")
	r.pass(true)
	r.requireRun(t, "the first pass", head, "success", freeTitle(1))
	r.h.Evaluator.Bot = botWithNoFacts{r.h.Evaluator.Bot}
	r.later(time.Second)
	r.requireRun(t, "with the bot's facts unread", head, "failure", "Not judged: #1 waits for the merge bot's groups")
}

type botWithNoFacts struct{ mergewindow.BotView }

func (botWithNoFacts) Facts(context.Context, mergewindow.Snapshot) (*mergewindow.BotFacts, error) {
	return nil, errors.New("canceling statement due to statement timeout")
}

// A read the window has owed one pull request for longer than GitHubReadBound posts Not judged at
// the first pass that sees it, naming since when: the fact was missing from the time the read was
// owed, so it waits no second bound. A read owed for less than the bound changes nothing.
//
// Fails where the wait counts from the first pass that sees the fact: that pass posts nothing.
func TestAReadOwedPastTheBoundPostsNotJudgedAtOnce(t *testing.T) {
	t.Parallel()
	r := factWaitRig(t)
	r.issue("ACME-1", "ACME", 1, "0010")
	head := r.open(1, "ACME-1", true, "s.txt")
	r.pass(true)
	r.requireRun(t, "the first pass", head, "success", freeTitle(1))
	owed := r.h.Clock.Now()
	r.h.Exec(`insert into merge_window_repairs (repo, number, reason, owed_at, read_owed) values ($1, 1, 'marker', $2, true)`, mergewindowtest.Repo, owed)
	r.later(mergewindow.GitHubReadBound - time.Second)
	r.requireRun(t, "a second before the bound", head, "success", freeTitle(1))
	r.later(2 * time.Second)
	r.requireRun(t, "past the bound", head, "failure",
		"Not judged: #1 waits for its GitHub facts, not read since "+owed.UTC().Format(time.RFC3339))
}
