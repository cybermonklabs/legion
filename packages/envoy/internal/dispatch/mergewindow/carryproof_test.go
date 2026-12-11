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
)

// The evaluator reads recorded worker answers, then applies the same proof as ProveCarry.
func TestProveCarryMatchesEvaluatorCarry(t *testing.T) {
	t.Parallel()
	const head, source = "head123456", "source123456"
	ready := mergewindow.Readiness{Ready: true}
	unread := mergewindow.Readiness{Unread: "the approval carry of #1"}
	for _, row := range []struct {
		name                           string
		baseMerges, forwardMerges      bool
		noAnswers, unknownBase, noBase bool
		stacked                        bool
		wantSource                     mergewindow.Readiness
	}{
		{name: "each standing approval needs its own suffix", noAnswers: true, wantSource: unread},
		{name: "base merges carry a resolution", baseMerges: true, wantSource: ready},
		{name: "an older worker proves clean carry", forwardMerges: true, wantSource: ready},
		{name: "before the first base read", noBase: true, wantSource: unread},
		{name: "own commit does not carry"},
		{name: "unread with no answer", noAnswers: true, wantSource: unread},
		{name: "base unknown", unknownBase: true, wantSource: mergewindow.Readiness{Reason: "the head of base branch gone is not known"}},
		{name: "unknown base before the first read", unknownBase: true, noBase: true, wantSource: unread},
		{name: "a stacked layer reads its own base", stacked: true, baseMerges: true, wantSource: ready},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := pull(1, issueRank(2, "ACME", "A"), atHead(head))
			p.Approvals = []mergewindow.Approval{{Reviewer: "reviewer", Commit: head}, {Reviewer: "another", Commit: source}}
			if row.unknownBase {
				p.BaseRef = "gone"
			}
			s := window(p)
			s.Repo = "o/r"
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
			answers := map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer{}
			pair := conflicts.ForwardMergePair{From: source, To: head}
			if !row.noAnswers {
				answers[pair] = conflicts.ForwardMergeAnswer{Pair: pair, BaseMergesOnly: row.baseMerges, ForwardMergeOnly: row.forwardMerges}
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
			e := &mergewindow.Evaluator{Worker: conflicts.NewClient(server.URL, server.Client())}
			live := s
			e.CarrySnapshot(t.Context(), s.Repo, "contents token", &live)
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
			})
			if !slices.Equal(lookupPairs, workerPairs) {
				t.Fatalf("ProveCarry asked %+v; want %+v from the evaluator's recorded answers", lookupPairs, workerPairs)
			}
			questions := mergewindow.CarryQuestions(s)
			if len(questions) != len(workerPairs) {
				t.Fatalf("CarryQuestions planned %+v; worker asked %+v", questions, workerPairs)
			}
			for i, q := range questions {
				if q.Base != base || q.Pair != workerPairs[i] {
					t.Errorf("carry question %+v differs from the live selection at %s: %+v", q, base, workerPairs[i])
				}
			}
			for i, p := range live.PullRequests {
				for j, a := range p.Approvals {
					if proof := got.PullRequests[i].Approvals[j].Proof; proof != a.Proof {
						t.Errorf("#%d approval %d has proof %+v, evaluator has %+v", p.Number, j, proof, a.Proof)
					}
				}
			}
			for i, want := range []mergewindow.Readiness{ready, row.wantSource} {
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
	p.Approvals = []mergewindow.Approval{{Reviewer: "reviewer", Commit: "older", Proof: mergewindow.Readiness{Reason: "caller proof"}}}
	s := window(p)
	before := s
	before.PullRequests = slices.Clone(s.PullRequests)
	before.PullRequests[0].Approvals = slices.Clone(p.Approvals)
	got := mergewindow.ProveCarry(s, mergewindow.CarryLookups{})
	if !reflect.DeepEqual(s, before) {
		t.Fatalf("ProveCarry mutated its input: got %+v, want %+v", s, before)
	}
	if got.PullRequests[0].Approvals[0].Proof.Unread != "the approval carry of #1" {
		t.Fatalf("ProveCarry kept the caller proof: %+v", got.PullRequests[0].Approvals[0].Proof)
	}
	got.PullRequests[0].Number = 99
	got.PullRequests[0].Approvals[0].Proof = mergewindow.Readiness{Ready: true}
	if !reflect.DeepEqual(s, before) {
		t.Fatal("the returned pull requests or standing approvals still alias the input")
	}
}

func TestProveCarryNilLookupsLeaveNeededProofsUnread(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"nil lookup", "missing answer", "answer with error", "wrong pair"} {
		t.Run(name, func(t *testing.T) {
			p := pull(1, issueRank(2, "ACME", "A"))
			p.Approvals = append(p.Approvals, mergewindow.Approval{Reviewer: "another", Commit: "older", Proof: mergewindow.Readiness{Ready: true}})
			l := mergewindow.CarryLookups{}
			if name != "nil lookup" {
				l.Answer = func(_ string, pair conflicts.ForwardMergePair) (conflicts.ForwardMergeAnswer, bool) {
					a := conflicts.ForwardMergeAnswer{Pair: pair, BaseMergesOnly: true}
					if name == "answer with error" {
						a.Error = "fetch refused"
					}
					if name == "wrong pair" {
						a.Pair.From = "another-commit"
					}
					return a, name != "missing answer"
				}
			}
			got := mergewindow.ProveCarry(window(p), l)
			for i, a := range got.PullRequests[0].Approvals {
				want := mergewindow.Readiness{Ready: true}
				if a.Commit != p.Head {
					want = mergewindow.Readiness{Unread: "the approval carry of #1"}
				}
				if a.Proof != want {
					t.Errorf("approval %d proof = %+v, want %+v", i, a.Proof, want)
				}
			}
		})
	}
}
