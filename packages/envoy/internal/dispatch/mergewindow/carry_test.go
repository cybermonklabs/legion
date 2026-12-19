package mergewindow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestApprovalCarry reads real Git proofs through the HTTP worker. Only base merges carry a
// standing review to a new head, in either parent order and whatever tree each records: a clean
// merge, a conflict resolution, or a merge that adds an edit. An ordinary commit and a merge of
// three parents carry none. Every required check still has to pass at that head.
func TestApprovalCarry(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	o := h.Origin
	work := o.Clone(t)
	main := o.SHA("main")
	base := o.Commit(t, work, main, "main edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
	apart := o.Commit(t, work, main, "edit q5", map[string]string{"q.txt": body("q", map[int]string{5: "q5 mine"})})
	clean := mergeOn(t, o, work, apart, base, "merge main")
	cleanBaseFirst := mergeWithEdits(t, o, work, clean, nil, "merge main, base first", base, apart)
	same := o.Commit(t, work, main, "edit s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
	resolved := mergeWithEdits(t, o, work, same, map[string]string{"s.txt": body("s", map[int]string{5: "s5 base and mine"})}, "merge main, resolving s5", same, base)
	resolvedBaseFirst := mergeWithEdits(t, o, work, resolved, nil, "resolve main, base first", base, same)
	edited := mergeWithEdits(t, o, work, clean, map[string]string{"edit.txt": "an edit the merge adds\n"}, "merge main, with an edit", apart, base)
	octopus := mergeWithEdits(t, o, work, clean, nil, "merge main and its parent", apart, base, main)
	nextBase := o.Commit(t, work, base, "advance main", map[string]string{"next.txt": "next\n"})
	suffix := mergeOn(t, o, work, resolved, nextBase, "clean merge after resolving")
	ordinary := o.Commit(t, work, clean, "ordinary edit", map[string]string{"after.txt": "after\n"})
	for n, row := range []struct {
		name, head, approved, checks string
		ready                        bool
	}{
		{"clean merge", clean, apart, "", true},
		{"clean base-first merge", cleanBaseFirst, apart, "", true},
		{"conflict-resolving merge", resolved, same, "", true},
		{"conflict-resolving base-first merge", resolvedBaseFirst, same, "", true},
		{"successive base merges", suffix, same, "", true},
		{"approval of a resolution carries", suffix, resolved, "", true},
		{"approval at the resolution", resolved, resolved, "", true},
		{"ordinary edit", ordinary, apart, "", false},
		{"merge of main with an edit carries", edited, apart, "", true},
		{"octopus merge", octopus, apart, "", false},
		{"nonancestor approval", clean, same, "", false},
		{"clean merge with running required check", clean, apart, "running", false},
		{"resolution with running required check", resolved, same, "running", false},
		{"clean merge with missing required check", clean, apart, "missing", false},
		{"resolution with missing required check", resolved, same, "missing", false},
		{"resolution with checks at the approved head only", resolved, same, "old", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := pull(n+1, issueRank(2, "ACME", "A"), atHead(row.head))
			p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: row.approved}}
			switch row.checks {
			case "running":
				p.PassedChecks, p.RunningChecks = nil, []string{"ci-ok"}
			case "missing":
				p.PassedChecks = nil
			case "old":
				p.ChecksHead = row.approved
			}
			s := window(p)
			s.Repo, s.BaseSHA = mergewindowtest.Repo, nextBase
			h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
			h.Pass()
			posts := h.Posted()
			if len(posts) == 0 {
				t.Fatal("the evaluator posted no verdict")
			}
			posted := posts[len(posts)-1]
			// A verdict with the same conclusion patches the existing run's output.
			// Read its conclusion from the run at the head, not the patch request.
			got, ok := h.GitHub.LatestCheckRun(row.head)
			if posted.Head != row.head || !ok || got.Summary != posted.Summary {
				t.Fatalf("the evaluator posted %+v, head %s holds %+v (present %t), want the posted summary at the new head", posted, row.head, got, ok)
			}
			basis := "approved at " + row.approved[:7]
			if row.approved != row.head {
				basis += ", carried across merges of main"
			}
			if row.ready {
				if got.Conclusion != "success" || !strings.Contains(got.Summary, "; "+basis+")") || strings.Contains(got.Summary, "not ready") {
					t.Fatalf("approval did not carry on basis %q: %+v", basis, got)
				}
			} else {
				if strings.Contains(got.Summary, "; approved at ") {
					t.Fatalf("ineligible head became ready: %+v", got)
				}
				switch row.checks {
				case "running":
					if !strings.Contains(got.Summary, "the required check ci-ok is still running at "+row.head[:7]) {
						t.Fatalf("readiness did not require the running check at the new head: %+v", got)
					}
				case "missing":
					if !strings.Contains(got.Summary, "the required check ci-ok has no passing run at "+row.head[:7]) {
						t.Fatalf("readiness did not require a check at the new head: %+v", got)
					}
				case "old":
					if got.Conclusion != "failure" || !strings.Contains(got.Summary, "the checks of #") {
						t.Fatalf("checks at the old head made the new head ready: %+v", got)
					}
				default:
					if !strings.Contains(got.Summary, "not ready") || strings.Contains(got.Summary, " not read)") {
						t.Fatalf("ineligible carry was accepted or left unread: %+v", got)
					}
				}
			}
			if s.PullRequests[0].Approvals[0].Proof != (mergewindow.Readiness{}) {
				t.Fatal("the evaluator mutated the loader's approval")
			}
			h.Pass()
			if len(h.Posted()) != len(posts) {
				t.Fatal("an unchanged input repeated publication")
			}
		})
	}
	t.Run("a pushed resolution waits for checks at its new head", func(t *testing.T) {
		x := mergewindowtest.NewHarness(t, storetest.Open(t))
		x.Evaluator.Worker = h.Evaluator.Worker
		x.PushMain(x.Origin.SHA("main"), nextBase)
		x.Issue("ACME-1", "ACME", 2, "A")
		x.Open(1, "ACME-1", same, "b1", "main")
		x.Approve(1, same)
		x.Settle(1, same)
		x.Reconcile()
		x.Pass()
		atApproval, ok := x.GitHub.LatestCheckRun(same)
		if !ok || !strings.Contains(atApproval.Summary, "; approved at "+same[:7]+")") {
			t.Fatalf("the approved head was not ready: %+v", atApproval)
		}
		x.Push(1, resolved)
		x.Reconcile()
		x.Pass()
		beforeChecks, ok := x.GitHub.LatestCheckRun(resolved)
		if !ok || strings.Contains(beforeChecks.Summary, "; approved at ") {
			t.Fatalf("the approved head's checks made the new head ready: %+v", beforeChecks)
		}
		x.Settle(1, resolved)
		x.Pass()
		afterChecks, ok := x.GitHub.LatestCheckRun(resolved)
		if !ok || afterChecks.Conclusion != "success" ||
			!strings.Contains(afterChecks.Summary, "; approved at "+same[:7]+", carried across merges of main)") {
			t.Fatalf("passing checks at the new head did not complete carry: %+v", afterChecks)
		}
	})
	t.Run("a head approval needs no worker proof", func(t *testing.T) {
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(server.Close)
		worker := h.Evaluator.Worker
		h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
		defer func() { h.Evaluator.Worker = worker }()
		p := pull(100, issueRank(2, "ACME", "A"), atHead(resolved))
		s := window(p)
		s.Repo = mergewindowtest.Repo
		s.BaseSHA = o.Commit(t, work, nextBase, "base for unavailable proof", map[string]string{"unavailable.txt": "base\n"})
		h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
		h.Pass()
		got, ok := h.GitHub.LatestCheckRun(resolved)
		if !ok || !strings.Contains(got.Summary, "; approved at "+resolved[:7]+")") || calls.Load() != 0 {
			t.Fatalf("head approval needed worker proof: calls=%d verdict=%+v", calls.Load(), got)
		}
		s.PullRequests[0].Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: same}}
		h.Pass()
		got, ok = h.GitHub.LatestCheckRun(resolved)
		if !ok || calls.Load() != 1 || got.Conclusion != "failure" || !strings.Contains(got.Summary, "the approval carry of #100") {
			t.Fatalf("an earlier approval bypassed unavailable proof: calls=%d verdict=%+v", calls.Load(), got)
		}
	})
	t.Run("an older worker still carries a clean merge", func(t *testing.T) {
		worker := h.Evaluator.Worker
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req conflicts.ForwardMergeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			answer, err := worker.ForwardMerges(r.Context(), req)
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			calls.Add(1)
			// Keep the real Git verdict but encode the wire shape of the preceding worker.
			type oldAnswer struct {
				Pair             conflicts.ForwardMergePair `json:"pair"`
				ForwardMergeOnly bool                       `json:"forward_merge_only"`
				ConflictMerges   []string                   `json:"conflict_merges"`
				Error            string                     `json:"error,omitempty"`
			}
			out := struct {
				Answers []oldAnswer `json:"answers"`
			}{}
			for _, a := range answer.Answers {
				out.Answers = append(out.Answers, oldAnswer{a.Pair, a.ForwardMergeOnly, a.ConflictMerges, a.Error})
			}
			_ = json.NewEncoder(w).Encode(out)
		}))
		t.Cleanup(server.Close)
		h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
		defer func() { h.Evaluator.Worker = worker }()
		// A distinct base avoids reusing the evaluator's already-known new-worker answer.
		olderBase := o.Commit(t, work, nextBase, "base for old worker", map[string]string{"old-worker.txt": "base\n"})
		p := pull(101, issueRank(2, "ACME", "A"), atHead(clean))
		p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: apart}}
		s := window(p)
		s.Repo, s.BaseSHA = mergewindowtest.Repo, olderBase
		h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
		h.Pass()
		got, ok := h.GitHub.LatestCheckRun(clean)
		if !ok || calls.Load() != 1 || got.Conclusion != "success" ||
			!strings.Contains(got.Summary, "; approved at "+apart[:7]+", carried across merges of main)") {
			t.Fatalf("the old worker's clean proof did not carry: calls=%d verdict=%+v", calls.Load(), got)
		}
	})
	t.Run("check mode asks for no approval carry", func(t *testing.T) {
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(server.Close)
		worker := h.Evaluator.Worker
		h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
		defer func() { h.Evaluator.Worker = worker }()
		p := pull(400, issueRank(2, "ACME", "A"), atHead(resolved))
		p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: same}}
		p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: resolved, AppID: 7, ID: 1, Conclusion: "success"}
		s := window(p)
		s.Repo, s.BaseSHA = mergewindowtest.Repo, nextBase
		s.RequiredChecks = append(s.RequiredChecks, "dispatch-approval")
		s.ApprovalCheck = mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 7}
		h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
		h.Pass()
		got, ok := h.GitHub.LatestCheckRun(resolved)
		if !ok || calls.Load() != 0 || !strings.Contains(got.Summary, "; approval check dispatch-approval passed at "+resolved[:7]+")") {
			t.Fatalf("check mode asked for review proof: calls=%d verdict=%+v", calls.Load(), got)
		}
		s.ApprovalCheck = mergewindow.ApprovalCheck{}
		h.Pass()
		got, ok = h.GitHub.LatestCheckRun(resolved)
		if !ok || calls.Load() != 1 || got.Conclusion != "failure" || !strings.Contains(got.Summary, "the approval carry of #400") {
			t.Fatalf("review mode bypassed carry proof: calls=%d verdict=%+v", calls.Load(), got)
		}
	})
	t.Run("a stacked layer carries merges of its own base", func(t *testing.T) {
		st := stackedLayer(t, o, work, main)
		for i, row := range []struct {
			name, head, baseRef, approved, readiness string
		}{
			{"conflict resolution", st.resolved, "b300", st.upperSame, "approved at " + st.upperSame[:7] + ", carried across merges of b300"},
			{"clean merge", st.clean, "b300", st.upperApart, "approved at " + st.upperApart[:7] + ", carried across merges of b300"},
			{"unknown base", st.clean, "gone", st.upperApart, "not ready: the head of base branch gone is not known"},
			{"head approval at unknown base", st.clean, "gone", st.clean, "approved at " + st.clean[:7]},
		} {
			t.Run(row.name, func(t *testing.T) {
				upper := pull(301+i, issueRank(2, "ACME", "A"), atHead(row.head), layerOf(9, row.baseRef))
				upper.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: row.approved}}
				s := window(pull(300, issueRank(2, "ACME", "A"), atHead(st.lowerHead), layerOf(9, "main")), upper)
				s.Repo, s.BaseSHA = mergewindowtest.Repo, nextBase
				h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
				h.Pass()
				got, ok := h.GitHub.LatestCheckRun(row.head)
				if !ok || !strings.Contains(got.Summary, "; "+row.readiness+")") {
					t.Fatalf("the layer's verdict did not say %q: %+v", row.readiness, got)
				}
			})
		}
	})
}

