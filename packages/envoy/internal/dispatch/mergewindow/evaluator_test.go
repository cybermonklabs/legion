package mergewindow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// freeTitle is the title of a pass of pull request n.
func freeTitle(n int) string {
	return fmt.Sprintf("No ready pull request of higher delivery rank conflicts with #%d", n)
}

// write is one create or patch a test expects: its method, its head, and for a create its
// conclusion and title.
type write struct{ method, head, conclusion, title string }

func create(head, conclusion, title string) write {
	return write{http.MethodPost, head, conclusion, title}
}
func patch(head string) write { return write{method: http.MethodPatch, head: head} }

// writes reads what the harness's GitHub took since the last read.
type writes struct {
	h    *mergewindowtest.Harness
	seen int
}

// since is every create and patch since the last call.
func (w *writes) since() []mergewindowtest.PostedCheckRun {
	posted := w.h.Posted()
	fresh := posted[w.seen:]
	w.seen = len(posted)
	return fresh
}

// require fails the test unless the creates and patches since the last read are exactly want,
// in any order.
func (w *writes) require(t *testing.T, step string, want ...write) []mergewindowtest.PostedCheckRun {
	t.Helper()
	got := w.since()
	render := func(m, head, conclusion, title string) string {
		if m == http.MethodPatch {
			return "PATCH " + head
		}
		return strings.Join([]string{m, head, conclusion, title}, " ")
	}
	var gotLines, wantLines []string
	for _, p := range got {
		gotLines = append(gotLines, render(p.Method, p.Head, p.Conclusion, p.Title))
	}
	for _, p := range want {
		wantLines = append(wantLines, render(p.method, p.head, p.conclusion, p.title))
	}
	slices.Sort(gotLines)
	slices.Sort(wantLines)
	if !slices.Equal(gotLines, wantLines) {
		var summaries strings.Builder
		for _, p := range got {
			fmt.Fprintf(&summaries, "\n%s %s:\n%s", p.Method, p.Head, p.Summary)
		}
		t.Fatalf("%s: wrote\n  %s\nwant\n  %s%s", step, strings.Join(gotLines, "\n  "), strings.Join(wantLines, "\n  "), summaries.String())
	}
	return got
}

// pair is the harness with pull request #1 (P, issue ACME-1 at P2) and #2 (Q, issue ACME-2 at
// P1), whose changes conflict in s.txt, each opened on main with its checks settled clean; P is
// approved at its head and Q is not.
type pair struct {
	h          *mergewindowtest.Harness
	base, p, q string
	w          *writes
}

// qNotJudgedOnP is the failure Q gets while P's queue place is unread and their changes conflict.
func (x *pair) qNotJudgedOnP() write { return create(x.q, "failure", "Not judged: the state of #1") }

func newPair(t *testing.T) *pair { return newPairWith(t, "s.txt", true) }

// newPairWith is newPair with P's change to pFile, which conflicts with Q's only where it is
// s.txt, and with Q's checks settled only where settleQ says so.
func newPairWith(t *testing.T, pFile string, settleQ bool) *pair {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	base := h.Origin.SHA("main")
	x := &pair{h: h, base: base, w: &writes{h: h}}
	x.p = h.Commit(base, "p edits "+pFile, map[string]string{pFile: "p\n"})
	x.q = h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
	h.Issue("ACME-1", "ACME", 2, "M")
	h.Issue("ACME-2", "ACME", 1, "A")
	h.Open(1, "ACME-1", x.p, "b1", "main")
	h.Approve(1, x.p)
	h.Settle(1, x.p)
	h.Open(2, "ACME-2", x.q, "b2", "main")
	if settleQ {
		h.Settle(2, x.q)
	}
	return x
}

