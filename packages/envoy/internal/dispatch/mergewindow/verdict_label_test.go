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
	h            *mergewindowtest.Harness
	mu           sync.Mutex
	writes       []string
	refusing     bool
	stalled      bool
	late         bool
	beforeAnswer func()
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
	if l.beforeAnswer != nil {
		l.beforeAnswer()
	}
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

func TestMergeWindowLabelAttemptsLinkOnlyToTheDecisionThatSentThem(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	called := make(chan time.Time, 8)
	labels.beforeAnswer = func() {
		called <- r.h.Clock.Now().Truncate(time.Microsecond)
		r.h.Clock.Advance(time.Second)
	}
	var passStarted time.Time
	pass := func(read bool) {
		passStarted = r.h.Clock.Now().Truncate(time.Microsecond)
		r.pass(read)
	}
	check := func(attempt int, outcome string, withDecision bool) {
		t.Helper()
		var decidedAt, passDecidedAt *time.Time
		var sentAt time.Time
		var passID *int64
		var verdict *string
		var gotOutcome string
		if err := r.h.Store.Pool.QueryRow(t.Context(), `select w.decided_at, w.sent_at, w.pass_id, p.decided_at, d.verdict, w.outcome
			from merge_window_label_writes w
			left join merge_window_decision_passes p on p.pass_id=w.pass_id and p.repo=w.repo
			left join merge_window_pass_decisions d on d.pass_id=p.pass_id and d.number=w.number and d.head=w.head
			where w.repo=$1 and w.number=2 order by w.id desc limit 1`, mergewindowtest.Repo).
			Scan(&decidedAt, &sentAt, &passID, &passDecidedAt, &verdict, &gotOutcome); err != nil {
			t.Fatalf("read attempt %d: %v", attempt, err)
		}
		select {
		case entered := <-called:
			if sentAt.Before(passStarted) || sentAt.After(entered) || !sentAt.Before(r.h.Clock.Now()) {
				t.Fatalf("attempt %d: sent_at %v outside [%v, %v], clock now %v", attempt, sentAt, passStarted, entered, r.h.Clock.Now())
			}
		default:
			t.Fatalf("attempt %d did not call the label writer", attempt)
		}
		if gotOutcome != outcome {
			t.Fatalf("attempt %d: got %q, want %q", attempt, gotOutcome, outcome)
		}
		if withDecision {
			if decidedAt == nil || passID == nil || passDecidedAt == nil || !decidedAt.Equal(*passDecidedAt) ||
				sentAt.Before(*decidedAt) || verdict == nil || *verdict != "held" {
				t.Fatalf("attempt %d: origin time %v, pass %v, pass time %v, verdict %v", attempt, decidedAt, passID, passDecidedAt, verdict)
			}
		} else if decidedAt != nil || passID != nil {
			t.Fatalf("attempt %d: recorded-state retry or cleanup got origin %v and pass %v", attempt, decidedAt, passID)
		}
	}
	labels.refuse(true)
	pass(true)
	requireWrites(t, "the evaluated attempt", labels, "add "+mergewindowtest.Repo+" #2")
	check(1, "failed", true)
	labels.refuse(false)
	pass(false)
	requireWrites(t, "recorded-state retry", labels, "add "+mergewindowtest.Repo+" #2")
	check(2, "written", false)
	r.h.Evaluator.CIGate = nil
	pass(false)
	requireWrites(t, "cleanup", labels, "remove "+mergewindowtest.Repo+" #2")
	check(3, "written", false)
}