// TestAHeldApprovalCarryLeavesTimeForConflictQuestions proves that a worker which ignores the
// forward-merge deadline cannot spend the questions' budget. Its unanswered carry stays unread,
// never ready, while a lower-ranked pull request gets a success from a real conflict answer.
func TestAHeldApprovalCarryLeavesTimeForConflictQuestions(t *testing.T) {
	t.Parallel()
	// The test logs where its time goes, the shared fixture's span and the rest's: the evaluator's
	// log lines mark no end of the fixture, and go test -json gives a parallel test other tests' lines.
	start := time.Now()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	fixture := time.Since(start)
	o := h.Origin
	work := h.Work()
	main := o.SHA("main")
	base := o.Commit(t, work, main, "advance main", map[string]string{"base.txt": "base\n"})
	earlier := o.Commit(t, work, main, "first change", map[string]string{"one.txt": "one\n"})
	head := mergeOn(t, o, work, earlier, base, "merge main")
	other := o.Commit(t, work, base, "second change", map[string]string{"two.txt": "two\n"})
	p := pull(1, issueRank(1, "ACME", "A"), atHead(head))
	p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: earlier}}
	s := window(p, pull(2, issueRank(2, "ACME", "A"), atHead(other)))
	s.Repo, s.BaseSHA = mergewindowtest.Repo, base
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	held := holdCarryAt(t, h, base)
	finishHeldCarryPass(t, h, held)

	// A posted success here needs the real answer comparing #2's change with unread #1.
	run, ok := h.GitHub.LatestCheckRun(other)
	if !ok || run.Conclusion != "success" || run.Title != freeTitle(2) {
		t.Fatalf("the held carry left #2's conflict question unanswered: %+v", run)
	}
	run, ok = h.GitHub.LatestCheckRun(head)
	if !ok || run.Conclusion != "failure" || run.Title != "Not judged: the approval carry of #1" ||
		strings.Contains(run.Summary, "; approved at ") {
		t.Fatalf("an unanswered carry became ready instead of staying unread: %+v", run)
	}
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