func TestEventsRecomputeTouchedVerdicts(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Pass()
	w.require(t, "start", create(x.p, "success", freeTitle(1)))

	h.Approve(2, x.q)
	h.Pass()
	w.require(t, "1. Q's approval at its head", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))

	q2 := h.Commit(x.q, "q edits s again", map[string]string{"s.txt": "q2\n"})
	h.Push(2, q2)
	h.Settle(2, q2)
	h.Pass()
	w.require(t, "2. a push to Q", create(x.p, "success", freeTitle(1)), create(q2, "success", freeTitle(2)))

	h.Approve(2, q2)
	h.Pass()
	w.require(t, "3. Q approved again", create(x.p, "failure", "Held by #2"), patch(q2))

	// P stays held: its run's summary names Q's place in the queue, so only that patch is written.
	// The queue read that answers the move reports Q's merge group too, which gets its own success.
	group := h.Enqueue(2)
	h.Pass()
	w.require(t, "4. Q enqueued", patch(x.p), create(q2, "success", queuedTitle(2)),
		create(group, "success", mergeGroupTitle))

	h.Dequeue(2)
	h.Dismiss(2)
	h.Pass()
	w.require(t, "5. Q dequeued, its approval dismissed", create(x.p, "success", freeTitle(1)))

	h.Approve(2, q2)
	h.Pass()
	w.require(t, "6. Q approved again", create(x.p, "failure", "Held by #2"), create(q2, "success", freeTitle(2)))
	h.Issue("ACME-2", "ACME", 3, "A")
	h.Pass()
	// Q, now ranked below P, is held by P in its turn.
	w.require(t, "6. Q's issue moves to P3", create(x.p, "success", freeTitle(1)), create(q2, "failure", "Held by #1"))

	h.Issue("ACME-2", "ACME", 1, "A")
	h.Pass()
	w.require(t, "7. Q's issue back at P1", create(x.p, "failure", "Held by #2"), create(q2, "success", freeTitle(2)))
	// Main takes P's own change to s.txt, so landing P lands nothing Q does not already meet.
	main2 := h.Commit(x.base, "main takes p's s", map[string]string{"s.txt": "p\n"})
	h.PushMain(x.base, main2)
	h.Pass()
	w.require(t, "7. a push to main where the conflict is gone", create(x.p, "success", freeTitle(1)))

	r := h.Commit(x.base, "r adds a file", map[string]string{"r.txt": "r\n"})
	h.Issue("ACME-3", "ACME", 2, "Z")
	h.Open(3, "ACME-3", r, "b3", "main")
	h.Settle(3, r)
	h.Approve(3, r)
	h.Pass()
	w.require(t, "8. an unrelated approval", create(r, "success", freeTitle(3)))
}

func TestReconcileFindsALostEvent(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Pass()
	w.require(t, "before the reconcile, no approval of Q is known", create(x.p, "success", freeTitle(1)))
	h.GitHub.SetPull(mergewindowtest.Pull{Number: 1, Head: x.p, HeadRef: "b1", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: x.p, WriteAccess: true}}})
	h.GitHub.SetPull(mergewindowtest.Pull{Number: 2, Head: x.q, HeadRef: "b2", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "bob", Commit: x.q, WriteAccess: true}}})
	h.Reconcile()
	h.Pass()
	w.require(t, "after the reconcile", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
}

// P names a priority in its title, its branch and its label, and its issue is P3: it is held by
// Q, a P1, as any P3 would be.
func TestNoSignalPasses(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	p := h.Commit(base, "p edits s", map[string]string{"s.txt": "p\n"})
	q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
	h.Issue("ACME-1", "ACME", 3, "M")
	h.Issue("ACME-2", "ACME", 1, "A")
	h.Open(1, "ACME-1", p, "priority/hotfix", "main")
	h.Retitle(1, "[P0] priority hotfix", "priority")
	h.Approve(1, p)
	h.Settle(1, p)
	h.Open(2, "ACME-2", q, "b2", "main")
	h.Approve(2, q)
	h.Settle(2, q)
	h.GitHub.SetPull(mergewindowtest.Pull{Number: 1, Head: p, HeadRef: "priority/hotfix", BaseRef: "main", Title: "[P0] priority hotfix", Labels: []string{"priority"},
		Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: p, WriteAccess: true}}})
	h.GitHub.SetPull(mergewindowtest.Pull{Number: 2, Head: q, HeadRef: "b2", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: q, WriteAccess: true}}})
	h.Reconcile()
	h.Pass()
	w.require(t, "a pull request that names a priority everywhere but Dispatch", create(p, "failure", "Held by #2"), create(q, "success", freeTitle(2)))
}

