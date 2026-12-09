package mergewindow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The evaluator reads recorded worker answers and current accounts, then applies the same proof
// as ProveCarry. Historical reads and standing approvals ask for separate suffixes.
func TestProveCarryMatchesEvaluatorCarry(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	const head, source, historical, first, merge = "head123456", "source123456", "history123456", "first123456", "merge123456"
	h.GitHub.SetCommitAccounts(merge, "maker", "committer")
	ready := mergewindow.Readiness{Ready: true}
	unread := mergewindow.Readiness{Unread: "the approval carry of #1"}
	refused := mergewindow.Readiness{Reason: "approved at history by maker, who made merge merge12, which resolved a conflict"}
	for _, row := range []struct {
		name                             string
		makerOnly, noAnswers, noBoundary bool
		noSuffix, unknownBase, stacked   bool
		sharedSuffix, noBase             bool
		wantHead, wantSource             mergewindow.Readiness
	}{
		{name: "independent review ready", wantHead: ready, wantSource: ready},
		{name: "maker-only resolving merge refused", makerOnly: true, wantHead: refused, wantSource: refused},
		{name: "unread with no answer", noAnswers: true, wantHead: unread, wantSource: unread},
		{name: "base unknown", unknownBase: true, wantHead: mergewindow.Readiness{Reason: "the head of base branch gone is not known"}, wantSource: mergewindow.Readiness{Reason: "the head of base branch gone is not known"}},
		{name: "unknown base before the first read", unknownBase: true, noBase: true, wantHead: unread, wantSource: unread},
		{name: "independent review clears an unread boundary", noBoundary: true, wantHead: ready, wantSource: ready},
		{name: "maker cannot settle an unread boundary", makerOnly: true, noBoundary: true, wantHead: unread, wantSource: unread},
		{name: "each standing approval needs its own suffix", noSuffix: true, wantHead: ready, wantSource: unread},
		{name: "a stacked layer reads its own base", stacked: true, wantHead: ready, wantSource: ready},
		{name: "unread history still reads a shared unclean suffix", sharedSuffix: true, wantHead: unread},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := pull(1, issueRank(2, "ACME", "A"), atHead(head))
			p.Approvals = []mergewindow.Approval{{Reviewer: "maker", Commit: head}, {Reviewer: "maker", Commit: source}}
			p.FirstApproved = first
			p.ApprovalReads = append([]mergewindow.Approval{{Reviewer: "independent", Commit: historical}}, p.Approvals...)
			if row.makerOnly {
				p.ApprovalReads[0].Reviewer = "maker"
			}
			if row.unknownBase {
				p.BaseRef = "gone"
			}
			s := window(p)
			s.Repo = mergewindowtest.Repo
			if row.noBase {
				s.BaseSHA = ""
			}
			base := s.BaseSHA
			if row.stacked {
				s.PullRequests[0].BaseRef = "b2"
				lower := pull(2, issueRank(2, "ACME", "B"), atHead("lower123456"))
				lower.Approvals = nil
				s.PullRequests = append(s.PullRequests, lower)
				base = lower.Head
			}
			if row.sharedSuffix {
				peer := p
				peer.Number = 2
				s.PullRequests[0].ApprovalReads = nil
				s.PullRequests = append(s.PullRequests, peer)
			}
			answers := map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer{}
			for _, from := range []string{base, first, historical, source} {
				pair := conflicts.ForwardMergePair{From: from, To: head}
				a := conflicts.ForwardMergeAnswer{Pair: pair, ConflictMerges: []string{}}
				if from == base || from == first {
					a.ConflictMerges = []string{merge}
				}
				a.ForwardMergeOnly = from == source && !row.sharedSuffix
				if row.noAnswers || row.noBoundary && from == first || row.noSuffix && from == source {
					continue
				}
				answers[pair] = a
			}
			var workerPairs []conflicts.ForwardMergePair
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req conflicts.ForwardMergeRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if req.Base != base {
					t.Errorf("worker read at base %s, want %s", req.Base, base)
				}
				workerPairs = append(workerPairs, req.Pairs...)
				out := conflicts.ForwardMergeResponse{}
				for _, pair := range req.Pairs {
					a, ok := answers[pair]
					if !ok {
						a = conflicts.ForwardMergeAnswer{Pair: pair, Error: "answer not recorded"}
					}
					out.Answers = append(out.Answers, a)
				}
				if err := json.NewEncoder(w).Encode(out); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			e := &mergewindow.Evaluator{GitHub: h.Evaluator.GitHub, Worker: conflicts.NewClient(server.URL, server.Client())}
			live := s
			e.CarrySnapshot(t.Context(), s.Repo, "fake merge-window contents token", &live)
			var lookupPairs []conflicts.ForwardMergePair
			got := mergewindow.ProveCarry(s, mergewindow.CarryLookups{
				Answer: func(at string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool) {
					if at != base {
						t.Fatalf("ProveCarry read at base %s, want %s", at, base)
					}
					lookupPairs = append(lookupPairs, pair)
					a, ok := answers[pair]
					return a, ok
				},
				Account: func(commit string) (mergewindow.ConflictMerge, bool) {
					if commit != merge {
						t.Fatalf("unexpected conflict merge %s", commit)
					}
					return mergewindow.ConflictMerge{Commit: commit, Author: "maker", Committer: "committer"}, true
				},
			})
			if row.noBase && len(lookupPairs) != 0 {
				t.Errorf("ProveCarry made %d carry lookups before the first base read, want none", len(lookupPairs))
			}
			wantPairs := workerPairs
			if row.sharedSuffix {
				wantPairs = append([]conflicts.ForwardMergePair{{From: source, To: head}}, workerPairs...)
			}
			if !slices.Equal(lookupPairs, wantPairs) {
				t.Fatalf("ProveCarry asked %+v; want %+v from the evaluator's recorded answers", lookupPairs, wantPairs)
			}
			for i, p := range live.PullRequests {
				for j, a := range p.Approvals {
					if proof := got.PullRequests[i].Approvals[j].Proof; proof != a.Proof {
						t.Errorf("#%d approval %d has proof %+v, evaluator has %+v", p.Number, j, proof, a.Proof)
					}
				}
			}
			for i, want := range []mergewindow.Readiness{row.wantHead, row.wantSource} {
				if proof := got.PullRequests[0].Approvals[i].Proof; proof != want {
					t.Errorf("approval %d proof = %+v, want %+v", i, proof, want)
				}
			}
		})
	}
}

