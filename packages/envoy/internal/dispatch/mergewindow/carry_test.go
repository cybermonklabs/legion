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

// TestApprovalCarry applies the actual evaluator's source and suffix proofs over the real
// forward-merge worker, keeping the first-approved boundary separate from later independent reads.
// A stacked layer's proofs are read at the head of the layer below it, its base branch's head.
func TestApprovalCarry(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	o := h.Origin
	work := o.Clone(t)
	base := o.Commit(t, work, o.SHA("main"), "main edits s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 base"})})
	apart := o.Commit(t, work, o.SHA("main"), "edit q5", map[string]string{"q.txt": body("q", map[int]string{5: "q5 mine"})})
	clean := mergeOn(t, o, work, apart, base, "merge main")
	cleanBaseFirst := mergeWithEdits(t, o, work, clean, nil, "merge main, base first", base, apart)
	same := o.Commit(t, work, o.SHA("main"), "edit s5", map[string]string{"s.txt": body("s", map[int]string{5: "s5 mine"})})
	resolved := mergeWithEdits(t, o, work, same, map[string]string{"s.txt": body("s", map[int]string{5: "s5 base and mine"})}, "merge main, resolving s5", same, base)
	edited := mergeWithEdits(t, o, work, clean, map[string]string{"edit.txt": "an edit the merge adds\n"}, "merge main, with an edit", apart, base)
	nextBase := o.Commit(t, work, base, "advance main", map[string]string{"next.txt": "next\n"})
	suffix := mergeOn(t, o, work, resolved, nextBase, "clean merge after resolving")
	afterEdit := o.Commit(t, work, suffix, "edit after clean merge", map[string]string{"after.txt": "after\n"})
	unrelated := o.Commit(t, work, base, "unrelated branch", map[string]string{"other.txt": "other\n"})
	secondBase := o.Commit(t, work, nextBase, "base edits q5", map[string]string{"q.txt": body("q", map[int]string{5: "q5 base"})})
	secondMine := o.Commit(t, work, suffix, "head edits q5", map[string]string{"q.txt": body("q", map[int]string{5: "q5 mine"})})
	secondMerge := mergeWithEdits(t, o, work, secondMine, map[string]string{"q.txt": body("q", map[int]string{5: "q5 resolved"})}, "resolve second base merge", secondMine, secondBase)
	composedHead := o.Commit(t, work, secondMerge, "ordinary edit after both resolutions", map[string]string{"after-both.txt": "after\n"})
	siblingReview := o.Commit(t, work, secondMerge, "review on a sibling branch", map[string]string{"sibling.txt": "reviewed\n"})
	approve := func(reviewer, commit string) mergewindow.Approval {
		return mergewindow.Approval{Reviewer: reviewer, Commit: commit}
	}
	// The refusal a row's verdict says: an approval before a merge that resolved a conflict does
	// not carry across it, and the verdict names that merge and why no approval reads it.
	refusals := map[string]string{
		"a merge of the base that resolved a conflict does not carry the approval":              "merge " + resolved[:7] + " resolved a conflict and has no independent approval",
		"an approval before the merge by its author does not carry and names the merge":         "approved at " + same[:7] + " by alice, who made merge " + resolved[:7] + ", which resolved a conflict",
		"an approval before a merge with an unlinked author does not carry and names the merge": "merge " + resolved[:7] + " resolved a conflict, and GitHub links its author or committer to no account",
	}
	for n, row := range []struct {
		name, head, author, committer string
		approvals                     []mergewindow.Approval
		readyAt, refusedMerge         string
	}{
		{"a clean merge of the base carries the approval", clean, "maker", "committer", []mergewindow.Approval{approve("alice", apart)}, apart, ""},
		{"a clean base-first merge of the base carries the approval", cleanBaseFirst, "maker", "committer", []mergewindow.Approval{approve("alice", apart)}, apart, ""},
		{"a merge of the base that resolved a conflict does not carry the approval", resolved, "maker", "committer", []mergewindow.Approval{approve("alice", same)}, "", resolved},
		{"an approval before the merge by its author does not carry and names the merge", resolved, "alice", "bill", []mergewindow.Approval{approve("alice", same)}, "", resolved},
		{"an approval before a merge with an unlinked author does not carry and names the merge", resolved, "", "bill", []mergewindow.Approval{approve("bob", same)}, "", resolved},
		{"an independent approval of the merge makes it ready again", resolved, "maker", "committer", []mergewindow.Approval{approve("alice", same), approve("bob", resolved)}, resolved, ""},
		{"a merge of the base that adds an edit does not carry the approval", edited, "maker", "committer", []mergewindow.Approval{approve("alice", apart)}, "", ""},
		{"a head approval by the conflict merge author does not count", resolved, "alice", "bill", []mergewindow.Approval{approve("alice", resolved)}, "", resolved},
		{"a head approval by the conflict merge committer does not count", resolved, "alice", "bill", []mergewindow.Approval{approve("bill", resolved)}, "", resolved},
		{"a head approval with an unlinked author does not count", resolved, "", "bill", []mergewindow.Approval{approve("bob", resolved)}, "", resolved},
		{"a head approval with an unlinked committer does not count", resolved, "alice", "", []mergewindow.Approval{approve("bob", resolved)}, "", resolved},
		{"carried maker stays refused", suffix, "alice", "bill", []mergewindow.Approval{approve("alice", resolved)}, "", resolved},
		{"carried committer stays refused", suffix, "alice", "bill", []mergewindow.Approval{approve("bill", resolved)}, "", resolved},
		{"carried unlinked author stays refused", suffix, "", "bill", []mergewindow.Approval{approve("bob", resolved)}, "", resolved},
		{"carried unlinked committer stays refused", suffix, "alice", "", []mergewindow.Approval{approve("bob", resolved)}, "", resolved},
		{"carried independent source stays ready", suffix, "alice", "bill", []mergewindow.Approval{approve("bob", resolved)}, resolved, ""},
		{"an invalid earlier approval is not a checkpoint", suffix, "alice", "bill", []mergewindow.Approval{approve("bill", resolved), approve("alice", suffix)}, "", resolved},
		{"an independent earlier approval is a checkpoint after an edit", afterEdit, "alice", "bill", []mergewindow.Approval{approve("alice", afterEdit), approve("bob", resolved)}, afterEdit, ""},
		{"a later invalid approval does not erase source conflicts", suffix, "alice", "bill", []mergewindow.Approval{approve("bill", suffix), approve("alice", resolved)}, "", resolved},
		{"an unrelated valid approval does not erase source conflicts", suffix, "alice", "bill", []mergewindow.Approval{approve("bob", unrelated), approve("alice", resolved)}, "", resolved},
		{"an independent head read validates an eligible earlier approval", suffix, "alice", "bill", []mergewindow.Approval{approve("alice", resolved), approve("bob", suffix)}, suffix, ""},
		{"a fresh independent head approval survives an ineligible source", afterEdit, "alice", "bill", []mergewindow.Approval{approve("alice", resolved), approve("bob", afterEdit)}, afterEdit, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.GitHub.SetCommitAccounts(resolved, row.author, row.committer)
			h.GitHub.SetCommitAccounts(edited, "maker", "committer")
			p := pull(n+1, issueRank(2, "ACME", "A"), atHead(row.head))
			p.Approvals = row.approvals
			p.FirstApproved, p.ApprovalReads = o.SHA("main"), row.approvals
			s := window(p)
			s.Repo, s.BaseSHA = mergewindowtest.Repo, nextBase
			h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
			if row.head == suffix && len(row.approvals) == 1 {
				// Judge the source first, then move only the head through a clean base merge.
				s.PullRequests[0].Head, s.PullRequests[0].FactsHead, s.PullRequests[0].ChecksHead = resolved, resolved, resolved
				h.Pass()
				posts := h.Posted()
				atSource := posts[len(posts)-1]
				if strings.Contains(atSource.Summary, "; approved at "+resolved[:7]) != (row.readyAt != "") ||
					strings.Contains(atSource.Summary, " not read)") {
					t.Fatalf("wrong readiness before the clean suffix: %s", atSource.Summary)
				}
				s.PullRequests[0].Head, s.PullRequests[0].FactsHead, s.PullRequests[0].ChecksHead = row.head, row.head, row.head
			}
			h.Pass()
			posts := h.Posted()
			if len(posts) == 0 {
				t.Fatal("the evaluator posted no verdict")
			}
			posted := posts[len(posts)-1]
			if posted.Head != row.head || posted.Conclusion != "success" {
				t.Fatalf("the evaluator posted %+v, want a settled verdict at %s", posted, row.head)
			}
			if row.readyAt != "" {
				// The line's basis names the approval's commit, and an approval of an earlier head
				// says it carries across merges of main, the pull request's base.
				basis := "approved at " + row.readyAt[:7]
				if row.readyAt != row.head {
					basis += ", carried across merges of main"
				}
				if !strings.Contains(posted.Summary, "; "+basis+")") || strings.Contains(posted.Summary, "not ready") {
					t.Fatalf("valid approval did not establish readiness on the basis %q: %s", basis, posted.Summary)
				}
			} else if !strings.Contains(posted.Summary, "not ready") || strings.Contains(posted.Summary, " not read)") {
				t.Fatalf("refused approval was accepted or left unread: %s", posted.Summary)
			}
			if row.refusedMerge != "" && !strings.Contains(posted.Summary, "merge "+row.refusedMerge[:7]) {
				t.Fatalf("refusal does not name conflict merge %s: %s", row.refusedMerge, posted.Summary)
			}
			if words, ok := refusals[row.name]; ok && !strings.Contains(posted.Summary, "; not ready: "+words+")") {
				t.Fatalf("refusal does not say %q: %s", words, posted.Summary)
			}
			for _, a := range s.PullRequests[0].Approvals {
				if a.Proof != (mergewindow.Readiness{}) {
					t.Fatalf("the evaluator mutated a raw loader approval: %+v", a)
				}
			}
			reads, postedCount := h.GitHub.CommitAccountReads(), len(posts)
			h.Pass()
			if h.GitHub.CommitAccountReads() != reads || len(h.Posted()) != postedCount {
				t.Fatal("an unchanged completed input repeated proof reads or publication")
			}
			if row.head == suffix && len(row.approvals) == 1 &&
				(row.approvals[0].Reviewer == row.author || row.approvals[0].Reviewer == row.committer) {
				// The same maker approves N too. Replacing the standing opinion does
				// not turn either of that maker's historical approvals into M's reader.
				headApproval := mergewindow.Approval{Reviewer: row.approvals[0].Reviewer, Commit: suffix, ReviewID: 2}
				s.PullRequests[0].Approvals = []mergewindow.Approval{headApproval}
				s.PullRequests[0].ApprovalReads = append(slices.Clone(s.PullRequests[0].ApprovalReads), headApproval)
				h.Pass()
				posts := h.Posted()
				got := posts[len(posts)-1]
				if !strings.Contains(got.Summary, "not ready: ") || !strings.Contains(got.Summary, "merge "+resolved[:7]) ||
					strings.Contains(got.Summary, " not read)") || h.GitHub.CommitAccountReads() != reads+1 {
					t.Fatalf("the maker's head approval waived M: %s (account reads %d -> %d)", got.Summary, reads, h.GitHub.CommitAccountReads())
				}
			}
			if row.head == suffix && row.readyAt == suffix {
				// Bob's approval of the head names the basis while it stands. Once it no longer
				// stands, his read of the head still covers merge M, so Alice's earlier approval
				// stands alone, carried across the clean merge of main.
				s.PullRequests[0].Approvals = row.approvals[:1]
				h.Pass()
				posts := h.Posted()
				got := posts[len(posts)-1]
				if want := "; approved at " + resolved[:7] + ", carried across merges of main)"; !strings.Contains(got.Summary, want) ||
					strings.Contains(got.Summary, "not ready") {
					t.Fatalf("Bob's read of the head no longer validates Alice's approval of M: %s", got.Summary)
				}
			}
		})
	}
	t.Run("a first approval at a conflict merge needs no independent read", func(t *testing.T) {
		h.GitHub.SetCommitAccounts(resolved, "alice", "bill")
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(server.Close)
		worker := h.Evaluator.Worker
		h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
		defer func() { h.Evaluator.Worker = worker }()
		reads := h.GitHub.CommitAccountReads()
		p := pull(100, issueRank(2, "ACME", "A"), atHead(resolved))
		p.Approvals = []mergewindow.Approval{approve("alice", resolved)}
		p.FirstApproved, p.ApprovalReads = resolved, slices.Clone(p.Approvals)
		s := window(p)
		s.Repo, s.BaseSHA = mergewindowtest.Repo, nextBase
		h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
		h.Pass()
		posts := h.Posted()
		got := posts[len(posts)-1]
		if got.Head != resolved || got.Conclusion != "success" || strings.Contains(got.Summary, "not ready") ||
			!strings.Contains(got.Summary, "approved at "+resolved[:7]) {
			t.Fatalf("the first approval required a pre-boundary independent read: %+v", got)
		}
		if calls.Load() != 0 || h.GitHub.CommitAccountReads() != reads {
			t.Fatalf("an empty post-boundary range asked for proof: worker calls=%d, account reads=%d -> %d",
				calls.Load(), reads, h.GitHub.CommitAccountReads())
		}
		// An older standing approval still needs a clean suffix, even when no resolution
		// needs an independent read after the first-approved boundary.
		older := approve("alice", same)
		s.PullRequests[0].Approvals = []mergewindow.Approval{older}
		s.PullRequests[0].ApprovalReads = append(slices.Clone(p.ApprovalReads), older)
		h.Pass()
		posts = h.Posted()
		got = posts[len(posts)-1]
		if calls.Load() != 1 || got.Conclusion != "failure" || !strings.Contains(got.Summary, "the approval carry of #100") {
			t.Fatalf("an older approval bypassed its unavailable clean-suffix proof: calls=%d verdict=%+v", calls.Load(), got)
		}
	})
	// In check mode approval is the approval check alone, so the evaluator asks the conflict worker
	// for no approval proof: a review of an earlier head, which review mode carries only on the
	// worker's proof, asks nothing, and the passing run of the check at the head makes the pull
	// request ready. The same snapshot with no approval check configured asks for that proof.
	t.Run("in check mode the evaluator asks for no approval proof", func(t *testing.T) {
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		t.Cleanup(server.Close)
		worker := h.Evaluator.Worker
		h.Evaluator.Worker = conflicts.NewClient(server.URL, server.Client())
		defer func() { h.Evaluator.Worker = worker }()
		reads := h.GitHub.CommitAccountReads()
		p := pull(400, issueRank(2, "ACME", "A"), atHead(resolved))
		p.Approvals = []mergewindow.Approval{approve("alice", same)}
		p.FirstApproved, p.ApprovalReads = same, slices.Clone(p.Approvals)
		p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: resolved, AppID: 7, ID: 1, Conclusion: "success"}
		s := window(p)
		s.Repo, s.BaseSHA, s.RequiredChecks = mergewindowtest.Repo, nextBase, append(s.RequiredChecks, "dispatch-approval")
		s.ApprovalCheck = mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 7}
		h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
		h.Pass()
		posts := h.Posted()
		got := posts[len(posts)-1]
		if got.Head != resolved || got.Conclusion != "success" || !strings.Contains(got.Summary, "; approval check dispatch-approval passed at "+resolved[:7]+")") {
			t.Fatalf("check mode did not judge #400 ready by its approval check: %+v", got)
		}
		if calls.Load() != 0 || h.GitHub.CommitAccountReads() != reads {
			t.Fatalf("check mode asked for approval proof: worker calls=%d, account reads=%d -> %d", calls.Load(), reads, h.GitHub.CommitAccountReads())
		}
		s.ApprovalCheck = mergewindow.ApprovalCheck{}
		h.Pass()
		posts = h.Posted()
		got = posts[len(posts)-1]
		if calls.Load() == 0 || got.Conclusion != "failure" || !strings.Contains(got.Summary, "the approval carry of #400") {
			t.Fatalf("review mode asked no approval proof of a review of an earlier head: calls=%d verdict=%+v", calls.Load(), got)
		}
	})
	t.Run("different reviewers can read each others merges", func(t *testing.T) {
		x := mergewindowtest.NewHarness(t, storetest.Open(t))
		x.Evaluator.Worker = h.Evaluator.Worker
		x.PushMain(x.Origin.SHA("main"), secondBase)
		x.Issue("ACME-1", "ACME", 2, "A")
		x.Open(1, "ACME-1", same, "b1", "main")
		x.Approve(1, same)
		x.Settle(1, same)
		x.GitHub.SetCommitAccounts(resolved, "bill", "carol")
		x.GitHub.SetCommitAccounts(secondMerge, "alice", "carol")
		x.Push(1, composedHead)
		x.Settle(1, composedHead)
		at := time.Now().UTC().Add(time.Minute)
		record := func(reviewer, commit, state string, id int64) {
			x.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
				review := mergewindowtest.Review{Reviewer: reviewer, Commit: commit, State: state, WriteAccess: true, ID: id, SubmittedAt: at.Add(time.Duration(id) * time.Second)}
				p.Approvals = append(slices.DeleteFunc(slices.Clone(p.Approvals), func(r mergewindowtest.Review) bool { return r.Reviewer == reviewer }), review)
				p.History = append(slices.Clone(p.History), review)
			})
		}
		record("bill", secondMerge, "APPROVED", 100)
		record("alice", composedHead, "APPROVED", 101)
		require := func(ready bool, merge string) {
			t.Helper()
			x.Reconcile()
			x.Pass()
			posts := x.Posted()
			got := posts[len(posts)-1]
			if strings.Contains(got.Summary, "; approved at ") != ready || strings.Contains(got.Summary, " not read)") {
				t.Fatalf("independent resolution coverage ready=%t: %s", ready, got.Summary)
			}
			if merge != "" && !strings.Contains(got.Summary, "merge "+merge[:7]) {
				t.Fatalf("refusal does not name merge %s: %s", merge, got.Summary)
			}
		}
		// Bill's B is stale after the edit, and each standing reviewer made one merge.
		require(true, "")
		record("bill", siblingReview, "APPROVED", 103)
		x.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
			p.History = slices.Clone(p.History)
			for i := range p.History {
				if p.History[i].ID == 100 {
					p.History[i].Dismissed = true
				}
			}
		})
		// This review is not an ancestor of Head, but it contains both immutable merges.
		// The unrelated-branch case above does not contain the required merge.
		require(true, "")
		authority := func(canPush bool) {
			x.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
				p.History, p.Approvals = slices.Clone(p.History), slices.Clone(p.Approvals)
				for _, list := range [][]mergewindowtest.Review{p.History, p.Approvals} {
					for i := range list {
						if list[i].Reviewer == "bill" {
							list[i].WriteAccess = canPush
						}
					}
				}
			})
		}
		authority(false)
		require(false, secondMerge)
		authority(true)
		require(true, "")
		record("bill", composedHead, "CHANGES_REQUESTED", 104)
		// The later opinion removes Bill's standing approval, not his earlier read of M2.
		require(true, "")
		x.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
			p.History = slices.Clone(p.History)
			for i := range p.History {
				if p.History[i].ID == 103 {
					p.History[i].Dismissed = true
				}
			}
		})
		require(false, secondMerge)
	})
	t.Run("a later maker approval cannot hide an unread resolution", func(t *testing.T) {
		x := mergewindowtest.NewHarness(t, storetest.Open(t))
		x.Evaluator.Worker = h.Evaluator.Worker
		x.PushMain(x.Origin.SHA("main"), nextBase)
		x.Issue("ACME-1", "ACME", 2, "A")
		// The first approval's webhook was never seen. Its dismissed origin must be
		// reconstructed from GitHub, not guessed from Bill's latest standing opinion.
		x.Open(1, "ACME-1", afterEdit, "b1", "main")
		x.GitHub.SetCommitAccounts(resolved, "bill", "carol")
		x.Settle(1, afterEdit)
		at := time.Now().UTC().Add(time.Minute)
		x.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
			first := mergewindowtest.Review{Reviewer: "alice", Commit: same, WriteAccess: true, ID: 99, SubmittedAt: at, Dismissed: true}
			before := mergewindowtest.Review{Reviewer: "bill", Commit: resolved, WriteAccess: true, ID: 100, SubmittedAt: at.Add(time.Second)}
			head := mergewindowtest.Review{Reviewer: "bill", Commit: afterEdit, WriteAccess: true, ID: 101, SubmittedAt: at.Add(2 * time.Second)}
			p.History = []mergewindowtest.Review{first, before, head}
			p.Approvals = []mergewindowtest.Review{head}
		})
		x.Reconcile()
		snapshot, err := x.Evaluator.Load(t.Context(), mergewindowtest.Repo, x.Clock.Now())
		if err != nil || len(snapshot.PullRequests) != 1 || snapshot.PullRequests[0].FirstApproved != same {
			t.Fatalf("the first approved boundary was not reconstructed: %+v (%v)", snapshot, err)
		}
		x.Pass()
		posts := x.Posted()
		got := posts[len(posts)-1]
		if !strings.Contains(got.Summary, "not ready: ") || !strings.Contains(got.Summary, "merge "+resolved[:7]) || strings.Contains(got.Summary, " not read)") {
			t.Fatalf("a maker's later approval erased the unread resolution: %s", got.Summary)
		}
	})
	t.Run("a reversed-parent conflict merge still needs an independent read", func(t *testing.T) {
		// A merge of the base whose first parent is the base and whose second parent is the
		// branch (as `jj new main@origin @` produces) resolves the same conflict and still
		// requires an independent, linked reviewer.
		reversedResolved := mergeWithEdits(t, o, work, same, map[string]string{"s.txt": body("s", map[int]string{5: "s5 base and mine"})}, "merge main (base first), resolving s5", base, same)
		for i, tc := range []struct {
			name, author, committer, reviewer string
			wantReady                         bool
		}{
			{"maker approves", "alice", "bill", "alice", false},
			{"unlinked actor", "", "bill", "bob", false},
			{"independent reviewer approves", "alice", "bill", "bob", true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h.GitHub.SetCommitAccounts(reversedResolved, tc.author, tc.committer)
				p := pull(201+i, issueRank(2, "ACME", "A"), atHead(reversedResolved))
				p.Approvals = []mergewindow.Approval{approve(tc.reviewer, reversedResolved)}
				p.FirstApproved, p.ApprovalReads = same, p.Approvals
				s := window(p)
				s.Repo, s.BaseSHA = mergewindowtest.Repo, nextBase
				h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
				h.Pass()
				posts := h.Posted()
				if len(posts) == 0 {
					t.Fatal("the evaluator posted no verdict")
				}
				got := posts[len(posts)-1]
				if tc.wantReady {
					want := "; approved at " + reversedResolved[:7] + ")"
					if !strings.Contains(got.Summary, want) || strings.Contains(got.Summary, "not ready") {
						t.Fatalf("independent approval on reversed-parent conflict merge %s was not ready: %s", reversedResolved[:7], got.Summary)
					}
				} else if !strings.Contains(got.Summary, "not ready: ") || !strings.Contains(got.Summary, "merge "+reversedResolved[:7]) || strings.Contains(got.Summary, " not read)") {
					t.Fatalf("reversed-parent conflict merge %s bypassed independent-read check: %s", reversedResolved[:7], got.Summary)
				}
			})
		}
	})
	t.Run("a stacked layer's merges of its lower layer are judged as merges of its base", func(t *testing.T) {
		// The lower layer, #300, is open on main at lowerHead, and each upper layer, U, on #300's
		// head branch, b300, so U's merges of #300 are read at lowerHead, as a pull request's merges
		// of main are at main's head; a U on a branch no open pull request heads has no such base.
		st := stackedLayer(t, o, work, o.SHA("main"))
		h.GitHub.SetCommitAccounts(st.resolved, "alice", "bill")
		for i, row := range []struct {
			name, head, baseRef, firstApproved string
			approval                           mergewindow.Approval
			// readiness is what U's line says of its readiness, between "; " and ")".
			readiness string
		}{
			{"a merge of the lower layer that resolved a conflict needs an independent read", st.resolved, "b300", st.upperSame, approve("alice", st.resolved),
				"not ready: approved at " + st.resolved[:7] + " by alice, who made merge " + st.resolved[:7] + ", which resolved a conflict"},
			{"a clean merge of the lower layer carries the approval", st.clean, "b300", st.upperApart, approve("alice", st.upperApart),
				"approved at " + st.upperApart[:7] + ", carried across merges of b300"},
			{"a base branch that no open pull request heads has no known head", st.clean, "gone", st.upperApart, approve("alice", st.upperApart),
				"not ready: the head of base branch gone is not known"},
		} {
			t.Run(row.name, func(t *testing.T) {
				upper := pull(301+i, issueRank(2, "ACME", "A"), atHead(row.head), layerOf(9, row.baseRef))
				upper.Approvals = []mergewindow.Approval{row.approval}
				upper.FirstApproved, upper.ApprovalReads = row.firstApproved, upper.Approvals
				s := window(pull(300, issueRank(2, "ACME", "A"), atHead(st.lowerHead), layerOf(9, "main")), upper)
				s.Repo, s.BaseSHA = mergewindowtest.Repo, nextBase
				h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
				h.Pass()
				var got mergewindowtest.PostedCheckRun
				for _, p := range h.Posted() {
					if p.Head == row.head {
						got = p
					}
				}
				if !strings.Contains(got.Summary, "; "+row.readiness+")") {
					t.Fatalf("the verdict at #%d's head does not say %q: %+v", upper.Number, row.readiness, got)
				}
			})
		}
	})
}

