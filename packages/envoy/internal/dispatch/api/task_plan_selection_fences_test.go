package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestLegacyPlanWriteCannotReplaceSelectedTaskPlan(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	path := "/plans/" + uuid.NewString()
	legacy := map[string]any{"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "legacy", "steps": []string{"implementer"}}}}
	original := decodeBody[model.PlanRecord](t, wantStatus(t, "record a step plan",
		rig.call(t, http.MethodPut, path, rig.daemon, legacy), http.StatusOK))

	taskID := uuid.NewString()
	wantStatus(t, "select a structured task plan before claiming plan custody",
		rig.call(t, http.MethodPut, "/plans/"+taskID, rig.daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{{"id": "work", "role": "implementer"}},
		}), http.StatusOK)
	snapshot := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the selected plan and custody",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if snapshot.Plan == nil || snapshot.Plan.ID != taskID || snapshot.PlanCustody != nil && snapshot.PlanCustody.Attempt != "" {
		t.Fatalf("fixture must hold the structured plan before custody: plan=%+v custody=%+v", snapshot.Plan, snapshot.PlanCustody)
	}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			put := func(path string, body any) *http.Request {
				t.Helper()
				return rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.issue.Key + path}}, tourRequest{As: rig.daemon, Body: body}, "")
			}
			replayed := decodeBody[model.PlanRecord](t, wantStatus(t, "reuse the exact recorded legacy plan",
				rig.serve(put(path, legacy)), http.StatusOK))
			if replayed.ID != original.ID {
				t.Fatalf("legacy replay returned %s, want %s", replayed.ID, original.ID)
			}
			newPath := "/plans/" + uuid.NewString()
			requireRefused(t, rig.serve(put(newPath, withFields(legacy, map[string]any{"generation": 3}))),
				http.StatusBadRequest, "PLAN_INPUT")
		})
	}
	after := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the plan after legacy requests",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != taskID || after.Revision != snapshot.Revision {
		t.Fatalf("legacy requests replaced selected work: %+v", after)
	}
}

func TestDaemonPlanRelayRequiresTheCurrentArchitectSession(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	activateTaskTeam(t, rig)
	before := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read current plan custody",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if before.Plan != nil || before.PlanCustody == nil || before.PlanCustody.Attempt == "" {
		t.Fatalf("fixture must hold a plan attempt with nothing selected: %+v", before)
	}
	const oldSession, newSession = "session-architect", "session-architect-new"
	wantStatus(t, "replace the architect without releasing its team's plan attempt",
		rig.call(t, http.MethodPut, "/role-holder-session-set", rig.daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": newSession}},
		}), http.StatusOK)
	body := map[string]any{"source": "default", "generation": 1, "plan_attempt": before.PlanCustody.Attempt,
		"tasks": []map[string]any{{"id": "work", "role": "implementer"}}}
	wantStatus(t, "the daemon's plan attempt alone does not authorize the relay",
		rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, body), http.StatusForbidden)
	wantStatus(t, "the daemon cannot relay a replaced architect's plan",
		rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon,
			withFields(body, map[string]any{"architect_session": oldSession})), http.StatusForbidden)
	refused := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read after both refused relays",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if refused.Plan != nil || len(refused.Tasks) != 0 {
		t.Fatalf("refused relays selected work: %+v", refused)
	}
	id := uuid.NewString()
	wantStatus(t, "relay the current architect's plan for the same attempt", rig.call(t, http.MethodPut, "/plans/"+id,
		rig.daemon, withFields(body, map[string]any{"architect_session": newSession})), http.StatusOK)
	after := decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the selected plan and its original custody",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if after.Plan == nil || after.Plan.ID != id || after.PlanCustody == nil || after.PlanCustody.Attempt != before.PlanCustody.Attempt {
		t.Fatalf("the accepted relay did not keep the plan attempt: %+v", after)
	}
}

