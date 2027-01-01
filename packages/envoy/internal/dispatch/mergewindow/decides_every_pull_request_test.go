package mergewindow_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// informationWords are the words of a line that names a conflict with a pull request of higher
// rank that holds nothing: R12 shows such a conflict as information, and it holds nobody.
const informationWords = "information only"

// TestMergeWindowDecidesEveryPullRequest holds the cases of c-verdict (Verification v164) that
// R12 names. The window decides for each open pull request, ready or not, draft or not, whether it
// is held. It holds one only for a conflict with a ready pull request of higher rank, or with a
// member of a group in test or merging at any rank. A draft holds nobody, from the event that
// makes it a draft. Any other conflict with a pull request of higher rank is shown as
// information, and holds nothing. Each case runs the window as it runs today: one decision pass
// after the event, with no clock moved.
func TestMergeWindowDecidesEveryPullRequest(t *testing.T) {
	t.Parallel()

	t.Run("draft_held", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 1, "A")
		r.issue("ACME-2", "ACME", 2, "M")
		r.open(1, "ACME-1", true, "s.txt")
		draft := r.open(2, "ACME-2", true, "s.txt")
		r.h.Draft(2, true)
		r.pass(true)
		requireHeldCheck(t, r, "the pass after #2 became a draft", 2, draft, 1, "s.txt")
		if head, verdict, holders := decisionOf(t, r, 2); head != draft || verdict != "held" || holders != "1" {
			t.Fatalf("the window recorded the decision %s at %s held by %q for draft #2; want held at %s by 1", verdict, head, holders, draft)
		}
	})

	t.Run("draft_holds_nobody", func(t *testing.T) {
		t.Parallel()
		t.Run("of_higher_rank_and_otherwise_ready", func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.issue("ACME-1", "ACME", 1, "A")
			r.issue("ACME-2", "ACME", 2, "M")
			r.open(1, "ACME-1", true, "s.txt")
			lower := r.open(2, "ACME-2", true, "s.txt")
			r.h.Draft(1, true)
			r.pass(true)
			requireFreeCheck(t, r, "the pass after #1 became a draft", 2, lower)
		})
		t.Run("member_of_a_group_in_test", func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.issue("ACME-1", "ACME", 2, "M")
			r.issue("ACME-2", "ACME", 1, "A")
			member := r.open(1, "ACME-1", true, "s.txt")
			higher := r.open(2, "ACME-2", true, "s.txt")
			r.startStaging(t, mergebot.Member{Number: 1, Head: member})
			r.h.Draft(1, true)
			r.pass(true)
			requireFreeCheck(t, r, "the pass after the member #1 became a draft", 2, higher)
		})
	})

	t.Run("becomes_draft_frees_at_once", func(t *testing.T) {
		t.Parallel()
		t.Run("ready_of_higher_rank", func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.issue("ACME-1", "ACME", 1, "A")
			r.issue("ACME-2", "ACME", 2, "M")
			r.open(1, "ACME-1", true, "s.txt")
			lower := r.open(2, "ACME-2", true, "s.txt")
			r.pass(true)
			requireHeldCheck(t, r, "before #1 becomes a draft", 2, lower, 1, "s.txt")
			r.h.Draft(1, true)
			r.pass(false)
			requireFreeCheck(t, r, "the first decision after the event that made #1 a draft", 2, lower)
		})
		t.Run("member_of_a_group_in_test", func(t *testing.T) {
			t.Parallel()
			r := newVerdictRig(t)
			r.issue("ACME-1", "ACME", 2, "M")
			r.issue("ACME-2", "ACME", 1, "A")
			member := r.open(1, "ACME-1", true, "s.txt")
			higher := r.open(2, "ACME-2", true, "s.txt")
			r.startStaging(t, mergebot.Member{Number: 1, Head: member})
			r.pass(true)
			requireHeldCheck(t, r, "before the member #1 becomes a draft", 2, higher, 1, "s.txt")
			r.h.Draft(1, true)
			r.pass(false)
			requireFreeCheck(t, r, "the first decision after the event that made the member #1 a draft", 2, higher)
		})
	})

	t.Run("not_ready_higher_named_as_information", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name     string
			approved bool
			notReady func(r *verdictRig, head string)
		}{
			{name: "no_approving_review"},
			{name: "required_check_failed", approved: true, notReady: func(r *verdictRig, head string) { r.h.Settle(1, head, "ci-ok") }},
			{name: "issue_check_failed", approved: true, notReady: func(r *verdictRig, _ string) { r.results.fail("ACME-1") }},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				r := newVerdictRig(t)
				r.issue("ACME-1", "ACME", 1, "A")
				r.issue("ACME-2", "ACME", 2, "M")
				higher := r.open(1, "ACME-1", row.approved, "s.txt")
				lower := r.open(2, "ACME-2", true, "s.txt")
				if row.notReady != nil {
					row.notReady(r, higher)
				}
				r.pass(true)
				requireInformation(t, r, "the pass", 2, lower, 1, "s.txt")
			})
		}
	})

	t.Run("running_ci_higher_named_as_information", func(t *testing.T) {
		t.Parallel()
		for _, ci := range []struct {
			name string
			run  holderRun
		}{
			{"queued", queuedRun("ci-ok", holderActions)},
			{"running", runningRun("ci-ok", holderActions)},
		} {
			t.Run(ci.name, func(t *testing.T) {
				t.Parallel()
				first := holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), ci.run}}
				r := newHolderRig(t, holderOptions{first: &first})
				// The window as production runs it: production sets no running-holder limit, the
				// former 90-minute rule, for any repository.
				r.h.Evaluator.RunningHolderLimits = nil
				r.read(2, r.b, holderRead{runs: []holderRun{completedRun("pr-title", "success", holderActions), completedRun("ci-ok", "success", holderActions)}})
				r.pass(false)
				if take := r.wouldTake(); take.Take || !take.Running || take.Unread != "" {
					t.Fatalf("the merge bot answers %+v for #1; want #1 ready at its head but for its required CI, which is %s", take, ci.name)
				}
				requireInformation(t, r.verdictRig, "#1's required CI "+ci.name, 2, r.b, 1, "s.txt")
			})
		}
	})

	t.Run("lower_ready_holds_nothing", func(t *testing.T) {
		t.Parallel()
		r := newVerdictRig(t)
		r.issue("ACME-1", "ACME", 2, "M")
		r.issue("ACME-2", "ACME", 1, "A")
		lower := r.open(1, "ACME-1", true, "s.txt")
		higher := r.open(2, "ACME-2", true, "s.txt")
		r.pass(true)
		requireFreeCheck(t, r, "the pass", 2, higher)
		requireHeldCheck(t, r, "the pass", 1, lower, 2, "s.txt")
	})

	t.Run("group_member_holds_at_any_rank", func(t *testing.T) {
		t.Parallel()
		for _, ci := range []struct {
			name string
			set  func(c *mergewindowtest.CIRecords, head string, names ...string)
		}{
			{"queued", (*mergewindowtest.CIRecords).Queued},
			{"running", (*mergewindowtest.CIRecords).Running},
		} {
			t.Run(ci.name, func(t *testing.T) {
				t.Parallel()
				r := newVerdictRig(t)
				r.issue("ACME-1", "ACME", 2, "M")
				r.issue("ACME-2", "ACME", 1, "A")
				member := r.open(1, "ACME-1", true, "s.txt")
				higher := r.open(2, "ACME-2", true, "s.txt")
				r.startStaging(t, mergebot.Member{Number: 1, Head: member})
				ci.set(r.h.CI, member, "ci-ok")
				r.h.SettleAsRecorded(1, member)
				r.pass(true)
				_, s := r.last(t)
				k := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })
				if k < 0 {
					t.Fatal("the member #1 is not in the pass's snapshot")
				}
				p := s.PullRequests[k]
				if ready := mergewindow.WindowReadiness(p, mergewindow.BaseHeads(s)[p.BaseRef], s.Producer, s.Admission); ready.Ready || ready.Unread != "" {
					t.Fatalf("the window reads the member #1 as %+v; want it not ready, its required ci-ok %s", ready, ci.name)
				}
				requireHeldCheck(t, r, "the member #1's required ci-ok "+ci.name, 2, higher, 1, "s.txt")
			})
		}
	})
}

