//go:build testhooks

package legion_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestACommitOnAnotherBaseIsJudgedAgainstThatBase is "a different base uses its own
// classification" on the task-form scheduler, in the rig of
// TestAnOrdinaryNewHeadSendsTheDeliveryBackAndItsChecksRunAgain. The pull request's base moves
// from main to release with its head unchanged, which keeps every pass (case 4 there). release is
// a branch one commit past the rig's main, and Dispatch records no tip for it, so the return reads
// GitHub's head of release. Then one event comes, and the check-states settler settles the issue:
//
//   - ordinary_commit: an own commit on the reported commit. join's receipt goes stale and the
//     delivery returns, as on main.
//   - merge_of_release: a merge of release's head into the reported commit. Every pass stands, and
//     the return answers not held.
//   - merge_of_main: main moves, and its record with it, and main is merged into the reported
//     commit. On release that is no merge of the base: join's receipt goes stale and the delivery
//     returns.
//   - release_read_fails: an own commit while GitHub does not answer the read of release. Nothing
//     is decided or written: every pass stands, the return answers the failed read, and the settler
//     leaves a retry mark.
//
// Red controls: the return's candidates joined to the default branch alone (ordinary_commit,
// merge_of_main and release_read_fails fail); release's head read as main's (merge_of_release,
// merge_of_main and release_read_fails fail).
func TestACommitOnAnotherBaseIsJudgedAgainstThatBase(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		stale bool
		event func(t *testing.T, r *approvalCommitRig) string
	}{
		{"ordinary_commit", true, func(t *testing.T, r *approvalCommitRig) string {
			return r.h.Origin.Commit(t, r.worktree, r.reported, "An own commit on release", map[string]string{"own.txt": "own\n"})
		}},
		{"merge_of_release", false, func(t *testing.T, r *approvalCommitRig) string {
			return r.mergeInto(t, r.release, "Merge release")
		}},
		{"merge_of_main", true, func(t *testing.T, r *approvalCommitRig) string {
			return r.mergeInto(t, r.moveMain(t), "Merge main into the pull request on release")
		}},
		{"release_read_fails", false, func(t *testing.T, r *approvalCommitRig) string {
			r.release = ""
			return r.h.Origin.Commit(t, r.worktree, r.reported, "An own commit while release is unread", map[string]string{"own.txt": "own\n"})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRig(t)
			r.onRelease(t)
			moved := c.event(t, r)
			r.readHead(t, moved, "release")
			r.Settle(t)
			if c.stale {
				r.requireReturned(t, moved)
				return
			}
			failed := c.name == "release_read_fails"
			if failed && r.retryMarks(t) == 0 {
				t.Fatalf("the return at %s with release unread left no retry mark for %s", moved, r.f.Issue.Key)
			}
			held, err := delivery.GateReaderReturnUncarriedTaskHeadsForTest((*delivery.CheckStatesSettlerTaskGateForTest(r.settler)), t.Context(), r.f.Issue.Key)
			if failed != (err != nil && strings.Contains(err.Error(), "/git/ref/heads/release")) || held {
				t.Fatalf("the direct return at %s answered held=%t, %v; want not held, and the failed read of release=%t", moved, held, err, failed)
			}
			r.requireStanding(t, moved, false)
		})
	}
}

// TestAReturnOnAnotherBaseComparesItsBaseBranchUnderTheIssueLock makes the reads of a return on
// release with no lock held (ordinaryTaskHead), then moves the pull request to another base,
// staging, with its head unchanged, and writes the return under the issue lock (returnTaskHead).
// With the base unchanged the write makes join's receipt stale; after the move it answers moved and
// writes nothing, as the reads were of release.
//
// Red control: the stored base branch left out of the comparison under the lock (moved_to_staging
// fails: the write makes the receipt stale).
func TestAReturnOnAnotherBaseComparesItsBaseBranchUnderTheIssueLock(t *testing.T) {
	t.Parallel()
	for _, retarget := range []string{"", "staging"} {
		name := "base_unchanged"
		if retarget != "" {
			name = "moved_to_" + retarget
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRig(t)
			r.onRelease(t)
			moved := r.h.Origin.Commit(t, r.worktree, r.reported, "An ordinary commit on release", map[string]string{"own.txt": "own\n"})
			r.readHead(t, moved, "release")
			gate := (*delivery.CheckStatesSettlerTaskGateForTest(r.settler))
			snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), r.f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			producer := delivery.UncarriedTaskProducerForTest(snapshot.TaskWorkflow, mergewindowtest.Repo, apitest.SettlementPull, moved)
			if producer == nil || producer.ID != r.join || producer.Report == nil || producer.Report.ID != r.receipt {
				t.Fatalf("the producer read before the lock is %+v; want join's attempt %s with receipt %s", producer, r.join, r.receipt)
			}
			ordinary, unknown, err := delivery.GateReaderOrdinaryTaskHeadForTest(gate, t.Context(), r.f.Issue.Key, mergewindowtest.Repo, "", "release", producer.Report.Commit, moved)
			if err != nil || !ordinary || unknown {
				t.Fatalf("the reads before the lock answered ordinary=%t unknown=%t, %v; want an ordinary head", ordinary, unknown, err)
			}
			if retarget != "" {
				r.readHead(t, moved, retarget)
			}
			got, err := delivery.GateReaderReturnTaskHeadForTest(gate, t.Context(), r.f.Issue.Key, mergewindowtest.Repo, apitest.SettlementPull, moved, "", "release", producer)
			if err != nil || got != (retarget != "") {
				t.Fatalf("the write under the lock answered moved=%t, %v; want moved=%t", got, err, retarget != "")
			}
			if retarget != "" {
				r.Publish(t)
				r.requireStanding(t, moved, false)
				return
			}
			if decision := r.Decision(t); decision != "stale" {
				t.Fatalf("join's receipt %s is %q after the return; want stale", r.receipt, decision)
			}
		})
	}
}

