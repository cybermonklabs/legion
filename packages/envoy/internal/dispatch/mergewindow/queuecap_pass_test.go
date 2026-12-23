package mergewindow_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func newCapHarness(t *testing.T) (*mergewindowtest.Harness, *writes, map[int]string, func(string)) {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
	base := h.Origin.SHA("main")
	heads := map[int]string{}
	for n, issue := range map[int]string{1: "ACME-1", 2: "ACME-2", 3: "ACME-3"} {
		heads[n] = h.Commit(base, issue+" edits its own file", map[string]string{issue + ".txt": issue + "\n"})
	}
	h.Issue("ACME-1", "ACME", 2, "0035")
	h.Issue("ACME-2", "ACME", 1, "0025")
	h.Issue("ACME-3", "ACME", 3, "0045")
	for n := 1; n <= 3; n++ {
		h.Open(n, []string{"", "ACME-1", "ACME-2", "ACME-3"}[n], heads[n], []string{"", "b1", "b2", "b3"}[n], "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	setting := func(value string) {
		t.Helper()
		caps, err := mergewindow.ParseQueueCaps(value, []string{mergewindowtest.Repo})
		if err != nil {
			t.Fatalf("ParseQueueCaps(%q): %v", value, err)
		}
		h.Evaluator.QueueCaps = caps
	}
	return h, &writes{h: h}, heads, setting
}

func TestTheEvaluatorPostsWhatTheQueueCapSettingDecides(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Pass()
	unread := "Not judged: the merge queue of o/r"
	w.require(t, "before a read of the queue", create(heads[1], "failure", unread), create(heads[2], "failure", unread), create(heads[3], "failure", unread))

	h.Reconcile()
	h.Pass()
	w.require(t, "an empty queue at a cap of 1", create(heads[2], "success", freeTitle(2)),
		retitle(heads[1], capTitle(1, 1)), retitle(heads[3], capTitle(3, 1)))

	group := h.Enqueue(2)
	h.Pass()
	posted := w.require(t, "#2 in the queue", retitle(heads[2], queuedTitle(2)), create(group, "success", mergeGroupTitle),
		patch(heads[1]), patch(heads[3]))
	for k, p := range posted {
		if p.Method == http.MethodPatch && slices.ContainsFunc(posted[k+1:], func(later mergewindowtest.PostedCheckRun) bool { return later.Method == http.MethodPost }) {
			t.Fatalf("#2 in the queue: the pass patched %s before a create; posted %+v", p.Head, posted)
		}
		if p.Method == http.MethodPatch && p.Head != heads[2] && !strings.Contains(p.Summary, "the queue holds 1 entry and its cap is 1") {
			t.Fatalf("#2 in the queue: the patch of %s says %q, want the queue's new length", p.Head, p.Summary)
		}
	}

	setting("o/r=3")
	h.Pass()
	w.require(t, "the cap raised to 3", create(heads[1], "success", freeTitle(1)), create(heads[3], "success", freeTitle(3)))
}

func TestTheEvaluatorKeepsHalfOfEachPostBoundForCreates(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	h.Pass()
	w.require(t, "an empty queue at a cap of 1", create(heads[2], "success", freeTitle(2)),
		create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))
	now := h.Clock.Now()
	backlog(t, h, 2)
	stale, fresh := heads[1], heads[3]
	if stale < fresh {
		stale, fresh = fresh, stale
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_verdicts set posted_at = $2 where head_sha = $1`, stale, now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	group := h.Enqueue(2)
	h.Pass()
	w.require(t, "creates beside a full patch backlog", retitle(heads[2], queuedTitle(2)), create(group, "success", mergeGroupTitle), patch(stale))
	h.Clock.Advance(time.Minute + time.Second)
	h.Pass()
	w.require(t, "the backlog out of the hour", patch(fresh))
}

func TestAnAdoptedRunIsPostedWhenThePassAdoptsIt(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: heads[1], Conclusion: "failure", LoseResponse: true})
	h.Pass()
	w.require(t, "an empty queue at a cap of 1, #1's answer lost", create(heads[2], "success", freeTitle(2)),
		create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))
	if _, _, _, ok := published(t, h, heads[1]); ok {
		t.Fatal("#1's lost create left a posted row, so the pass adopts nothing")
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_verdicts set posted_at = $2 where head_sha = $1`, heads[3], h.Clock.Now().Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	backlog(t, h, 2)
	group := h.Enqueue(2)
	h.Pass()
	w.require(t, "#2 in the queue", retitle(heads[2], queuedTitle(2)), create(group, "success", mergeGroupTitle), patch(heads[3]))
	h.Clock.Advance(time.Minute + time.Second)
	h.Pass()
	w.require(t, "the backlog out of the hour", patch(heads[1]))
}

func TestTheEvaluatorPostsTheStayPatchOfAWaitsRunOnTheWholeBound(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	h.Pass()
	w.require(t, "an empty queue at a cap of 1", create(heads[2], "success", freeTitle(2)),
		create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))
	now := h.Clock.Now()
	group := h.Enqueue(1)
	h.GitHub.HideQueuePulls()
	h.Reconcile()
	backlog(t, h, 2)
	if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_verdicts set posted_at = $2 where head_sha = $1`, heads[3], now.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	h.Pass()
	posted := w.require(t, "a stay at #1's waiting head beside #3's older wait", create(heads[2], "failure", capTitle(2, 1)),
		create(group, "success", mergeGroupTitle), patch(heads[1]))
	for _, p := range posted {
		if p.Method == http.MethodPatch && !strings.Contains(p.Summary, "keeps the result it was given at this commit") {
			t.Fatalf("the patch of #1's head says %q, want a stay's summary", p.Summary)
		}
	}
	if conclusion, title, _, ok := published(t, h, heads[1]); !ok || conclusion != "failure" || title != capTitle(1, 1) {
		t.Fatalf("#1's head holds %q %q (%t), want its wait's run kept", conclusion, title, ok)
	}
}

func backlog(t *testing.T, h *mergewindowtest.Harness, creates int) {
	t.Helper()
	now := h.Clock.Now()
	var spent int
	if err := h.Store.Pool.QueryRow(t.Context(), `select count(*) from merge_window_post_attempts where installation = 'installation:1' and attempted_at > $1`,
		now.Add(-time.Hour)).Scan(&spent); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Store.Pool.Exec(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved, creates_run)
		select 'installation:1', $1, 'o/other', lpad(to_hex(n), 40, '0'), false, false from generate_series(1, $2) n`,
		now.Add(-59*time.Minute), mergewindow.CapWaitPostsPerHour-spent-creates-1); err != nil {
		t.Fatal(err)
	}
}

