package mergewindowreplay

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestPreparedCarryQuestionsUseLiveSelectionAndLayerBases(t *testing.T) {
	t.Parallel()
	first := waiting(1)
	first.FirstApproved = "first"
	first.Approvals = []Approval{{Reviewer: "standing", Commit: "standing"}}
	first.ApprovalReads = []Approval{{Reviewer: "historical", Commit: "history"}, first.Approvals[0]}
	peer := first
	peer.Number, peer.HeadRef = 2, "peer"
	top := waiting(3)
	top.BaseRef, top.FirstApproved = first.HeadRef, "upper-first"
	top.Approvals = []Approval{{Reviewer: "upper", Commit: "upper-old"}}
	top.ApprovalReads = top.Approvals
	draft, conflicting, queuedPull := first, first, queued(6)
	draft.Number, draft.Head, draft.HeadRef, draft.Draft = 4, head(4), "b4", true
	conflicting.Number, conflicting.Head, conflicting.HeadRef, conflicting.Conflicting = 5, head(5), "b5", true
	queuedPull.Approvals, queuedPull.ApprovalReads, queuedPull.FirstApproved = first.Approvals, first.ApprovalReads, first.FirstApproved
	unread, unknown, noApproval := first, first, waiting(9)
	unread.Number, unread.Head, unread.HeadRef, unread.ApprovalReads = 7, head(7), "b7", nil
	unknown.Number, unknown.Head, unknown.HeadRef, unknown.BaseRef = 8, head(8), "b8", "unrecorded-branch"
	in := record([]int{6}, first, peer, top, draft, conflicting, queuedPull, unread, unknown, noApproval)
	in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
	p := prepared(t, in, 0)
	want := []CarryQuestion{
		{Base: in.BaseSHA, Pair: ForwardMergePair{From: in.BaseSHA, To: first.Head}},
		{Base: in.BaseSHA, Pair: ForwardMergePair{From: first.FirstApproved, To: first.Head}},
		{Base: in.BaseSHA, Pair: ForwardMergePair{From: "history", To: first.Head}},
		{Base: in.BaseSHA, Pair: ForwardMergePair{From: "standing", To: first.Head}},
		{Base: first.Head, Pair: ForwardMergePair{From: first.Head, To: top.Head}},
		{Base: first.Head, Pair: ForwardMergePair{From: top.FirstApproved, To: top.Head}},
		{Base: first.Head, Pair: ForwardMergePair{From: "upper-old", To: top.Head}},
	}
	if got := p.CarryQuestions(); !slices.Equal(got, want) {
		t.Fatalf("carry selection = %+v, want %+v", got, want)
	}
	if got := mergewindow.CarryQuestions(p.snapshot); !slices.Equal(got, want) {
		t.Fatalf("live shared selection = %+v, want %+v", got, want)
	}
	// A caller may edit its returned plan without changing what proof can read.
	returned := p.CarryQuestions()
	returned[0].Base = "invented"
	if got := p.CarryQuestions(); !slices.Equal(got, want) {
		t.Fatalf("caller changed prepared selection: %+v", got)
	}
	in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok", approvalCheck}, ApprovalCheck{Name: approvalCheck, AppID: 7}
	if got := prepared(t, in, 0).CarryQuestions(); len(got) != 0 {
		t.Fatalf("check mode asked review carry questions: %+v", got)
	}
	in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
	in.BaseSHA = ""
	if got := prepared(t, in, 0).CarryQuestions(); len(got) != 0 {
		t.Fatalf("empty BaseSHA planned carry questions: %+v", got)
	}
}