func TestASummaryChangePatchesTheRun(t *testing.T) {
	t.Parallel()
	x := newPair(t)
	h, w := x.h, x.w
	h.Approve(2, x.q)
	h.Pass()
	first := w.require(t, "P held by Q", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
	q2 := h.Commit(x.q, "q edits s again", map[string]string{"s.txt": "q2\n"})
	h.Push(2, q2)
	h.Settle(2, q2)
	h.Approve(2, q2)
	h.Pass()
	got := w.require(t, "Q at a new head that still conflicts, approved again", patch(x.p), create(q2, "success", freeTitle(2)))
	held := first[slices.IndexFunc(first, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == x.p })]
	patched := got[slices.IndexFunc(got, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == x.p })]
	if patched.ID != held.ID || patched.Title != "Held by #2" || !strings.Contains(patched.Summary, q2[:7]) {
		t.Fatalf("the patch = %+v; want run %d, still Held by #2, naming Q's new head %s", patched, held.ID, q2[:7])
	}
}

func TestPostsAreBoundedPerPass(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
	h.Evaluator.Worker = cleanWorker(t, conflicts.MethodVersion)
	// 61 pull requests with no issue, of equal rank, so no conflict question is asked.
	for n := 1; n <= 61; n++ {
		head := fmt.Sprintf("%040x", n)
		h.Open(n, "", head, fmt.Sprintf("b%d", n), "main")
		h.Approve(n, head)
		h.Settle(n, head)
	}
	before := h.Clock.Now()
	due := h.Pass()
	if got := len(w.since()); got != 60 {
		t.Fatalf("the first pass wrote %d check runs, want 60", got)
	}
	if !due.Before(before.Add(mergewindow.PassInterval)) || due.Before(before.Add(time.Minute)) {
		t.Fatalf("the first pass is due again at %v, want a minute after its posts began (%v)", due, before)
	}
	h.Pass()
	if got := len(w.since()); got != 0 {
		t.Fatalf("a pass inside the same minute wrote %d check runs, want none", got)
	}
	h.Clock.Advance(time.Minute)
	h.Pass()
	if got := len(w.since()); got != 1 {
		t.Fatalf("the pass a minute later wrote %d check runs, want the 61st", got)
	}
}

func TestATokenThatCannotWriteChecksPostsNothing(t *testing.T) {
	t.Parallel()
	x := newPair(t)
	var logged bytes.Buffer
	x.h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
	x.h.GitHub.SetChecksPermission("read")
	x.h.Approve(2, x.q)
	// Setup reads cached the old grant. The evaluator must start with the read-only grant.
	x.h.Evaluator.GitHub = x.h.GitHubClient()
	x.h.Pass()
	if got := x.h.GitHub.Attempts(); got != 0 {
		t.Fatalf("a token that reads checks only: %d write attempts, want none", got)
	}
	var errorsNamingChecks int
	for line := range strings.Lines(logged.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a log line that is no JSON: %q", line)
		}
		if record["level"] == "ERROR" && record["permission"] == "checks" && record["repository"] == mergewindowtest.Repo {
			errorsNamingChecks++
		}
	}
	if errorsNamingChecks != 1 {
		t.Fatalf("logged %d errors naming the Checks permission of %s, want one:\n%s", errorsNamingChecks, mergewindowtest.Repo, logged.String())
	}
}

func replica(e *mergewindow.Evaluator) *mergewindow.Evaluator {
	return &mergewindow.Evaluator{Pool: e.Pool, Load: e.Load, GitHub: e.GitHub, Worker: e.Worker, Repos: e.Repos, Clock: e.Clock, Log: e.Log, Build: e.Build}
}