// requireFreeCheck is that pull request n at head is free and that its merge-window check is a
// success.
func requireFreeCheck(t *testing.T, r *verdictRig, step string, n int, head string) {
	t.Helper()
	r.requireFree(t, step, n)
	if run, ok := r.h.GitHub.LatestCheckRun(head); !ok || run.Conclusion != "success" {
		t.Fatalf("%s: the check run at #%d's head %s is %+v (posted %t); want a success", step, n, head, run, ok)
	}
}

// requireHeldCheck is that pull request n at head is held by holder alone, and that its failed
// merge-window check names the holder and each of files.
func requireHeldCheck(t *testing.T, r *verdictRig, step string, n int, head string, holder int, files ...string) {
	t.Helper()
	r.requireHeld(t, step, n, holder)
	run, ok := r.h.GitHub.LatestCheckRun(head)
	if title := fmt.Sprintf("Held by #%d", holder); !ok || run.Conclusion != "failure" || run.Title != title {
		t.Fatalf("%s: the check run at #%d's head %s is %+v (posted %t); want a failure titled %s", step, n, head, run, ok, title)
	}
	for _, want := range namedIn(holder, files) {
		if !strings.Contains(run.Summary, want) {
			t.Fatalf("%s: the held check of #%d does not name %s:\n%s", step, n, want, run.Summary)
		}
	}
}

// requireInformation is that pull request n at head is free, that its merge-window check is a
// success, and that its line and that check name holder and each of files as information only.
func requireInformation(t *testing.T, r *verdictRig, step string, n int, head string, holder int, files ...string) {
	t.Helper()
	requireFreeCheck(t, r, step, n, head)
	v, _ := r.verdict(t, n)
	run, _ := r.h.GitHub.LatestCheckRun(head)
	for _, want := range append(namedIn(holder, files), informationWords) {
		if !strings.Contains(v.Line, want) {
			t.Fatalf("%s: #%d's line does not say %q:\n%s", step, n, want, v.Line)
		}
		if !strings.Contains(run.Summary, want) {
			t.Fatalf("%s: the check of #%d does not say %q:\n%s", step, n, want, run.Summary)
		}
	}
}

func namedIn(holder int, files []string) []string {
	named := []string{fmt.Sprintf("#%d (", holder)}
	for _, f := range files {
		named = append(named, "`"+f+"`")
	}
	return named
}
