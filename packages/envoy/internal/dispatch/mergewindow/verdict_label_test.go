package mergewindow_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const labelStall = 30 * time.Second

type heldLabels struct {
	h        *mergewindowtest.Harness
	mu       sync.Mutex
	writes   []string
	refusing bool
	stalled  bool
	late     bool
}

func (l *heldLabels) AddHeld(ctx context.Context, repo string, number int) ([]string, error) {
	return l.write(ctx, repo, number, "add")
}

func (l *heldLabels) RemoveHeld(ctx context.Context, repo string, number int) ([]string, error) {
	return l.write(ctx, repo, number, "remove")
}

func (l *heldLabels) write(ctx context.Context, repo string, number int, action string) ([]string, error) {
	l.mu.Lock()
	l.writes = append(l.writes, fmt.Sprintf("%s %s #%d", action, repo, number))
	refusing, stalled, late := l.refusing, l.stalled, l.late
	l.mu.Unlock()
	unanswered := func() ([]string, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(labelStall):
			return nil, errors.New("GitHub answered nothing")
		}
	}
	if stalled {
		return unanswered()
	}
	if refusing {
		return nil, fmt.Errorf("%w: GitHub answered HTTP 422", mergewindow.ErrHeldLabelNotWritten)
	}
	var after []string
	held := false
	l.h.GitHub.Edit(number, func(p *mergewindowtest.Pull) {
		held = slices.Contains(p.Labels, mergewindow.HeldLabel)
		p.Labels = slices.DeleteFunc(slices.Clone(p.Labels), func(label string) bool { return label == mergewindow.HeldLabel })
		if action == "add" {
			p.Labels = append(p.Labels, mergewindow.HeldLabel)
		}
		after = slices.Clone(p.Labels)
	})
	if late {
		return unanswered()
	}
	if action == "remove" && !held {
		return nil, mergewindow.ErrHeldLabelAbsent
	}
	return after, nil
}

func (l *heldLabels) answerLate(late bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.late = late
}

func (l *heldLabels) stall(stalled bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stalled = stalled
}

func (l *heldLabels) refuse(refusing bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.refusing = refusing
}

func (l *heldLabels) taken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	taken := l.writes
	l.writes = nil
	return taken
}

func gatedRig(t *testing.T) (*verdictRig, *heldLabels) {
	t.Helper()
	r := newVerdictRig(t)
	labels := &heldLabels{h: r.h}
	r.h.Evaluator.CIGate, r.h.Evaluator.Labels = []string{mergewindowtest.Repo}, labels
	return r, labels
}

func labelOf(r *verdictRig, n int, labels ...string) {
	r.h.GitHub.Edit(n, func(p *mergewindowtest.Pull) { p.Labels = labels })
}

func requireWrites(t *testing.T, step string, l *heldLabels, want ...string) {
	t.Helper()
	if got := l.taken(); !slices.Equal(got, want) {
		t.Fatalf("%s: the window wrote %q; want %q", step, got, want)
	}
}