func TestCompleteSnapshotCannotHideStaleSuccess(t *testing.T) {
	for _, otherProcess := range []bool{false, true} {
		t.Run(fmt.Sprintf("another replica %t", otherProcess), func(t *testing.T) {
			x := newPair(t)
			h, w := x.h, x.w
			h.Approve(2, x.q)
			h.Pass()
			w.require(t, "complete F", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
			first := h.Evaluator
			if otherProcess {
				h.Evaluator = replica(first)
			}
			h.GitHub.RefuseWrites(http.MethodPatch, http.StatusBadGateway, 1)
			h.Settle(2, x.q, "ci-ok")
			h.Pass()
			w.require(t, "partial G publishes P success", create(x.p, "success", freeTitle(1)))
			h.Evaluator = first
			h.Settle(2, x.q)
			h.Pass()
			got := w.since()
			if !slices.ContainsFunc(got, func(p mergewindowtest.PostedCheckRun) bool {
				return p.Head == x.p && p.Conclusion == "failure" && p.Title == "Held by #2"
			}) {
				t.Fatalf("return to F left the stale success: writes %+v", got)
			}
		})
	}
}

func TestSummaryPatchRetriesWithoutNewRun(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			x := newPair(t)
			h, w := x.h, x.w
			h.Pass()
			first := w.require(t, "initial run", create(x.p, "success", freeTitle(1)))[0]
			h.Issue("ACME-1", "ACME", 3, "M")
			h.GitHub.RefuseWrites(http.MethodPatch, status, 1)
			h.Pass()
			w.require(t, "refused patch")
			h.Clock.Advance(time.Minute)
			h.Pass()
			if status == http.StatusNotFound {
				w.require(t, "missing run is replaced", create(x.p, "success", freeTitle(1)))
			} else {
				got := w.require(t, "temporary refusal retries the same run", patch(x.p))
				if got[0].ID != first.ID {
					t.Fatalf("patched run %d, want %d", got[0].ID, first.ID)
				}
			}
		})
	}
}

func TestPostAttemptsShareInstallationBudget(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused %t", refused), func(t *testing.T) {
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Evaluator.Load = groupLoad(61)
			if refused {
				h.GitHub.RefuseWrites(http.MethodPost, http.StatusForbidden, 60)
			}
			h.Pass()
			if n := h.GitHub.Attempts(); n != 60 {
				t.Fatalf("first repository attempted %d writes, want 60", n)
			}
			other := replica(h.Evaluator)
			other.Repos = []string{"o/other"}
			other.Pass(t.Context())
			if n := h.GitHub.Attempts(); n != 60 {
				t.Fatalf("two repositories and replicas attempted %d writes inside one minute, want 60", n)
			}
			h.Clock.Advance(time.Minute)
			other.Pass(t.Context())
			if n := h.GitHub.Attempts(); n != 120 {
				t.Fatalf("minute boundary attempted %d writes total, want 120", n)
			}
		})
	}
}

func TestWorkerRepliesSurviveUnrelatedWakes(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	carryCalls, conflictCalls := 0, 0
	refuse, changed := true, false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "forward-merges") {
			var req conflicts.ForwardMergeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			if req.FetchToken != "fake merge-window contents token" {
				t.Errorf("worker received posting token %q", req.FetchToken)
			}
			carryCalls++
			if refuse {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			out := conflicts.ForwardMergeResponse{}
			for _, pair := range req.Pairs {
				out.Answers = append(out.Answers, conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true, ConflictMerges: []string{}})
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if req.FetchToken != "fake merge-window contents token" {
			t.Errorf("worker received posting token %q", req.FetchToken)
		}
		conflictCalls++
		out := conflicts.Response{}
		for _, q := range req.Questions {
			out.Answers = append(out.Answers, conflicts.Answer{Question: q, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		s := window(pull(1, issueRank(2, "ACME", "A"), atHead(fmt.Sprintf("%040x", 1)), approvedEarlier), pull(2, issueRank(1, "ACME", "A"), atHead(fmt.Sprintf("%040x", 2))))
		if changed {
			s.MergeGroups = []string{fmt.Sprintf("%040x", 99)}
		}
		return s, nil
	}
	h.Pass()
	var text string
	for _, run := range h.Posted() {
		text += run.Summary
	}
	if !strings.Contains(text, "the approval carry of #1") || strings.Contains(text, "the reviews of #1 not read") {
		t.Fatalf("refused carry reported the wrong fact: %s", text)
	}
	h.Pass()
	if carryCalls != 1 {
		t.Fatalf("an immediate wake retried %d carries", carryCalls)
	}
	refuse = false
	h.Clock.Advance(time.Minute)
	h.Pass()
	beforeCarry, beforeConflict := carryCalls, conflictCalls
	changed = true
	h.Pass()
	if carryCalls != beforeCarry || conflictCalls != beforeConflict {
		t.Fatalf("unrelated wake repeated answered work: carries %d -> %d, conflicts %d -> %d", beforeCarry, carryCalls, beforeConflict, conflictCalls)
	}
}

func TestWorkerDeadlineStillPostsNotJudged(t *testing.T) {
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	entered := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "forward-merges") {
			var req conflicts.ForwardMergeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			out := conflicts.ForwardMergeResponse{}
			for _, pair := range req.Pairs {
				out.Answers = append(out.Answers, conflicts.ForwardMergeAnswer{Pair: pair, ConflictMerges: []string{}})
			}
			_ = json.NewEncoder(w).Encode(out)
			return
		}
		var req conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		close(entered)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		return window(pull(1, issueRank(2, "ACME", "A"), atHead(fmt.Sprintf("%040x", 1))), pull(2, issueRank(1, "ACME", "A"), atHead(fmt.Sprintf("%040x", 2)))), nil
	}
	done := make(chan struct{})
	go func() { defer close(done); h.Pass() }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("worker request did not start")
	}
	h.Clock.Advance(5 * time.Minute)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("pass did not end at the worker deadline")
	}
	if !slices.ContainsFunc(h.Posted(), func(p mergewindowtest.PostedCheckRun) bool {
		return p.Conclusion == "failure" && strings.HasPrefix(p.Title, "Not judged:")
	}) {
		t.Fatalf("worker deadline published no failure: %+v", h.Posted())
	}
}