func TestUnselectedTaskPlanWriteStillRefusesDependencyCycle(t *testing.T) {
	useQualifiedPlanWriter(t)
	tour := newRouteTour(t)
	activateQualifiedNeedFixture(t, tour.database)
	a := newDependencyPlanIssue(t, tour, "work")
	b := newDependencyPlanIssue(t, tour, "work")
	active := uuid.NewString()
	wantStatus(t, "select an independent newer plan", tour.serve(a.selection(t, active, 2, graphTask("work"))), http.StatusOK)
	recordNeed := func(consumer, producer dependencyPlanIssue) string {
		t.Helper()
		need := producer.need("work")
		editToVersion(t, tour.handler, consumer.issue.Document, 2, map[string]any{
			"op": "replace", "find": "Carry out work.",
			"with": ":::plan_task{#work role=\"implementer\" merges=\"false\" needs=\"" + need + "\"}\nCarry out work.\n:::",
		})
		return need
	}
	needA := recordNeed(b, a)
	wantStatus(t, "select B's wait on A",
		tour.serve(b.versionSelection(t, uuid.NewString(), 2, 2, graphTask("work", needA))), http.StatusOK)

	wantStatus(t, "an independent plan can be recorded at an older generation",
		tour.serve(a.selection(t, uuid.NewString(), 1, graphTask("work"))), http.StatusOK)
	id := uuid.NewString()
	needB := recordNeed(a, b)
	response := tour.serve(a.versionSelection(t, id, 1, 2, graphTask("work", needB)))
	assertPlanDependencyRefusal(t, response, "cycle")
	if code, _ := refusalOf(t, response); code != "PLAN_INPUT" {
		t.Fatalf("cycle returned %s, want PLAN_INPUT", code)
	}
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), tour.database.Pool, a.issue.Key, id); err != nil || found {
		t.Fatalf("refused plan was stored: found=%t plan=%+v err=%v", found, plan, err)
	}
	a.assertSelected(t, active)
}

