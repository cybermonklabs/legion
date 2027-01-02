//go:build testhooks

package legion_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// orderRig is one issue whose attesting joiner publishes pull request 72 from the input of pull
// request 71, as newApprovedJoin builds it. It is written again here so that the same file runs on
// the commit before the change, where newApprovedJoin does not exist.
type orderRig struct {
	joinedInputRig
	input, head   string
	inputReceipt  report.Receipt
	join, receipt string
	gate          *apidelivery.GateReader
}

const orderInputPull, orderOutputPull = 71, 72

func newOrderRig(t *testing.T) orderRig {
	t.Helper()
	r := newJoinedInputRig(t)
	const repo = mergewindowtest.Repo
	input := r.Commit(t, r.base, "Write the input", map[string]string{"input.txt": "input\n"})
	head := r.Commit(t, input, "Join the checked input", map[string]string{"joined.txt": "joined\n"})
	r.Open(t, orderInputPull, "input", input)
	r.Open(t, orderOutputPull, "output", head)
	r.SetPlan(t, map[string]any{"id": "input", "role": "implementer", "merges": false},
		map[string]any{"id": "join", "role": "joiner", "attests": []string{"input"}, "merges": true,
			"repository": repo, "pull_request": orderOutputPull},
		map[string]any{"id": "follow", "role": "reviewer", "attests": []string{"join"}})
	inputReceipt := r.Run(t, "input", "session-input", input, orderInputPull, "{}")
	join := r.Take(t, "join", r.Team)
	worker, binding := r.Worker(t, "session-join"), uuid.NewString()
	apitest.WantStatus(t, "confirm the joining attester as review", r.Call(t, http.MethodPut,
		"/runs/"+join+"/launches/1"+apitest.DurableReportBind, r.Daemon, report.Binding{
			TeamRun: r.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding, RoleType: "review",
			Repository: repo, PullRequest: orderOutputPull, Revision: head, ReadinessRevision: r.LaunchRevision(t, join),
		}), http.StatusOK)
	receipt := r.ReportFor(t, join, binding, worker, report.Facts{
		Summary: "Checked the input and published the join", Commit: head, Verdict: "pass", Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: orderOutputPull, RepositoryID: mergewindowtest.RepositoryID,
			PullID: mergewindowtest.PullRequestID(orderOutputPull)},
	})
	r.Run(t, "follow", "session-follow", head, orderOutputPull, "{}")
	return orderRig{joinedInputRig: r, input: input, head: head, inputReceipt: inputReceipt,
		join: join, receipt: receipt.ID, gate: apidelivery.NewGateReader(r.deps, nil)}
}

// settle is one pass of the gate's settler of joined merges (S).
func (r orderRig) settle(t *testing.T) {
	t.Helper()
	if err := apidelivery.GateReaderSettleJoinedTaskMergesForTest(r.gate, t.Context(), r.Issue.Key); err != nil {
		t.Fatalf("settle the joined merges: %v", err)
	}
}

// settleMarks runs the check-states settler as its loop does: it settles the joined merges only
// while a mark of the issue is due.
func (r orderRig) settleMarks(t *testing.T) {
	t.Helper()
	settler := apidelivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	for round := 1; round <= 5; round++ {
		more, err := apidelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), r.Issue.Key)
		if err != nil {
			t.Fatalf("check-states settle round %d: %v", round, err)
		}
		if !more {
			return
		}
	}
}

func (r orderRig) dueMarks(t *testing.T) int {
	t.Helper()
	marks, _, err := apidelivery.DueMarksOfForTest(t.Context(), r.Database.Pool, r.Issue.Key)
	if err != nil {
		t.Fatalf("read the due marks: %v", err)
	}
	return len(marks)
}