// Source approvals join the worker's ancestry and conflict ranges with current linked actors.
// Refused reads and unsupported worker evidence remain unread; null account links are settled
// refusals. Immutable worker proofs survive new inputs, but GitHub account links are reread.
func TestHeadApprovalConflictMerges(t *testing.T) {
	t.Parallel()
	const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const merge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const before = "cccccccccccccccccccccccccccccccccccccccc"
	const earlier = "dddddddddddddddddddddddddddddddddddddddd"
	const newer = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	for _, row := range []struct {
		name, author, committer                                                string
		reviewers                                                              []string
		earlier                                                                []string
		refused, unread                                                        bool
		failAccounts, oldWorker, missingWorker, missingSource, missingBoundary bool
	}{
		{name: "author", author: "ALICE", committer: "carol", refused: true},
		{name: "committer app", author: "carol", committer: "Legion-Implementer[bot]", reviewers: []string{"legion-implementer"}, refused: true},
		{name: "another account", author: "bob", committer: "carol"},
		{name: "unlinked author", committer: "carol", refused: true},
		{name: "unlinked committer", author: "carol", refused: true},
		{name: "another head approval", author: "alice", committer: "carol", reviewers: []string{"alice", "bob"}},
		{name: "intersection excludes already reviewed merge", author: "bob", committer: "carol", earlier: []string{earlier, newer}},
		{name: "accounts read refused", author: "alice", committer: "carol", failAccounts: true, unread: true},
		{name: "older worker cannot prove independence", author: "alice", committer: "carol", earlier: []string{earlier, newer}, oldWorker: true, unread: true},
		{name: "an unread source does not suppress an independent head", author: "bob", committer: "carol", earlier: []string{earlier}, missingSource: true},
		{name: "an unread boundary does not suppress an independent head", author: "bob", committer: "carol", earlier: []string{earlier}, missingBoundary: true},
		{name: "unanswered worker", author: "alice", committer: "carol", missingWorker: true, unread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.GitHub.SetCommitAccounts(merge, row.author, row.committer)
			h.GitHub.SetCommitAccounts(before, "alice", "alice")
			if row.missingSource || row.missingBoundary {
				h.GitHub.SetCommitAccounts(before, "bob", "carol")
			}
			if row.failAccounts {
				h.GitHub.FailCommitAccountReads(1)
			}
			var logged logtest.Buffer
			h.Evaluator.Log = slog.New(slog.NewJSONHandler(&logged, nil))
			base, calls := h.Origin.SHA("main"), 0
			reviewers := row.reviewers
			if len(reviewers) == 0 {
				reviewers = []string{"alice"}
			}
			p := pull(1, issueRank(2, "ACME", "A"), atHead(head))
			p.Approvals = nil
			for _, reviewer := range reviewers {
				p.Approvals = append(p.Approvals, mergewindow.Approval{Reviewer: reviewer, Commit: head})
			}
			for i, commit := range row.earlier {
				p.Approvals = append(p.Approvals, mergewindow.Approval{Reviewer: fmt.Sprintf("reviewer%d", i), Commit: commit})
			}
			p.ApprovalReads = slices.Clone(p.Approvals)
			h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
				p.FirstApproved = base
				if row.missingBoundary {
					p.FirstApproved = earlier
				}
				s := window(p)
				s.BaseSHA = base
				return s, nil
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "forward-merges") {
					t.Errorf("unexpected worker request: %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var req conflicts.ForwardMergeRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				calls++
				wantCount := 1 + len(row.earlier)
				out := conflicts.ForwardMergeResponse{}
				for _, pair := range req.Pairs {
					a := conflicts.ForwardMergeAnswer{Pair: pair, ConflictMerges: []string{merge}}
					if len(row.earlier) > 0 && (pair.From == base || pair.From == earlier) {
						a.ConflictMerges = []string{before, merge}
					}
					if row.oldWorker {
						a.ConflictMerges = nil
						a.ForwardMergeOnly = true
					}
					if (row.missingSource || row.missingBoundary) && pair.From == earlier {
						a.Error = "source commit could not be read"
					}
					if row.missingWorker {
						a.Error = "commit could not be read"
					}
					out.Answers = append(out.Answers, a)
				}
				if len(req.Pairs) != wantCount || !slices.Contains(req.Pairs, conflicts.ForwardMergePair{From: base, To: head}) || req.FetchToken != "fake merge-window contents token" {
					t.Errorf("worker request = %+v, want %d proof ranges with contents token", req, wantCount)
				}
				_ = json.NewEncoder(w).Encode(out)
			}))
			t.Cleanup(server.Close)
			h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
			h.Pass()
			posts := h.Posted()
			if len(posts) != 1 {
				t.Fatalf("posted %+v, want one verdict", posts)
			}
			summary := posts[0].Summary
			switch {
			case row.unread:
				if !strings.Contains(summary, "the approval carry of #1") || posts[0].Conclusion != "failure" {
					t.Fatalf("unanswered proof posted %+v", posts[0])
				}
			case row.refused:
				if !strings.Contains(summary, "not ready: ") || !strings.Contains(summary, merge[:7]) || strings.Contains(summary, " not read)") {
					t.Fatalf("refused head approval posted %s", summary)
				}
			default:
				if !strings.Contains(summary, "approved at "+head[:7]) || strings.Contains(summary, "not ready") {
					t.Fatalf("independent head approval posted %s", summary)
				}
			}
			if row.oldWorker {
				lines := strings.Split(strings.TrimSpace(logged.Lines("an older conflict worker")), "\n")
				if len(lines) != 1 || !strings.Contains(lines[0], server.URL) {
					t.Fatalf("older worker warning = %v, want one naming %s", lines, server.URL)
				}
			}
			if row.unread {
				// An incomplete pass retries even with an unchanged snapshot. Worker proofs
				// survive an accounts failure, but an unsupported worker's answers never do.
				h.Clock.Advance(time.Minute)
				h.Pass()
				if row.failAccounts {
					posts = h.Posted()
					if calls != 1 || h.GitHub.CommitAccountReads() != 2 || !strings.Contains(posts[len(posts)-1].Summary, merge[:7]) {
						t.Fatalf("failed account read did not recover from its kept worker proof: calls=%d reads=%d posts=%+v", calls, h.GitHub.CommitAccountReads(), posts)
					}
				} else if calls != 2 {
					t.Fatalf("incomplete worker proof did not retry: %d calls", calls)
				}
				return
			}
			if h.GitHub.CommitAccountReads() != 1 {
				t.Fatalf("read accounts %d times, want once", h.GitHub.CommitAccountReads())
			}
			h.Pass()
			if calls != 1 || h.GitHub.CommitAccountReads() != 1 {
				t.Fatalf("unchanged input repeated proof work: worker calls=%d account reads=%d", calls, h.GitHub.CommitAccountReads())
			}
			base = "ffffffffffffffffffffffffffffffffffffffff"
			h.Pass()
			if calls != 2 || h.GitHub.CommitAccountReads() != 2 {
				t.Fatalf("base move: worker calls=%d account reads=%d, want 2 and 2", calls, h.GitHub.CommitAccountReads())
			}
		})
	}
	t.Run("new review IDs read current account associations", func(t *testing.T) {
		t.Parallel()
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		o := h.Origin
		work := o.Clone(t)
		start := o.SHA("main")
		base := o.Commit(t, work, start, "base edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
		mine := o.Commit(t, work, start, "head edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
		resolved := mergeWithEdits(t, o, work, mine, map[string]string{"s.txt": body("s", map[int]string{5: "s5 resolved"})}, "resolve base merge", mine, base)
		h.PushMain(start, base)
		h.Issue("ACME-1", "ACME", 2, "A")
		h.Open(1, "ACME-1", mine, "b1", "main")
		h.Approve(1, mine)
		h.Push(1, resolved)
		h.Settle(1, resolved)
		for i, step := range []struct {
			author string
			ready  bool
		}{{"alice", false}, {"bob", true}, {"", false}, {"bob", true}, {"alice", false}} {
			h.GitHub.SetCommitAccounts(resolved, step.author, "bill")
			h.Approve(1, resolved)
			h.Pass()
			posts := h.Posted()
			got := posts[len(posts)-1]
			if got.Head != resolved || strings.Contains(got.Summary, "; approved at "+resolved[:7]) != step.ready {
				t.Fatalf("review %d, author %q: stale account evidence: %+v", i+1, step.author, got)
			}
			if !step.ready && (!strings.Contains(got.Summary, "merge "+resolved[:7]) || strings.Contains(got.Summary, " not read)")) {
				t.Fatalf("review %d: expected a settled refusal naming the merge: %s", i+1, got.Summary)
			}
			if reads := h.GitHub.CommitAccountReads(); reads != i+1 {
				t.Fatalf("review %d made %d account reads, want %d", i+1, reads, i+1)
			}
			count := len(posts)
			h.Pass()
			if h.GitHub.CommitAccountReads() != i+1 || len(h.Posted()) != count {
				t.Fatal("the unchanged review repeated completed work")
			}
		}
	})
	t.Run("a known base conflict needs no approval proof", func(t *testing.T) {
		t.Parallel()
		h := mergewindowtest.NewHarness(t, storetest.Open(t))
		h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) {
			p := pull(1, issueRank(2, "ACME", "A"), atHead(head))
			p.Conflicting = true
			return window(p), nil
		}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("a known conflicting pull request asked for proof: %s", r.URL.Path)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(server.Close)
		h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
		h.Pass()
		posts := h.Posted()
		if h.GitHub.CommitAccountReads() != 0 || len(posts) != 1 || !strings.Contains(posts[0].Summary, "conflicts with main") {
			t.Fatalf("known conflict: account reads=%d posts=%+v", h.GitHub.CommitAccountReads(), posts)
		}
	})
}

