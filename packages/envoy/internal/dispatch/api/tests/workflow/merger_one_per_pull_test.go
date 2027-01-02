//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const generatedWorkMerger = "generated/merger/1/default/work"

type mergerContest struct {
	testserver.TaskSettlementFixture
	merger, binding string
	plan            []map[string]any
}

func importRunningMerger(t *testing.T, edit func(task, placement map[string]any)) mergerContest {
	t.Helper()
	return importRunningMergerInto(t, testserver.NewTaskSettlementFixture(t), "session-contest", edit)
}

func importRunningMergerInto(t *testing.T, f testserver.TaskSettlementFixture, sessions string, edit func(task, placement map[string]any)) mergerContest {
	t.Helper()
	c := mergerContest{TaskSettlementFixture: f, merger: uuid.NewString(), binding: uuid.NewString()}
	work, review, reviewer := uuid.NewString(), uuid.NewString(), c.Worker(t, sessions+"-reviewer")
	tasks, attempts := convertedSettlement(c.TaskSettlementFixture, work, c.merger, c.binding,
		c.Worker(t, sessions+"-implementer"), c.Worker(t, sessions+"-merger"))
	placement := func(attempt map[string]any) map[string]any {
		return attempt["launches"].([]map[string]any)[0]["placement"].(map[string]any)
	}
	if edit != nil {
		edit(tasks[1], placement(attempts[1]))
	}
	c.plan = append(tasks, map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	importConvertedPlan(t, c.TaskWorkflowRig, c.Team, c.plan, append(attempts, map[string]any{
		"id": review, "task": "review", "team_run": c.Team, "current": true, "decision": "pass",
		"inputs": []map[string]any{{"attempt": work, "attests": true}},
		"launches": []map[string]any{{"number": 1, "session": reviewer.Token, "retired": true, "binding_id": uuid.NewString(),
			"agent_key": "legion-converted-reviewer", "placement": placement(attempts[0])}},
		"report": map[string]any{"id": uuid.NewString(), "issue": c.Issue.Key, "run": review, "launch": 1, "session": reviewer.Token,
			"status": report.Applied, "summary": "Reviewed the work", "verdict": "pass", "commit": apitest.TaskWorkflowHead},
	}))
	return c
}

func (c mergerContest) wantOffer(t *testing.T, key string, offered bool) workflowstore.TaskSlot {
	t.Helper()
	w, err := workflowstore.ReadTaskWorkflow(t.Context(), c.Database.Pool, c.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	slot := w.Slot(key)
	if slot == nil || slot.ReadinessRevision <= 0 || slot.Ready != offered {
		t.Fatalf("offer of %s = %+v, want a saved readiness with ready = %t", key, slot, offered)
	}
	if !offered {
		apitest.WantStatus(t, "take a merger that Dispatch does not offer", c.Call(t, http.MethodPost,
			"/tasks/"+url.PathEscape(key)+"/take", c.Daemon,
			apitest.TakeTaskBody(c.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	}
	return *slot
}

func (c mergerContest) endLaunch(t *testing.T, launch, binding string) {
	t.Helper()
	apitest.WantStatus(t, "record the exact end of the launch", c.Call(t, http.MethodPut, launch+"/execution",
		c.Daemon, report.LaunchExecution{TeamRun: c.Team, BindingID: binding, EndedAt: new(time.Now().UTC())}), http.StatusOK)
}

func (c mergerContest) startOffered(t *testing.T, key string) {
	t.Helper()
	next := testserver.TakeGeneratedRolesTask(t, c.TaskSettlementFixture, c.wantOffer(t, key, true))
	c.ConfirmAt(t, next, c.Worker(t, "session-contest-next-merger"), apitest.TaskWorkflowHead)
}

// TestAnImportedMergerKeepsItsPullUntilItsLaunchEnds imports a merger whose worker still runs and
// then keeps, renames or removes its task in the plan. Dispatch offers no second merger of the
// same pull request before the exact end of the imported launch, and offers one after it.
func TestAnImportedMergerKeepsItsPullUntilItsLaunchEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(c mergerContest) []map[string]any
	}{
		{name: "the plan keeps the merger's task"},
		{name: "the plan renames the merger's task", change: func(c mergerContest) []map[string]any {
			c.plan[1]["id"] = "renamed-" + uuid.NewString()
			return c.plan
		}},
		{name: "the plan removes the merger's task", change: func(c mergerContest) []map[string]any {
			return []map[string]any{c.plan[0], c.plan[2]}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := importRunningMerger(t, nil)
			if tc.change != nil {
				c.SetPlan(t, tc.change(c)...)
			}
			c.wantOffer(t, generatedWorkMerger, false)
			c.endLaunch(t, "/runs/"+c.merger+"/launches/1", c.binding)
			c.startOffered(t, generatedWorkMerger)
		})
	}
}

// TestARunningMergerKeepsOnlyItsOwnPull imports a running merger of another pull request, or of
// one that its launch does not prove. Only GitHub's ids on both sides, or another number, free
// the pull request while that merger runs: another spelling of the repository's name does not.
func TestARunningMergerKeepsOnlyItsOwnPull(t *testing.T) {
	t.Parallel()
	const former = "example-org/former"
	for _, tc := range []struct {
		name string
		edit func(task, placement map[string]any)
		free bool
	}{
		{name: "the same number with other ids", free: true, edit: func(task, placement map[string]any) {
			task["repository"], placement["repository"] = former, former
			placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(former, apitest.SettlementPull)
		}},
		{name: "another number", free: true, edit: func(task, placement map[string]any) {
			task["pull_request"], placement["pull_request"] = apitest.SettlementPull+1, apitest.SettlementPull+1
		}},
		{name: "the same number under a former name with no ids", edit: func(task, placement map[string]any) {
			task["repository"], placement["repository"] = former, former
		}},
		{name: "a launch that names no pull request", edit: func(_, placement map[string]any) {
			delete(placement, "pull_request")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := importRunningMerger(t, tc.edit)
			if !tc.free {
				c.wantOffer(t, generatedWorkMerger, false)
				c.endLaunch(t, "/runs/"+c.merger+"/launches/1", c.binding)
			}
			c.startOffered(t, generatedWorkMerger)
		})
	}
}

// TestAnEarlierMergerKeepsItsPullUntilItsLaunchEnds runs a merger that Dispatch or the plan named,
// selects the plan's next generation and asks for that generation's merger of the same pull request.
func TestAnEarlierMergerKeepsItsPullUntilItsLaunchEnds(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		name := "the earlier generation's merger"
		if named {
			name = "a merger that the plan names"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tasks := []map[string]any{
				{"id": "work", "role": "implementer", "merges": true},
				{"id": "review", "role": "reviewer", "attests": []string{"work"}},
			}
			if named {
				tasks = append(tasks, map[string]any{"id": "ship", "role": "merger", "merges": false,
					"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull})
			}
			c := mergerContest{TaskSettlementFixture: testserver.NewTaskSettlementFixture(t)}
			c.SetPlan(t, tasks...)
			implementer, reviewer := c.Worker(t, "session-generation-work"), c.Worker(t, "session-generation-review")
			work := c.Take(t, "work", c.Team)
			c.ReportFor(t, work, c.ConfirmAt(t, work, implementer, apitest.TaskWorkflowHead), implementer, report.Facts{
				Summary: "The work is ready", Commit: apitest.TaskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
			})
			review := c.Take(t, "review", c.Team)
			c.ReportReview(t, review, c.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
			var running string
			if named {
				running = c.Take(t, "ship", c.Team)
			} else {
				running = testserver.TakeGeneratedRolesTask(t, c.TaskSettlementFixture, c.wantOffer(t, generatedWorkMerger, true))
			}
			binding := c.ConfirmAt(t, running, c.Worker(t, "session-generation-merger"), apitest.TaskWorkflowHead)
			apitest.WantStatus(t, "select the next generation while the merger runs", c.Call(t, http.MethodPut,
				"/plans/"+uuid.NewString(), c.Daemon, map[string]any{"source": "default", "generation": 2, "tasks": tasks}), http.StatusOK)
			const next = "generated/merger/2/default/work"
			c.wantOffer(t, next, false)
			c.endLaunch(t, "/runs/"+running+"/launches/1", binding)
			c.startOffered(t, next)
		})
	}
}

// TestOneOfTwoMergersGetsTheLaunch lets an imported merger and a generated one hold their tasks with
// no running launch, and sends both confirmations to a busy issue, in each order. One prepared
// launch, which has no worker yet, keeps the other merger out until that launch ends.
func TestOneOfTwoMergersGetsTheLaunch(t *testing.T) {
	t.Parallel()
	for _, importedFirst := range []bool{false, true} {
		name := "the generated merger confirms first"
		if importedFirst {
			name = "the imported merger confirms first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := importRunningMerger(t, nil)
			pullLaunches{rig: c.TaskWorkflowRig}.end(t, c.merger, "1", c.binding, "")
			type contender struct {
				attempt, launch string
				binding         report.Binding
			}
			generated := testserver.TakeGeneratedRolesTask(t, c.TaskSettlementFixture, c.wantOffer(t, generatedWorkMerger, true))
			contenders := []*contender{
				{attempt: generated, launch: "/runs/" + generated + "/launches/1"},
				{attempt: c.merger, launch: "/runs/" + c.merger + "/launches/2"},
			}
			if importedFirst {
				contenders[0], contenders[1] = contenders[1], contenders[0]
			}
			confirm := func(s *contender) *http.Request {
				t.Helper()
				s.binding.ReadinessRevision = c.LaunchRevision(t, s.attempt)
				return c.RequestFor(t, http.MethodPut, s.launch+apitest.DurableReportBind, c.Daemon, s.binding)
			}
			requests := make([]*http.Request, len(contenders))
			for i, s := range contenders {
				s.binding = report.Binding{TeamRun: c.Team, BindingID: uuid.NewString(),
					Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull, Revision: apitest.TaskWorkflowHead}
				requests[i] = confirm(s)
			}
			hold, err := c.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hold.Rollback(t.Context()) }()
			if err := store.LockOwner(t.Context(), hold, store.IssueOwner(c.Issue.Key)); err != nil {
				t.Fatal(err)
			}
			replies := make([]chan *httptest.ResponseRecorder, len(contenders))
			for i, request := range requests {
				connection := uuid.NewString()
				rig := testserver.NewRouteTourOnStore(t, storetest.SingleConnectionNamed(t, c.Database, connection))
				credential, found := c.BrokerAnswer(c.Daemon.Token)
				if !found {
					t.Fatal("the fixture daemon has no broker answer")
				}
				rig.BrokerSays(c.Daemon.Token, credential)
				reply := make(chan *httptest.ResponseRecorder, 1)
				go func() { reply <- rig.Serve(request) }()
				backend := storetest.LockWaitingBackend(t, c.Database, connection, reply)
				if answer, early := storetest.WaitForQueuedBehind(t, hold, backend, reply); early {
					t.Fatalf("confirmation %d answered before the issue was free: %d %s", i, answer.Code, answer.Body)
				}
				replies[i] = reply
			}
			if err := hold.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			first := testwait.Receive(t, "the first confirmation", replies[0])
			second := testwait.Receive(t, "the second confirmation", replies[1])
			winner, loser := contenders[0], contenders[1]
			if second.Code == http.StatusOK {
				winner, loser, first, second = loser, winner, second, first
			}
			apitest.WantStatus(t, "one merger prepares a launch", first, http.StatusOK)
			apitest.RequireRefused(t, second, http.StatusConflict, "RUN_REPORT_CONFLICT")
			launches := func() int { return len(apitest.TaskAttemptIn(t, c.Workflow(t), loser.attempt).Launches) }
			before := launches()
			c.RequireLaunchReady(t, loser.attempt, false)
			apitest.WantStatus(t, "the other merger asks again beside the prepared launch", c.Serve(confirm(loser)), http.StatusConflict)
			apitest.WantStatus(t, "the exact confirmation again", c.Serve(confirm(winner)), http.StatusOK)
			if launches() != before {
				t.Fatal("the refused merger got a launch")
			}
			worker := c.Worker(t, "session-contest-winner")
			winner.binding.Session, winner.binding.AgentKey = worker.Token, worker.Token
			apitest.WantStatus(t, "the prepared launch binds its worker", c.Serve(confirm(winner)), http.StatusOK)
			c.endLaunch(t, winner.launch, winner.binding.BindingID)
			c.RequireLaunchReady(t, loser.attempt, true)
			apitest.WantStatus(t, "the other merger starts after that end", c.Serve(confirm(loser)), http.StatusOK)
		})
	}
}

func TestProbeTwoIssuesOnOnePull(t *testing.T) {
	t.Parallel()
	unbound := func(task, _ map[string]any) {
		delete(task, "repository")
		delete(task, "pull_request")
	}
	for _, linked := range []bool{true, false} {
		for _, plan := range []string{"both plans name the pull", "no plan names the pull"} {
			for _, kind := range []string{"imported", "generated"} {
				name := kind + ", " + plan + ", the pull belongs to the first issue"
				if !linked {
					name = kind + ", " + plan + ", the pull belongs to no issue"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					var edit func(task, placement map[string]any)
					if plan == "no plan names the pull" {
						edit = unbound
					}
					f := testserver.NewTaskSettlementFixture(t)
					if !linked {
						if _, err := f.Database.Pool.Exec(t.Context(), `update pull_request_heads set issue_key = null, attribution_source = 'none'
							where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull); err != nil {
							t.Fatal(err)
						}
					}
					second := f
					second.Issue, second.Team = f.RouteTour.Issue(t), uuid.NewString()
					t.Logf("PROBE2 issues %s %s", f.Issue.Key, second.Issue.Key)
					var codes []int
					for i, on := range []testserver.TaskSettlementFixture{f, second} {
						sessions := []string{"session-contest-one", "session-contest-two"}[i]
						c := importRunningMergerInto(t, on, sessions, edit)
						pullLaunches{rig: c.TaskWorkflowRig}.end(t, c.merger, "1", c.binding, "")
						attempt, launch := c.merger, "/launches/2"
						w, err := workflowstore.ReadTaskWorkflow(t.Context(), c.Database.Pool, c.Issue.Key)
						if err != nil {
							t.Fatal(err)
						}
						slot := w.Slot(generatedWorkMerger)
						t.Logf("PROBE2 issue %d offers a generated merger: %t", i+1, slot != nil && slot.Ready)
						if kind == "generated" {
							if slot == nil || !slot.Ready {
								t.Logf("PROBE2 RESULT issue %d has no generated merger to start", i+1)
								continue
							}
							attempt, launch = testserver.TakeGeneratedRolesTask(t, c.TaskSettlementFixture, *slot), "/launches/1"
						}
						answer := c.Call(t, http.MethodPut, "/runs/"+attempt+launch+apitest.DurableReportBind, c.Daemon, report.Binding{
							TeamRun: c.Team, BindingID: uuid.NewString(), Repository: apitest.SettlementRepo, PullRequest: apitest.SettlementPull,
							Revision: apitest.TaskWorkflowHead, ReadinessRevision: c.LaunchRevision(t, attempt)})
						codes = append(codes, answer.Code)
						t.Logf("PROBE2 RESULT issue %d confirms: %d %.300s", i+1, answer.Code, answer.Body.String())
					}
					t.Logf("PROBE2 CODES %v", codes)
				})
			}
		}
	}
}