// DismissAll revokes the exact standing reviews, not an earlier review by the same account.
// The reconcile reads their history through the fake GitHub before the snapshot consumes it.
func TestAllActiveDismissalsRevokeOnlyTheirApprovalHistoryReads(t *testing.T) {
	t.Parallel()
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	first := h.Origin.SHA("main")
	head := h.Commit(first, "change after the first approval", map[string]string{"approval-history.txt": "a newer head\n"})
	h.Issue("ACME-1", "ACME", 2, "A")
	h.Open(1, "ACME-1", head, "b1", "main")
	h.ApproveAs(1, "alice", first) // Review 1 stays in history, but is no longer the latest opinion.
	h.ApproveAs(1, "alice", head)  // Review 2 is already dismissed before DismissAll.
	h.Dismiss(1)
	h.ApproveAs(1, "bill", head) // Review 3 is the only active opinion DismissAll selects.
	h.DismissAll(1)
	h.DismissAll(1)
	h.ApproveAs(1, "carol", head) // Review 4 makes the pull request a subject of the history read.
	h.Reconcile()
	snapshot, err := h.Evaluator.Load(t.Context(), mergewindowtest.Repo, h.Clock.Now())
	if err != nil || len(snapshot.PullRequests) != 1 {
		t.Fatalf("read the reconciled approval history: %+v (%v)", snapshot, err)
	}
	p := snapshot.PullRequests[0]
	if len(p.Approvals) != 1 || p.Approvals[0].Reviewer != "carol" || p.Approvals[0].ReviewID != 4 {
		t.Fatalf("standing approvals after all-active dismissal = %+v; want only carol's new review 4", p.Approvals)
	}
	if len(p.ApprovalReads) != 2 ||
		!slices.ContainsFunc(p.ApprovalReads, func(r mergewindow.Approval) bool {
			return r.Reviewer == "alice" && r.ReviewID == 1 && r.Commit == first
		}) ||
		!slices.ContainsFunc(p.ApprovalReads, func(r mergewindow.Approval) bool { return r.Reviewer == "carol" && r.ReviewID == 4 && r.Commit == head }) {
		t.Fatalf("historical independent reads = %+v; want unselected review 1 and new review 4, never dismissed reviews 2 or 3", p.ApprovalReads)
	}
	if p.FirstApproved != first {
		t.Fatalf("the historical first-approved boundary = %q; want %s, not the newer head %s", p.FirstApproved, first, head)
	}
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
	p.FirstApproved, p.ApprovalReads = earlier, slices.Clone(p.Approvals)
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

// TestAPartialCarryReadsAccountsInItsReserve proves that answers returned before another base's
// request stalls can prove an independent approval in the same pass. The live account read uses
// the carry's remaining reserve, not the expired forward-merge context; the stalled layer stays
// unread.
func TestAPartialCarryReadsAccountsInItsReserve(t *testing.T) {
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
	h.GitHub.SetCommitAccounts(resolved, "maker", "committer")
	p := pull(1, issueRank(2, "ACME", "A"), atHead(resolved))
	p.Approvals = []mergewindow.Approval{{Reviewer: "bob", Commit: resolved}}
	p.FirstApproved = mine
	p.ApprovalReads = []mergewindow.Approval{{Reviewer: "alice", Commit: mine}, p.Approvals[0]}
	st := stackedLayer(t, o, work, main)
	lower := pull(300, issueRank(2, "ACME", "A"), atHead(st.lowerHead), layerOf(9, "main"))
	upper := pull(301, issueRank(2, "ACME", "A"), atHead(st.clean), layerOf(9, "b300"))
	upper.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: st.upperApart}}
	upper.FirstApproved, upper.ApprovalReads = st.upperApart, slices.Clone(upper.Approvals)
	s := window(p, lower, upper)
	s.Repo, s.BaseSHA = mergewindowtest.Repo, base
	h.Evaluator.Load = func(context.Context, string, time.Time) (mergewindow.Snapshot, error) { return s, nil }
	held := holdCarryAt(t, h, st.lowerHead)
	finishHeldCarryPass(t, h, held)

	run, ok := h.GitHub.LatestCheckRun(resolved)
	if !ok || run.Conclusion != "success" || !strings.Contains(run.Summary, "; approved at "+resolved[:7]+")") {
		t.Fatalf("the completed carry's independent approval was not proven in the account-read reserve: %+v", run)
	}
	if reads := h.GitHub.CommitAccountReads(); reads != 1 {
		t.Fatalf("the partial carry made %d live account reads, want one in its reserve", reads)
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
		head, earlier := fmt.Sprintf("%040x", n), fmt.Sprintf("%040x", n+100)
		p := pull(n, issueRank(2, "ACME", "A"), atHead(head))
		p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: earlier}}
		p.FirstApproved, p.ApprovalReads = earlier, slices.Clone(p.Approvals)
		prs = append(prs, p)
		pairs = append(pairs, conflicts.ForwardMergePair{From: base, To: head}, conflicts.ForwardMergePair{From: earlier, To: head})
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