// The account query's alias bound does not truncate the conflict merges a head approval must
// clear. The last of 51 merges was made by its reviewer, so both batches must reach readiness.
func TestHeadApprovalAccountsBatching(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	merges := make([]string, 51)
	for i := range merges {
		merges[i] = fmt.Sprintf("%07x%033x", i+1, 0)
		h.GitHub.SetCommitAccounts(merges[i], "bob", "carol")
	}
	h.GitHub.SetCommitAccounts(merges[50], "alice", "carol")
	h.Evaluator.Load = func(_ context.Context, _ string, _ time.Time) (mergewindow.Snapshot, error) {
		s := window(pull(1, issueRank(2, "ACME", "A"), atHead("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")))
		s.PullRequests[0].FirstApproved = s.BaseSHA
		return s, nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		out := conflicts.ForwardMergeResponse{}
		for _, pair := range req.Pairs {
			out.Answers = append(out.Answers, conflicts.ForwardMergeAnswer{Pair: pair, ConflictMerges: merges})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	h.Pass()
	posts := h.Posted()
	if h.GitHub.CommitAccountReads() != 2 || len(posts) != 1 || !strings.Contains(posts[0].Summary, "merge "+merges[50][:7]) {
		t.Fatalf("account batches=%d, posts=%+v, want two queries and the last merge's refusal", h.GitHub.CommitAccountReads(), posts)
	}
}