// TestTheGateCarriesAPassOnAnotherBaseOnlyOverAMergeOfThatBase reads the gate (ResultsAt) for the
// rig's pull request on release, with release's head as its base, once the settler published the
// check scope of the new head with no return (publish). At a merge of release into the reported
// commit the gate carries the passes and the acceptance, and records the carry of join's receipt
// there at release's head, on base_ref release. At a merge of main into the reported commit, which
// on release is no merge of the base, the gate refuses on task_delivery_head and records no carry.
//
// Red control: the carry's stored rows compared with main's recorded base on release too
// (merge_of_release fails: the write answers that the report is stale).
func TestTheGateCarriesAPassOnAnotherBaseOnlyOverAMergeOfThatBase(t *testing.T) {
	t.Parallel()
	for _, overRelease := range []bool{true, false} {
		name := "merge_of_main"
		if overRelease {
			name = "merge_of_release"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRig(t)
			r.onRelease(t)
			parent := r.release
			if !overRelease {
				parent = r.moveMain(t)
			}
			merge := r.mergeInto(t, parent, "Merge "+parent)
			r.readHead(t, merge, "release")
			r.Publish(t)
			result, err := r.gate.ResultsAt(t.Context(), r.f.Issue.Key, merge, mergewindowtest.Repo, r.release, apitest.SettlementPull)
			if err != nil || !result.Read || result.AcceptancePassed != overRelease ||
				overRelease != (len(result.Failing) == 0) || !overRelease && !slices.Contains(result.Failing, "task_delivery_head") {
				t.Fatalf("the gate at %s on release = %+v, %v; want the acceptance carried=%t, and task_delivery_head failing otherwise", merge, result, err, overRelease)
			}
			carries := apitest.CountRows(t, r.f.Database, `select count(*) from workflow_task_carried_heads
				where issue_key = $1 and head_sha = $2 and receipt_id = $3::uuid and base_ref = 'release' and base_sha = $4`,
				r.f.Issue.Key, merge, r.receipt, r.release)
			others := apitest.CountRows(t, r.f.Database, `select count(*) from workflow_task_carried_heads
				where issue_key = $1 and (base_ref <> 'release' or base_sha <> $2)`, r.f.Issue.Key, r.release)
			if want := map[bool]int64{true: 1, false: 0}[overRelease]; carries != want || others != 0 {
				t.Fatalf("the gate recorded %d carries of join's receipt at %s on release's head and %d on another base; want %d and none", carries, merge, others, want)
			}
		})
	}
}

// onRelease makes release a branch one commit past the rig's main and moves the pull request's
// base to it, with its head unchanged.
func (r *approvalCommitRig) onRelease(t *testing.T) {
	t.Helper()
	r.release = r.h.Origin.Commit(t, r.worktree, r.base, "release moves past main", map[string]string{"release.txt": "release\n"})
	r.readHead(t, r.reported, "release")
}

// moveMain moves main, and its record, one commit on and returns its new head.
func (r *approvalCommitRig) moveMain(t *testing.T) string {
	t.Helper()
	main := r.h.Origin.Commit(t, r.worktree, r.base, "main moves", map[string]string{"main_moved.txt": "moved\n"})
	r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
	r.base = main
	return main
}

// mergeInto pushes a merge of parent into the reported commit, with the tree Git's merge gives,
// and returns it.
func (r *approvalCommitRig) mergeInto(t *testing.T, parent, message string) string {
	t.Helper()
	tree := r.git(t, "merge-tree", "--write-tree", parent, r.reported)
	merge := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", parent, "-m", message)
	r.h.Origin.Push(t, r.worktree, merge)
	return merge
}