type twoRepositories struct {
	h       *mergewindowtest.Harness
	w       *writes
	heads   map[int]string
	queues  map[string][]mergewindow.QueueEntry
	loading func(repo string)
}

func newTwoRepositories(t *testing.T) *twoRepositories {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
	h.Origin.Serve(t, "o/s")
	repos := []string{mergewindowtest.Repo, "o/s"}
	x := &twoRepositories{h: h, w: &writes{h: h}, heads: map[int]string{}, queues: map[string][]mergewindow.QueueEntry{
		repos[0]: {{Number: 90, Head: headOf(90), Position: 1}},
		repos[1]: {{Number: 91, Head: headOf(91), Position: 1}},
	}}
	for n := 1; n <= 4; n++ {
		x.open(n)
	}
	members := map[string][]int{repos[0]: {1, 2}, repos[1]: {3, 4, 5}}
	caps, err := mergewindow.ParseQueueCaps("o/r=1,o/s=1", repos)
	if err != nil {
		t.Fatal(err)
	}
	h.Evaluator.Repos, h.Evaluator.QueueCaps = repos, caps
	h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		if x.loading != nil {
			x.loading(repo)
		}
		s, err := delivery.NewAttributor().LoadWindowSnapshot(ctx, h.Store.Pool, mergewindowtest.Repo, now)
		if err != nil {
			return s, err
		}
		s.Repo, s.Queue, s.QueueUnread = repo, x.queues[repo], ""
		s.PullRequests = slices.DeleteFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return !slices.Contains(members[repo], p.Number) })
		return s, nil
	}
	return x
}