// TestAPartialCarryKeepsAnsweredBases proves that an answered conflict-resolution carry remains
// usable when a request at another base exhausts the carry budget. Only that layer stays unread.
func TestAPartialCarryKeepsAnsweredBases(t *testing.T) {
	t.Parallel()
	start := time.Now()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	fixture := time.Since(start)
	o := h.Origin
	work := h.Work()
	main := o.SHA("main")
	base := o.Commit(t, work, main, "main edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
	mine := o.Commit(t, work, main, "head edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
	resolved := mergeWithEdits(t, o, work, mine, map[string]string{"s.txt": body("s", map[int]string{5: "s5 resolved"})}, "resolve main merge", mine, base)
	p := pull(1, issueRank(2, "ACME", "A"), atHead(resolved))
	p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: mine}}
	st := stackedLayer(t, o, work, main)
	lower := pull(300, issueRank(2, "ACME", "A"), atHead(st.lowerHead), layerOf(9, "main"))
	upper := pull(301, issueRank(2, "ACME", "A"), atHead(st.clean), layerOf(9, "b300"))
	upper.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: st.upperApart}}
	s := window(p, lower, upper)
	s.Repo, s.BaseSHA = mergewindowtest.Repo, base
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	held := holdCarryAt(t, h, st.lowerHead)
	finishHeldCarryPass(t, h, held)

	run, ok := h.GitHub.LatestCheckRun(resolved)
	if !ok || run.Conclusion != "success" || !strings.Contains(run.Summary, "; approved at "+mine[:7]+", carried across merges of main)") {
		t.Fatalf("the answered base's conflict-resolution proof was discarded: %+v", run)
	}
	run, ok = h.GitHub.LatestCheckRun(st.clean)
	if !ok || run.Conclusion != "failure" || run.Title != "Not judged: the approval carry of #301" ||
		strings.Contains(run.Summary, "; approved at ") {
		t.Fatalf("the stalled layer's unanswered carry did not stay unread: %+v", run)
	}
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

