//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	turnRepeatedCommit = "1d0adea3bdada61b2c393bfd3bff5888093cbe8d"
	turnRepeatedCheck  = ":::check{#c9 when=\"after_merge\"}\nProduction runs the image of the merged commit.\n:::\n"
)

func TestWritesOfATaskWorkflowThatWaitForABusyIssueHoldNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, process *turnProcess) turnScene
	}{
		{"an issue's positional plans", func(t *testing.T, process *turnProcess) turnScene {
			handler := process.handler
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					request := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v1/issues/"+busy+"/plans/"+uuid.NewString(),
						apitest.DefaultPlanBody(apitest.DaemonSessionOf("TEST"), 1), "")
					request.Header.Set("Authorization", "Bearer agent-token")
					return turnRequest{name: fmt.Sprintf("positional plan %d", i), request: request}
				}),
			}
		}},
		{"an issue's task plans", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			id := uuid.NewString()
			body := map[string]any{"source": "default", "generation": 1, "tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
			apitest.WantStatus(t, "select the task plan", rig.Call(t, http.MethodPut, "/plans/"+id, rig.Daemon, body), http.StatusOK)
			return turnScene{
				holds: turnComment(rig.Issue.Key, "the comment that holds the task plan's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("task plan %d", i), request: rig.RequestFor(t, http.MethodPut, "/plans/"+id, rig.Daemon, body)}
				}),
			}
		}},
		{"an issue's task takes", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			body := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), rig.Revision(t, "work"))
			apitest.WantStatus(t, "take the task", rig.Call(t, http.MethodPost, "/tasks/work/take", rig.Daemon, body), http.StatusOK)
			return turnScene{
				holds: turnComment(rig.Issue.Key, "the comment that holds the task's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("task take %d", i), request: rig.RequestFor(t, http.MethodPost, "/tasks/work/take", rig.Daemon, body)}
				}),
			}
		}},
		{"an issue's run reports", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-turn-worker")
			binding := rig.Confirm(t, attempt, team, worker)
			submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{Summary: "Finished work", Commit: apitest.TaskWorkflowHead, Body: "{}"}}
			return turnScene{
				holds: turnComment(rig.Issue.Key, "the comment that holds the report's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("run report %d", i), request: rig.ReportRequest(t, attempt, worker, submission, uuid.NewString())}
				}),
			}
		}},
		{"an issue's ask waits", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			architect := rig.Worker(t, "session-turn-architect")
			apitest.WantStatus(t, "publish the architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon,
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
			ask := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "open the architect's ask", rig.Call(t, http.MethodPost, "/asks", architect,
				map[string]any{"question": "Which branch ships?"}), http.StatusCreated))
			snapshot := testserver.ReadPeopleSnapshot(t, rig.RouteTour, rig.Issue, testserver.TourPerson("alice"))
			var revision int
			for _, row := range snapshot.People.Asks {
				if row.ID == ask.ID {
					revision = row.Revision
				}
			}
			id := uuid.NewString()
			return turnScene{
				holds: turnComment(rig.Issue.Key, "the comment that holds the ask wait's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("ask wait %d", i), request: rig.RequestFor(t, http.MethodPut, "/workflow/waits/"+id, architect,
						map[string]any{"ask_id": ask.ID, "ask_revision": revision})}
				}),
			}
		}},
		{"an issue's task waits", func(t *testing.T, process *turnProcess) turnScene {
			rig := turnWorkflowRig(t, process)
			rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
			team := uuid.NewString()
			attempt := rig.Take(t, "work", team)
			worker := rig.Worker(t, "session-turn-worker")
			binding := rig.Confirm(t, attempt, team, worker)
			workflow := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the task key",
				rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			var task string
			for _, held := range workflow.Attempts {
				if held.ID == attempt {
					task = held.TaskKey
				}
			}
			wait := report.TaskWaitDeclaration{TaskWaitProof: report.TaskWaitProof{
				Task: task, Attempt: attempt, Launch: 1, Session: worker.Token, TeamRun: team, BindingID: binding,
			}, WaitingOn: "The next check run", WakeAt: time.Now().Add(time.Hour)}
			return turnScene{
				holds: turnComment(rig.Issue.Key, "the comment that holds the task wait's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("task wait %d", i), request: rig.RequestFor(t, http.MethodPut, "/workflow/waits/"+uuid.NewString(), rig.Daemon,
						map[string]any{"task_wait": wait})}
				}),
			}
		}},
		{"an issue's result supersessions", func(t *testing.T, process *turnProcess) turnScene {
			options, github := testserver.AfterMergeGitHubOptions(t, nil)
			options.Store, options.Tracer = process.store, process.observer
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			process.handler, process.store = handler, database
			rig := &testserver.AfterMergeRig{Handler: handler, Database: database, Served: served, Github: github}
			issue := rig.Issue(t, "Repeated measurements", turnRepeatedCheck)
			github.Carry("main", turnRepeatedCommit)
			earlier := apitest.RecordBranchResultAsPerson(t, handler, issue, "bob",
				apitest.ResultBody("c9", "fail", turnRepeatedCommit, map[string]any{"failed": 1, "run_branch": "main"}))
			later := apitest.RecordBranchResultAsPerson(t, handler, issue, "bob",
				apitest.ResultBody("c9", "pass", turnRepeatedCommit, map[string]any{"run_branch": "main"}))
			return turnScene{
				holds: turnComment(issue, "the comment that holds the measurement's issue"),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("supersession %d", i), method: http.MethodPut,
						target: "/api/v2/results/" + later.ID + "/supersession",
						body:   apitest.SupersessionBody(earlier.ID, "The second measurement repeats the check after the gateway was repaired.")}
				}),
			}
		}},
		{"the gate's task carry", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			evidence := turnGateEvidence(t, gate, r.Issue.Key, head, r.Base)
			return turnScene{
				holds: turnOwnerHold(process, r.Issue.Key),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("withdraw unrecorded carry %d", i), run: func(ctx context.Context) error {
						return delivery.GateReaderRecordTaskCarryForTest(gate, ctx, r.Issue.Key, mergewindowtest.Repo, apitest.SettlementPull, r.Base, head, evidence, false)
					}}
				}),
			}
		}},
		{"the gate's joined approval", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			evidence := turnGateEvidence(t, gate, r.Issue.Key, head, r.Base)
			if err := delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), r.Issue.Key, mergewindowtest.Repo, apitest.SettlementPull, r.Base, head, evidence, true); err != nil {
				t.Fatal(err)
			}
			evidence = turnGateEvidence(t, gate, r.Issue.Key, head, r.Base)
			return turnScene{
				holds: turnOwnerHold(process, r.Issue.Key),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("confirm joined approval %d", i), run: func(ctx context.Context) error {
						return delivery.GateReaderConfirmJoinedApprovalForTest(gate, ctx, r.Issue.Key, mergewindowtest.Repo, apitest.SettlementPull, "main", r.Base, head, evidence, false)
					}}
				}),
			}
		}},
		{"the gate's returned task head", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), r.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			producer := snapshot.TaskWorkflow.MergeProducer(mergewindowtest.Repo, apitest.SettlementPull)
			return turnScene{
				holds: turnOwnerHold(process, r.Issue.Key),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("keep task head %d", i), run: func(ctx context.Context) error {
						_, err := delivery.GateReaderReturnTaskHeadForTest(gate, ctx, r.Issue.Key, mergewindowtest.Repo, apitest.SettlementPull, head, r.Base, "main", producer)
						return err
					}}
				}),
			}
		}},
		{"the gate's landed task carry", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			evidence := turnGateEvidence(t, gate, r.Issue.Key, head, r.Base)
			if err := delivery.GateReaderRecordTaskCarryForTest(gate, t.Context(), r.Issue.Key, mergewindowtest.Repo, apitest.SettlementPull, r.Base, head, evidence, true); err != nil {
				t.Fatal(err)
			}
			r.WriteFact(t, apitest.SettlementPull, "joined", head, "merged", head)
			snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), r.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			before := snapshot.TaskWorkflow
			pull := before.Pull(mergewindowtest.Repo, apitest.SettlementPull)
			source := before.MergeProducer(mergewindowtest.Repo, apitest.SettlementPull)
			if !before.JoinedDeliveryOwed(pull, source.Report) {
				t.Fatal("the protected merge owes no joined delivery")
			}
			if err := delivery.GateReaderRecordLandedTaskCarryForTest(gate, t.Context(), before, pull, source, delivery.TaskGateResultJoinedProofForTest(&evidence).Tree, nil); err != nil {
				t.Fatal(err)
			}
			snapshot, err = api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), r.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			current := snapshot.TaskWorkflow
			if current.JoinedDeliveryOwed(current.Pull(mergewindowtest.Repo, apitest.SettlementPull), source.Report) {
				t.Fatal("the joined delivery was not recorded")
			}
			pull = current.Pull(mergewindowtest.Repo, apitest.SettlementPull)
			source = current.MergeProducer(mergewindowtest.Repo, apitest.SettlementPull)
			return turnScene{
				holds: turnOwnerHold(process, r.Issue.Key),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					return turnRequest{name: fmt.Sprintf("landed task carry %d", i), run: func(ctx context.Context) error {
						return delivery.GateReaderRecordLandedTaskCarryForTest(gate, ctx, current, pull, source, delivery.TaskGateResultJoinedProofForTest(&evidence).Tree, nil)
					}}
				}),
			}
		}},
		{"the gate's merged joined inputs", func(t *testing.T, process *turnProcess) turnScene {
			r, gate, head := turnJoinedGate(t, process)
			r.WriteFact(t, apitest.SettlementPull, "joined", head, "merged", head)
			snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), r.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			prior := snapshot.TaskWorkflow
			pull := prior.Pull(mergewindowtest.Repo, apitest.SettlementPull)
			source := prior.MergeProducer(mergewindowtest.Repo, apitest.SettlementPull)
			if len(prior.UnheldJoinedInputs(source, pull)) == 0 {
				t.Fatal("the protected merge owes no input proof")
			}
			wait := turnRequests(turnWriters-1, func(i int) turnRequest {
				request := turnOwnerHold(process, r.Issue.Key)
				request.name = fmt.Sprintf("unchanged issue %d", i)
				return request
			})
			wait = append(wait, turnRequest{name: "settle merged joined inputs", run: func(ctx context.Context) error {
				return delivery.GateReaderSettleMergedJoinedInputsForTest(gate, ctx, prior, pull)
			}})
			return turnScene{holds: turnOwnerHold(process, r.Issue.Key), wait: wait}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requireTurnScene(t, test.scene)
		})
	}
}