func TestProveCarryKeepsItsInputIntact(t *testing.T) {
	t.Parallel()
	p := pull(1, issueRank(2, "ACME", "A"))
	p.FirstApproved = "first"
	p.Approvals = []mergewindow.Approval{{Reviewer: "reviewer", Commit: p.Head, Proof: mergewindow.Readiness{Reason: "caller proof"}}}
	// The loader may share the standing approval slice with the history slice.
	p.ApprovalReads = p.Approvals
	s := window(p)
	before := s
	before.PullRequests = slices.Clone(s.PullRequests)
	before.PullRequests[0].Approvals = slices.Clone(p.Approvals)
	before.PullRequests[0].ApprovalReads = slices.Clone(p.ApprovalReads)
	got := mergewindow.ProveCarry(s, mergewindow.CarryLookups{})
	if !reflect.DeepEqual(s, before) {
		t.Fatalf("ProveCarry mutated its input: got %+v, want %+v", s, before)
	}
	if got.PullRequests[0].Approvals[0].Proof.Unread != "the approval carry of #1" {
		t.Fatalf("ProveCarry kept the caller proof: %+v", got.PullRequests[0].Approvals[0].Proof)
	}
	if !slices.Equal(got.PullRequests[0].ApprovalReads, before.PullRequests[0].ApprovalReads) {
		t.Fatal("ProveCarry changed the historical approval reads")
	}
	got.PullRequests[0].Number = 99
	got.PullRequests[0].Approvals[0].Proof = mergewindow.Readiness{Ready: true}
	if !reflect.DeepEqual(s, before) {
		t.Fatal("the returned pull requests or standing approvals still alias the input")
	}
}

func TestProveCarryNilLookupsLeaveNeededProofsUnread(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"both nil", "answer nil", "account nil", "answer with error", "answer without merge list"} {
		t.Run(name, func(t *testing.T) {
			p := pull(1, issueRank(2, "ACME", "A"))
			p.FirstApproved = "first"
			p.Approvals = append(p.Approvals, mergewindow.Approval{Reviewer: "another", Commit: "older", Proof: mergewindow.Readiness{Ready: true}})
			p.ApprovalReads = p.Approvals
			l := mergewindow.CarryLookups{}
			if name == "account nil" {
				l.Answer = func(_ string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool) {
					return conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true, ConflictMerges: []string{"merge"}}, true
				}
			}
			if name == "answer with error" || name == "answer without merge list" {
				// The live evaluator keeps neither: an answer with an error, or one that omits
				// the conflict merges of an older worker, leaves the carry unread.
				l.Answer = func(_ string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool) {
					a := conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true, ConflictMerges: []string{}}
					if name == "answer with error" {
						a.Error = "fetch refused"
					} else {
						a.ConflictMerges = nil
					}
					return a, true
				}
				l.Account = func(commit string) (mergewindow.ConflictMerge, bool) {
					return mergewindow.ConflictMerge{Commit: commit, Author: "maker", Committer: "committer"}, true
				}
			}
			if name == "answer nil" {
				l.Account = func(commit string) (mergewindow.ConflictMerge, bool) {
					return mergewindow.ConflictMerge{Commit: commit, Author: "maker", Committer: "committer"}, true
				}
			}
			got := mergewindow.ProveCarry(window(p), l)
			for i, a := range got.PullRequests[0].Approvals {
				if want := (mergewindow.Readiness{Unread: "the approval carry of #1"}); a.Proof != want {
					t.Errorf("approval %d proof = %+v, want %+v", i, a.Proof, want)
				}
			}
		})
	}
}
