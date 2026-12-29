package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTaskRetryRereadsInputsAndArchitectUnderTheirOwners(t *testing.T) {
	useQualifiedPlanWriter(t)
	for _, race := range []string{"qualified-input", "architect"} {
		t.Run(race, func(t *testing.T) {
			tour := newRouteTour(t)
			activateQualifiedNeedFixture(t, tour.database)
			input := newDependencyPlanIssue(t, tour, "required")
			work := newDependencyPlanIssue(t, tour, "repair")
			wantStatus(t, "select the exact qualified input", tour.serve(work.selection(t, uuid.NewString(), 2,
				graphTask("repair", input.need("required")))), http.StatusOK)
			workflow := func(subject dependencyPlanIssue) workflowstore.TaskWorkflow {
				t.Helper()
				view, err := workflowstore.ReadTaskWorkflow(t.Context(), tour.database.Pool, subject.issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				return *view
			}
			team := uuid.NewString()
			finish := func(subject dependencyPlanIssue, task, verdict string) report.Receipt {
				t.Helper()
				path := selectedDependencyTaskPath(t, subject, task)
				slot := taskSlotIn(t, workflow(subject), task)
				ordinary := report.TaskTake{TeamRun: team, RequestID: uuid.NewString(),
					ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs}
				keyed := subject.requestFor(t, http.MethodPost, "/tasks/"+path+"/take", subject.daemon, ordinary)
				keyed.Header.Set(contracts.IdempotencyKeyHeader, ordinary.RequestID)
				requireRefused(t, tour.serve(keyed), http.StatusBadRequest, undeclaredKeyRefusal.Code.Name())
				grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take "+task, subject.call(t, http.MethodPost,
					"/tasks/"+path+"/take", subject.daemon, report.TaskTake{TeamRun: team, RequestID: uuid.NewString(),
						ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs}), http.StatusOK))
				worker := subject.worker(t, "session-"+task)
				binding := subject.confirm(t, grant.Attempt, team, worker)
				return decodeBody[report.Receipt](t, wantStatus(t, "record "+task, subject.submit(t, grant.Attempt, binding, worker,
					report.Facts{Summary: "Settle " + task, Commit: taskWorkflowHead, Verdict: verdict, Body: "{}"}), http.StatusOK))
			}
			provider := finish(input, "required", "pass")
			failure := finish(work, "repair", "fail")
			architect := work.worker(t, "session-race-original-architect")
			replacement := work.worker(t, "session-race-new-architect")
			wantStatus(t, "register the retry architect", work.call(t, http.MethodPut, "/role-holder-session-set", work.daemon,
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)

			old := workflow(work)
			slot := taskSlotIn(t, old, "repair")
			if !slices.EqualFunc(slot.DependencyInputs, []report.TaskDependencyResult{{Issue: input.issue.Key, Attempt: provider.Run}},
				func(got, want report.TaskDependencyResult) bool {
					return got.Issue == want.Issue && got.Attempt == want.Attempt
				}) ||
				len(old.FailureRounds) != 1 || !slices.Equal(old.FailureRounds[0].Failed, []string{failure.Run}) {
				t.Fatalf("seed did not establish an exact third-party input and retry basis: slot %+v, rounds %+v", slot, old.FailureRounds)
			}
			take := report.TaskTake{TeamRun: team, RequestID: uuid.NewString(), ArchitectSession: architect.Token,
				ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
				Retry: &report.TaskRetry{Attempt: failure.Run, ExpectedRevision: old.Revision, Round: old.FailureRounds[0].ID,
					Reports: []string{failure.ID}, Inputs: []report.AttemptInput{}}}
			path := "/tasks/" + selectedDependencyTaskPath(t, work, "repair") + "/take"
			requestAs := func(input report.TaskTake, daemon tourCaller) *http.Request {
				t.Helper()
				req := work.requestFor(t, http.MethodPost, path, daemon, input)
				req.Header.Set(contracts.IdempotencyKeyHeader, input.RequestID)
				return req
			}
			request := func(input report.TaskTake) *http.Request {
				t.Helper()
				return requestAs(input, work.daemon)
			}

			owner, args := input.issue.Key, []any{provider.ID, "stale"}
			mutation := `update workflow_run_reports set task_decision = $2 where id = $1 and state in ('accepted', 'applied')`
			status, code := http.StatusConflict, apicode.RunReportConflict.Name()
			if race == "architect" {
				owner, args = work.issue.Key, []any{work.issue.Key, replacement.Token}
				mutation = `update issue_role_session_holders set session = $2 where issue_key = $1 and role = 'architect' and daemon_proven`
				status, code = http.StatusForbidden, apicode.RunReportForbidden.Name()
			}
			tx, err := tour.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if err := store.LockOwner(t.Context(), tx, store.IssueOwner(owner)); err != nil {
				t.Fatal(err)
			}
			handler, backend := oneConnectionHandler(t, tour.served.deps)
			req := request(take)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, req)
				answered <- res
			}()
			if early, answered := storetest.WaitForQueuedBehind(t, tx, backend, answered); answered {
				t.Fatalf("the retry answered before locking %s: %d %s", owner, early.Code, early.Body)
			}
			if result, err := tx.Exec(t.Context(), mutation, args...); err != nil || result.RowsAffected() != 1 {
				t.Fatalf("move the exact %s row behind the lock: %v, %v", race, result, err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			refused := <-answered
			requireRefused(t, refused, status, code)
			current := workflow(work)
			if len(current.Attempts) != len(old.Attempts) || taskSlotIn(t, current, "repair").Attempt != failure.Run {
				t.Fatalf("a stale %s selected a replacement: %+v", race, current.Attempts)
			}

			if race == "qualified-input" {
				args[1] = "pass"
			} else {
				args[1] = architect.Token
			}
			seedExec(t, tour.database, "restore the original retry evidence", mutation, args...)
			replayedRefusal := tour.serve(request(take))
			if !replayed(replayedRefusal) || replayedRefusal.Code != refused.Code || replayedRefusal.Body.String() != refused.Body.String() {
				t.Fatalf("the saved %s refusal changed after evidence recovered: %d %s", race, replayedRefusal.Code, replayedRefusal.Body)
			}
			fresh := take
			fresh.RequestID = uuid.NewString()
			fresh.Retry = &report.TaskRetry{Attempt: take.Retry.Attempt, ExpectedRevision: workflow(work).Revision,
				Round: take.Retry.Round, Reports: take.Retry.Reports, Inputs: take.Retry.Inputs}
			fresh.ReadinessRevision = taskSlotIn(t, workflow(work), "repair").ReadinessRevision
			lost := &failingStatement{marker: "update request_keys set status = $4, headers = $5, response = $6, leased_at = null"}
			config := tour.database.Pool.Config()
			config.ConnConfig.Tracer = lost
			_, commitsWithoutAnswer, _ := oneConnectionServerOn(t, tour.served.deps, config)
			answer := httptest.NewRecorder()
			commitsWithoutAnswer.ServeHTTP(answer, request(fresh))
			success := wantStatus(t, "commit the repair before HTTP answer bookkeeping fails", answer, http.StatusOK)
			var unsettled bool
			if err := tour.database.Pool.QueryRow(t.Context(), `select
				status is null and headers is null and response is null and committed_at is not null
				and recovery->>'task_retry_issue' = $2 and leased_at >= now() - make_interval(secs => $3)
				from request_keys where idempotency_key = $1`, fresh.RequestID, work.issue.Key,
				tour.served.keyLease().Seconds()).Scan(&unsettled); err != nil || !unsettled || lost.failed.Load() != 1 {
				t.Fatalf("expected the real commit to retain its recovery point and live lease before bookkeeping: unsettled=%t, fault hits=%d, error=%v",
					unsettled, lost.failed.Load(), err)
			}
			grant := decodeBody[report.TaskGrant](t, success)
			if after := workflow(work); len(after.Attempts) != len(old.Attempts)+1 ||
				taskAttemptIn(t, after, grant.Attempt).Previous != failure.Run {
				t.Fatalf("the fresh retry did not select exactly one replacement: %+v", after.Attempts)
			}
			changed, err := tour.database.Pool.Exec(t.Context(), `update request_keys
				set response = null, headers = null, status = null, leased_at = clock_timestamp()
				where idempotency_key = $1 and response is not null and recovery->>'task_retry_issue' = $2
					and committed_at is null and login = $3`, take.RequestID, work.issue.Key, brokerTestPerson)
			if err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("restore the committed refusal before HTTP bookkeeping for %s: %v, %v", take.RequestID, changed, err)
			}
			for _, inputToReplay := range []report.TaskTake{take, fresh} {
				foreign := wantStatus(t, "refuse the same owner's daemon from the other project",
					tour.serve(requestAs(inputToReplay, input.daemon)), http.StatusForbidden)
				if foreign.Body.String() == refused.Body.String() || foreign.Body.String() == success.Body.String() {
					t.Fatalf("the foreign daemon received the saved retry answer: %s", foreign.Body)
				}
			}
			for _, entry := range []struct {
				input report.TaskTake
				want  *httptest.ResponseRecorder
			}{{take, refused}, {fresh, success}} {
				for _, expect := range []string{"", "100-continue"} {
					req := request(entry.input)
					if expect != "" {
						req.Header.Set("Expect", expect)
					}
					answer := tour.serve(req)
					if !replayed(answer) || answer.Code != entry.want.Code || answer.Body.String() != entry.want.Body.String() {
						t.Errorf("fresh-lease replay of %s (Expect %q) gave %d %s, want %d %s", entry.input.RequestID,
							expect, answer.Code, answer.Body, entry.want.Code, entry.want.Body)
					}
				}
			}

			seedExec(t, tour.database, "age both retry receipts past ordinary expiry", `update request_keys
				set created_at = now() - make_interval(secs => $3) - interval '1 minute'
				where idempotency_key in ($1, $2)`, take.RequestID, fresh.RequestID, contracts.IdempotencyKeyTTL.Seconds())
			seedExec(t, tour.database, "close the source for the replay retention control",
				`update issues set closed_at = clock_timestamp(), status = 'done' where key = $1`, work.issue.Key)
			if err := sweepRequestKeys(t.Context(), tour.database.Pool); err != nil {
				t.Fatal(err)
			}
			for _, entry := range []struct {
				input report.TaskTake
				want  *httptest.ResponseRecorder
			}{{take, refused}, {fresh, success}} {
				answer := tour.serve(request(entry.input))
				if !replayed(answer) || answer.Code != entry.want.Code || answer.Body.String() != entry.want.Body.String() {
					t.Fatalf("closed-source replay of %s gave %d %s, want %d %s", entry.input.RequestID,
						answer.Code, answer.Body, entry.want.Code, entry.want.Body)
				}
			}
			if after := workflow(work); len(after.Attempts) != len(old.Attempts)+1 {
				t.Fatalf("aged replay after close created another attempt: %+v", after.Attempts)
			}
		})
	}
}

