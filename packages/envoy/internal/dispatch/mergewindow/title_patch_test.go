package mergewindow_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// oneHolder and twoHolders are the titles of H's hold before and after B joins it.
const (
	oneHolder  = "Held by #7439"
	twoHolders = "Held by #7439, #7464"
)

// heldTwice is the harness with H, #1, an ACME issue at board rank M whose change edits s.txt and
// t.txt; A, #7439, at board rank A, whose change edits s.txt; and B, #7464, at board rank B, whose
// change edits t.txt. A and B are above H on the board. Each is opened on main with its checks
// settled clean, and H and A are approved, so A holds H; B is not approved yet, so it holds
// nothing. A's and B's changes share no file, so neither holds the other once both are ready. The
// first pass has posted H's hold, run, and A's pass.
type heldTwice struct {
	h          *mergewindowtest.Harness
	w          *writes
	held, a, b string
	run        mergewindowtest.PostedCheckRun
}

func newHeldTwice(t *testing.T) *heldTwice {
	t.Helper()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	base := h.Origin.SHA("main")
	x := &heldTwice{h: h, w: &writes{h: h}}
	x.held = h.Commit(base, "h edits s and t", map[string]string{"s.txt": "h\n", "t.txt": "h\n"})
	x.a = h.Commit(base, "a edits s", map[string]string{"s.txt": "a\n"})
	x.b = h.Commit(base, "b edits t", map[string]string{"t.txt": "b\n"})
	h.Issue("ACME-1", "ACME", 2, "M")
	h.Issue("ACME-7439", "ACME", 1, "A")
	h.Issue("ACME-7464", "ACME", 1, "B")
	h.Open(1, "ACME-1", x.held, "b1", "main")
	h.Approve(1, x.held)
	h.Settle(1, x.held)
	h.Open(7439, "ACME-7439", x.a, "b7439", "main")
	h.Approve(7439, x.a)
	h.Settle(7439, x.a)
	h.Open(7464, "ACME-7464", x.b, "b7464", "main")
	h.Settle(7464, x.b)
	h.Pass()
	first := x.w.require(t, "H held by A", create(x.held, "failure", oneHolder), create(x.a, "success", freeTitle(7439)))
	x.run = postedAt(first, x.held)
	return x
}

// joinHold approves B, so B holds H beside A, runs a pass, and answers the patch of H's run and
// B's new run, failing the test unless those are the pass's only writes.
func (x *heldTwice) joinHold(t *testing.T) (patched, created mergewindowtest.PostedCheckRun) {
	t.Helper()
	x.h.Approve(7464, x.b)
	x.h.Pass()
	got := x.w.require(t, "B approved", retitle(x.held, twoHolders), create(x.b, "success", freeTitle(7464)))
	return postedAt(got, x.held), postedAt(got, x.b)
}

// postedAt is the write of posted at head.
func postedAt(posted []mergewindowtest.PostedCheckRun, head string) mergewindowtest.PostedCheckRun {
	return posted[slices.IndexFunc(posted, func(p mergewindowtest.PostedCheckRun) bool { return p.Head == head })]
}

// createdLine is the line the window logs for a new run at head, run, made for reason.
func createdLine(head, reason string, run int64) string {
	return fmt.Sprintf("%s %s %d", head, reason, run)
}