func TestFixedPlanOnlyTheDefaultWorkTextCanChange(t *testing.T) {
	for _, tc := range []struct {
		name, group string
		boundPull   bool
	}{
		{name: "default", group: "default"},
		{name: "owner-alone", group: "owner-alone"},
		{name: "default_with_bound_pull", group: "default", boundPull: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			path := "/plans/" + uuid.NewString()
			tasks := []map[string]any{
				{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner", "needs": []string{}},
				{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
			}
			const repo, number, acceptanceKey = "acme/widgets", 73, "default/acceptance"
			pullAttribute := ""
			if tc.boundPull {
				t.Cleanup(pmdoc.CreateStagedForTest())
				rig.serveRepositoryRead(repo)
				setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
				serveOriginalPull(t, rig, http.StatusOK, repo)
				tasks[1]["repository"], tasks[1]["pull_request"] = repo, number
				pullAttribute = ` pull_request="https://github.com/acme/widgets/pull/73"`
			}
			put := func(body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return rig.call(t, http.MethodPut, path, rig.daemon, body)
			}
			seed := map[string]any{"source": "default", "generation": 1, "plan_group": tc.group, "tasks": tasks}
			wantStatus(t, "record the fixed plan from the issue's assigned group", put(seed), http.StatusOK)
			read := func() *workflowstore.Plan {
				t.Helper()
				p, err := workflowstore.NewestPlan(t.Context(), rig.database.Pool, rig.issue.Key)
				if err != nil || p == nil || p.Group != tc.group || len(p.Tasks) != 2 {
					t.Fatalf("read the selected fixed plan: %+v (%v)", p, err)
				}
				return p
			}
			held := read()
			checkPullBinding := func() {
				t.Helper()
				var issue, key string
				err := rig.database.Pool.QueryRow(t.Context(), `select issue_key, task_key from workflow_task_pull_requests
					where repo = $1 and number = $2`, repo, number).Scan(&issue, &key)
				if err != nil || issue != rig.issue.Key || key != acceptanceKey {
					t.Fatalf("pull assignment for %s#%d = %s/%s (%v), want %s/%s", repo, number, issue, key, err, rig.issue.Key, acceptanceKey)
				}
			}
			var attempt string
			if tc.boundPull {
				checkPullBinding()
				attempt = rig.take(t, "implementer", uuid.NewString())
			}
			writeDoc := func(name, work, acceptance string, definitions []map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				ref := "dispatch://" + rig.issue.Key + "/artifact/" + strings.TrimSuffix(name, ".md") + "-md#b-implementer"
				merges := ""
				if definitions[0]["merges"] != nil {
					merges = ` merges="false"`
				}
				doc := createIssueDocument(t, rig.handler, rig.issue.Key, name,
					":::plan_task{#implementer role=\"implementer\" agent=\"owner\""+merges+"}\n"+work+"\n:::\n\n"+
						":::plan_task{#acceptance role=\"acceptance\" agent=\"owner\" needs=\""+ref+"\""+pullAttribute+"}\n"+acceptance+"\n:::\n")
				return put(withFields(seed, map[string]any{
					"source": "owner", "artifact_id": doc.ID, "version": 1, "tasks": definitions,
				}))
			}
			wantStatus(t, "acceptance text is not the default work", writeDoc("wrong.md", "", "Accept without evidence.", tasks), http.StatusBadRequest)
			structural := []map[string]any{withFields(tasks[0], map[string]any{"merges": false}), tasks[1]}
			wantStatus(t, "the assigned plan structure cannot change", writeDoc("graph.md", "Refine implementation.", "", structural), http.StatusBadRequest)
			if after := read(); after.Document != nil || after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() {
				t.Fatalf("a refused edit replaced selected work: %+v", after)
			}
			wantStatus(t, "revise the default work's text", writeDoc("work.md", "Refine implementation.", "", tasks), http.StatusOK)
			after := read()
			if after.Document == nil || after.Tasks[0].Text != "Refine implementation." || after.Tasks[1].Text != "" ||
				after.Tasks[0].TaskKey() != held.Tasks[0].TaskKey() || after.Tasks[1].TaskKey() != held.Tasks[1].TaskKey() {
				t.Fatalf("reloading the edit did not keep the fixed task identities: %+v", after)
			}
			if tc.boundPull {
				checkPullBinding()
				acceptance := after.Tasks[1]
				if acceptance.TaskKey() != acceptanceKey || acceptance.Repository != repo || acceptance.PullRequest != number {
					t.Fatalf("stored acceptance task lost %s#%d on %s: %+v", repo, number, acceptanceKey, acceptance)
				}
				current := readNativePlanWorkflow(t, rig)
				if current.Plan == nil || current.Plan.ID != held.ID || current.TaskWorkflow == nil {
					t.Fatalf("workflow lost edited plan %s and its tasks: %+v", held.ID, current)
				}
				slot := taskSlotIn(t, *current.TaskWorkflow, "implementer")
				run := taskAttemptIn(t, *current.TaskWorkflow, attempt)
				if slot.Key != "default/implementer" || slot.Attempt != attempt || slot.Cancelled ||
					!run.Current || run.TaskKey != slot.Key {
					t.Fatalf("the edit lost current implementation attempt %s: slot=%+v attempt=%+v", attempt, slot, run)
				}
			}
		})
	}
}

func TestFixedPlanDocumentlessWriteCannotAddReviewType(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	original, candidate := uuid.NewString(), uuid.NewString()
	tasks := []map[string]any{
		{"id": "implementer", "role": "implementer", "type": "implementation", "agent": "owner", "needs": []string{}},
		{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{"implementer"}},
	}
	body := map[string]any{"source": "default", "generation": 1, "plan_group": "default", "tasks": tasks}
	wantStatus(t, "select the fixed default plan without a document", rig.call(t, http.MethodPut, "/plans/"+original, rig.daemon, body), http.StatusOK)
	before := readNativePlanWorkflow(t, rig)
	if before.Plan == nil || before.Plan.ID != original || before.Plan.ArtifactID != nil ||
		len(before.Plan.Tasks) != 2 || before.Plan.Tasks[1].Type != "" {
		t.Fatalf("fixture must select a documentless plan with typeless acceptance: %+v", before.Plan)
	}

	changed := []map[string]any{tasks[0], withFields(tasks[1], map[string]any{"type": "review"})}
	response := rig.call(t, http.MethodPut, "/plans/"+candidate, rig.daemon, withFields(body, map[string]any{"tasks": changed}))
	if response.Code != http.StatusBadRequest {
		t.Errorf("a documentless write added a review type without refusal: status=%d body=%s", response.Code, response.Body.String())
	} else {
		requireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
	}
	after := readNativePlanWorkflow(t, rig)
	if !reflect.DeepEqual(after.Plan, before.Plan) {
		t.Errorf("the documentless write changed the selected plan: before=%+v after=%+v", before.Plan, after.Plan)
	}
	if _, found, err := workflowstore.PlanOfIssue(t.Context(), rig.database.Pool, rig.issue.Key, candidate); err != nil || found {
		t.Errorf("the documentless write stored candidate %s: found=%t err=%v", candidate, found, err)
	}
}

func TestNativePlanRegistrationAuthority(t *testing.T) {
	const authoredCycle = "authored cycle"
	for _, tc := range []struct {
		name   string
		status int
		code   string
		change func(map[string]any, []map[string]any)
	}{
		{name: "exact and replay", status: http.StatusOK},
		{name: "null tasks", status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(body map[string]any, _ []map[string]any) {
			body["tasks"] = nil
		}},
		{name: "null needs", status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(_ map[string]any, tasks []map[string]any) {
			tasks[0]["needs"] = nil
		}},
		{name: "missing needs", status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(_ map[string]any, tasks []map[string]any) {
			delete(tasks[0], "needs")
		}},
		{name: "forged role type", status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(_ map[string]any, tasks []map[string]any) {
			tasks[0]["type"] = "testing"
		}},
		{name: "forged local reference", status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(_ map[string]any, tasks []map[string]any) {
			tasks[2]["needs"] = []string{"parallel"}
		}},
		{name: "stale attempt", status: http.StatusConflict, code: "RUN_REPORT_CONFLICT", change: func(body map[string]any, _ []map[string]any) {
			body["plan_attempt"] = uuid.NewString()
		}},
		{name: "stale architect", status: http.StatusForbidden, code: "RUN_REPORT_FORBIDDEN", change: func(body map[string]any, _ []map[string]any) {
			body["architect_session"] = "session-architect-previous"
		}},
		{name: authoredCycle, status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(_ map[string]any, tasks []map[string]any) {
			tasks[0]["needs"] = []string{"review"}
		}},
		{name: "earlier artifact version", status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(body map[string]any, _ []map[string]any) {
			body["version"] = 1
		}},
		{name: "positional launch", status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(body map[string]any, _ []map[string]any) {
			body["tasks"] = []map[string]any{{"id": "build", "steps": []string{"implementer"}}}
		}},
		{name: "other artifact", status: http.StatusBadRequest, code: "PLAN_INPUT", change: func(body map[string]any, _ []map[string]any) {
			body["artifact_id"] = uuid.NewString()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			const prompt = "Follow the repository role's implementation checklist."
			const build = ":::plan_role{#repo-builder type=\"implementation\" model=\"sonnet\"}\n" + prompt + "\n:::\n\n" +
				":::plan_task{#build role=\"repo-builder\" merges=\"false\"}\nBuild the change.\n:::\n\n"
			doc := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", build)
			ref := "dispatch://" + rig.issue.Key + "/artifact/" + doc.Slug + "#b-build"
			pathToArtifact := "/api/v1/issues/" + rig.issue.Key
			authored := build +
				":::plan_task{#parallel role=\"repo-builder\" agent=\"deep\" model=\"opus\" merges=\"false\"}\nPrepare notes.\n:::\n\n" +
				":::plan_task{#review role=\"reviewer\" needs=\"" + ref + "\" attests=\"" + ref + "\" merges=\"false\"}\nReview the change.\n:::\n"
			if tc.name == authoredCycle {
				review := strings.TrimSuffix(ref, "build") + "review"
				authored = strings.Replace(authored, "#build role=", "#build needs=\""+review+"\" role=", 1)
			}
			selected := uploadDocument(t, rig.handler, pathToArtifact, "plan.md", authored)
			if selected.Artifact.ID != doc.ID || selected.Version.Number != 2 {
				t.Fatalf("want version 2 of selected artifact %s, got %+v", doc.ID, selected)
			}
			if tc.status == http.StatusOK {
				latest := uploadDocument(t, rig.handler, pathToArtifact, "plan.md", strings.Replace(authored, "Build the change.", "Build the revised change.", 1))
				if latest.Artifact.ID != doc.ID || latest.Version.Number != 3 {
					t.Fatalf("want a later draft of the same artifact, got %+v", latest)
				}
			}
			awaitSettled(t, rig.database, doc.ID)
			team := activateTaskTeam(t, rig)
			read := func() issueWorkflowSnapshot {
				t.Helper()
				return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read selected plan and attempts",
					rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
			}
			before := read()
			if before.Plan != nil || before.PlanCustody == nil || before.PlanCustody.Attempt == "" {
				t.Fatalf("fixture must have current @plan custody and no selected work: %+v", before)
			}
			id := uuid.NewString()
			tasks := []map[string]any{
				{"id": "build", "role": "repo-builder", "needs": []string{}, "merges": false},
				{"id": "parallel", "role": "repo-builder", "agent": "deep", "model": "opus", "needs": []string{}, "merges": false},
				{"id": "review", "role": "reviewer", "needs": []string{"build"}, "attests": []string{"build"}, "merges": false},
			}
			body := map[string]any{
				"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": doc.ID, "version": 2,
				"plan_attempt": before.PlanCustody.Attempt, "architect_session": "session-architect", "tasks": tasks,
			}
			if tc.change != nil {
				tc.change(body, tasks)
			}
			path := "/plans/" + id
			answer := rig.call(t, http.MethodPut, path, rig.daemon, body)
			if tc.status != http.StatusOK {
				requireRefused(t, answer, tc.status, tc.code)
				if tc.name == authoredCycle {
					_, reason := refusalOf(t, answer)
					if !strings.Contains(reason, "cycle") {
						t.Errorf("the matching authored cycle did not reach graph validation: %s", reason)
					}
				}
				after := read()
				if after.Plan != nil || len(after.Tasks) != 0 || !reflect.DeepEqual(before.Attempts, after.Attempts) {
					t.Errorf("refused registration changed selected work: %+v", after)
				}
				if events := planEventsOf(t, rig.database, rig.issue.Key); len(events) != 0 {
					t.Errorf("refused registration wrote plan events: %+v", events)
				}
				if _, found, err := workflowstore.PlanOfIssue(t.Context(), rig.database.Pool, rig.issue.Key, id); err != nil || found {
					t.Errorf("read refused plan id: found=%t err=%v", found, err)
				}
				return
			}
			first := decodeBody[model.PlanRecord](t, wantStatus(t, "select the exact authored plan", answer, http.StatusOK))
			if first.ID != id || first.ArtifactID == nil || *first.ArtifactID != doc.ID || first.Version == nil || *first.Version != 2 ||
				len(first.Tasks) != 3 || len(first.Attempts) != 0 {
				t.Fatalf("first registration = %+v", first)
			}
			for i, task := range first.Tasks[:2] {
				model, agent := "sonnet", ""
				if i == 1 {
					model, agent = "opus", "deep"
				}
				if task.BlockID == "" || task.Role != "repo-builder" || task.Type != "implementation" ||
					task.Model != model || task.Agent != agent || task.RolePrompt == nil || *task.RolePrompt != prompt ||
					task.Needs == nil || *task.Needs == nil || len(*task.Needs) != 0 {
					t.Errorf("bound task = %+v, want role repo-builder, type implementation, model %s, agent %q, exact prompt and needs []", task, model, agent)
				}
			}
			take := func(task model.PlanTask) string {
				t.Helper()
				grant := decodeBody[taskTakeResult](t, wantStatus(t, "take "+task.ID,
					rig.call(t, http.MethodPost, "/tasks/"+url.PathEscape(task.BlockID)+"/take", rig.daemon,
						takeTaskBody(team, uuid.NewString(), rig.revision(t, task.ID))), http.StatusOK))
				if grant.Attempt == "" || grant.TeamRun != team {
					t.Fatalf("take %s did not grant a current attempt: %+v", task.ID, grant)
				}
				return grant.Attempt
			}
			running := take(first.Tasks[0])
			rig.confirm(t, running, team, rig.worker(t, "native-plan-running"))
			waiting := take(first.Tasks[1])
			snapshot := read()
			if snapshot.Plan == nil || snapshot.Plan.ID != id || snapshot.PlanCustody == nil || snapshot.PlanCustody.Attempt != before.PlanCustody.Attempt {
				t.Fatalf("selected plan or custody changed after taking both attempts: %+v", snapshot)
			}
			var want []model.PlanAttemptSummary
			for _, slot := range snapshot.Tasks {
				switch slot.Attempt {
				case running:
					want = append(want, model.PlanAttemptSummary{Task: "build", TaskKey: slot.Key, Attempt: running, State: "running"})
				case waiting:
					want = append(want, model.PlanAttemptSummary{Task: "parallel", TaskKey: slot.Key, Attempt: waiting, State: "waiting"})
				}
			}
			if len(want) != 2 {
				t.Fatalf("fixture did not create both current task attempts: %+v", snapshot.Tasks)
			}
			checkReply := func(name string, version int, request map[string]any) {
				t.Helper()
				reply := decodeBody[model.PlanRecord](t, wantStatus(t, name, rig.call(t, http.MethodPut, path, rig.daemon, request), http.StatusOK))
				if reply.ID != id || reply.Version == nil || *reply.Version != version || len(reply.Attempts) != len(want) {
					t.Fatalf("%s returned plan %s at version %v and attempts %+v, want %s at version %d and %+v",
						name, reply.ID, reply.Version, reply.Attempts, id, version, want)
				}
				for _, attempt := range want {
					if !slices.Contains(reply.Attempts, attempt) {
						t.Errorf("%s omitted %+v from %+v", name, attempt, reply.Attempts)
					}
				}
			}
			events := planEventsOf(t, rig.database, rig.issue.Key)
			if len(events) != 1 {
				t.Fatalf("the accepted fixture recorded %d plan events, want 1", len(events))
			}
			checkReply("replay version 2", 2, body)
			if after := planEventsOf(t, rig.database, rig.issue.Key); len(after) != len(events) {
				t.Errorf("exact replay wrote plan events: before=%+v after=%+v", events, after)
			}
			revision := withFields(body, map[string]any{"version": 3})
			checkReply("accept version 3", 3, revision)
			checkReply("replay version 3", 3, revision)
			if after := planEventsOf(t, rig.database, rig.issue.Key); len(after) != 2 {
				t.Errorf("the later version and its replay recorded %d total plan events, want 2", len(after))
			}
		})
	}
}

func TestNativePlanRegistrationKeepsQualifiedNeedsAuthored(t *testing.T) {
	useQualifiedPlanWriter(t)
	rig := newTaskWorkflowRig(t)
	target, alternate := rig.routeTour.issue(t), rig.routeTour.issue(t)
	need := "dispatch://" + target.Key
	doc := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md",
		":::plan_task{#work role=\"implementer\" needs=\""+need+"\" merges=\"false\"}\nUse the original issue's work.\n:::\n")
	id := uuid.NewString()
	path := "/plans/" + id
	register := func(qualified string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPut, path, rig.daemon, map[string]any{
			"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "needs": []string{qualified}, "merges": false}},
		})
	}
	requireRefused(t, register(need), http.StatusBadRequest, "PLAN_INPUT")
	activateQualifiedNeedFixture(t, rig.database)
	requireRefused(t, register("dispatch://"+alternate.Key), http.StatusBadRequest, "PLAN_INPUT")
	if plan, found, err := workflowstore.PlanOfIssue(t.Context(), rig.database.Pool, rig.issue.Key, id); err != nil || found {
		t.Fatalf("the forged qualified reference stored a plan: found=%t plan=%+v err=%v", found, plan, err)
	}
	if events := planEventsOf(t, rig.database, rig.issue.Key); len(events) != 0 {
		t.Fatalf("the refused qualified reference wrote plan events: %+v", events)
	}
	registered := decodeBody[model.PlanRecord](t, wantStatus(t, "bind the exact authored qualified need", register(need), http.StatusOK))
	if len(registered.Tasks) != 1 || len(registered.Tasks[0].QualifiedNeeds) != 1 {
		t.Fatalf("the accepted registration did not bind one qualified need: %+v", registered)
	}
	got := registered.Tasks[0].QualifiedNeeds[0]
	if got.Reference != need || got.Issue != target.Key {
		t.Fatalf("the registered need = %+v, want %s", got, need)
	}
}