// TestAPartialCarryRetriesOnlyUnansweredPairs proves that one ForwardMerges call's completed
// 64-pair request survives a failure of its second request. In the next pass the evaluator asks
// only that second request's pairs, and all approvals become ready.
func TestAPartialCarryRetriesOnlyUnansweredPairs(t *testing.T) {
	t.Parallel()
	start := time.Now()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	fixture := time.Since(start)
	base := h.Origin.SHA("main")
	var prs []mergewindow.PullRequest
	var pairs []conflicts.ForwardMergePair
	for n := 1; n <= 33; n++ {
		head, earlier, second := fmt.Sprintf("%040x", n), fmt.Sprintf("%040x", n+100), fmt.Sprintf("%040x", n+200)
		p := pull(n, issueRank(2, "ACME", "A"), atHead(head))
		p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: earlier}, {Reviewer: "bob", Commit: second}}
		prs = append(prs, p)
		pairs = append(pairs, conflicts.ForwardMergePair{From: earlier, To: head}, conflicts.ForwardMergePair{From: second, To: head})
	}
	s := window(prs...)
	s.Repo, s.BaseSHA = mergewindowtest.Repo, base
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	var mu sync.Mutex
	var requests []conflicts.ForwardMergeRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/forward-merges" {
			t.Errorf("unexpected worker path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var req conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode forward-merge request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, req)
		n := len(requests)
		mu.Unlock()
		if n == 2 {
			http.Error(w, "the worker is busy", http.StatusServiceUnavailable)
			return
		}
		out := conflicts.ForwardMergeResponse{Answers: make([]conflicts.ForwardMergeAnswer, 0, len(req.Pairs))}
		for _, pair := range req.Pairs {
			out.Answers = append(out.Answers, conflicts.ForwardMergeAnswer{Pair: pair, ForwardMergeOnly: true, ConflictMerges: []string{}})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(server.Close)
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	h.Pass()
	firstPosts := h.Posted()
	mu.Lock()
	firstRequests := slices.Clone(requests)
	mu.Unlock()
	if len(firstRequests) != 2 || !slices.Equal(firstRequests[0].Pairs, pairs[:64]) || !slices.Equal(firstRequests[1].Pairs, pairs[64:]) {
		t.Fatalf("the first pass's requests = %+v, want the 66 pairs in requests of 64 and 2 at one base", firstRequests)
	}
	h.Clock.Advance(time.Minute)
	h.Pass()
	mu.Lock()
	again := slices.Clone(requests[2:])
	mu.Unlock()
	if len(again) != 1 || !slices.Equal(again[0].Pairs, pairs[64:]) || again[0].Base != base {
		t.Fatalf("the second pass re-asked completed pairs: got %+v, want only %+v at %s", again, pairs[64:], base)
	}
	for _, p := range prs {
		first := slices.IndexFunc(firstPosts, func(run mergewindowtest.PostedCheckRun) bool { return run.Head == p.Head })
		if first < 0 {
			t.Fatalf("the first pass posted no verdict for #%d", p.Number)
		}
		run := firstPosts[first]
		if p.Number == 33 {
			if run.Conclusion != "failure" || run.Title != "Not judged: the approval carry of #33" {
				t.Fatalf("the failed request's carry was not unread in the first pass: %+v", run)
			}
		} else if run.Conclusion != "success" || !strings.Contains(run.Summary, "; approved at "+p.Approvals[0].Commit[:7]+", carried across merges of main)") {
			t.Fatalf("the first pass discarded a completed carry of #%d: %+v", p.Number, run)
		}
		latest, ok := h.GitHub.LatestCheckRun(p.Head)
		if !ok || latest.Conclusion != "success" || !strings.Contains(latest.Summary, "; approved at ") {
			t.Fatalf("the second pass did not prove #%d's approval: %+v", p.Number, latest)
		}
	}
	t.Logf("the shared fixture took %v, and the rest of this test %v", fixture, time.Since(start)-fixture)
}

// holdCarryAt puts a worker beside the harness's real worker which ignores the deadline of each
// forward-merge request at base and holds it until its request context ends. Other requests go to
// the real worker, so answered pairs and conflict questions still have real Git proofs.
func holdCarryAt(t *testing.T, h *mergewindowtest.Harness, base string) <-chan conflicts.ForwardMergeRequest {
	t.Helper()
	realWorker := h.Evaluator.Worker
	held := make(chan conflicts.ForwardMergeRequest, 1)
	stop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/forward-merges":
			var req conflicts.ForwardMergeRequest
			err := json.NewDecoder(r.Body).Decode(&req)
			// Reading the body to EOF lets net/http observe the client close a held request.
			_, _ = io.Copy(io.Discard, r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req.Base == base {
				held <- req
				select {
				case <-r.Context().Done():
				case <-stop:
				}
				return
			}
			out, err := realWorker.ForwardMerges(r.Context(), req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(out)
		case "/v1/conflicts":
			var req conflicts.Request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			out, err := realWorker.Conflicts(r.Context(), req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(out)
		default:
			t.Errorf("unexpected worker path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(stop) })
	h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
	return held
}

// finishHeldCarryPass waits for a held request and an armed deadline before moving the fake to
// the earliest deadline. With separate budgets that ends only the forward-merge work; with one
// shared budget it ends all worker work, so the caller's verdict checks fail rather than hanging.
func finishHeldCarryPass(t *testing.T, h *mergewindowtest.Harness, held <-chan conflicts.ForwardMergeRequest) {
	t.Helper()
	h.Clock = clocktest.New(h.Clock.Now())
	h.Evaluator.Clock = h.Clock
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Pass()
	}()
	t.Cleanup(func() {
		testwait.Receive(t, "the held-carry pass to stop", done)
	})
	req := testwait.Receive(t, "the forward-merge request to reach its hold", held)
	if len(req.Pairs) == 0 {
		t.Fatal("the held request contains no pair")
	}
	armed := h.Clock.AwaitArmed(t, "the held forward-merge request's deadline", 1)
	h.Clock.Set(armed[0])
	testwait.Receive(t, "the pass to finish after the held request's deadline", done)
}