func TestOutsideTaskRetryRechecksProjectAndSourceOnReplay(t *testing.T) {
	source := newTaskWorkflowRig(t)
	project := legionProjectOf(source.issue.Key)
	setDefaultRepository(t, source.handler, project, "acme/source")
	source.setPlan(t, graphTask("work"))
	taker, team := activeTaskTeam(t, source.routeTour)
	initial := readDependencyWorkflow(t, source)
	slot := taskSlotIn(t, *initial.TaskWorkflow, "work")
	grant := decodeBody[report.TaskGrant](t, wantStatus(t, "take the original task from the executing project",
		source.call(t, http.MethodPost, "/tasks/work/take", taker.daemon,
			outsideTaskTakeBody(taker.issue.Key, team, slot.ReadinessRevision, "acme/source", "implementer")),
		http.StatusOK))
	worker := taker.worker(t, "session-outside-retry-worker")
	binding := uuid.NewString()
	wantStatus(t, "confirm the exact outside launch for durable reporting",
		source.call(t, http.MethodPut, "/runs/"+grant.Attempt+"/launches/1"+durableReportBind, taker.daemon,
			map[string]any{"team_run": grant.TeamRun, "session": worker.Token, "binding_id": binding,
				"readiness_revision": source.launchRevision(t, grant.Attempt)}), http.StatusOK)
	executing := legionProjectOf(taker.issue.Key)
	if executing == project {
		t.Fatal("UNKNOWN: the original source and executing daemon share a project")
	}
	failure := decodeBody[report.Receipt](t, wantStatus(t, "accept the exact outside holder's failure",
		source.submit(t, grant.Attempt, binding, worker, report.Facts{
			Summary: "Failed while executing outside the source project", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}",
		}), http.StatusOK))
	before := readDependencyWorkflow(t, source)
	if len(before.FailureRounds) != 1 || !slices.Equal(before.FailureRounds[0].Failed, []string{failure.Run}) {
		t.Fatalf("UNKNOWN: the original failed attempt did not open one exact round: %+v", before.FailureRounds)
	}
	take := report.TaskTake{
		TeamRun: grant.TeamRun, TeamIssue: taker.issue.Key, RequestID: uuid.NewString(),
		ReadinessRevision: taskSlotIn(t, *before.TaskWorkflow, "work").ReadinessRevision,
		ArchitectSession:  "session-architect",
		Capability:        &report.TaskCapability{Repository: "acme/source", Role: "implementer"},
		Retry: &report.TaskRetry{Attempt: failure.Run, Round: before.FailureRounds[0].ID, ExpectedRevision: before.TaskWorkflow.Revision,
			Reports: []string{failure.ID}, Inputs: []report.AttemptInput{}},
	}
	request := func(input report.TaskTake, daemon tourCaller) *http.Request {
		t.Helper()
		req := source.requestFor(t, http.MethodPost, "/tasks/work/take", daemon, input)
		req.Header.Set(contracts.IdempotencyKeyHeader, input.RequestID)
		return req
	}
	stale := take
	stale.RequestID = uuid.NewString()
	staleRetry := *take.Retry
	staleRetry.ExpectedRevision++
	stale.Retry = &staleRetry
	refused := source.serve(request(stale, taker.daemon))
	requireRefused(t, refused, http.StatusConflict, apicode.RunReportConflict.Name())
	granted := wantStatus(t, "the authorized outside daemon takes one replacement",
		source.serve(request(take, taker.daemon)), http.StatusOK)
	replacement := decodeBody[report.TaskGrant](t, granted)
	for _, entry := range []struct {
		name  string
		input report.TaskTake
		want  *httptest.ResponseRecorder
	}{{"grant", take, granted}, {"refusal", stale, refused}} {
		t.Run(entry.name, func(t *testing.T) {
			original := source.serve(request(entry.input, taker.daemon))
			if !replayed(original) || original.Code != entry.want.Code || original.Body.String() != entry.want.Body.String() {
				t.Fatalf("UNKNOWN: the original executing daemon did not receive its exact saved %s: %d %s",
					entry.name, original.Code, original.Body)
			}
			foreign := source.serve(request(entry.input, source.daemon))
			requireRefused(t, foreign, http.StatusForbidden, apicode.RunReportForbidden.Name())
			if !replayed(foreign) {
				t.Fatal("UNKNOWN: the source daemon was refused before reaching the saved-answer route")
			}

			hold := newHeldStatement(t, "select request_digest, method, path, attempt")
			config := source.database.Pool.Config()
			config.ConnConfig.Tracer = hold
			_, replayHandler, _ := oneConnectionServerOn(t, source.served.deps, config)
			hold.armed.Store(true)
			req := request(entry.input, taker.daemon)
			responses := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				replayHandler.ServeHTTP(response, req)
				responses <- response
			}()
			testwait.Receive(t, "the mounted replay's key read after source admission", hold.reached)
			setVisibility := func(visibility string) {
				t.Helper()
				seedExec(t, source.database, "set the source project's live visibility",
					`update projects set visibility = $2 where key = $1`, project, visibility)
			}
			defer setVisibility("public")
			setVisibility("private")
			hold.let()
			hidden := awaitResponse(t, responses)
			requireRefused(t, hidden, http.StatusForbidden, apicode.ProjectScope.Name())
			if !replayed(hidden) {
				t.Fatal("UNKNOWN: the visibility refusal did not reach saved-answer replay")
			}
		})
	}
	after := readDependencyWorkflow(t, source)
	if len(after.Attempts) != len(before.Attempts)+1 || taskSlotIn(t, *after.TaskWorkflow, "work").Attempt != replacement.Attempt {
		t.Fatalf("the replay routes changed the selected outside replacement: %+v", after.Attempts)
	}
}