func TestKeyedNativePlanReplayUsesCurrentAttemptsAndCustody(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	team, body := prepareNativePlanAttempts(t, rig)
	planID, key := uuid.NewString(), uuid.NewString()
	put := func(t *testing.T, requestBody map[string]any, requestKey string) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.requestFor(t, http.MethodPut, "/plans/"+planID, rig.daemon, requestBody)
		if requestKey != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, requestKey)
		}
		return rig.serve(request)
	}
	first := decodeBody[model.PlanRecord](t, wantStatus(t, "select native work with a request key before launch",
		put(t, body, key), http.StatusOK))
	if first.ID != planID || len(first.Attempts) != 0 {
		t.Fatalf("fixture must first select %s without attempts: %+v", planID, first)
	}
	running, waiting, worker := launchNativePlanAttempts(t, rig, first, team)
	snapshot := readNativePlanWorkflow(t, rig)
	want := nativePlanAttemptSummaries(t, snapshot, planID, running, waiting, worker)
	unkeyed := decodeBody[model.PlanRecord](t, wantStatus(t, "replay without the key under current custody",
		put(t, body, ""), http.StatusOK))
	requireNativePlanAttemptReceipt(t, "unkeyed control", unkeyed, planID, want)

	t.Run("current_attempts", func(t *testing.T) {
		reply := decodeBody[model.PlanRecord](t, wantStatus(t, "replay the original key after launch",
			put(t, body, key), http.StatusOK))
		requireNativePlanAttemptReceipt(t, "keyed replay after launch", reply, planID, want)
	})
	t.Run("body_mismatch", func(t *testing.T) {
		changed := withFields(body, map[string]any{"generation": 2})
		requireRefused(t, put(t, changed, key), http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
	})

	const replacement = "session-architect-replacement"
	wantStatus(t, "replace the architect without releasing the plan attempt",
		rig.call(t, http.MethodPut, "/role-holder-session-set", rig.daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": replacement}},
		}), http.StatusOK)
	after := readNativePlanWorkflow(t, rig)
	if after.PlanCustody == nil || after.PlanCustody.Attempt != body["plan_attempt"] {
		t.Fatalf("fixture must retain the same plan attempt after replacing the architect: %+v", after.PlanCustody)
	}
	wantStatus(t, "the replaced architect is refused without a key", put(t, body, ""), http.StatusForbidden)
	replacementBody := withFields(body, map[string]any{"architect_session": replacement})
	newReceipt := decodeBody[model.PlanRecord](t, wantStatus(t, "the replacement architect can read the same selection",
		put(t, replacementBody, ""), http.StatusOK))
	requireNativePlanAttemptReceipt(t, "current architect control", newReceipt, planID, want)
	t.Run("replaced_architect", func(t *testing.T) {
		requireRefused(t, put(t, body, key), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	})
	if events := planEventsOf(t, rig.database, rig.issue.Key); len(events) != 1 {
		t.Errorf("selection and replay wrote %d plan events, want one", len(events))
	}
}