func requireJournalledLabelWrite(t *testing.T, r *verdictRig, number int, action, outcome string) {
	t.Helper()
	var got, gotOutcome, head string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select action, outcome, head from merge_window_label_writes
		where repo = $1 and number = $2 order by id desc limit 1`, mergewindowtest.Repo, number).Scan(&got, &gotOutcome, &head); err != nil {
		t.Fatalf("read #%d's last label write: %v", number, err)
	}
	if got != action || gotOutcome != outcome || head == "" {
		t.Fatalf("#%d's last label write is %s (%s) at %q; want %s, %s, at its head", number, got, gotOutcome, head, action, outcome)
	}
}

func TestMergeWindowRunningHolderLabelExpiresAtTheOriginalLimit(t *testing.T) {
	t.Parallel()
	first := holderRead{runs: []holderRun{queuedRun("ci-ok", holderActions)}}
	r := newHolderRig(t, holderOptions{first: &first})
	r.h.RequireChecks("ci-ok")
	r.h.Evaluator.CIGate = []string{mergewindowtest.Repo}
	r.h.Evaluator.Labels = &heldLabels{h: r.h}
	requireLabel := func(step string, want bool) {
		t.Helper()
		var labels []string
		r.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { labels = slices.Clone(p.Labels) })
		if slices.Contains(labels, "merge-window:held") != want {
			t.Fatalf("%s: #2's GitHub labels are %q; want merge-window:held present = %t", step, labels, want)
		}
	}

	requireLabel("before the window judges the running holder", false)
	r.pass(false)
	requireLabel("the running holder's first pass", true)

	r.at(r.firstRead, time.Hour)
	r.read(1, r.a, holderRead{runs: []holderRun{queuedRun("ci-ok", holderActions), queuedRun("ci-ok", holderOther)}})
	r.h.PinChecks(holderOther, "ci-ok")
	// The facts read under the rules before the switch are unread under the new ones: a read of
	// them again, as a ruleset wake owes, lets the window judge both pull requests.
	r.h.ReadGitHub(1, 2)
	r.pass(false)
	requireLabel("after the rules switch to the second App", true)

	r.at(r.firstRead, 89*time.Minute)
	r.pass(false)
	requireLabel("89 minutes from the first read", true)

	r.at(r.firstRead, 90*time.Minute+time.Second)
	r.pass(false)
	requireLabel("the first pass after the original 90-minute limit", false)
}

func TestMergeWindowPeerReadKeepsHeldLabel(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.pass(true)
	r.requireHeld(t, "confirmed hold", 2, 1)
	requireWrites(t, "confirmed hold", labels, "add "+mergewindowtest.Repo+" #2")

	r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableUnknown })
	r.pass(true)
	if v, ok := r.verdict(t, 2); !ok || v.Kind != mergewindow.NotJudged {
		t.Fatalf("pending peer verdict = %+v (judged %t); want no current judgement", v, ok)
	}
	if got := labels.taken(); len(got) != 0 {
		t.Errorf("the live judgement changed the label during the peer read: %v", got)
	}
	labelOf(r, 2, mergewindow.HeldLabel)
	judged := r.judgements()
	r.pass(true)
	if r.judgements() != judged {
		t.Fatal("the second pass did not use the recorded decision")
	}
	if got := labels.taken(); len(got) != 0 {
		t.Errorf("the recorded judgement changed the label during the peer read: %v", got)
	}
	r.h.Clock.Advance(mergewindow.GitHubReadBound + time.Second)
	r.h.Exec(`update merge_window_repositories set read_at = $1`, r.h.Clock.Now())
	r.pass(false)
	requireWrites(t, "past the peer read bound", labels, "remove "+mergewindowtest.Repo+" #2")
}

// TestMergeWindowVerdictForEveryPullRequestSetsTheHeldLabel: in a repository of the CI gate, after
// each decision the window sets merge-window:held to match the verdict, also where another writer
// changed the label: a held verdict adds it, a free or unread one removes it, and a pull request
// whose label already matches gets no write. A write that was certainly not made (GitHub refused it,
// or no request was sent) waits a minute, then two, doubling with each refusal in a row of the same
// write at the same head; once its wait ends, the next pass sends it, though nothing changed. A
// repository outside the gate gets no write.
func TestMergeWindowVerdictForEveryPullRequestSetsTheHeldLabel(t *testing.T) {
	t.Parallel()
	holderAndHeld := func(r *verdictRig) {
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "s.txt")
	}

	t.Run("held adds", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		holderAndHeld(r)
		r.pass(true)
		r.requireHeld(t, "the pass", 2, 1)
		requireWrites(t, "the pass", labels, "add "+mergewindowtest.Repo+" #2")
		requireJournalledLabelWrite(t, r, 2, "add", "written")
	})

	t.Run("free removes", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		r.open(2, "ACME-2", true, "t.txt")
		labelOf(r, 2, "priority", mergewindow.HeldLabel)
		r.pass(true)
		r.requireFree(t, "the pass", 2)
		requireWrites(t, "the pass", labels, "remove "+mergewindowtest.Repo+" #2")
		requireJournalledLabelWrite(t, r, 2, "remove", "written")
	})

	t.Run("unread removes", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		r.open(1, "", true, "s.txt")
		labelOf(r, 1, mergewindow.HeldLabel)
		r.h.Reconcile()
		r.h.Exec(`update pull_request_heads set checked_at = null where repo = $1`, mergewindowtest.Repo)
		r.pass(false)
		if v, ok := r.verdict(t, 1); !ok || v.Kind != mergewindow.NotJudged {
			t.Fatalf("#1's verdict is %+v (judged %t); want not judged", v, ok)
		}
		requireWrites(t, "the pass", labels, "remove "+mergewindowtest.Repo+" #1")
	})

	t.Run("a label another writer removed is added back while held", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		holderAndHeld(r)
		r.pass(true)
		requireWrites(t, "the first pass", labels, "add "+mergewindowtest.Repo+" #2")
		r.pass(true)
		requireWrites(t, "the pass after the window's own add", labels)
		labelOf(r, 2)
		judged := r.judgements()
		r.pass(true)
		if r.judgements() != judged {
			t.Fatal("the pass after another writer removed the label judged the repository again; want a label change alone to run no judgement")
		}
		r.requireHeld(t, "after another writer removed the label", 2, 1)
		requireWrites(t, "after another writer removed the label", labels, "add "+mergewindowtest.Repo+" #2")
	})

	t.Run("a refused write waits before a pass sends it again", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		holderAndHeld(r)
		add := "add " + mergewindowtest.Repo + " #2"
		labels.refuse(true)
		r.pass(true)
		requireWrites(t, "the refused pass", labels, add)
		requireJournalledLabelWrite(t, r, 2, "add", "failed")
		judged := r.judgements()
		r.pass(false)
		if r.judgements() != judged {
			t.Fatal("the pass after the refusal judged the repository again; want it to find the input unchanged")
		}
		requireWrites(t, "the pass right after the refusal", labels)
		for refusals, wait := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
			r.h.Clock.Advance(wait - 10*time.Second)
			r.pass(false)
			requireWrites(t, fmt.Sprintf("10 s before %s after %d refusals", wait, refusals+1), labels)
			r.h.Clock.Advance(10 * time.Second)
			if refusals == 2 {
				labels.refuse(false)
			}
			r.pass(false)
			requireWrites(t, fmt.Sprintf("%s after %d refusals", wait, refusals+1), labels, add)
		}
		requireJournalledLabelWrite(t, r, 2, "add", "written")
		r.pass(false)
		requireWrites(t, "the pass after GitHub took the write", labels)
	})

	t.Run("a repository outside the setting gets no write", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		r.h.Evaluator.CIGate = nil
		holderAndHeld(r)
		labelOf(r, 1, mergewindow.HeldLabel)
		r.pass(true)
		r.requireHeld(t, "the pass", 2, 1)
		requireWrites(t, "the pass", labels)
	})

	t.Run("a remove of a label GitHub no longer holds is journalled absent", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.open(1, "ACME-1", true, "s.txt")
		r.pass(true)
		r.requireFree(t, "the first pass", 1)
		requireWrites(t, "the first pass", labels)
		r.h.Exec(`update pull_request_window_facts set labels = array['priority', $1] where lower(repo) = lower($2) and number = 1`,
			mergewindow.HeldLabel, mergewindowtest.Repo)
		r.pass(false)
		requireWrites(t, "the pass over the stale facts", labels, "remove "+mergewindowtest.Repo+" #1")
		requireJournalledLabelWrite(t, r, 1, "remove", "absent")
		r.pass(false)
		requireWrites(t, "the pass after the absent remove", labels)
	})
}

// TestMergeWindowVerdictForEveryPullRequestRemovesItsLabelsWhenTheGateGoesOff: once a repository
// leaves the CI gate, the window removes each label whose last journalled write GitHub took was its
// own add, once, a removal GitHub refused again a minute later, and leaves every other label as it
// stands, one another writer added among them.
func TestMergeWindowVerdictForEveryPullRequestRemovesItsLabelsWhenTheGateGoesOff(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.issue("ACME-3", "ACME", 3, "Z")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.open(3, "ACME-3", true, "t.txt")
	r.pass(true)
	requireWrites(t, "the gated pass", labels, "add "+mergewindowtest.Repo+" #2")

	r.h.Evaluator.CIGate = nil
	labelOf(r, 3, mergewindow.HeldLabel)
	labels.refuse(true)
	r.pass(true)
	requireWrites(t, "the refused pass with the gate off", labels, "remove "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "remove", "failed")
	labels.refuse(false)
	r.pass(true)
	requireWrites(t, "the pass right after the refused remove", labels)
	r.h.Clock.Advance(time.Minute)
	r.pass(true)
	requireWrites(t, "the first pass GitHub takes with the gate off", labels, "remove "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "remove", "written")
	r.pass(true)
	requireWrites(t, "the next pass with the gate off", labels)
	var held []string
	r.h.GitHub.Edit(3, func(p *mergewindowtest.Pull) { held = slices.Clone(p.Labels) })
	if strings.Join(held, ",") != mergewindow.HeldLabel {
		t.Fatalf("#3's labels are %q; want the label another writer added left standing", held)
	}
}

// TestMergeWindowVerdictForEveryPullRequestRemovesItsLabelAtOnceAfterAPush: once a repository
// leaves the CI gate, a removal GitHub refused waits only at the head it was refused at: after a
// push the next pass sends it again, and journals it at the new head.
func TestMergeWindowVerdictForEveryPullRequestRemovesItsLabelAtOnceAfterAPush(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.pass(true)
	requireWrites(t, "the gated pass", labels, "add "+mergewindowtest.Repo+" #2")
	r.h.Evaluator.CIGate = nil
	labels.refuse(true)
	r.pass(true)
	requireWrites(t, "the refused pass with the gate off", labels, "remove "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "remove", "failed")
	pushed := strings.Repeat("f", 40)
	r.h.Exec(`update pull_request_heads set head_sha = $1 where lower(repo) = lower($2) and number = 2`, pushed, mergewindowtest.Repo)
	r.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Head = pushed })
	labels.refuse(false)
	r.pass(false)
	requireWrites(t, "the pass after a push", labels, "remove "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "remove", "written")
	var head string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select head from merge_window_label_writes
		where repo = $1 and number = 2 order by id desc limit 1`, mergewindowtest.Repo).Scan(&head); err != nil || head != pushed {
		t.Fatalf("the removal after the push is journalled at %q (%v); want the new head %q", head, err, pushed)
	}
}