func (x *twoRepositories) open(n int) {
	key := fmt.Sprintf("ACME-%d", n)
	base := x.h.Origin.SHA("main")
	x.heads[n] = x.h.Commit(base, key+" edits its own file", map[string]string{key + ".txt": key + "\n"})
	x.h.Issue(key, "ACME", min(n-1, 3), fmt.Sprintf("M%d", n))
	x.h.Open(n, key, x.heads[n], fmt.Sprintf("b%d", n), "main")
	x.h.Approve(n, x.heads[n])
	x.h.Settle(n, x.heads[n])
}

func (x *twoRepositories) grow(repos ...string) {
	for _, repo := range repos {
		x.queues[repo] = append(x.queues[repo], mergewindow.QueueEntry{Number: 92, Head: headOf(92), Position: len(x.queues[repo]) + 1})
	}
}

func TestTheEvaluatorPostsEveryCreateBeforeAnyPatchAndPatchesStalestFirstAcrossRepositories(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newTwoRepositories(t)
	h, w, heads := x.h, x.w, x.heads
	h.Pass()
	w.require(t, "every pull request waiting", create(heads[1], "failure", capTitle(1, 1)), create(heads[2], "failure", capTitle(2, 1)),
		create(heads[3], "failure", capTitle(3, 1)), create(heads[4], "failure", capTitle(4, 1)))
	now := h.Clock.Now()
	for k, n := range []int{3, 1, 4, 2} {
		if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_verdicts set posted_at = $2 where head_sha = $1`, heads[n], now.Add(time.Duration(k*2-10)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	x.grow(mergewindowtest.Repo, "o/s")
	x.open(5)
	backlog(t, h, 1)
	h.Pass()
	posted := w.require(t, "both queues grown, #5 open, one attempt in the share", create(heads[5], "failure", capTitle(5, 1)), patch(heads[3]))
	if posted[0].Method != http.MethodPost {
		t.Fatalf("the pass patched %s before it created #5's run", posted[0].Head)
	}
	h.Clock.Advance(time.Minute + time.Second)
	h.Pass()
	posted = w.require(t, "the backlog out of the hour", patch(heads[1]), patch(heads[4]), patch(heads[2]))
	if order := []string{posted[0].Head, posted[1].Head, posted[2].Head}; !slices.Equal(order, []string{heads[1], heads[4], heads[2]}) {
		t.Fatalf("the pass patched %v, want #1, #4 and #2 in the order their runs were last posted", order)
	}
}

func TestTheEvaluatorReadsTheCheckTokenAgainBeforeARepositorysPatches(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newTwoRepositories(t)
	h, w, heads := x.h, x.w, x.heads
	h.Pass()
	created := w.require(t, "every pull request waiting", create(heads[1], "failure", capTitle(1, 1)), create(heads[2], "failure", capTitle(2, 1)),
		create(heads[3], "failure", capTitle(3, 1)), create(heads[4], "failure", capTitle(4, 1)))
	first := created[slices.IndexFunc(created, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == heads[1] })].Token
	x.grow(mergewindowtest.Repo)
	x.loading = func(repo string) {
		if repo == "o/s" {
			h.Clock.Advance(59*time.Minute + 30*time.Second)
			x.loading = nil
		}
	}
	h.Pass()
	for _, p := range w.require(t, "o/r's queue grown while o/s is judged", patch(heads[1]), patch(heads[2])) {
		if p.Token == first || !h.GitHub.Minted(p.Token) {
			t.Fatalf("o/r's patch of %s carried the token minted an hour ago (%t) or one the fake did not mint", p.Head, p.Token == first)
		}
	}
}

func TestTheEvaluatorLogsAMissingChecksWriteOnceWhicheverMintFindsIt(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newTwoRepositories(t)
	h := x.h
	var logged logtest.Buffer
	h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	noChecksWrite := func() int {
		t.Helper()
		logs := 0
		for _, record := range logtest.JSONLines(t, logged.String()) {
			if record["level"] == "ERROR" && record["permission"] == "checks" && record["repository"] == mergewindowtest.Repo {
				logs++
			}
		}
		return logs
	}
	h.Pass()
	x.grow(mergewindowtest.Repo)
	x.loading = func(repo string) {
		if repo == "o/s" {
			h.Clock.Advance(59*time.Minute + 30*time.Second)
			h.GitHub.SetChecksPermission("read")
			h.Evaluator.GitHub = h.GitHubClient()
			x.loading = nil
		}
	}
	h.Pass()
	if logs := noChecksWrite(); logs != 1 {
		t.Fatalf("the pass whose mint before o/r's patches found Checks write gone logged %d errors naming it for o/r, want one:\n%s", logs, logged.String())
	}
	h.Clock.Advance(time.Minute + time.Second)
	h.Pass()
	if logs := noChecksWrite(); logs != 1 {
		t.Fatalf("after the next pass's mint at o/r's start found Checks write gone too, o/r has %d errors naming it, want still one:\n%s", logs, logged.String())
	}
}

func TestEvaluatorPostOrderRenewsNoTokenInsideAnotherReplicasMintRetry(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newTwoRepositories(t)
	h, w, heads := x.h, x.w, x.heads
	h.Pass()
	created := w.require(t, "every pull request waiting", create(heads[1], "failure", capTitle(1, 1)), create(heads[2], "failure", capTitle(2, 1)),
		create(heads[3], "failure", capTitle(3, 1)), create(heads[4], "failure", capTitle(4, 1)))
	first := created[slices.IndexFunc(created, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == heads[1] })].Token
	readNow := func() {
		t.Helper()
		if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_repositories set read_at = $1`, h.Clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	h.Clock.Advance(50 * time.Minute)
	readNow()
	x.grow(mergewindowtest.Repo)
	other := replica(h.Evaluator)
	other.QueueCaps, other.GitHub = h.Evaluator.QueueCaps, h.GitHubClient()
	h.GitHub.RefuseCheckMintsAfter(mergewindowtest.Repo, http.StatusTooManyRequests, time.Hour, 1)
	other.Pass(t.Context())
	w.require(t, "the other replica's pass, whose mint GitHub refused")
	_, retry, _ := mintState(t, h)
	if retry == nil || !retry.After(h.Clock.Now().Add(10*time.Minute)) {
		t.Fatalf("the other replica's refused mint stored the mint retry time %v, want one past the next pass's renewal of o/r's token", retry)
	}

	x.grow(mergewindowtest.Repo)
	x.loading = func(repo string) {
		if repo == "o/s" {
			h.Clock.Advance(9*time.Minute + 30*time.Second)
			x.loading = nil
		}
	}
	before := h.GitHub.CheckMints(mergewindowtest.Repo)
	h.Pass()
	if mints := h.GitHub.CheckMints(mergewindowtest.Repo) - before; mints != 0 {
		t.Fatalf("the renewal of o/r's token before its patches made %d Checks write mints inside the other replica's mint retry time, want none", mints)
	}
	w.require(t, "o/r's queue grown again while o/s is read")
	retryAt, mintRetryAt, _ := mintState(t, h)
	requireTime(t, "o/r's mint retry time after the held renewal", mintRetryAt, *retry)
	requireTime(t, "o/r's retry time after the held renewal", retryAt, *retry)

	h.Clock.Set(*retry)
	readNow()
	h.Pass()
	for _, p := range w.require(t, "o/r at the mint retry time", patch(heads[1]), patch(heads[2])) {
		if p.Token == first || !h.GitHub.Minted(p.Token) {
			t.Fatalf("o/r's patch of %s carried the token minted before the refusal (%t) or one the fake did not mint", p.Head, p.Token == first)
		}
	}
}

func TestTheEvaluatorPostsAFreeingRunBeforeHoldsThatRevokeNothing(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	heads := map[int]string{}
	for n := 1; n <= 3; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		heads[n] = h.Commit(base, key+" edits its own file", map[string]string{key + ".txt": key + "\n"})
	}
	last := 1
	for n := 2; n <= 3; n++ {
		if heads[n] > heads[last] {
			last = n
		}
	}
	for n := 1; n <= 3; n++ {
		key := fmt.Sprintf("ACME-%d", n)
		priority, rank := 2, fmt.Sprintf("M%d", n)
		if n == last {
			priority, rank = 0, "A"
		}
		h.Issue(key, "ACME", priority, rank)
		h.Open(n, key, heads[n], fmt.Sprintf("b%d", n), "main")
		h.Approve(n, heads[n])
		h.Settle(n, heads[n])
	}
	caps, err := mergewindow.ParseQueueCaps("o/r=1", []string{mergewindowtest.Repo})
	if err != nil {
		t.Fatal(err)
	}
	h.Evaluator.QueueCaps = caps
	h.Reconcile()
	h.Pass()
	posted := w.since()
	var conclusions []string
	for _, p := range posted {
		conclusions = append(conclusions, p.Conclusion)
	}
	if !slices.Equal(conclusions, []string{"success", "failure", "failure"}) || posted[0].Head != heads[last] {
		t.Fatalf("the pass posted %v, the success at %s; want #%d's success before both waits", conclusions, posted[0].Head, last)
	}
}