func TestNativePlanReceiptKeepsAttemptsAcrossPlanIDs(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	team, body := prepareNativePlanAttempts(t, rig)
	ids := []string{uuid.NewString(), uuid.NewString()}
	slices.Sort(ids)
	selectPlan := func(id string) model.PlanRecord {
		t.Helper()
		return decodeBody[model.PlanRecord](t, wantStatus(t, "select native plan "+id,
			rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, body), http.StatusOK))
	}
	first := selectPlan(ids[0])
	running, waiting, worker := launchNativePlanAttempts(t, rig, first, team)
	before := nativePlanAttemptSummaries(t, readNativePlanWorkflow(t, rig), ids[0], running, waiting, worker)

	replacement := selectPlan(ids[1])
	after := nativePlanAttemptSummaries(t, readNativePlanWorkflow(t, rig), ids[1], running, waiting, worker)
	if !slices.Equal(after, before) {
		t.Fatalf("the new plan ID must leave both task slots and attempts current: before=%+v after=%+v", before, after)
	}
	requireNativePlanAttemptReceipt(t, "new plan ID", replacement, ids[1], after)
}

func readNativePlanWorkflow(t *testing.T, rig taskWorkflowRig) issueWorkflowSnapshot {
	t.Helper()
	return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read current plan and task custody",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
}