// TestMergeWindowVerdictForEveryPullRequestSendsARefusedLabelAtOnceAfterAPush: in a repository of
// the CI gate, a push in the middle of a refusal streak ends the wait: the first pass that judges
// the new head sends the write, though the old head's 2 min wait has not ended, and journals it at
// the new head.
func TestMergeWindowVerdictForEveryPullRequestSendsARefusedLabelAtOnceAfterAPush(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	add := "add " + mergewindowtest.Repo + " #2"
	labels.refuse(true)
	r.pass(true)
	requireWrites(t, "the first refused pass", labels, add)
	r.h.Exec(`update merge_window_label_writes set written_at = $1 where number = 2`, r.h.Clock.Now().Add(-time.Minute))
	r.pass(false)
	requireWrites(t, "the pass a minute after the first refusal", labels, add)
	r.pass(false)
	requireWrites(t, "the pass right after the second refusal", labels)
	head := r.h.Commit(r.base, "#2 edits s.txt again", map[string]string{"s.txt": "#2 again\n"})
	r.h.Push(2, head)
	r.h.Settle(2, head)
	r.h.Approve(2, head)
	r.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	r.pass(true)
	r.requireHeld(t, "the pass after the push", 2, 1)
	requireWrites(t, "the pass after the push", labels, add)
	var journalled string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select head from merge_window_label_writes
		where number = 2 order by id desc limit 1`).Scan(&journalled); err != nil || journalled != head {
		t.Fatalf("the last journalled write of #2 is at %q (%v); want the new head %q", journalled, err, head)
	}
}

func takenSorted(l *heldLabels) []string {
	taken := l.taken()
	slices.Sort(taken)
	return taken
}

// TestMergeWindowVerdictForEveryPullRequestBoundsItsLabelWrites: a pass spends at most its label
// budget (Evaluator.LabelBudget) on label writes, so a GitHub that answers none of them stalls no
// pass: the pass ends, the window still records its verdicts, and the next pass sends each label
// that did not stand again.
func TestMergeWindowVerdictForEveryPullRequestBoundsItsLabelWrites(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.h.Evaluator.LabelBudget = 300 * time.Millisecond
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.issue("ACME-3", "ACME", 3, "Z")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.open(3, "ACME-3", true, "s.txt")
	r.h.Reconcile()
	labels.stall(true)
	start := time.Now()
	r.pass(false)
	if took := time.Since(start); took > labelStall/3 {
		t.Fatalf("the pass with GitHub answering no label write took %s; want it to end within its label budget, far below the stall of %s", took, labelStall)
	}
	r.requireHeld(t, "the stalled pass", 2, 1)
	if got, want := takenSorted(labels), []string{"add " + mergewindowtest.Repo + " #2", "add " + mergewindowtest.Repo + " #3"}; !slices.Equal(got, want) {
		t.Fatalf("the stalled pass sent %q; want %q", got, want)
	}
	labels.stall(false)
	r.pass(false)
	if got, want := takenSorted(labels), []string{"add " + mergewindowtest.Repo + " #2", "add " + mergewindowtest.Repo + " #3"}; !slices.Equal(got, want) {
		t.Fatalf("the pass after the stall sent %q; want each label that did not stand sent again, %q", got, want)
	}
	requireJournalledLabelWrite(t, r, 2, "add", "written")
	requireJournalledLabelWrite(t, r, 3, "add", "written")
}

// TestMergeWindowVerdictForEveryPullRequestCountsAnAddOfUnknownOutcomeAsItsOwn: an add the label
// budget cut before GitHub answered may have landed, so the journal keeps its outcome as unknown,
// not failed, and once the repository leaves the CI gate the window removes the label as its own.
func TestMergeWindowVerdictForEveryPullRequestCountsAnAddOfUnknownOutcomeAsItsOwn(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.h.Evaluator.LabelBudget = 300 * time.Millisecond
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	labels.answerLate(true)
	r.pass(true)
	r.requireHeld(t, "the pass whose add GitHub answered late", 2, 1)
	requireWrites(t, "the pass whose add GitHub answered late", labels, "add "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "add", "unknown")
	labels.answerLate(false)
	r.pass(true)
	requireWrites(t, "the pass that reads the label standing", labels)

	r.h.Evaluator.CIGate = nil
	r.pass(false)
	requireWrites(t, "the pass with the gate off", labels, "remove "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "remove", "written")
}

// TestMergeWindowVerdictForEveryPullRequestResendsALabelInARetryWait: a pass whose check posts
// GitHub refused leaves its repository in a retry wait, which the next pass does not judge; that
// pass still sends again the label write the failed pass left unmatched, from the decisions it
// recorded: an unanswered write at once, and a refused one once its minute has passed.
func TestMergeWindowVerdictForEveryPullRequestResendsALabelInARetryWait(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		set     func(*heldLabels, bool)
		outcome string
		wait    time.Duration
	}{
		{name: "a write GitHub refused", set: (*heldLabels).refuse, outcome: "failed", wait: time.Minute},
		{name: "a write GitHub did not answer", set: (*heldLabels).stall, outcome: "unknown"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, labels := gatedRig(t)
			r.h.Evaluator.LabelBudget = 300 * time.Millisecond
			r.issue("ACME-1", "ACME", 1, "A")
			r.issue("ACME-2", "ACME", 2, "M")
			r.open(1, "ACME-1", true, "s.txt")
			r.open(2, "ACME-2", true, "s.txt")
			r.h.GitHub.RefuseWrites(http.MethodPost, http.StatusInternalServerError, 100)
			c.set(labels, true)
			r.pass(true)
			requireWrites(t, "the pass whose check posts failed", labels, "add "+mergewindowtest.Repo+" #2")
			requireJournalledLabelWrite(t, r, 2, "add", c.outcome)
			c.set(labels, false)
			judged := r.judgements()
			if c.wait > 0 {
				r.pass(false)
				requireWrites(t, "the pass in the retry wait within the refused write's wait", labels)
				r.h.Exec(`update merge_window_label_writes set written_at = written_at - make_interval(secs => $2)
					where lower(repo) = lower($1) and number = 2`, mergewindowtest.Repo, c.wait.Seconds())
			}
			r.pass(false)
			if r.judgements() != judged {
				t.Fatal("the passes after the failed check posts judged the repository; want it waiting out its retry")
			}
			requireWrites(t, "the pass in the retry wait", labels, "add "+mergewindowtest.Repo+" #2")
			requireJournalledLabelWrite(t, r, 2, "add", "written")
		})
	}
}

// TestMergeWindowVerdictForEveryPullRequestRemovesItsOwnLabelsOfOpenPullRequests: once a repository
// leaves the CI gate, the window reads its label journal for the open pull requests alone, so the
// read does not grow with the pull requests that closed: a closed pull request's label the window
// added stays, and is removed once the pull request opens again.
func TestMergeWindowVerdictForEveryPullRequestRemovesItsOwnLabelsOfOpenPullRequests(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.issue("ACME-3", "ACME", 3, "Z")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.open(3, "ACME-3", true, "s.txt")
	r.pass(true)
	if got, want := takenSorted(labels), []string{"add " + mergewindowtest.Repo + " #2", "add " + mergewindowtest.Repo + " #3"}; !slices.Equal(got, want) {
		t.Fatalf("the gated pass sent %q; want %q", got, want)
	}

	r.h.Evaluator.CIGate = nil
	r.h.Exec(`update pull_request_heads set state = 'closed' where lower(repo) = lower($1) and number = 3`, mergewindowtest.Repo)
	r.pass(false)
	requireWrites(t, "the pass with the gate off and #3 closed", labels, "remove "+mergewindowtest.Repo+" #2")
	r.h.Exec(`update pull_request_heads set state = 'open' where lower(repo) = lower($1) and number = 3`, mergewindowtest.Repo)
	r.pass(false)
	requireWrites(t, "the pass after #3 opened again", labels, "remove "+mergewindowtest.Repo+" #3")
}

type answeredLabels struct {
	mu     sync.Mutex
	writes []string
	fail   error
}

func (l *answeredLabels) AddHeld(_ context.Context, repo string, number int) ([]string, error) {
	return l.write(repo, number, "add", []string{mergewindow.HeldLabel})
}

func (l *answeredLabels) RemoveHeld(_ context.Context, repo string, number int) ([]string, error) {
	return l.write(repo, number, "remove", []string{})
}

func (l *answeredLabels) write(repo string, number int, action string, after []string) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writes = append(l.writes, fmt.Sprintf("%s %s #%d", action, repo, number))
	if l.fail != nil {
		return nil, l.fail
	}
	return after, nil
}

func (l *answeredLabels) taken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	taken := l.writes
	l.writes = nil
	return taken
}

// TestMergeWindowVerdictForEveryPullRequestResendsALabelWhenTheJudgementStops: a held repository
// that a pass judges because its installation's sibling is due, and whose judgement stops at the
// pass row's write, still has its labels matched to the decisions it recorded in that pass: a
// write GitHub did not answer at once, and one GitHub refused once its minute has passed.
func TestMergeWindowVerdictForEveryPullRequestResendsALabelWhenTheJudgementStops(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	for _, c := range []struct {
		name    string
		fail    error
		outcome string
		wait    time.Duration
	}{
		{name: "a write GitHub refused", fail: fmt.Errorf("%w: GitHub answered HTTP 422", mergewindow.ErrHeldLabelNotWritten), outcome: "failed", wait: time.Minute},
		{name: "a write GitHub did not answer", fail: errors.New("GitHub answered nothing"), outcome: "unknown"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
			h.Evaluator.Clock = h.Clock
			labels := &answeredLabels{fail: c.fail}
			h.Evaluator.CIGate, h.Evaluator.Labels = []string{"o/r"}, labels
			held, free := strings.Repeat("a", 40), strings.Repeat("b", 40)
			labelled := func(p *mergewindow.PullRequest) { p.Labels = []string{mergewindow.HeldLabel} }
			prs := map[string][]mergewindow.PullRequest{
				"o/r": {pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}, atHead(held), failedChecks, labelled)},
			}
			h.Evaluator.Repos = []string{"o/r", "o/q"}
			base := h.Origin.SHA("main")
			h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
				s := windowAt(base, prs[repo]...)
				s.Repo = repo
				return s, nil
			}
			lastWrite := func() (string, string) {
				t.Helper()
				var action, outcome string
				if err := h.Store.Pool.QueryRow(t.Context(), `select action, outcome from merge_window_label_writes
					where repo = 'o/r' and number = 1 order by id desc limit 1`).Scan(&action, &outcome); err != nil {
					t.Fatalf("read o/r #1's last label write: %v", err)
				}
				return action, outcome
			}
			h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
			h.Pass()
			if got, want := labels.taken(), []string{"remove o/r #1"}; !slices.Equal(got, want) {
				t.Fatalf("the first pass sent %q; want %q, which GitHub did not take", got, want)
			}
			if action, outcome := lastWrite(); action != "remove" || outcome != c.outcome {
				t.Fatalf("the first pass journalled %s (%s); want remove, %s", action, outcome, c.outcome)
			}
			labels.mu.Lock()
			labels.fail = nil
			labels.mu.Unlock()
			if _, err := h.Store.Pool.Exec(t.Context(), `create function refuse_or_pass() returns trigger language plpgsql as $$
				begin if new.repo = 'o/r' then raise exception 'the test refuses o/r''s pass row'; end if; return new; end $$;
				create trigger refuse_or_pass before insert or update on merge_window_passes for each row execute function refuse_or_pass()`); err != nil {
				t.Fatal(err)
			}
			if _, err := h.Store.Pool.Exec(t.Context(), `update merge_window_label_writes set written_at = written_at - make_interval(secs => $1)
				where repo = 'o/r' and number = 1`, c.wait.Seconds()); err != nil {
				t.Fatal(err)
			}
			prs["o/q"] = []mergewindow.PullRequest{pull(1, issueAt("ACME", 10), atHead(free), failedChecks)}
			h.Clock.Advance(time.Second)
			h.Pass()
			if got, want := labels.taken(), []string{"remove o/r #1"}; !slices.Equal(got, want) {
				t.Fatalf("the pass whose judgement of held o/r stopped at its pass row sent %q; want %q", got, want)
			}
			if action, outcome := lastWrite(); action != "remove" || outcome != "written" {
				t.Fatalf("o/r #1's last label write is %s (%s); want remove, written", action, outcome)
			}
		})
	}
}