func TestPreparedCarryDoesNotReadUnselectedEvidence(t *testing.T) {
	t.Parallel()
	p := waiting(2)
	p.Approvals = []Approval{{Reviewer: "reviewer", Commit: "old", Proof: mergewindow.Readiness{Ready: true}}}
	p.FirstApproved = "old"
	// Unread history asks no pairs. Even an available unclean suffix must not
	// turn an unread proof into a settled refusal by supplying extra information.
	in := record(nil, p)
	in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
	prepared := prepared(t, in, 0)
	if got := prepared.CarryQuestions(); len(got) != 0 {
		t.Fatalf("unread history planned %+v", got)
	}
	w := prepared.ProveCarry(CarryLookups{
		Answer: func(_ string, pair ForwardMergePair) (ForwardMergeAnswer, bool) {
			t.Fatalf("read an unselected pair: %+v", pair)
			return ForwardMergeAnswer{}, false
		},
		Account: func(commit string) (ConflictMerge, bool) {
			t.Fatalf("read an unselected account: %s", commit)
			return ConflictMerge{}, false
		},
	})
	requireVerdict(t, w.Judge(nil), 2, NotJudged, "Not judged: the approval carry of #2", "the approval carry of #2")
	if !in.PullRequests[0].Approvals[0].Proof.Ready {
		t.Fatal("proof derivation changed recorded input")
	}
}

func TestPreparedCarryLeavesInvalidAnswersAndMissingAccountsUnread(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"old worker", "worker error", "wrong pair", "missing account", "missing answer"} {
		t.Run(mode, func(t *testing.T) {
			p := waiting(2)
			p.FirstApproved = "first"
			p.Approvals = []Approval{{Reviewer: "reviewer", Commit: p.Head, Proof: mergewindow.Readiness{Ready: true}}}
			p.ApprovalReads = p.Approvals
			in := record(nil, p)
			in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
			w := prepared(t, in, 0).ProveCarry(CarryLookups{
				Answer: func(_ string, pair ForwardMergePair) (ForwardMergeAnswer, bool) {
					a := ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true, ConflictMerges: []string{"resolution"}}
					switch mode {
					case "old worker":
						a.ConflictMerges = nil
					case "worker error":
						a.Error = "object not captured"
					case "wrong pair":
						a.Pair.From = "another-commit"
					}
					return a, mode != "missing answer"
				},
			})
			if got := w.Questions(); len(got) != 0 {
				t.Fatalf("unproved approval planned conflicts: %+v", got)
			}
			requireVerdict(t, w.Judge(nil), 2, NotJudged, "Not judged: the approval carry of #2", "the approval carry of #2")
		})
	}
}

func TestPreparedCarryReusesASelectedSharedSuffix(t *testing.T) {
	t.Parallel()
	unread := waiting(1)
	unread.Approvals = []Approval{{Reviewer: "reviewer", Commit: "old"}}
	peer := unread
	peer.Number, peer.HeadRef = 2, "peer"
	peer.FirstApproved, peer.ApprovalReads = "old", peer.Approvals
	in := record(nil, unread, peer)
	in.RequiredChecks, in.ApprovalCheck = []string{"ci-ok"}, ApprovalCheck{}
	p := prepared(t, in, 0)
	want := []CarryQuestion{
		{Base: in.BaseSHA, Pair: ForwardMergePair{From: in.BaseSHA, To: unread.Head}},
		{Base: in.BaseSHA, Pair: ForwardMergePair{From: "old", To: unread.Head}},
	}
	if got := p.CarryQuestions(); !slices.Equal(got, want) {
		t.Fatalf("shared suffix selection = %+v, want %+v", got, want)
	}
	w := p.ProveCarry(CarryLookups{
		Answer: func(base string, pair ForwardMergePair) (ForwardMergeAnswer, bool) {
			if !slices.Contains(want, CarryQuestion{Base: base, Pair: pair}) {
				t.Fatalf("read an unselected pair at %s: %+v", base, pair)
			}
			return ForwardMergeAnswer{Pair: pair, ConflictMerges: []string{}}, true
		},
	})
	// A selected unclean suffix independently refuses carry, even for the peer
	// whose history is unread. Without that selected peer it must remain unread.
	if proof := w.snapshot.PullRequests[0].Approvals[0].Proof; proof != (mergewindow.Readiness{}) {
		t.Fatalf("shared unclean suffix left proof %+v, want a settled non-ready proof", proof)
	}
	_, verdict := verdictOf(t, w.Judge(nil), unread.Number)
	if verdict.Kind == NotJudged || len(verdict.Unread) != 0 {
		t.Fatalf("selected unclean suffix remained unread: %+v", verdict)
	}
}