func prepareNativePlanAttempts(t *testing.T, rig taskWorkflowRig) (string, map[string]any) {
	t.Helper()
	doc := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md",
		":::plan_task{#build role=\"implementer\" merges=\"false\"}\nBuild the change.\n:::\n\n"+
			":::plan_task{#parallel role=\"implementer\" merges=\"false\"}\nPrepare the notes.\n:::\n")
	awaitSettled(t, rig.database, doc.ID)
	team := activateTaskTeam(t, rig)
	snapshot := readNativePlanWorkflow(t, rig)
	if snapshot.Plan != nil || snapshot.PlanCustody == nil || snapshot.PlanCustody.Attempt == "" ||
		snapshot.PlanCustody.TeamRun != team {
		t.Fatalf("fixture needs a current plan holder and no selection: plan=%+v custody=%+v", snapshot.Plan, snapshot.PlanCustody)
	}
	return team, map[string]any{
		"source": "owner", "generation": 1, "plan_group": "owner", "artifact_id": doc.ID, "version": 1,
		"plan_attempt": snapshot.PlanCustody.Attempt, "architect_session": "session-architect",
		"tasks": []map[string]any{
			{"id": "build", "role": "implementer", "needs": []string{}, "merges": false},
			{"id": "parallel", "role": "implementer", "needs": []string{}, "merges": false},
		},
	}
}