func TestQualifiedJoinWaitsForFailedSourceUntilThatSourceReportsItsRepair(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	source := newDependencyPlanIssue(t, tour, "work", "review")
	consumer := newDependencyPlanIssue(t, tour, "join")
	reviewer := graphTask("review")
	reviewer["role"], reviewer["attests"] = "reviewer", []string{"work"}
	wantStatus(t, "select an independent review of the source work",
		tour.serve(source.selection(t, uuid.NewString(), 2, graphTask("work"), reviewer)), http.StatusOK)
	join := graphTask("join", source.need("work"))
	join["role"] = "joiner"
	wantStatus(t, "select a join that needs an exact result from the source issue",
		tour.serve(consumer.selection(t, uuid.NewString(), 2, join)), http.StatusOK)
	work := taskSettlementFixture{taskWorkflowRig: source.taskWorkflowRig, team: uuid.NewString()}
	waiter := taskSettlementFixture{taskWorkflowRig: consumer.taskWorkflowRig, team: uuid.NewString()}
	architect := work.registerCIRetryArchitect(t)
	takeSource := func(task string, view workflowstore.TaskWorkflow, retry *report.TaskRetry) string {
		t.Helper()
		slot := taskSlotIn(t, view, task)
		input := report.TaskTake{TeamRun: work.team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision,
			ArchitectSession: architect, DependencyInputs: slot.DependencyInputs, Retry: retry}
		req := source.requestFor(t, http.MethodPost, "/tasks/"+selectedDependencyTaskPath(t, source, task)+"/take", source.daemon, input)
		if retry != nil {
			req.Header.Set(contracts.IdempotencyKeyHeader, input.RequestID)
		}
		return decodeBody[report.TaskGrant](t, wantStatus(t, "take the exact qualified source task "+task,
			tour.serve(req), http.StatusOK)).Attempt
	}
	record := func(attempt, session, head, verdict string) report.Receipt {
		t.Helper()
		worker := work.worker(t, session)
		return work.reportFor(t, attempt, work.confirm(t, attempt, work.team, worker), worker,
			report.Facts{Summary: session, Commit: head, Verdict: verdict, Body: "{}"})
	}
	original := takeSource("work", work.workflow(t), nil)
	record(original, "session-qualified-original-work", taskWorkflowHead, "pass")
	wanted := taskSlotIn(t, waiter.workflow(t), "join")
	if !wanted.Ready || len(wanted.DependencyInputs) != 1 || wanted.DependencyInputs[0].Attempt != original {
		t.Fatalf("the qualified join did not see the original passing result: %+v", wanted)
	}
	failed := record(takeSource("review", work.workflow(t), nil), "session-qualified-review", taskWorkflowHead, "fail")
	held := waiter.workflow(t)
	if len(held.Attempts) != 0 || taskSlotIn(t, held, "join").Ready {
		t.Fatalf("a qualified consumer must wait for the source's exact failed result to be repaired: %+v", held)
	}
	request := func(slot workflowstore.TaskSlot) *httptest.ResponseRecorder {
		t.Helper()
		return consumer.call(t, http.MethodPost, "/tasks/"+selectedDependencyTaskPath(t, consumer, "join")+"/take", consumer.daemon,
			report.TaskTake{TeamRun: waiter.team, RequestID: uuid.NewString(),
				ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs})
	}
	stale := taskSlotIn(t, held, "join")
	stale.DependencyInputs = wanted.DependencyInputs
	requireRefused(t, request(stale), http.StatusConflict, apicode.RunReportConflict.Name())
	view := work.workflow(t)
	if len(view.FailureRounds) != 1 || !slices.Equal(view.FailureRounds[0].Failed, []string{original}) {
		t.Fatalf("the source did not retain the exact failed attempt: %+v", view.FailureRounds)
	}
	replacement := takeSource("work", view, &report.TaskRetry{Attempt: original, ExpectedRevision: view.Revision,
		Round: view.FailureRounds[0].ID, Reports: []string{failed.ID},
		Inputs: append([]report.AttemptInput{}, taskAttemptIn(t, view, original).Inputs...)})
	record(replacement, "session-qualified-repaired-work", lifecycleNextHead, "pass")
	ready := taskSlotIn(t, waiter.workflow(t), "join")
	if !ready.Ready || len(ready.DependencyInputs) != 1 || ready.DependencyInputs[0].Attempt != replacement {
		t.Fatalf("the qualified join did not see the exact repaired result: %+v", ready)
	}
	wantStatus(t, "take the join once with the repaired source result", request(ready), http.StatusOK)
}
