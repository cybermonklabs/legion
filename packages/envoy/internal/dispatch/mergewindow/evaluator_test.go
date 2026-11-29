package mergewindow_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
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

// pair is the harness with pull request #1 (P, issue INFRA-1 at P2) and #2 (Q, issue INFRA-2 at
// P1), whose changes conflict in s.txt, each opened on main with its checks settled clean; P is
// approved at its head and Q is not.
type pair struct {
	h          *mergewindowtest.Harness
	base, p, q string
	w          *writes
}

func newPair(t *testing.T) *pair { return newPairWith(t, "s.txt", true) }

// newPairWith is newPair with P's change to pFile, which conflicts with Q's only where it is
// s.txt, and with Q's checks settled only where settleQ says so.
func newPairWith(t *testing.T, pFile string, settleQ bool) *pair {
	h := mergewindowtest.NewHarness(t)
	base := h.Origin.SHA("main")
	x := &pair{h: h, base: base, w: &writes{h: h}}
	x.p = h.Commit(base, "p edits "+pFile, map[string]string{pFile: "p\n"})
	x.q = h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
	h.Issue("INFRA-1", "INFRA", 2, "M")
	h.Issue("INFRA-2", "INFRA", 1, "A")
	h.Open(1, "INFRA-1", x.p, "b1", "main")
	h.Approve(1, x.p)
	h.Settle(1, x.p)
	h.Open(2, "INFRA-2", x.q, "b2", "main")
	if settleQ {
		h.Settle(2, x.q)
	}
	return x
}

func TestEventsRecomputeTouchedVerdicts(t *testing.T) {
	t.Parallel()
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
	h.Enqueue(2)
	h.Pass()
	w.require(t, "4. Q enqueued", patch(x.p), create(q2, "success", "In the merge queue: #2 lands"))

	h.Dequeue(2)
	h.Dismiss(2)
	h.Pass()
	w.require(t, "5. Q dequeued, its approval dismissed", create(x.p, "success", freeTitle(1)))

	h.Approve(2, q2)
	h.Pass()
	w.require(t, "6. Q approved again", create(x.p, "failure", "Held by #2"), create(q2, "success", freeTitle(2)))
	h.Issue("INFRA-2", "INFRA", 3, "A")
	h.Pass()
	// Q, now ranked below P, is held by P in its turn.
	w.require(t, "6. Q's issue moves to P3", create(x.p, "success", freeTitle(1)), create(q2, "failure", "Held by #1"))

	h.Issue("INFRA-2", "INFRA", 1, "A")
	h.Pass()
	w.require(t, "7. Q's issue back at P1", create(x.p, "failure", "Held by #2"), create(q2, "success", freeTitle(2)))
	// Main takes P's own change to s.txt, so landing P lands nothing Q does not already meet.
	main2 := h.Commit(x.base, "main takes p's s", map[string]string{"s.txt": "p\n"})
	h.PushMain(x.base, main2)
	h.Pass()
	w.require(t, "7. a push to main where the conflict is gone", create(x.p, "success", freeTitle(1)))

	r := h.Commit(x.base, "r adds a file", map[string]string{"r.txt": "r\n"})
	h.Issue("INFRA-3", "INFRA", 2, "Z")
	h.Open(3, "INFRA-3", r, "b3", "main")
	h.Settle(3, r)
	h.Approve(3, r)
	h.Pass()
	w.require(t, "8. an unrelated approval", create(r, "success", freeTitle(3)))
}

func TestReconcileFindsALostEvent(t *testing.T) {
	t.Parallel()
	x := newPair(t)
	h, w := x.h, x.w
	h.Pass()
	w.require(t, "before the reconcile, no approval of Q is known", create(x.p, "success", freeTitle(1)))
	h.GitHub.SetPull(mergewindowtest.Pull{Number: 1, Head: x.p, HeadRef: "b1", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: x.p}}})
	h.GitHub.SetPull(mergewindowtest.Pull{Number: 2, Head: x.q, HeadRef: "b2", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "bob", Commit: x.q}}})
	h.Reconcile()
	h.Pass()
	w.require(t, "after the reconcile", create(x.p, "failure", "Held by #2"), create(x.q, "success", freeTitle(2)))
}

// P names a priority in its title, its branch and its label, and its issue is P3: it is held by
// Q, a P1, as any P3 would be.
func TestNoSignalPasses(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t)
	w := &writes{h: h}
	base := h.Origin.SHA("main")
	p := h.Commit(base, "p edits s", map[string]string{"s.txt": "p\n"})
	q := h.Commit(base, "q edits s", map[string]string{"s.txt": "q\n"})
	h.Issue("INFRA-1", "INFRA", 3, "M")
	h.Issue("INFRA-2", "INFRA", 1, "A")
	h.Open(1, "INFRA-1", p, "priority/hotfix", "main")
	h.Retitle(1, "[P0] priority hotfix", "priority")
	h.Approve(1, p)
	h.Settle(1, p)
	h.Open(2, "INFRA-2", q, "b2", "main")
	h.Approve(2, q)
	h.Settle(2, q)
	h.GitHub.SetPull(mergewindowtest.Pull{Number: 1, Head: p, HeadRef: "priority/hotfix", BaseRef: "main", Title: "[P0] priority hotfix", Labels: []string{"priority"},
		Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: p}}})
	h.GitHub.SetPull(mergewindowtest.Pull{Number: 2, Head: q, HeadRef: "b2", BaseRef: "main", Approvals: []mergewindowtest.Review{{Reviewer: "alice", Commit: q}}})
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
	h := mergewindowtest.NewHarness(t)
	w := &writes{h: h}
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
	x.h.Pass()
	x.w.require(t, "a token that reads checks only")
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