func launchNativePlanAttempts(t *testing.T, rig taskWorkflowRig, selected model.PlanRecord, team string) (string, string, tourCaller) {
	t.Helper()
	take := func(task model.PlanTask) string {
		t.Helper()
		if task.BlockID == "" {
			t.Fatalf("fixture task %s did not bind an authored block", task.ID)
		}
		grant := decodeBody[taskTakeResult](t, wantStatus(t, "take "+task.ID,
			rig.call(t, http.MethodPost, "/tasks/"+url.PathEscape(task.BlockID)+"/take", rig.daemon,
				takeTaskBody(team, uuid.NewString(), rig.revision(t, task.ID))), http.StatusOK))
		if grant.Attempt == "" || grant.TeamRun != team {
			t.Fatalf("take %s did not grant a current attempt: %+v", task.ID, grant)
		}
		return grant.Attempt
	}
	if len(selected.Tasks) != 2 || selected.Tasks[0].ID != "build" || selected.Tasks[1].ID != "parallel" {
		t.Fatalf("fixture needs the two submitted authored tasks: %+v", selected.Tasks)
	}
	running := take(selected.Tasks[0])
	worker := rig.worker(t, "session-native-plan-running")
	rig.confirm(t, running, team, worker)
	waiting := take(selected.Tasks[1])
	return running, waiting, worker
}