// requireCreatedLines fails the test unless the lines logged for new runs are exactly want, in any
// order, each as createdLine renders it.
func requireCreatedLines(t *testing.T, logged *logtest.Buffer, want ...string) {
	t.Helper()
	var got []string
	for _, record := range logtest.JSONLines(t, logged.String()) {
		if record["msg"] == "dispatch: merge window: create a check run" {
			got = append(got, fmt.Sprintf("%v %v %v", record["head"], record["reason"], record["check_run"]))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the new runs logged\n  %s\nwant\n  %s\nlog:\n%s", strings.Join(got, "\n  "), strings.Join(want, "\n  "), logged.String())
	}
}

// A holder joining a hold changes the held head's title, which names every holder, and leaves its
// conclusion: the window patches the run posted there with the new title and summary and makes no
// new run, so the head's CI record keeps its run. Only a changed conclusion, a posted run that is
// not confirmed, or no posted run makes a new run, and the window logs each one with its reason.
// After the patch, the window's row of the posted verdict holds the patched title and summary, so
// a pass that judges the same verdicts again posts nothing.
// Negative controls: making a new run where the title alone differs fails the holder-change row,
// and keeping the row's old title on a patch fails the next-pass row.
func TestAHolderChangeWithTheSameConclusionPatchesTheRun(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	t.Run("holder-change", func(t *testing.T) {
		t.Parallel()
		x := newHeldTwice(t)
		logged := logJSON(x.h.Evaluator)
		patched, created := x.joinHold(t)
		if patched.ID != x.run.ID || patched.Summary == x.run.Summary || !strings.Contains(patched.Summary, "#7464") {
			t.Fatalf("the patch at H = %+v; want run %d with a new summary that names #7464, beside the old one:\n%s", patched, x.run.ID, x.run.Summary)
		}
		requireCreatedLines(t, logged, createdLine(x.b, "no posted run", created.ID))
	})
	t.Run("conclusion", func(t *testing.T) {
		t.Parallel()
		x := newHeldTwice(t)
		logged := logJSON(x.h.Evaluator)
		x.h.Dismiss(7439)
		x.h.Pass()
		got := x.w.require(t, "A's approval dismissed", create(x.held, "success", freeTitle(1)))
		requireCreatedLines(t, logged, createdLine(x.held, "conclusion changed", got[0].ID))
	})
	t.Run("unconfirmed", func(t *testing.T) {
		t.Parallel()
		x := newHeldTwice(t)
		// A create whose answer never came leaves the head's row so (beginPublication): GitHub
		// may hold a newer run there than the row names.
		x.h.Exec(`update merge_window_verdicts set confirmed = false where repo = $1 and head_sha = $2`, mergewindowtest.Repo, x.held)
		logged := logJSON(x.h.Evaluator)
		x.h.Approve(7464, x.b)
		x.h.Pass()
		got := x.w.require(t, "B approved, H's run not confirmed", create(x.held, "failure", twoHolders), create(x.b, "success", freeTitle(7464)))
		requireCreatedLines(t, logged, createdLine(x.held, "posted run not confirmed", postedAt(got, x.held).ID),
			createdLine(x.b, "no posted run", postedAt(got, x.b).ID))
	})
	t.Run("next-pass", func(t *testing.T) {
		t.Parallel()
		x := newHeldTwice(t)
		patched, _ := x.joinHold(t)
		var id int64
		var title, summary string
		var confirmed bool
		if err := x.h.Store.Pool.QueryRow(t.Context(), `select check_run_id, title, summary_sha256, confirmed from merge_window_verdicts
			where repo = $1 and head_sha = $2`, mergewindowtest.Repo, x.held).Scan(&id, &title, &summary, &confirmed); err != nil {
			t.Fatalf("read H's posted verdict: %v", err)
		}
		sum := sha256.Sum256([]byte(patched.Summary))
		if id != x.run.ID || title != twoHolders || summary != hex.EncodeToString(sum[:]) || !confirmed {
			t.Errorf("H's posted verdict after the patch = run %d %q summary %s confirmed %t; want run %d %q, the patch's summary %x, confirmed",
				id, title, summary, confirmed, x.run.ID, twoHolders, sum)
		}
		// A completed input stands only for the build that completed it, so another build's pass
		// judges the same verdicts again and compares them with the row, whatever the check above
		// found.
		next := replica(x.h.Evaluator)
		next.Build = "legion@" + strings.Repeat("c", 40)
		logged := logJSON(next)
		next.Pass(t.Context())
		x.w.require(t, "the same verdicts judged again")
		var passes int
		for _, record := range logtest.JSONLines(t, logged.String()) {
			if record["msg"] != "dispatch: merge window pass" {
				continue
			}
			passes++
			if record["heads"] != float64(3) || record["created"] != float64(0) || record["patched"] != float64(0) {
				t.Fatalf("the pass of another build logged %v heads, %v created and %v patched; want the three heads judged and nothing posted:\n%s",
					record["heads"], record["created"], record["patched"], logged.String())
			}
		}
		if passes != 1 {
			t.Fatalf("the pass of another build logged %d pass lines, want one:\n%s", passes, logged.String())
		}
	})
}

// A patch whose answer was lost may have set its run's title and summary or not, and it is the same
// run either way: where GitHub's run holds the title the patch sent and the row the title before
// it, the window patches that run again and makes no new one. Negative control: reading the title
// GitHub holds and the row does not as a run not confirmed makes a new run, and the test fails.
func TestALostTitlePatchPatchesTheSameRunAgain(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newHeldTwice(t)
	x.joinHold(t)
	// The row and the patch's attempt as a lost answer leaves them: the row as before the patch,
	// and the attempt unresolved (beginPublication), while GitHub holds the patched run.
	x.h.Exec(`update merge_window_verdicts set title = $3, summary_sha256 = $4 where repo = $1 and head_sha = $2`,
		mergewindowtest.Repo, x.held, oneHolder, fmt.Sprintf("%x", sha256.Sum256([]byte(x.run.Summary))))
	if tag := x.h.Exec(`update merge_window_post_attempts set unresolved = true, observe_after = null
		where repo = $1 and head_sha = $2 and not creates_run`, mergewindowtest.Repo, x.held); tag.RowsAffected() != 1 {
		t.Fatalf("the patch of H left %d attempts, want one", tag.RowsAffected())
	}
	logged := logJSON(x.h.Evaluator)
	reads := x.h.GitHub.PublicationReads()
	x.h.Pass()
	if x.h.GitHub.PublicationReads() == reads {
		t.Fatal("the pass did not observe the unresolved patch, so it proves nothing")
	}
	got := x.w.require(t, "the pass after the lost answer", retitle(x.held, twoHolders))
	if got[0].ID != x.run.ID {
		t.Fatalf("patched run %d at H, want its run %d", got[0].ID, x.run.ID)
	}
	requireCreatedLines(t, logged)
}

// TestAQueueStayIsNotHeldBehindARefusedTitlePatch: with the half bound spent, H's title patch of
// a failure, which sorts before A's success, is refused, and A's queue-stay patch still posts on
// the whole bound: a refused half-bound patch never stops a write the whole bound admits.
func TestAQueueStayIsNotHeldBehindARefusedTitlePatch(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newHeldTwice(t)
	group := x.h.Enqueue(7439)
	x.h.GitHub.HideQueuePulls()
	x.h.Reconcile()
	x.h.Approve(7464, x.b)
	backlog(t, x.h, 1)
	x.h.Pass()
	posted := x.w.require(t, "B approved while A's queue place is unread", create(group, "success", mergeGroupTitle),
		create(x.b, "success", freeTitle(7464)), patch(x.a))
	for _, p := range posted {
		if p.Method == http.MethodPatch && !strings.Contains(p.Summary, "keeps the result it was given at this commit") {
			t.Fatalf("the patch of A's head says %q, want a stay's summary", p.Summary)
		}
	}
}