func turnWorkflowRig(t *testing.T, process *turnProcess) testserver.TaskWorkflowRig {
	t.Helper()
	tour := testserver.NewRouteTourOn(t, process.observer, process.store)
	process.handler, process.store = tour.Handler, tour.Database
	issue := tour.Issue(t)
	return testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
}

func turnOwnerHold(process *turnProcess, issue string) turnRequest {
	return turnRequest{name: "the unchanged issue's holder", run: func(ctx context.Context) error {
		tx, err := process.store.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return store.LockOwner(ctx, tx, store.IssueOwner(issue))
		})
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		return tx.Commit(ctx)
	}}
}

func turnJoinedGate(t *testing.T, process *turnProcess) (testserver.JoinedInputRig, *delivery.GateReader, string) {
	t.Helper()
	r := testserver.NewJoinedInputRigOn(t, turnWorkflowRig(t, process))
	const inputPull = apitest.SettlementPull + 1
	input := r.Commit(t, r.Base, "The joined input", map[string]string{"input.txt": "input\n"})
	head := r.Commit(t, input, "The joined delivery", map[string]string{"joined.txt": "joined\n"})
	r.Open(t, inputPull, "input", input)
	r.Open(t, apitest.SettlementPull, "joined", head)
	r.H.Exec(`update pull_request_heads
		set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
		where repo = $1 and number = any($2)`, mergewindowtest.Repo, []int{inputPull, apitest.SettlementPull}, r.Base)
	r.SetPlan(t, map[string]any{"id": "input", "role": "implementer"},
		map[string]any{"id": "input-review", "role": "reviewer", "attests": []string{"input"}},
		map[string]any{"id": "joined", "role": "joiner", "needs": []string{"input"}, "merges": true},
		map[string]any{"id": "joined-review", "role": "reviewer", "attests": []string{"joined"}})
	r.Run(t, "input", "session-turn-input", input, inputPull, "{}")
	r.Run(t, "input-review", "session-turn-input-review", input, inputPull, "{}")
	r.Run(t, "joined", "session-turn-joined", head, apitest.SettlementPull, "")
	r.Run(t, "joined-review", "session-turn-joined-review", head, apitest.SettlementPull, "{}")
	r.Deps.Store = process.store
	return r, delivery.NewGateReader(r.Deps, nil), head
}

func turnGateEvidence(t *testing.T, gate *delivery.GateReader, issue, head, base string) delivery.TaskGateResultForTest {
	t.Helper()
	snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), issue)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := delivery.GateReaderTaskMergeEvidenceForTest(gate, t.Context(), snapshot.TaskWorkflow, head, mergewindowtest.Repo, base, apitest.SettlementPull)
	if err != nil || !delivery.TaskGateResultAcceptedForTest(&evidence) || len(delivery.TaskGateResultMissingForTest(&evidence)) != 0 || delivery.TaskGateResultJoinedProofForTest(&evidence) == nil {
		t.Fatalf("the joined carry evidence is %+v, %v", evidence, err)
	}
	delivery.TaskGateResultVerificationBasisForTest(&evidence).Branch = "joined"
	return evidence
}