func TestTheEvaluatorPostsTheVerdictOfAPushedHeadWithNoRunWhileItsMoveWaits(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	group := h.Enqueue(3)
	h.Pass()
	w.require(t, "#3 in the queue", create(heads[3], "success", queuedTitle(3)), create(group, "success", mergeGroupTitle),
		create(heads[2], "failure", capTitle(2, 1)), create(heads[1], "failure", capTitle(1, 1)))
	pushed := h.Commit(heads[3], "ACME-3 edits its file again", map[string]string{"ACME-3.txt": "again\n"})
	h.Approve(3, pushed)
	h.Settle(3, pushed)
	h.PushUnread(3, pushed)
	h.Pass()
	w.require(t, "#3 pushed, approved and settled before a read of the queue", create(pushed, "failure", capTitle(3, 1)))
}

func TestTheEvaluatorKeepsTheRunOfADequeuedPullRequestUntilTheQueueIsRead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	group := h.Enqueue(3)
	h.Pass()
	w.require(t, "#3 in the queue", create(heads[3], "success", queuedTitle(3)), create(group, "success", mergeGroupTitle),
		create(heads[2], "failure", capTitle(2, 1)), create(heads[1], "failure", capTitle(1, 1)))
	h.MoveUnread(3, false)
	h.Pass()
	w.require(t, "the dequeue of #3 before a read of the queue")
	h.Reconcile()
	h.Pass()
	w.require(t, "the queue read after the dequeue", create(heads[2], "success", freeTitle(2)), create(heads[3], "failure", capTitle(3, 1)), patch(heads[1]))
}

