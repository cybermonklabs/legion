package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func selectDeliveryPlan(t *testing.T, rig *brokerTokenRig, caller *brokerCaller, key string, revision int64, expected int, pulls []map[string]any) {
	t.Helper()
	body := workLedgerBody(revision)
	body["expected_record_revision"] = expected
	task := func(name string, rows []map[string]any) map[string]any {
		if rows == nil {
			rows = []map[string]any{}
		}
		return map[string]any{"task_id": name, "text": name, "needs": []any{}, "merges": true, "sub_owner": nil,
			"checkout": nil, "pull_requests": rows, "steps": []any{}}
	}
	body["actions"] = []any{map[string]any{
		"action_id": uuid.NewString(), "kind": "plan_select", "plan_revision": expected + 1,
		"source": "architect", "document_ref": nil, "roles": []any{}, "dispositions": []any{},
		"tasks": []any{task("primary", pulls), task("extra-a", nil), task("extra-b", nil)},
	}}
	path := "/api/v2/issues/" + key + "/work-record/decisions"
	response := rig.serve(caller.presenting(t, http.MethodPost, path, "architect", body))
	requireWorkEngineStatus(t, response, http.StatusOK)
	if answer := decodeBody[engineevent.EngineHTTPAnswer](t, response); answer.Answer != "committed" {
		t.Fatalf("plan selection was not committed: %s", response.Body)
	}
}

func TestAPlanSelectBindingCancelsItToo(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	head := strings.Repeat("a", 40)
	const number = 81
	selectDeliveryPlan(t, rig, caller, key, revision, 0, nil)
	independentTestHead(t, rig, key, number, head)
	independentTestSettle(t, rig, key)
	assert := func(wantState, wantReason string) {
		t.Helper()
		var state string
		var reason *string
		err := rig.database.Pool.QueryRow(t.Context(), `select state,cancel_reason from work_obligations
			where addressed_issue=$1 and kind='pull_request_unbound' and source_id=$2`, key, key+":"+independentTestRepo+"#81").Scan(&state, &reason)
		if err != nil || state != wantState || (reason == nil && wantReason != "") || (reason != nil && *reason != wantReason) {
			t.Errorf("want %q/%q for the same unbound obligation, got %q/%v (%v)", wantState, wantReason, state, reason, err)
		}
	}
	assert("open", "")
	selectDeliveryPlan(t, rig, caller, key, revision, 1, []map[string]any{{"repo": independentTestRepo, "number": number}})
	assert("cancelled", "premise_stale")
	var primary string
	if err := rig.database.Pool.QueryRow(t.Context(), `select task_id from work_pr_bindings where issue_key=$1 and repo=$2 and number=$3`,
		key, independentTestRepo, number).Scan(&primary); err != nil || primary != "primary" {
		t.Fatalf("the old repo+number plan JSON did not bind its primary task: %q (%v)", primary, err)
	}
}

func TestPlanUpdatesItsContributorsWithoutRewritingAnExplicitDeliverySet(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	head := strings.Repeat("b", 40)
	const number = 82
	independentTestHead(t, rig, key, number, head)
	contributors := func(task string) []map[string]any {
		return []map[string]any{{"issue_key": nil, "task_id": task}}
	}
	planWith := func(task string, expected int) {
		t.Helper()
		selectDeliveryPlan(t, rig, caller, key, revision, expected, []map[string]any{
			{"repo": independentTestRepo, "number": number, "contributing_tasks": contributors(task)},
		})
	}
	wantContributors := func(want ...string) {
		t.Helper()
		response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/issues/"+key+"/work-record", "architect", nil))
		requireWorkEngineStatus(t, response, http.StatusOK)
		record := decodeBody[engineevent.EngineWorkRecord](t, response)
		if record.IndependentPasses == nil {
			t.Fatalf("the work record did not place the PR's contributors: %s", response.Body)
		}
		var tasks []string
		for _, state := range *record.IndependentPasses {
			if state.Number != number || state.Head != head || state.State != "unknown" || state.Contributor == nil {
				t.Fatalf("unexpected independent state: %+v", state)
			}
			tasks = append(tasks, state.Contributor.TaskID)
		}
		slices.Sort(tasks)
		if !slices.Equal(tasks, want) {
			t.Fatalf("effective contributors = %v, want %v", tasks, want)
		}
	}
	planWith("extra-a", 0)
	wantContributors("extra-a", "primary")
	independentTestGate(t, rig, key, head, number, true)
	planWith("extra-b", 1)
	wantContributors("extra-b", "primary")
	delivery := map[string]any{
		"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": revision,
		"expected_record_revision": 2, "authority_epoch": 1, "verification_version": 1, "delivers": "repository",
		"pull_requests": []map[string]any{{"repo": independentTestRepo, "number": number, "task_id": "primary",
			"carrier_issue": key, "contributing_tasks": contributors("extra-a")}},
	}
	response := rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/issues/"+key+"/work-record/delivery-set", "architect", delivery))
	requireWorkEngineStatus(t, response, http.StatusOK)
	planWith("extra-b", 3)
	wantContributors("extra-a", "primary")
}