func nativePlanAttemptSummaries(t *testing.T, snapshot issueWorkflowSnapshot, planID, running, waiting string,
	worker tourCaller,
) []model.PlanAttemptSummary {
	t.Helper()
	if snapshot.Plan == nil || snapshot.Plan.ID != planID || snapshot.TaskWorkflow == nil {
		t.Fatalf("workflow selected %+v, want plan %s and its task slots", snapshot.Plan, planID)
	}
	summaries := []model.PlanAttemptSummary{
		{Task: "build", Attempt: running, State: "running"},
		{Task: "parallel", Attempt: waiting, State: "waiting"},
	}
	for i := range summaries {
		want := &summaries[i]
		slot := taskSlotIn(t, *snapshot.TaskWorkflow, want.Task)
		attempt := taskAttemptIn(t, *snapshot.TaskWorkflow, want.Attempt)
		if slot.Attempt != want.Attempt || slot.Key == "" || slot.Key != attempt.TaskKey || slot.Cancelled ||
			slot.ClosedAt != nil || !attempt.Current || attempt.Report != nil {
			t.Fatalf("workflow must keep attempt %s current on %s: slot=%+v attempt=%+v", want.Attempt, want.Task, slot, attempt)
		}
		want.TaskKey = slot.Key
		launch := attempt.LatestLaunch()
		if i == 0 && (launch == nil || launch.Session != worker.Token || launch.Retired || launch.EndedAt != nil) {
			t.Fatalf("workflow must carry the confirmed launch of %s under %s: %+v", want.Attempt, worker.Token, launch)
		}
		if i == 1 && launch != nil {
			t.Fatalf("workflow must carry granted attempt %s without a confirmed launch: %+v", want.Attempt, launch)
		}
	}
	return summaries
}

func requireNativePlanAttemptReceipt(t *testing.T, name string, receipt model.PlanRecord, planID string, want []model.PlanAttemptSummary) {
	t.Helper()
	if receipt.ID != planID || len(receipt.Attempts) != len(want) {
		t.Fatalf("%s returned plan %s with attempts %+v, want plan %s with current workflow attempts %+v",
			name, receipt.ID, receipt.Attempts, planID, want)
	}
	for _, attempt := range want {
		if !slices.Contains(receipt.Attempts, attempt) {
			t.Errorf("%s omitted current workflow attempt %+v from %+v", name, attempt, receipt.Attempts)
		}
	}
}