func TestTheEvaluatorKeepsTheRunOfAPullRequestInTheQueueWhileALateEnqueueWaitsForARead(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.Reconcile()
	group := h.Enqueue(2)
	h.Pass()
	w.require(t, "#2 in the queue", create(heads[2], "success", queuedTitle(2)), create(group, "success", mergeGroupTitle),
		create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))
	h.MoveUnread(2, true)
	h.Pass()
	w.require(t, "a late enqueue of #2 before a read of the queue")
	h.Reconcile()
	h.Pass()
	w.require(t, "the queue read after the late enqueue")
}

func TestQueueCapEvaluatorTracksRequiredCheckChanges(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h, w, heads, setting := newCapHarness(t)
	setting("o/r=1")
	h.RequireChecks("ci-ok")
	h.Reconcile()
	h.Pass()
	w.require(t, "the check is not required", create(heads[1], "success", freeTitle(1)),
		create(heads[2], "success", freeTitle(2)), create(heads[3], "success", freeTitle(3)))

	h.RequireChecks("ci-ok", checknames.MergeWindowCheck)
	h.Reconcile()
	h.Pass()
	w.require(t, "the check becomes required", create(heads[1], "failure", capTitle(1, 1)), create(heads[3], "failure", capTitle(3, 1)))

	h.RequireChecks("ci-ok")
	h.Reconcile()
	h.Pass()
	w.require(t, "the check is no longer required", create(heads[1], "success", freeTitle(1)), create(heads[3], "success", freeTitle(3)))
}
