package mergewindow_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

// TestTheDecisionJournalRecordsTheJudgementOfARelabelledRun: #2's own change conflicts with main,
// and peer #3, which conflicts with #1's change below it, owes the read of its Dispatch issue.
// The window judges #2 Not judged on that unread fact and the check publishes it as a conflict
// with main, so the decision journal records the judgement, not the published verdict.
//
// The control reads #3 below #1: the window then judges #2 a conflict with main itself and the
// journal records free, as it did before this change. A journal that recorded the published
// verdict would record free in both rows, and one that recorded unread in both would fail the
// control.
func TestTheDecisionJournalRecordsTheJudgementOfARelabelledRun(t *testing.T) {
	t.Parallel()
	build := func(peerRank mergewindow.DeliveryRank) (mergewindow.Snapshot, mergewindow.Answers) {
		s := window(
			pull(1, issueAt("ACME", 20), layerOf(5, "main")),
			pull(2, issueAt("ACME", 30), layerOf(5, "b1")),
			pull(3, peerRank),
			pull(9, issueAt("ACME", 5)),
		)
		a := answer(s, edge{headOf(1), headOf(3)})
		for key, given := range a {
			if key.Below == headOf(1) && key.Head == headOf(2) {
				given.Verdict, given.Files = conflicts.VerdictChangeConflictsBase, []string{"m.txt"}
				a[key] = given
			}
		}
		return s, a
	}
	for _, row := range []struct {
		name    string
		peer    mergewindow.DeliveryRank
		journal string
		lower   mergewindow.VerdictKind
	}{
		{"#3's Dispatch issue is unread: #2 is judged Not judged and journalled unread",
			mergewindow.DeliveryRank{Unread: "the Dispatch issue of #3", LinkUnread: true},
			"unread", mergewindow.NotJudged},
		{"#3 is read below #1: #2 is judged a conflict with main and journalled free",
			issueAt("ACME", 50), "free", mergewindow.Free},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, a := build(row.peer)
			e := mergewindow.Evaluate(s, a)
			if _, v := verdictOf(t, e.Heads, 2); v.Kind != mergewindow.ConflictsWithBase {
				t.Fatalf("published #2 = kind %v on %q; want a conflict with main in both rows", v.Kind, v.Unread)
			}
			if _, v := verdictOf(t, e.Heads, 1); v.Kind != row.lower {
				t.Fatalf("#1 = kind %v; want %v, which makes #2's judgement what this row tests", v.Kind, row.lower)
			}
			if got := mergewindow.JournalVerdicts(s, e); got[2] != row.journal {
				t.Fatalf("the journal of #2 = %q; want %q (every row: %+v)", got[2], row.journal, got)
			}
		})
	}
}