func (r orderRig) read(t *testing.T) *workflowstore.TaskWorkflow {
	t.Helper()
	w, err := workflowstore.ReadTaskWorkflow(t.Context(), r.Database.Pool, r.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (r orderRig) now(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := r.Database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// waitPast waits until the database's clock is past at.
func (r orderRig) waitPast(t *testing.T, at time.Time) {
	t.Helper()
	testwait.Until(t, "the database clock passes "+at.String(), func() (time.Time, bool) {
		now := r.now(t)
		return now, now.After(at)
	})
}

// approve is A and C: the gate's pass writes the joined approval and confirms it while Dispatch
// reads pull request 72 as open.
func (r orderRig) approve(t *testing.T) {
	t.Helper()
	const repo = mergewindowtest.Repo
	r.settle(t)
	w := r.read(t)
	if !w.HasJoinedApproval(w.Pull(repo, orderOutputPull), r.receipt) {
		if results, err := r.gate.ResultsAt(t.Context(), r.Issue.Key, r.head, repo, r.base, orderOutputPull); err != nil || !results.AcceptancePassed {
			t.Fatalf("the gate could not approve the joined content: %+v, %v", results, err)
		}
		w = r.read(t)
	}
	if !w.HasJoinedApproval(w.Pull(repo, orderOutputPull), r.receipt) {
		t.Fatal("the open pull request has no joined approval")
	}
}

type approvalRow struct {
	confirmed, ended *time.Time
	count            int
}

// approvalOf reads the newest joined approval that the join's carried row at head holds.
func (r orderRig) approvalOf(t *testing.T, head string) approvalRow {
	t.Helper()
	var a approvalRow
	if err := r.Database.Pool.QueryRow(t.Context(), `
		select (joined_approvals -> -1 ->> 'confirmed_at')::timestamptz, (joined_approvals -> -1 ->> 'ended_at')::timestamptz,
		       jsonb_array_length(joined_approvals)
		from workflow_task_carried_heads
		where issue_key = $1 and receipt_id = $2::uuid and head_sha = $3 and joined_scopes is not null
		order by jsonb_array_length(joined_approvals) desc limit 1`, r.Issue.Key, r.receipt, head).Scan(&a.confirmed, &a.ended, &a.count); err != nil {
		t.Fatalf("read the joined approval at %s: %v", head, err)
	}
	return a
}

func (r orderRig) confirmedAt(t *testing.T) time.Time {
	t.Helper()
	a := r.approvalOf(t, r.head)
	if a.confirmed == nil {
		t.Fatalf("the gate's approval is not confirmed: %+v", a)
	}
	return *a.confirmed
}

// unconfirm leaves the approval written and not confirmed, as a gate stopped between A and C.
func (r orderRig) unconfirm(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, r.Database, "stop the gate between an approval and its confirmation", `
		update workflow_task_carried_heads
		set joined_approvals = joined_approvals #- '{-1,confirmed_at}' where issue_key = $1`, r.Issue.Key)
	if a := r.approvalOf(t, r.head); a.confirmed != nil {
		t.Fatalf("the approval is still confirmed: %+v", a)
	}
}

// withdraw is W: the rows that GateReader.withdrawJoinedCarry writes, with its end time given.
func (r orderRig) withdraw(t *testing.T, ended time.Time) {
	t.Helper()
	apitest.SeedExec(t, r.Database, "the gate withdraws the joined carry", `
		update workflow_task_carried_heads c
		set joined_withdrawn = true, carry_kept = false, joined_approvals = end_joined_approval(c.joined_approvals, $3::timestamptz)
		where c.issue_key = $1 and c.head_sha = $2 and not c.joined_withdrawn and c.landed_sha is null
		  and exists (select from workflow_task_carried_heads source
		      where (source.issue_key, source.repository, source.pull_request, source.base_ref, source.head_sha, source.base_sha) =
		            (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.base_sha)
		        and source.receipt_id = $4::uuid and source.joined_scopes is not null)`, r.Issue.Key, r.head, ended, r.receipt)
	if a := r.approvalOf(t, r.head); a.ended == nil {
		t.Fatalf("the approval did not end: %+v", a)
	}
}

// mergeCommit is M on GitHub's side: the merge commit of head in the origin's main.
func (r orderRig) mergeCommit(t *testing.T, head, kind string) string {
	t.Helper()
	var args []string
	switch kind {
	case "holds":
		args = []string{"commit-tree", r.git(t, "rev-parse", head+"^{tree}"), "-p", r.base, "-p", head}
	case "drops":
		args = []string{"commit-tree", r.git(t, "rev-parse", r.base+"^{tree}"), "-p", r.base, "-p", head}
	case "squash":
		args = []string{"commit-tree", r.git(t, "rev-parse", head+"^{tree}"), "-p", r.base}
	default:
		t.Fatalf("no merge kind %q", kind)
	}
	merge := r.git(t, append(args, "-m", "Merge the join ("+kind+")")...)
	r.git(t, "push", "--quiet", "origin", merge+":refs/heads/main")
	return merge
}

// fact records GitHub's fact about a pull request as the intake does, at the database's clock; a
// merge carries GitHub's merge time, mergedAt.
func (r orderRig) fact(t *testing.T, number int, branch, head, state, merge string, mergedAt *time.Time) {
	t.Helper()
	at := r.now(t)
	fact := delivery.PullRequestHead{
		Repo: mergewindowtest.Repo, Number: number, HeadSHA: head, HeadRef: branch, BaseRef: "main",
		PullRepositoryID: mergewindowtest.RepositoryID, PullRequestID: mergewindowtest.PullRequestID(number),
		IssueKey: &r.Issue.Key, AttributionSource: "title", AttributionComplete: true, VerifiedHeadRepository: mergewindowtest.Repo,
		State: state, EventAt: &at, CheckedAt: &at,
	}
	if merge != "" {
		fact.MergeCommitSHA, fact.MergedAt = merge, mergedAt
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, api.ServerDepsForTest(r.Served).Events, fact); err != nil {
		t.Fatalf("record pull request #%d %s at %s: %v", number, state, head, err)
	}
	apitest.VerifyFixturePullRepository(t, r.Database, mergewindowtest.Repo, number)
}

// recordMerge is R: Dispatch hears the push of main and the merge of pull request 72 at GitHub's
// time mergedAt, and, where closeInput, the close of the input's own pull request.
func (r orderRig) recordMerge(t *testing.T, head, merge string, mergedAt time.Time, push, closeInput bool) {
	t.Helper()
	if push {
		r.h.PushMain(r.base, merge)
	}
	r.fact(t, orderOutputPull, "output", head, "merged", merge, &mergedAt)
	if closeInput {
		r.fact(t, orderInputPull, "input", r.input, "closed", "", nil)
	}
}

type orderOutcome struct {
	delivered, approved, owed bool
	carried                   int
}

func (r orderRig) outcome(t *testing.T, head, merge string) orderOutcome {
	t.Helper()
	w := r.read(t)
	pull := w.Pull(mergewindowtest.Repo, orderOutputPull)
	o := orderOutcome{carried: len(r.mergeCarries(t, orderOutputPull, head, merge))}
	if a := w.Attempt(r.join); a != nil {
		o.delivered = a.Delivered
		if a.Report != nil {
			o.approved, o.owed = w.HasJoinedApproval(pull, r.receipt), w.JoinedDeliveryOwed(pull, a.Report)
		}
	}
	return o
}

// closeNow asks for the verified close and answers "closed" or the refusal's code.
func (r orderRig) closeNow(t *testing.T) string {
	t.Helper()
	closer := testserver.CloseRig{RouteTour: r.RouteTour, Project: core.LegionProjectOfForTest(r.Issue.Key), Issue: r.Issue.Key, Daemon: r.Daemon}
	response := closer.Close(t, closer.Daemon, uuid.NewString(), closer.Revision(t))
	if response.Code == http.StatusOK {
		return "closed"
	}
	var body struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if body.Code == "" {
		return response.Body.String()
	}
	return body.Code
}

// judge writes the line the report's table reads, then checks the delivery and the close against
// the model's answer.
func (r orderRig) judge(t *testing.T, line, name string, deliver bool, head, merge string) {
	t.Helper()
	o := r.outcome(t, head, merge)
	closed := r.closeNow(t)
	expected := "refused"
	if deliver {
		expected = "delivered"
	}
	t.Logf("%s|%s|expected=%s|delivered=%t|close=%s|approved=%t|owed=%t|carried=%d",
		line, name, expected, o.delivered, closed, o.approved, o.owed, o.carried)
	if o.delivered != deliver {
		t.Errorf("%s: delivered=%t, the model says %s", name, o.delivered, expected)
	}
	switch {
	case deliver && closed != "closed":
		t.Errorf("%s: the close answered %s, want closed", name, closed)
	case !deliver && closed != apicode.CloseDeliveryMissing.Name():
		t.Errorf("%s: the close answered %s, want %s", name, closed, apicode.CloseDeliveryMissing.Name())
	}
}

type orderCase struct {
	name    string
	deliver bool
	passes  int
	marks   bool
	play    func(t *testing.T, r orderRig) (head, merge string)
}

// The model, written before the first run. T is GitHub's merge time in whole seconds; the true merge
// is in [T, T+1). An approval holds at the merge when it was confirmed before T and did not end
// before T+1 (joined_approval_holds_at). Then the delivery counts only when the landed tree is the
// approved one. An approval confirmed before T that ended before T (withdrawn or retracted) keeps
// the delivery refused (rule b). An approval whose order against the merge is unknown because it
// was confirmed and then ended inside [T, T+1) is treated the same way, as the code already treats
// a retraction inside that second. Otherwise the join stands as one the gate never approved: the
// delivery counts only when the merge commit holds the input's commit and its file (a squash merge
// does not). A head that moved before the merge holds no approval at the merged head, and nothing
// in this rig proves that the merged head holds the joiner's reported commit, so it stays refused.
func orderCases() []orderCase {
	after := func(t *testing.T, r orderRig) time.Time {
		t.Helper()
		return r.now(t).Truncate(time.Second).Add(-time.Second)
	}
	held := func(kind string) func(t *testing.T, r orderRig) (string, string) {
		return func(t *testing.T, r orderRig) (string, string) {
			r.approve(t)
			mergedAt := r.confirmedAt(t).Truncate(time.Second).Add(time.Second)
			r.waitPast(t, mergedAt)
			merge := r.mergeCommit(t, r.head, kind)
			r.recordMerge(t, r.head, merge, mergedAt, true, true)
			return r.head, merge
		}
	}
	late := func(kind string) func(t *testing.T, r orderRig) (string, string) {
		return func(t *testing.T, r orderRig) (string, string) {
			mergedAt := after(t, r)
			merge := r.mergeCommit(t, r.head, kind)
			r.approve(t)
			r.recordMerge(t, r.head, merge, mergedAt, true, true)
			return r.head, merge
		}
	}
	sameSecond := func(kind string) func(t *testing.T, r orderRig) (string, string) {
		return func(t *testing.T, r orderRig) (string, string) {
			r.approve(t)
			mergedAt := r.confirmedAt(t).Truncate(time.Second)
			merge := r.mergeCommit(t, r.head, kind)
			r.recordMerge(t, r.head, merge, mergedAt, true, true)
			return r.head, merge
		}
	}
	unconfirmed := func(kind string) func(t *testing.T, r orderRig) (string, string) {
		return func(t *testing.T, r orderRig) (string, string) {
			r.approve(t)
			r.unconfirm(t)
			mergedAt := r.now(t).Truncate(time.Second)
			merge := r.mergeCommit(t, r.head, kind)
			r.recordMerge(t, r.head, merge, mergedAt, true, true)
			return r.head, merge
		}
	}
	never := func(kind string) func(t *testing.T, r orderRig) (string, string) {
		return func(t *testing.T, r orderRig) (string, string) {
			mergedAt := r.now(t).Truncate(time.Second)
			merge := r.mergeCommit(t, r.head, kind)
			r.recordMerge(t, r.head, merge, mergedAt, true, true)
			return r.head, merge
		}
	}
	return []orderCase{
		{name: "A C M R S, merge holds the input", deliver: true, play: held("holds")},
		{name: "A C M R S, landed tree lacks the input", deliver: false, play: held("drops")},
		{name: "A C M R S, squash merge", deliver: true, play: held("squash")},
		{name: "M A C R S, merge holds the input", deliver: true, play: late("holds")},
		{name: "M A C R S, landed tree lacks the input", deliver: false, passes: 10, marks: true, play: late("drops")},
		{name: "M A C R S, squash merge", deliver: false, passes: 10, marks: true, play: late("squash")},
		{name: "A C in the merge second, M R S, merge holds the input", deliver: true, play: sameSecond("holds")},
		{name: "A C in the merge second, M R S, landed tree lacks the input", deliver: false, play: sameSecond("drops")},
		{name: "A C in the merge second, M R S, squash merge", deliver: false, play: sameSecond("squash")},
		{name: "A M R S, never confirmed, merge holds the input", deliver: true, play: unconfirmed("holds")},
		{name: "A M R S, never confirmed, landed tree lacks the input", deliver: false, passes: 10, marks: true, play: unconfirmed("drops")},
		{name: "rule a: never approved, M R S x10, landed tree lacks the input", deliver: false, passes: 10, marks: true, play: never("drops")},
		{name: "rule a: never approved, M R S x10, squash merge", deliver: false, passes: 10, marks: true, play: never("squash")},
		{name: "never approved, M R S, merge holds the input (control of rule a)", deliver: true, play: never("holds")},
		{name: "rule b: A C W M R S x10, merge holds the input", deliver: false, passes: 10, marks: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				r.approve(t)
				r.withdraw(t, r.now(t))
				mergedAt := r.approvalOf(t, r.head).ended.Truncate(time.Second).Add(time.Second)
				r.waitPast(t, mergedAt)
				merge := r.mergeCommit(t, r.head, "holds")
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
		{name: "A C M W R S, W a second after M, merge holds the input", deliver: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				r.approve(t)
				mergedAt := r.confirmedAt(t).Truncate(time.Second).Add(time.Second)
				r.waitPast(t, mergedAt.Add(time.Second))
				merge := r.mergeCommit(t, r.head, "holds")
				r.withdraw(t, r.now(t))
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
		{name: "A C M W R S, W in the merge second, merge holds the input", deliver: false,
			play: func(t *testing.T, r orderRig) (string, string) {
				r.approve(t)
				mergedAt := r.confirmedAt(t).Truncate(time.Second).Add(time.Second)
				r.withdraw(t, mergedAt.Add(time.Millisecond))
				r.waitPast(t, mergedAt)
				merge := r.mergeCommit(t, r.head, "holds")
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
		{name: "rule b: A C W in the merge second, M R S x10, merge holds the input", deliver: false, passes: 10, marks: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				r.approve(t)
				confirmed := r.confirmedAt(t)
				mergedAt := confirmed.Truncate(time.Second)
				r.withdraw(t, confirmed.Add(time.Microsecond))
				merge := r.mergeCommit(t, r.head, "holds")
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
		{name: "A W M R S, never confirmed, merge holds the input", deliver: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				r.approve(t)
				r.unconfirm(t)
				r.withdraw(t, r.now(t))
				mergedAt := r.approvalOf(t, r.head).ended.Truncate(time.Second).Add(time.Second)
				r.waitPast(t, mergedAt)
				merge := r.mergeCommit(t, r.head, "holds")
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
		{name: "M A C W R S, merge holds the input", deliver: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				mergedAt := after(t, r)
				merge := r.mergeCommit(t, r.head, "holds")
				r.approve(t)
				r.withdraw(t, r.now(t))
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
		{name: "M, Dispatch hears the push of main, A C R S, merge holds the input", deliver: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				mergedAt := after(t, r)
				merge := r.mergeCommit(t, r.head, "holds")
				r.h.PushMain(r.base, merge)
				if err := apidelivery.GateReaderSettleJoinedTaskMergesForTest(r.gate, t.Context(), r.Issue.Key); err != nil {
					t.Logf("the gate's pass after the push of main: %v", err)
				}
				t.Logf("approval after the push of main: %+v", r.read(t).HasJoinedApproval(r.read(t).Pull(mergewindowtest.Repo, orderOutputPull), r.receipt))
				r.recordMerge(t, r.head, merge, mergedAt, false, true)
				return r.head, merge
			}},
		{name: "A C, head moves, M R S, merge holds the input", deliver: false,
			play: func(t *testing.T, r orderRig) (string, string) {
				r.approve(t)
				moved := r.Commit(t, r.head, "Move the head", map[string]string{"moved.txt": "moved\n"})
				r.git(t, "push", "--quiet", "origin", moved+":refs/heads/output")
				r.fact(t, orderOutputPull, "output", moved, "open", "", nil)
				mergedAt := r.now(t).Truncate(time.Second).Add(time.Second)
				r.waitPast(t, mergedAt)
				merge := r.mergeCommit(t, moved, "holds")
				r.recordMerge(t, moved, merge, mergedAt, true, true)
				return moved, merge
			}},
	}
}

func TestTesterJoinOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range orderCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOrderRig(t)
			head, merge := tc.play(t, r)
			passes := max(tc.passes, 3)
			for range passes {
				r.settle(t)
			}
			if tc.marks {
				r.settleMarks(t)
			}
			r.judge(t, "ORDER", tc.name, tc.deliver, head, merge)
		})
	}
}

// TestTesterJoinOrdersRetraction plays V: a Verification result of the approval is retracted. The
// rig's gate approves with no Verification, so the test records a real result of a check, writes
// its id into the approval as the gate writes its Verification results, and retracts it through the
// API. The model is the one above orderCases.
func TestTesterJoinOrdersRetraction(t *testing.T) {
	t.Parallel()
	retract := func(t *testing.T, r orderRig) time.Time {
		t.Helper()
		doc := apitest.UploadDocument(t, r.Handler, "/api/v1/issues/"+r.Issue.Key, "verification.md",
			apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the joined work at the pull request head."))
		testserver.AwaitSettled(t, r.Database, doc.Artifact.ID)
		response := testserver.RecordResultAsRole(t, r.Handler, r.Issue.Key, "", apitest.ResultBody("proof", "pass", r.head,
			map[string]any{"observed": "The joined work ran."}))
		result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the Verification result", response, http.StatusCreated)).Result
		apitest.SeedExec(t, r.Database, "the approval names the Verification result", `
			update workflow_task_carried_heads set joined_approvals = jsonb_set(joined_approvals, '{-1,verification}', jsonb_build_array($3::text))
			where issue_key = $1 and receipt_id = $2::uuid and joined_scopes is not null`, r.Issue.Key, r.receipt, result.ID)
		apitest.WantStatus(t, "retract the Verification result", apitest.RetractAsPerson(t, r.Handler, result.ID, "The run did not exercise the joined work."), http.StatusCreated)
		var at time.Time
		if err := r.Database.Pool.QueryRow(t.Context(), `select created_at from check_result_retractions where result_id = $1::uuid`, result.ID).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	moveRetraction := func(t *testing.T, r orderRig, at time.Time) {
		t.Helper()
		apitest.SeedExec(t, r.Database, "the retraction's time", `update check_result_retractions set created_at = $2
			where result_id in (select r.id from check_results r where r.issue_key = $1)`, r.Issue.Key, at)
	}
	for _, tc := range []orderCase{
		{name: "rule b: A C V M R S x10, merge holds the input", deliver: false, passes: 10, marks: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				r.approve(t)
				retracted := retract(t, r)
				mergedAt := retracted.Truncate(time.Second).Add(time.Second)
				r.waitPast(t, mergedAt)
				merge := r.mergeCommit(t, r.head, "holds")
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
		{name: "rule b: A C V in the merge second, M R S x10, merge holds the input", deliver: false, passes: 10, marks: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				r.approve(t)
				confirmed := r.confirmedAt(t)
				retract(t, r)
				moveRetraction(t, r, confirmed.Add(time.Microsecond))
				mergedAt := confirmed.Truncate(time.Second)
				merge := r.mergeCommit(t, r.head, "holds")
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
		{name: "M A C V R S, merge holds the input", deliver: true,
			play: func(t *testing.T, r orderRig) (string, string) {
				mergedAt := r.now(t).Truncate(time.Second).Add(-time.Second)
				merge := r.mergeCommit(t, r.head, "holds")
				r.approve(t)
				retract(t, r)
				r.recordMerge(t, r.head, merge, mergedAt, true, true)
				return r.head, merge
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOrderRig(t)
			head, merge := tc.play(t, r)
			for range max(tc.passes, 3) {
				r.settle(t)
			}
			if tc.marks {
				r.settleMarks(t)
			}
			// The Verification check this test adds can refuse the close for its own reason, so the
			// delivery alone is judged; the close's answer is written down.
			o := r.outcome(t, head, merge)
			closed := r.closeNow(t)
			expected := "refused"
			if tc.deliver {
				expected = "delivered"
			}
			t.Logf("RETRACT|%s|expected=%s|delivered=%t|close=%s|approved=%t|owed=%t|carried=%d",
				tc.name, expected, o.delivered, closed, o.approved, o.owed, o.carried)
			if o.delivered != tc.deliver {
				t.Errorf("%s: delivered=%t, the model says %s", tc.name, o.delivered, expected)
			}
		})
	}
}

// TestTesterStuckJoinFreedBy stores an issue as the code before the change leaves it: GitHub merged
// pull request 72, the gate approved and confirmed the join after that while Dispatch read it as
// open, Dispatch recorded the merge, and the settler ran, proved nothing and took the marks. The
// same binary then reads that database, so the rows are the old code's rows under the new code.
// Each event then runs the check-states settler as its loop does.
//
// The model, written before the run: nothing settles the issue without a due mark, since the
// settler settles joined merges only under a mark. A close, a comment, a status change and the same
// merge fact again write no mark. A push of main marks only issues with an open pull request on that
// base (check_states_owe_merge_basis), so it frees the issue only while the input's own pull request
// is still open; a deploy (MarkOpenHeadsOwed) the same. A link to a pull request marks the issue
// (check_states_owe_external_link), and so does a mark written by hand. Where the repository is in
// workflow_task_readiness_repositories, as each start of Dispatch writes the merge window's
// repositories, a push of main also marks through owe_workflow_task_readiness_trunk each open issue
// with task slots and a pull request with window facts on that base, merged or not: there it frees
// the issue also with the input's pull request closed. The watch alone, with no push, frees nothing.
func TestTesterStuckJoinFreedBy(t *testing.T) {
	t.Parallel()
	const link = "https://github.com/" + mergewindowtest.Repo + "/pull/72"
	for _, tc := range []struct {
		name      string
		inputOpen bool
		watched   bool
		frees     bool
		event     func(t *testing.T, r orderRig, merge string, mergedAt time.Time)
	}{
		{name: "nothing", event: func(*testing.T, orderRig, string, time.Time) {}},
		{name: "the close asked again", event: func(t *testing.T, r orderRig, _ string, _ time.Time) {
			t.Logf("the close answered %s", r.closeNow(t))
		}},
		{name: "a comment", event: func(t *testing.T, r orderRig, _ string, _ time.Time) {
			response := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v1/issues/"+r.Issue.Key+"/comments",
				map[string]any{"body": "Is the join delivered?"}, "alice")
			t.Logf("the comment answered %d", response.Code)
		}},
		{name: "a status change", event: func(t *testing.T, r orderRig, _ string, _ time.Time) {
			response := apitest.DispatchRequest(t, r.Handler, http.MethodPatch, "/api/v2/issues/"+r.Issue.Key,
				map[string]any{"status": "needs_review"}, "alice")
			t.Logf("the status change answered %d %s", response.Code, response.Body.String())
		}},
		{name: "the same merge fact again", event: func(t *testing.T, r orderRig, merge string, mergedAt time.Time) {
			r.fact(t, orderOutputPull, "output", r.head, "merged", merge, &mergedAt)
		}},
		{name: "a deploy, the input's pull request closed", event: func(t *testing.T, r orderRig, _ string, _ time.Time) {
			if err := cievents.MarkOpenHeadsOwed(t.Context(), r.Database.Pool); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a deploy, the input's pull request open", inputOpen: true, frees: true, event: func(t *testing.T, r orderRig, _ string, _ time.Time) {
			if err := cievents.MarkOpenHeadsOwed(t.Context(), r.Database.Pool); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the next push of main, the input's pull request closed", event: pushNext},
		{name: "the next push of main, the input's pull request open", inputOpen: true, frees: true, event: pushNext},
		{name: "watched repository, nothing", watched: true, event: func(*testing.T, orderRig, string, time.Time) {}},
		{name: "watched repository, the next push of main, the input's pull request closed", watched: true, frees: true, event: pushNext},
		{name: "watched repository, the next push of main, the input's pull request open", watched: true, inputOpen: true, frees: true, event: pushNext},
		{name: "a link to the pull request", frees: true, event: func(t *testing.T, r orderRig, _ string, _ time.Time) {
			response := apitest.DispatchRequest(t, r.Handler, http.MethodPatch, "/api/v2/issues/"+r.Issue.Key,
				map[string]any{"external_links": []map[string]any{{"url": link, "kind": "url"}}}, "alice")
			t.Logf("the link answered %d %s", response.Code, response.Body.String())
		}},
		{name: "a mark written by hand", frees: true, event: func(t *testing.T, r orderRig, _ string, _ time.Time) {
			apitest.SeedExec(t, r.Database, "owe the issue's check states", `select check_states_owe($1)`, r.Issue.Key)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOrderRig(t)
			if tc.watched {
				if err := delivery.ConfigureTaskReadinessRepositories(t.Context(), r.Database.Pool, []string{mergewindowtest.Repo}); err != nil {
					t.Fatal(err)
				}
			}
			watch := func(stage string) {
				var facts72, facts71, owed, tips int
				if err := r.Database.Pool.QueryRow(t.Context(), `select
					(select count(*) from pull_request_window_facts where repo = lower($1) and number = 72),
					(select count(*) from pull_request_window_facts where repo = lower($1) and number = 71),
					(select count(*) from workflow_task_github_readiness_owed where issue_key = $2),
					(select count(*) from workflow_task_readiness_base_tips where repo = lower($1))`,
					mergewindowtest.Repo, r.Issue.Key).Scan(&facts72, &facts71, &owed, &tips); err != nil {
					t.Fatal(err)
				}
				t.Logf("STUCK-WATCH|%s|%s|watched=%t|window_facts_72=%d|window_facts_71=%d|readiness_owed_rows=%d|base_tips=%d",
					tc.name, stage, tc.watched, facts72, facts71, owed, tips)
			}
			mergedAt := r.now(t).Truncate(time.Second).Add(-time.Second)
			merge := r.mergeCommit(t, r.head, "holds")
			r.approve(t)
			r.recordMerge(t, r.head, merge, mergedAt, true, !tc.inputOpen)
			if r.dueMarks(t) == 0 {
				t.Fatal("the merge left no mark, so the old settler's run cannot be played")
			}
			apitest.SeedExec(t, r.Database, "the old settler ran and took the marks", `delete from check_states_owed where issue_key = $1`, r.Issue.Key)
			r.settleMarks(t)
			before := r.outcome(t, r.head, merge)
			t.Logf("STUCK-BEFORE|%s|delivered=%t|approved=%t|owed=%t|carried=%d", tc.name, before.delivered, before.approved, before.owed, before.carried)
			watch("before the event")
			tc.event(t, r, merge, mergedAt)
			marks := r.dueMarks(t)
			watch("after the event")
			r.settleMarks(t)
			o := r.outcome(t, r.head, merge)
			closed := r.closeNow(t)
			t.Logf("STUCK|%s|model_frees=%t|marks_after_event=%d|delivered=%t|close=%s|approved=%t|carried=%d",
				tc.name, tc.frees, marks, o.delivered, closed, o.approved, o.carried)
			if o.delivered != tc.frees {
				t.Errorf("%s: delivered=%t, the model says frees=%t", tc.name, o.delivered, tc.frees)
			}
		})
	}
}

// pushNext is the next push of main after the merge: GitHub's push event moves main past the merge.
func pushNext(t *testing.T, r orderRig, merge string, _ time.Time) {
	t.Helper()
	next := r.Commit(t, merge, "Another change on main", map[string]string{"other.txt": "other\n"})
	r.git(t, "push", "--quiet", "origin", next+":refs/heads/main")
	r.h.PushMain(merge, next)
	var base string
	if err := r.Database.Pool.QueryRow(t.Context(), `select coalesce(max(base_sha), '') from merge_window_repositories where repo = lower($1)`,
		mergewindowtest.Repo).Scan(&base); err != nil {
		t.Fatal(err)
	}
	t.Logf("after the push Dispatch's base of main is the new tip: %t", base == next)
}

// TestTesterLegacyJoinedRows reads rows from before joined_approvals was kept: the column's default
// '[]' with the joined scopes and landing the older code wrote. The model: an issue that counted as
// delivered counts still; a join whose approval was stored with no record of its time stands as one
// the gate never approved.
func TestTesterLegacyJoinedRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		land    bool
		only    bool
		deliver bool
	}{
		{name: "landed, every receipt", land: true, deliver: true},
		{name: "landed, the join's row alone", land: true, only: true, deliver: true},
		{name: "approved, not landed", deliver: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOrderRig(t)
			r.approve(t)
			mergedAt := r.confirmedAt(t).Truncate(time.Second).Add(time.Second)
			r.waitPast(t, mergedAt)
			merge := r.mergeCommit(t, r.head, "holds")
			r.recordMerge(t, r.head, merge, mergedAt, true, true)
			if tc.land {
				r.settle(t)
				if o := r.outcome(t, r.head, merge); !o.delivered {
					t.Fatalf("the approved merge did not land before the rows were aged: %+v", o)
				}
			}
			apitest.SeedExec(t, r.Database, "rows from before joined_approvals", `
				update workflow_task_carried_heads set joined_approvals = '[]' where issue_key = $1`, r.Issue.Key)
			if tc.only {
				apitest.SeedExec(t, r.Database, "the older landing marked the join's row alone", `
					update workflow_task_carried_heads set landed_sha = null where issue_key = $1 and receipt_id <> $2::uuid`, r.Issue.Key, r.receipt)
			}
			before := r.outcome(t, r.head, merge)
			t.Logf("LEGACY-READ|%s|delivered_before_settle=%t|approved=%t|owed=%t", tc.name, before.delivered, before.approved, before.owed)
			if tc.land && !before.delivered {
				t.Errorf("%s: a delivery that counted does not count on the aged rows: %+v", tc.name, before)
			}
			for range 3 {
				r.settle(t)
			}
			r.judge(t, "LEGACY", tc.name, tc.deliver, r.head, merge)
		})
	}
}
