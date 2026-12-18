package mergewindow_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// heldLabels stands in for the window's label writer (mergewindow.LabelWrites): it changes the
// labels the harness's fake GitHub holds of each pull request, as GitHub's own answer to the
// write would, and records each write.
type heldLabels struct {
	h      *mergewindowtest.Harness
	mu     sync.Mutex
	writes []string
}

func (l *heldLabels) AddHeld(_ context.Context, repo string, number int) ([]string, error) {
	return l.write(repo, number, "add")
}

func (l *heldLabels) RemoveHeld(_ context.Context, repo string, number int) ([]string, error) {
	return l.write(repo, number, "remove")
}

func (l *heldLabels) write(repo string, number int, action string) ([]string, error) {
	var after []string
	l.h.GitHub.Edit(number, func(p *mergewindowtest.Pull) {
		p.Labels = slices.DeleteFunc(slices.Clone(p.Labels), func(label string) bool { return label == mergewindow.HeldLabel })
		if action == "add" {
			p.Labels = append(p.Labels, mergewindow.HeldLabel)
		}
		after = slices.Clone(p.Labels)
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	l.writes = append(l.writes, fmt.Sprintf("%s %s #%d", action, repo, number))
	return after, nil
}

// taken is each write since the last call, in order.
func (l *heldLabels) taken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	taken := l.writes
	l.writes = nil
	return taken
}

// gatedRig is the verdict rig with the CI gate on for the harness's repository, its label writes
// going to the fake GitHub.
func gatedRig(t *testing.T) (*verdictRig, *heldLabels) {
	t.Helper()
	r := newVerdictRig(t)
	labels := &heldLabels{h: r.h}
	r.h.Evaluator.CIGate, r.h.Evaluator.Labels = []string{mergewindowtest.Repo}, labels
	return r, labels
}

// labelOf sets pull request n's labels on the fake GitHub, as another writer does.
func labelOf(r *verdictRig, n int, labels ...string) {
	r.h.GitHub.Edit(n, func(p *mergewindowtest.Pull) { p.Labels = labels })
}

// requireWrites fails the test unless the label writes since the last read are want.
func requireWrites(t *testing.T, step string, l *heldLabels, want ...string) {
	t.Helper()
	if got := l.taken(); !slices.Equal(got, want) {
		t.Fatalf("%s: the window wrote %q; want %q", step, got, want)
	}
}

// requireJournalledLabelWrite fails the test unless the last write the label journal holds of
// pull request number is action, with outcome written.
func requireJournalledLabelWrite(t *testing.T, r *verdictRig, number int, action string) {
	t.Helper()
	var got, outcome, head string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select action, outcome, head from merge_window_label_writes
		where repo = $1 and number = $2 order by id desc limit 1`, mergewindowtest.Repo, number).Scan(&got, &outcome, &head); err != nil {
		t.Fatalf("read #%d's last label write: %v", number, err)
	}
	if got != action || outcome != "written" || head == "" {
		t.Fatalf("#%d's last label write is %s (%s) at %q; want %s, written, at its head", number, got, outcome, head, action)
	}
}

// TestMergeWindowVerdictForEveryPullRequestSetsTheHeldLabel: in a repository of the CI gate, after
// each decision the window sets merge-window:held to match the verdict, also where another writer
// changed the label: a held verdict adds it, a free or unread one removes it, and a pull request
// whose label already matches gets no write. A repository outside the gate gets no write.
func TestMergeWindowVerdictForEveryPullRequestSetsTheHeldLabel(t *testing.T) {
	t.Parallel()
	// holderAndHeld opens #1 (ACME-1, P1) and #2 (ACME-2, P2), both ready and conflicting in s.txt.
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
		requireJournalledLabelWrite(t, r, 2, "add")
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
		requireJournalledLabelWrite(t, r, 2, "remove")
	})

	t.Run("unread removes", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		r.open(1, "", true, "s.txt")
		labelOf(r, 1, mergewindow.HeldLabel)
		r.h.Reconcile()
		// No read has decided the pull request's issue link, so its rank was not read.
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
		r.pass(true)
		r.requireHeld(t, "after another writer removed the label", 2, 1)
		requireWrites(t, "after another writer removed the label", labels, "add "+mergewindowtest.Repo+" #2")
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
}

// TestMergeWindowVerdictForEveryPullRequestRemovesItsLabelsWhenTheGateGoesOff: once a repository
// leaves the CI gate, the window removes each label whose last journalled write was its own add,
// once, and leaves every other label as it stands, one another writer added among them.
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
	r.pass(true)
	requireWrites(t, "the first pass with the gate off", labels, "remove "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "remove")
	r.pass(true)
	requireWrites(t, "the next pass with the gate off", labels)
	var held []string
	r.h.GitHub.Edit(3, func(p *mergewindowtest.Pull) { held = slices.Clone(p.Labels) })
	if strings.Join(held, ",") != mergewindow.HeldLabel {
		t.Fatalf("#3's labels are %q; want the label another writer added left standing", held)
	}
}