func TestOnlyThePersistedSoloExperimentArmWaivesIndependentPass(t *testing.T) {
	t.Parallel()
	for _, group := range []int64{0, 2, 3} {
		t.Run(fmt.Sprintf("arm-%d", group), func(t *testing.T) {
			t.Parallel()
			r := newWorkReportRig(t)
			key, head := r.issueKey, strings.Repeat("c", 40)
			const number = 83
			independentTestHead(t, r.brokerTokenRig, key, number, head)
			tx, err := r.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if group != 0 {
				if err := saveAdmissionExperiment(t.Context(), tx, key, &engineevent.EngineAdmissionExperiment{ExperimentID: "planning", Group: group}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(t.Context(), `with binding as (
				insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue) values ($1,$2,$3,'implementation',$3))
				insert into work_acceptance_receipts(evidence_id,issue_key,task_id,repo,number,accepted_commit,work_round,run_epoch,mode_epoch,author,standing,standing_head)
				values(gen_random_uuid(),$3,'implementation',$1,$2,$4,1,1,1,'{"kind":"session","id":"architect"}','holds',$4)`, independentTestRepo, number, key, head); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			r.independentTestReport(t, "implementation", "implementer", "solo-worker", "solo-author", head, number)
			result, err := NewGateReader(r.deps, nil).ResultsAt(t.Context(), key, head, independentTestRepo, "main", number, mergebot.SnapshotChecks{})
			if err != nil {
				t.Fatal(err)
			}
			ready := botReadiness(key, head, number, result)
			wantReady := group == 3
			if ready.Ready != wantReady || !wantReady && ready.Reason != mergebot.LeftOutIssueResultsNotPassed {
				t.Errorf("persisted group %d readiness = %+v, want ready=%t (gate: %+v)", group, ready, wantReady, result)
			}
			checkAnswer, checkReason := "no", "no_result"
			if wantReady {
				checkAnswer, checkReason = "", ""
			}
			independentTestCheck(t, r.brokerTokenRig, key, number, head, checkAnswer, checkReason)
			var owed bool
			if err := r.database.Pool.QueryRow(t.Context(), `select exists(select from work_obligations where addressed_issue=$1 and kind='attester_missing')`, key).Scan(&owed); err != nil || owed == wantReady {
				t.Errorf("persisted group %d attester_missing = %t (%v), want %t", group, owed, err, !wantReady)
			}
			if wantReady {
				independentTestHead(t, r.brokerTokenRig, key, number+1, head)
				independentTestSettle(t, r.brokerTokenRig, key)
				if err := r.database.Pool.QueryRow(t.Context(), `select exists(select from work_obligations where addressed_issue=$1 and kind='pull_request_unbound')`, key).Scan(&owed); err != nil || !owed {
					t.Errorf("solo exemption suppressed the separate unbound obligation: %t (%v)", owed, err)
				}
			}
		})
	}
}

func TestAnAdoptedImplementationAuthorCannotPassTheOriginalContributor(t *testing.T) {
	t.Parallel()
	r := newWorkReportRig(t)
	key, head := r.issueKey, strings.Repeat("d", 40)
	source := r.issue(t, nil, key, "")
	const number = 84
	if _, err := r.database.Pool.Exec(t.Context(), `with custody as (
		update issues set claimed_by='{"kind":"session","id":"engine-report-worker"}',claimed_at=now() where key=$1
	), original as (update issues set mode='a2' where key=$2)
	insert into work_tasks(issue_key, task_id) values ($2,'original')`, key, source); err != nil {
		t.Fatal(err)
	}
	sendDecision := func(action map[string]any) engineevent.EngineHTTPAnswer {
		t.Helper()
		var revision, recordRevision int64
		if err := r.database.Pool.QueryRow(t.Context(), `select i.last_seq,w.record_revision from issues i
			join work_records w on w.issue_key=i.key where i.key=$1`, key).Scan(&revision, &recordRevision); err != nil {
			t.Fatal(err)
		}
		body := workLedgerBody(revision)
		body["expected_record_revision"] = recordRevision
		action["action_id"] = uuid.NewString()
		body["actions"] = []any{action}
		got := r.worker.send(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", body)
		requireWorkEngineStatus(t, got, http.StatusOK)
		return decodeBody[engineevent.EngineHTTPAnswer](t, got)
	}
	sendDecision(map[string]any{
		"kind": "plan_select", "source": "architect", "plan_revision": 1, "document_ref": nil, "roles": []any{}, "dispositions": []any{},
		"tasks": []any{map[string]any{"task_id": "implementation", "text": "Use the original task", "merges": true, "checkout": nil,
			"sub_owner": nil, "needs": []any{map[string]any{"issue_key": source, "task_id": "original"}}, "steps": []any{}, "pull_requests": []any{}}},
	})
	independentTestHead(t, r.brokerTokenRig, key, number, head)
	got := r.worker.send(t, http.MethodPut, "/api/v2/issues/"+key+"/work-record/delivery-set", map[string]any{
		"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": 1, "authority_epoch": 1,
		"expected_record_revision": 2, "verification_version": 1, "delivers": "repository",
		"pull_requests": []any{map[string]any{"repo": independentTestRepo, "number": number, "task_id": "implementation", "carrier_issue": key,
			"contributing_tasks": []any{map[string]any{"issue_key": source, "task_id": "original"}}}},
	})
	requireWorkEngineStatus(t, got, http.StatusOK)
	r.independentTestReport(t, "implementation", "tester", "carrier-tester", "carrier-tester", head, number)
	report := func(role, session, author string, attests []any) {
		t.Helper()
		answer := sendDecision(map[string]any{"kind": "session_request", "task_id": "original", "task_issue_key": source,
			"role": role, "brief": "Work on the original task", "model": nil, "work_label": "Original work", "agent_key": nil, "inputs": []any{},
			"checkout": engineevent.EngineCheckout{Repo: independentTestRepo, Ref: "main", Commit: &head}})
		var decided engineevent.EngineRequestWorkDecisionResult
		if err := json.Unmarshal(answer.Result, &decided); err != nil || len(decided.Actions) != 1 || decided.Actions[0].RequestID == nil {
			t.Fatalf("no owned request for original work: %s (%v)", answer.Result, err)
		}
		worker := r
		worker.sessionRequest, worker.attempt = *decided.Actions[0].RequestID, uuid.NewString()
		fact := worker.fact("running", session)
		fact["role"], fact["agent_key"] = role, author
		requireWorkEngineStatus(t, worker.postFact(t, worker.credential(t, legionDaemonToken), fact), http.StatusOK)
		body := worker.report()
		body["attests"] = attests
		body["evidence"] = map[string]any{"start_commit": nil, "end_commit": nil, "link": nil, "pull_requests": []any{
			map[string]any{"repo": independentTestRepo, "number": number, "head": head},
		}}
		requireWorkEngineStatus(t, worker.postReport(t, worker.provenSession(t, session), body), http.StatusOK)
	}
	report("implementer", "adopted-implementation", "borrowed-author", []any{})
	report("tester", "adopted-self-pass", "borrowed-author", []any{"original"})
	independentTestGate(t, r.brokerTokenRig, key, head, number, true)
	report("tester", "adopted-fresh-pass", "fresh-author", []any{"original"})
	independentTestGate(t, r.brokerTokenRig, key, head, number, false)
}

func TestFirstSessionRequestOwesAnAlreadyOpenUnboundPullRequest(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	head := strings.Repeat("f", 40)
	const number = 85
	independentTestHead(t, rig, key, number, head)
	independentTestSettle(t, rig, key)
	count := func(want int) {
		t.Helper()
		var n int
		err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from work_obligations
			where addressed_issue=$1 and kind='pull_request_unbound' and state='open' and source_id=$2`,
			key, key+":"+independentTestRepo+"#85").Scan(&n)
		if err != nil || n != want {
			t.Errorf("open unbound obligations = %d, want %d (%v)", n, want, err)
		}
	}
	count(0)
	body := workLedgerBody(revision)
	body["actions"] = []any{map[string]any{"action_id": uuid.NewString(), "kind": "session_request", "task_id": "implementation",
		"role": "implementer", "brief": "Implement the work", "model": nil, "work_label": "Implementation", "agent_key": nil, "inputs": []any{},
		"checkout": engineevent.EngineCheckout{Repo: independentTestRepo, Ref: "main"}}}
	reply := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
	requireWorkEngineStatus(t, reply, http.StatusOK)
	count(1)
}

func TestABindingDecisionResolvesOnlyTheUnboundObligationItCancelled(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	head := strings.Repeat("a", 40)
	const number = 86
	selectDeliveryPlan(t, rig, caller, key, revision, 0, nil)
	independentTestHead(t, rig, key, number, head)
	independentTestSettle(t, rig, key)
	var obligation string
	if err := rig.database.Pool.QueryRow(t.Context(), `select obligation_id::text from work_obligations
		where addressed_issue=$1 and kind='pull_request_unbound' and source_id=$2`,
		key, key+":"+independentTestRepo+"#86").Scan(&obligation); err != nil {
		t.Fatal(err)
	}
	bindingDecision := func(expected int) map[string]any {
		body := workLedgerBody(revision)
		body["expected_record_revision"], body["obligation_ids"] = expected, []string{obligation}
		body["actions"] = []any{engineevent.EnginePlanSelectAction{
			ActionID: uuid.NewString(), Kind: "plan_select", Source: "architect", PlanRevision: int64(expected + 1),
			Tasks: []engineevent.EnginePlanSelectionTask{{TaskID: "primary", Text: "Deliver", Merges: true,
				Needs: []engineevent.EnginePlanNeed{}, Steps: []engineevent.EnginePlanSelectionStep{},
				PullRequests: []engineevent.EnginePlanPullRequest{{Repo: independentTestRepo, Number: number}}}},
			Roles: []engineevent.EnginePlanRole{}, Dispositions: []engineevent.EnginePlanDisposition{},
		}}
		return body
	}
	path := "/api/v2/issues/" + key + "/work-record/decisions"
	first := bindingDecision(1)
	write := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(caller.presenting(t, http.MethodPost, path, "architect", body))
	}
	committed := write(first)
	requireWorkEngineStatus(t, committed, http.StatusOK)
	replay := write(first)
	requireSameWorkAnswer(t, committed, replay)
	stale := write(bindingDecision(2))
	requireWorkEngineStatus(t, stale, http.StatusBadRequest)
	var state, reason, task string
	var cancelled, decided, decisions, recordRevision, cancelledAt int64
	err := rig.database.Pool.QueryRow(t.Context(), `select o.state,o.cancel_reason,o.record_revision,
		(select task_id from work_pr_bindings where issue_key=$1 and repo=$2 and number=$3),
		(select count(*) from events where issue_key=$1 and type='work.obligation_cancelled'
			and payload->'payload'->>'obligation_id'=$4),
		(select count(*) from events where issue_key=$1 and type='work.obligation_decided'
			and payload->'payload'->>'obligation_id'=$4),
		(select count(*) from work_decisions where issue_key=$1),
		(select record_revision from work_records where issue_key=$1)
		from work_obligations o where o.obligation_id=$4::text::uuid`, key, independentTestRepo, number, obligation).
		Scan(&state, &reason, &cancelledAt, &task, &cancelled, &decided, &decisions, &recordRevision)
	if err != nil || state != "cancelled" || reason != "premise_stale" || cancelledAt != 2 || task != "primary" ||
		cancelled != 1 || decided != 0 || decisions != 2 || recordRevision != 2 {
		t.Errorf("binding/cancellation/replay: state=%s/%s at %d task=%s cancelled=%d decided=%d decisions=%d revision=%d (%v)",
			state, reason, cancelledAt, task, cancelled, decided, decisions, recordRevision, err)
	}
}