func TestMergeWindowLabelAttemptSurvivesDecisionRollback(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.h.Exec(`create function refuse_pass_commit() returns trigger language plpgsql as $$
		begin raise exception 'refuse the settlement at commit'; end $$;
		create constraint trigger refuse_pass_commit after insert on merge_window_decision_passes
		deferrable initially deferred for each row execute function refuse_pass_commit()`)
	r.pass(true)
	requireWrites(t, "failed settlement", labels, "add "+mergewindowtest.Repo+" #2")
	var recorded, sent bool
	var passID *int64
	var outcome string
	if err := r.h.Store.Pool.QueryRow(t.Context(), `select decided_at is not null, sent_at >= decided_at, pass_id, outcome
		from merge_window_label_writes where repo=$1 and number=2`, mergewindowtest.Repo).
		Scan(&recorded, &sent, &passID, &outcome); err != nil || !recorded || !sent || passID != nil || outcome != "written" {
		t.Fatalf("attempt after rollback: decision time %t, send order %t, pass %v, outcome %s, error %v", recorded, sent, passID, outcome, err)
	}
	for _, table := range []string{"merge_window_decisions", "merge_window_decision_inputs", "merge_window_decision_passes", "merge_window_pass_decisions"} {
		var count int
		if err := r.h.Store.Pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s survived rollback: %d rows, %v", table, count, err)
		}
	}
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
// whose label already matches gets no write. A write GitHub refused is sent again by the next pass,
// though nothing changed. A repository outside the gate gets no write.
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

	t.Run("a write GitHub refused is sent again by the next pass", func(t *testing.T) {
		t.Parallel()
		r, labels := gatedRig(t)
		holderAndHeld(r)
		labels.refuse(true)
		r.pass(true)
		requireWrites(t, "the refused pass", labels, "add "+mergewindowtest.Repo+" #2")
		requireJournalledLabelWrite(t, r, 2, "add", "failed")
		labels.refuse(false)
		judged := r.judgements()
		r.pass(false)
		if r.judgements() != judged {
			t.Fatal("the pass after the refusal judged the repository again; want it to find the input unchanged")
		}
		requireWrites(t, "the next pass", labels, "add "+mergewindowtest.Repo+" #2")
		requireJournalledLabelWrite(t, r, 2, "add", "written")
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
// own add, once, a removal GitHub refused again at the next pass, and leaves every other label as
// it stands, one another writer added among them.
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
// recorded.
func TestMergeWindowVerdictForEveryPullRequestResendsALabelInARetryWait(t *testing.T) {
	t.Parallel()
	r, labels := gatedRig(t)
	r.issue("ACME-1", "ACME", 1, "A")
	r.issue("ACME-2", "ACME", 2, "M")
	r.open(1, "ACME-1", true, "s.txt")
	r.open(2, "ACME-2", true, "s.txt")
	r.h.GitHub.RefuseWrites(http.MethodPost, http.StatusInternalServerError, 100)
	labels.refuse(true)
	r.pass(true)
	requireWrites(t, "the pass whose check posts failed", labels, "add "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "add", "failed")
	labels.refuse(false)
	judged := r.judgements()
	r.pass(false)
	if r.judgements() != judged {
		t.Fatal("the pass after the failed check posts judged the repository; want it waiting out its retry")
	}
	requireWrites(t, "the pass in the retry wait", labels, "add "+mergewindowtest.Repo+" #2")
	requireJournalledLabelWrite(t, r, 2, "add", "written")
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
	mu       sync.Mutex
	writes   []string
	refusing bool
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
	if l.refusing {
		return nil, fmt.Errorf("%w: GitHub answered HTTP 422", mergewindow.ErrHeldLabelNotWritten)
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
// pass row's write, still has its labels matched to the decisions it recorded in that pass.
func TestMergeWindowVerdictForEveryPullRequestResendsALabelWhenTheJudgementStops(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	h.Evaluator.Clock = h.Clock
	labels := &answeredLabels{refusing: true}
	h.Evaluator.CIGate, h.Evaluator.Labels = []string{"o/r"}, labels
	held, free := strings.Repeat("a", 40), strings.Repeat("b", 40)
	failed := func(p *mergewindow.PullRequest) { p.FailedChecks = []string{"ci-ok"} }
	labelled := func(p *mergewindow.PullRequest) { p.Labels = []string{mergewindow.HeldLabel} }
	prs := map[string][]mergewindow.PullRequest{
		"o/r": {pull(1, mergewindow.DeliveryRank{Unread: "the Dispatch issue of #1"}, atHead(held), failed, labelled)},
	}
	h.Evaluator.Repos = []string{"o/r", "o/q"}
	base := h.Origin.SHA("main")
	h.Evaluator.Load = func(_ context.Context, repo string, _ time.Time) (mergewindow.Snapshot, error) {
		return mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: base,
			RequiredChecks: []string{"ci-ok"}, PullRequests: prs[repo]}, nil
	}
	h.GitHub.RefuseWrites(http.MethodPost, http.StatusBadGateway, 1)
	h.Pass()
	if got, want := labels.taken(), []string{"remove o/r #1"}; !slices.Equal(got, want) {
		t.Fatalf("the first pass sent %q; want %q, which GitHub refused", got, want)
	}
	labels.mu.Lock()
	labels.refusing = false
	labels.mu.Unlock()
	if _, err := h.Store.Pool.Exec(t.Context(), `create function refuse_or_pass() returns trigger language plpgsql as $$
		begin if new.repo = 'o/r' then raise exception 'the test refuses o/r''s pass row'; end if; return new; end $$;
		create trigger refuse_or_pass before insert or update on merge_window_passes for each row execute function refuse_or_pass()`); err != nil {
		t.Fatal(err)
	}
	prs["o/q"] = []mergewindow.PullRequest{pull(1, issueAt("ACME", 10), atHead(free), failed)}
	h.Clock.Advance(time.Second)
	h.Pass()
	if got, want := labels.taken(), []string{"remove o/r #1"}; !slices.Equal(got, want) {
		t.Fatalf("the pass whose judgement of held o/r stopped at its pass row sent %q; want %q", got, want)
	}
	var action, outcome string
	if err := h.Store.Pool.QueryRow(t.Context(), `select action, outcome from merge_window_label_writes
		where repo = 'o/r' and number = 1 order by id desc limit 1`).Scan(&action, &outcome); err != nil || action != "remove" || outcome != "written" {
		t.Fatalf("o/r #1's last label write is %s (%s), %v; want remove, written", action, outcome, err)
	}
}
