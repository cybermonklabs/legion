package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func init() { addTourSteps("steps", stepsTourSteps) }

// stepsTourSteps are the route tour's steps of an issue's step records, their rating, their
// experiment and their commits: the read of the runs of an issue, the end of a run its start has
// made, as the issue's daemon writes it, the rating of a retro its start has made, the experiment
// and the variant of a run its start has made, and the commits of a run its start has made. A
// run's {id} names a stored record only to a write that cannot make one, so the write's missing
// step is a write that names no identity, the end, the rating, the experiment or the commits, sent
// to an id no record has. It holds the plans too: the plan of a run, whose write makes the plan
// whatever id it names, so its {id} names no missing object, and the read of a project's finished
// issues, one closed with its plan. And it holds the read of an issue's tasks with their needs: a
// plan of two tasks, b needing a, a run of a, and b unrun. Last, an issue's attestations: the
// daemon's write of one, which makes it whatever key it names, so only its {key} names a missing
// object, and the read of an issue's attestations, one written.
func stepsTourSteps() []tourStep {
	issueMissing := tourMissing{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}
	// The positive daemon credential names a project; on a missing issue that scope
	// would refuse the request before the route can report that the issue does not exist.
	daemonWriteIssueMissing := issueMissing
	daemonWriteIssueMissing.As = new(tourPerson("alice"))
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/step-tasks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.writeTwoTasks(t, issue)
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{issueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/steps", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.writeStep(t, issue, uuid.NewString(), tourStepStart())
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{issueMissing},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				run := uuid.NewString()
				tour.writeStep(t, issue, run, tourStepStart())
				return tour.provenStepWriteOf(t, issue, run, tourStepEnd())
			},
			Missing: []tourMissing{daemonWriteIssueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/rating", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				run := uuid.NewString()
				tour.writeStep(t, issue, run, tourRetroStart())
				return stepWriteOf(issue, run, tourRating())
			},
			Missing: []tourMissing{issueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/experiment", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				run := uuid.NewString()
				tour.writeStep(t, issue, run, tourStepStart())
				return tour.provenStepWriteOf(t, issue, run, tourExperiment())
			},
			Missing: []tourMissing{daemonWriteIssueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				run := uuid.NewString()
				tour.writeStep(t, issue, run, tourStepStart())
				return tour.provenStepWriteOf(t, issue, run, tourCommits())
			},
			Missing: []tourMissing{daemonWriteIssueMissing, {Param: "id", Value: uuid.NewString(), Code: apicode.StepNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tour.provenStepWriteOf(t, tour.issue(t), uuid.NewString(), tourDefaultPlan())
			},
			Missing: []tourMissing{daemonWriteIssueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/plans", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.writePlan(t, issue, uuid.NewString(), tourDefaultPlan())
				closeIssue(t, tour.handler, issue.Key)
				return tourRequest{Path: map[string]string{"key": tour.projectOf(t, issue)}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tour.attestationWriteOf(t, tour.issue(t))
			},
			Missing: []tourMissing{daemonWriteIssueMissing},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/attestations", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				route := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"})
				if written := tour.send(t, route, tour.attestationWriteOf(t, issue), ""); written.Code != http.StatusOK {
					t.Fatalf("write an attestation of %s: %d %s", issue.Key, written.Code, written.Body.String())
				}
				return tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}
			},
			Missing: []tourMissing{issueMissing},
		},
	}
}

func (tour *routeTour) attestationWriteOf(t *testing.T, issue tourIssue) tourRequest {
	t.Helper()
	return tourRequest{
		Path: map[string]string{"key": issue.Key, "generation": "1", "task": "default", "attester": "default", "place": "3"},
		Body: map[string]any{
			"actor": map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
			"step":  uuid.NewString(), "entry": 1, "attempt": 0, "source_head": headX, "read_head": headX, "verdict": "pass",
		},
		As: tour.provenDaemon(t, issue),
	}
}

// tourStepStart is the start of the implementing step of an issue's first run, as the daemon writes
// it: the run's identity, which makes its record, and when it started.
func tourStepStart() map[string]any {
	return map[string]any{
		"task": "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation",
		"generation": 1, "started_at": "2026-11-16T10:00:00Z",
	}
}

// tourStepEnd is that run's end as the daemon writes it when its start has landed: how it ended
// and when, and no identity.
func tourStepEnd() map[string]any {
	return map[string]any{"result": "passed", "ended_at": "2026-11-16T10:25:00Z"}
}

// tourRetroStart is the start of the retro of an issue's first run, as the daemon writes it: the
// run's identity, which makes its record, and when it started.
func tourRetroStart() map[string]any {
	return map[string]any{
		"task": "default", "step": 0, "kind": "retro", "role": "implementer", "generation": 1,
		"started_at": "2026-11-16T11:00:00Z",
	}
}

// tourRating is the rating that retro gave the plan, as the daemon writes it when the retro's start
// has landed: the rating and its reason, and no identity.
func tourRating() map[string]any {
	return map[string]any{"rating": 4, "rating_reason": "The plan put the tests before the review."}
}

// tourExperiment is the experiment a draw put an issue in and the variant it drew there, as the
// daemon writes them once the run's start has landed: the pair, and no identity.
func tourExperiment() map[string]any {
	return map[string]any{"experiment": "planning", "variant": "b"}
}

// tourCommits is the commits a run's task's head was at when the run started and when it ended,
// with the check the run fixes, as the daemon writes them once the run's start has landed: the
// three, and no identity.
func tourCommits() map[string]any {
	return map[string]any{"start_commit": headX, "end_commit": headY, "fix_check": "k-ci"}
}

// tourDefaultPlan is the plan of an issue's first run whose owner gave none, in the shape the
// daemon writes it: the source default and the one task default, whose steps are the
// daemon's default steps of a project that names none (config.Project.RunsByDefault), all
// but acceptance:owner.
func tourDefaultPlan() map[string]any {
	return map[string]any{
		"generation": 1, "source": "default",
		"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", "implementer", "tester", "reviewer"}}},
	}
}

// tourTwoTaskPlan is the plan of an issue's first run that its owner gave in document, at version
// 1, in the shape the daemon writes it: task a, an implementer then a reviewer, which needs no
// task, and task b, a tester, which needs a.
func tourTwoTaskPlan(document string) map[string]any {
	return map[string]any{
		"generation": 1, "source": "owner", "artifact_id": document, "version": 1,
		"tasks": []map[string]any{
			{"id": "a", "steps": []string{"implementer", "reviewer"}, "needs": []string{}},
			{"id": "b", "steps": []string{"tester"}, "needs": []string{"a"}},
		},
	}
}

// tourTaskStart is the start of step place of task in an issue's first run, an implementer's, as
// the daemon writes it (tourStepStart).
func tourTaskStart(task string, place int) map[string]any {
	start := tourStepStart()
	start["task"], start["step"] = task, place
	return start
}

// writeTwoTasks writes tourTwoTaskPlan as the plan of issue's first run, its document the issue's
// spec, and the start of task a's implementer, and answers that run's id: task b, which needs a,
// runs nothing.
func (tour *routeTour) writeTwoTasks(t *testing.T, issue tourIssue) string {
	t.Helper()
	tour.writePlan(t, issue, uuid.NewString(), tourTwoTaskPlan(issue.Document))
	run := uuid.NewString()
	tour.writeStep(t, issue, run, tourTaskStart("a", 1))
	return run
}

// stepWriteOf is the write of body as run of issue, as its project's Legion daemon sends it: the
// shared token, naming the daemon's session in actor.
func stepWriteOf(issue tourIssue, run string, body map[string]any) tourRequest {
	body["actor"] = map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)}
	return tourRequest{
		Path: map[string]string{"key": issue.Key, "id": run},
		Body: body,
		As:   tourBearer("agent-token"),
	}
}

func (tour *routeTour) provenStepWriteOf(t *testing.T, issue tourIssue, run string, body map[string]any) tourRequest {
	t.Helper()
	request := stepWriteOf(issue, run, body)
	request.As = tour.provenDaemon(t, issue)
	return request
}

func (tour *routeTour) provenDaemon(t *testing.T, issue tourIssue) tourCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "tour-daemon-" + uuid.NewString()
	tour.brokerSays(token, liveDaemonTokenOf(caller.jkt, tour.projectOf(t, issue)))
	return tourCaller{Token: token, Broker: caller}
}

// writeStep writes body as run of issue through the /api/v2 route, answering the record it
// answered.
func (tour *routeTour) writeStep(t *testing.T, issue tourIssue, run string, body map[string]any) model.StepRecord {
	t.Helper()
	written := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}"}),
		tour.provenStepWriteOf(t, issue, run, body), "")
	if written.Code != http.StatusOK {
		t.Fatalf("write step %s of %s: %d %s", run, issue.Key, written.Code, written.Body.String())
	}
	return decodeBody[model.StepRecord](t, written)
}

// writePlan writes body as plan of issue through the /api/v2 route, answering the plan it
// answered.
func (tour *routeTour) writePlan(t *testing.T, issue tourIssue, plan string, body map[string]any) model.PlanRecord {
	t.Helper()
	written := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}"}),
		tour.provenStepWriteOf(t, issue, plan, body), "")
	if written.Code != http.StatusOK {
		t.Fatalf("write plan %s of %s: %d %s", plan, issue.Key, written.Code, written.Body.String())
	}
	return decodeBody[model.PlanRecord](t, written)
}

// refusalWithoutExperiment leaves the experiment and the variant out of an experiment write's
// body, which then names neither.
func refusalWithoutExperiment(_ *testing.T, _ *routeTour, request tourRequest) tourRequest {
	body := maps.Clone(request.Body.(map[string]any))
	delete(body, "experiment")
	delete(body, "variant")
	request.Body = body
	return request
}

// refusalStepOfAnotherIssue names in {id} a run that another issue's daemon recorded on that
// issue, made in a project of its own (tour.issue), so the write's issue holds no record of that
// id and the store holds it as the other's.
func refusalStepOfAnotherIssue(t *testing.T, tour *routeTour, request tourRequest) tourRequest {
	t.Helper()
	run := uuid.NewString()
	tour.writeStep(t, tour.issue(t), run, tourStepStart())
	request.Path = maps.Clone(request.Path)
	request.Path["id"] = run
	return request
}

// answeredWhileTheRowIsHeld serves the equal write sending, which name names, on a backend of its
// own (oneConnectionHandler) while another transaction holds the workflow row of kind and id, and
// answers the write's answer. An equal write takes no lock of that row, so its backend queued
// behind the hold is a write that took it: the test then fails at once, where the shared wait
// would fail only at its bound. It watches that one backend, since another session queued on the
// same row would say nothing of this write. The hold ends before it returns.
func (tour *routeTour) answeredWhileTheRowIsHeld(t *testing.T, kind, id string, sending *http.Request, name string) *httptest.ResponseRecorder {
	t.Helper()
	handler, pid := oneConnectionHandler(t, tour.served.deps)
	holding, err := tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the %s row %s: %v", kind, id, err)
	}
	defer func() {
		if err := holding.Rollback(t.Context()); err != nil {
			t.Errorf("release the %s row %s: %v", kind, id, err)
		}
	}()
	if _, err := holding.Exec(t.Context(), `select id from workflow_nodes where kind = $1 and id = $2 for update`, kind, id); err != nil {
		t.Fatalf("lock the %s row %s: %v", kind, id, err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, sending)
		answered <- response
	}()
	response, early := storetest.WaitForQueuedBehind(t, holding, pid, answered)
	if !early {
		t.Fatalf("%s waited on the lock of the record's row: it wrote, where an equal write writes nothing", name)
	}
	return response
}

// TestV2StepWriteOfWhatTheRecordHoldsWritesNothing: a write of a run every field of which the
// record already holds as sent is the no-op PUT of decision 8. It answers the record as it stands
// and makes no write: it answers while another transaction holds the run's row, which a write's
// lock would wait on. An end the record does not hold yet is a change, and is stored. Sent again
// beside that end once the record holds it, answers that break a rule of a step record's answers
// (a model with 0 calls) are refused 400 STEP_INPUT, and a set model, then answers, that the record
// does not hold yet are each a change, and stored. The list reads the run as the writes answered
// it.
func TestV2StepWriteOfWhatTheRecordHoldsWritesNothing(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	route := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}"})
	issue := tour.issue(t)
	run := uuid.NewString()
	started := tour.writeStep(t, issue, run, tourStepStart())

	again := tour.request(t, route, tour.provenStepWriteOf(t, issue, run, tourStepStart()), "")
	response := tour.answeredWhileTheRowIsHeld(t, workflowstore.KindStep, run, again, "the start again")
	if response.Code != http.StatusOK {
		t.Fatalf("the start again: %d %s, want 200 with the record", response.Code, response.Body.String())
	}
	if answer := decodeBody[model.StepRecord](t, response); answer.ID != started.ID || answer.Result != "" ||
		answer.StartedAt == nil || !answer.StartedAt.Equal(*started.StartedAt) {
		t.Fatalf("the start again answered %+v, want the record as it was started, %+v", answer, started)
	}

	ended := tour.writeStep(t, issue, run, tourStepEnd())
	if ended.Result != "passed" || ended.EndedAt == nil || ended.Role != "implementer" {
		t.Fatalf("the end answered %+v, want the started record ended passed", ended)
	}

	broken := tour.send(t, route, tour.provenStepWriteOf(t, issue, run, withFields(tourStepEnd(), map[string]any{
		"answers": []map[string]any{modelCalls(modelA, 0)},
	})), "")
	if code, text := refusalOf(t, broken); broken.Code != apicode.StepInput.Status() || code != apicode.StepInput.Name() {
		t.Errorf("the end again with an answer of 0 calls answered %d %s %q, want %d %s",
			broken.Code, code, text, apicode.StepInput.Status(), apicode.StepInput.Name())
	}
	set := tour.writeStep(t, issue, run, withFields(tourStepEnd(), map[string]any{"set_model": modelA}))
	if set.SetModel != modelA || set.Answers != nil {
		t.Errorf("the end again with set_model %s answered set_model %q and answers %v, want set_model %s and answers null",
			modelA, set.SetModel, set.Answers, modelA)
	}
	answers := []model.StepAnswer{{Model: modelA, Calls: 41}, {Model: modelB, Calls: 3}}
	counted := tour.writeStep(t, issue, run, withFields(tourStepEnd(), map[string]any{
		"answers": []map[string]any{modelCalls(modelA, 41), modelCalls(modelB, 3)},
	}))
	if counted.SetModel != modelA || !reflect.DeepEqual(counted.Answers, answers) {
		t.Errorf("the end again with answers answered set_model %q and answers %v, want set_model %s and answers %v",
			counted.SetModel, counted.Answers, modelA, answers)
	}
	listed := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodGet, Pattern: "/issues/{key}/steps"}),
		tourRequest{Path: map[string]string{"key": issue.Key}, As: tourPerson("alice")}, "")
	if read := decodeBody[page[model.StepRecord]](t, listed); listed.Code != http.StatusOK || read.Total != 1 ||
		len(read.Items) != 1 || read.Items[0].ID != run || read.Items[0].Result != "passed" ||
		read.Items[0].SetModel != modelA || !reflect.DeepEqual(read.Items[0].Answers, answers) {
		t.Fatalf("the list answered %d %s, want the one run, ended passed, on set model %s with answers %v",
			listed.Code, listed.Body.String(), modelA, answers)
	}
}

// TestV2PlanAndRatingWritesOfWhatTheyHoldWriteNothing: a write of a plan, or of a retro's rating,
// every member of which the record already holds as sent is the no-op PUT of decision 8, as a
// step's write is (TestV2StepWriteOfWhatTheRecordHoldsWritesNothing): it answers the record as it
// stands while another transaction holds the record's row, which a write's lock would wait on. A
// rating the record does not hold yet is a change, and is stored; and the read of the project's
// finished issues lists the closed issue, one page, with that plan and that rating.
func TestV2PlanAndRatingWritesOfWhatTheyHoldWriteNothing(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	rating := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/rating"})
	issue := tour.issue(t)
	plan, retro := uuid.NewString(), uuid.NewString()
	written := tour.writePlan(t, issue, plan, tourDefaultPlan())
	tour.writeStep(t, issue, retro, tourRetroStart())
	rated := tour.send(t, rating, stepWriteOf(issue, retro, tourRating()), "")
	if record := decodeBody[model.StepRecord](t, rated); rated.Code != http.StatusOK || record.Rating == nil || *record.Rating != 4 {
		t.Fatalf("the rating answered %d %s, want 200 with the record rated 4", rated.Code, rated.Body.String())
	}

	for _, again := range []struct {
		name, kind, id string
		route          apiRoute
		body           map[string]any
		// stands answers whether the write's answer is the record as it stands.
		stands func(t *testing.T, answer *httptest.ResponseRecorder) bool
	}{
		{"the plan again", workflowstore.KindPlan, plan, tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/plans/{id}"}), tourDefaultPlan(),
			func(t *testing.T, answer *httptest.ResponseRecorder) bool {
				return decodeBody[model.PlanRecord](t, answer).ID == written.ID
			}},
		{"the rating again", workflowstore.KindStep, retro, rating, tourRating(),
			func(t *testing.T, answer *httptest.ResponseRecorder) bool {
				record := decodeBody[model.StepRecord](t, answer)
				return record.ID == retro && record.Rating != nil && *record.Rating == 4 &&
					record.RatingReason != nil && *record.RatingReason == tourRating()["rating_reason"]
			}},
	} {
		t.Run(again.name, func(t *testing.T) {
			request := stepWriteOf(issue, again.id, again.body)
			if again.kind == workflowstore.KindPlan {
				request.As = tour.provenDaemon(t, issue)
			}
			sending := tour.request(t, again.route, request, "")
			response := tour.answeredWhileTheRowIsHeld(t, again.kind, again.id, sending, again.name)
			if response.Code != http.StatusOK || !again.stands(t, response) {
				t.Fatalf("%s: %d %s, want 200 with the record as it stands", again.name, response.Code, response.Body.String())
			}
		})
	}

	closeIssue(t, tour.handler, issue.Key)
	listed := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodGet, Pattern: "/projects/{key}/plans"}),
		tourRequest{Path: map[string]string{"key": tour.projectOf(t, issue)}, As: tourPerson("alice")}, "")
	read := decodeBody[page[model.FinishedIssue]](t, listed)
	if listed.Code != http.StatusOK || read.Total != 1 || len(read.Items) != 1 {
		t.Fatalf("the list answered %d %s, want the one finished issue", listed.Code, listed.Body.String())
	}
	if finished := read.Items[0]; finished.Issue != issue.Key || finished.Plan == nil || finished.Plan.ID != written.ID ||
		len(finished.Ratings) != 1 || finished.Ratings[0].Rating != 4 || finished.Ratings[0].StepID != retro {
		t.Fatalf("the list answered %s, want %s with plan %s and the retro's one rating, 4", listed.Body.String(), issue.Key, written.ID)
	}
}

// TestV2StepTasksMatchV1AndPage: GET /api/v2/issues/{key}/step-tasks pages, one task an item, the
// tasks GET /api/v1/issues/{key}/steps answers, each as /api/v1 answers it: task a of the plan with
// needs [], its planned steps and its run; task b of the plan, which needs a and ran no step, with
// needs ["a"], its tester planned and not started, and runs []; and task unplanned, which the plan
// does not name, with null needs, no planned and its run. limit=1&offset=1 answers b alone, of a
// total of 3, and an issue with no plan and no run reads []. /api/v1's answer links the /api/v2
// read (R3.1). The faults are a read that leaves out a task's needs or its planned steps, which
// answers a and b otherwise than /api/v1 does, and a /api/v1 answer that links GET
// /api/v2/issues/{key}/steps, whose items are runs.
func TestV2StepTasksMatchV1AndPage(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	route := tour.stepRoute(t, tourStep{Method: http.MethodGet, Pattern: "/issues/{key}/step-tasks"})
	issue := tour.issue(t)
	implementing := tour.writeTwoTasks(t, issue)
	unplanned := uuid.NewString()
	tour.writeStep(t, issue, unplanned, tourTaskStart("unplanned", 1))
	of := func(key string, query url.Values) tourRequest {
		return tourRequest{Path: map[string]string{"key": key}, Query: query, As: tourPerson("alice")}
	}

	v1 := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/steps", nil, "alice")
	if v1.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues/%s/steps answered %d %s, want 200", issue.Key, v1.Code, v1.Body.String())
	}
	if link, want := v1.Header().Get("Link"), successorLinkOf("/api/v2/issues/"+issue.Key+"/step-tasks"); link != want {
		t.Errorf("GET /api/v1/issues/%s/steps links %q, want %q", issue.Key, link, want)
	}
	v1Tasks := decodeBody[struct {
		Tasks []any `json:"tasks"`
	}](t, v1).Tasks

	listed := tour.send(t, route, of(issue.Key, nil), "")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks answered %d %s, want 200", issue.Key, listed.Code, listed.Body.String())
	}
	want := []stepsTask{
		{Task: "a", Needs: &[]string{}, Planned: []string{"1 implementer running", "2 reviewer not started"}, Runs: []string{implementing}},
		{Task: "b", Needs: &[]string{"a"}, Planned: notStarted("tester")},
		{Task: "unplanned", Runs: []string{unplanned}},
	}
	if got := stepsTasks(model.IssueSteps{Tasks: decodeBody[page[model.StepTask]](t, listed).Items}); !reflect.DeepEqual(got, want) {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks lists\n%+v\nwant\n%+v", issue.Key, got, want)
	}
	if read := decodeBody[page[any]](t, listed); read.Total != len(want) || !reflect.DeepEqual(read.Items, v1Tasks) {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks answered %s, want a total of %d and the tasks GET /api/v1/issues/%s/steps answers, %s",
			issue.Key, listed.Body.String(), len(want), issue.Key, v1.Body.String())
	}

	paged := tour.send(t, route, of(issue.Key, url.Values{"limit": {"1"}, "offset": {"1"}}), "")
	if read := decodeBody[page[any]](t, paged); paged.Code != http.StatusOK || read.Total != len(want) || read.Limit != 1 ||
		read.Offset != 1 || len(read.Items) != 1 || !reflect.DeepEqual(read.Items[0], v1Tasks[1]) {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks?limit=1&offset=1 answered %d %s, want task b alone, of a total of %d",
			issue.Key, paged.Code, paged.Body.String(), len(want))
	}

	none := tour.issue(t)
	empty := tour.send(t, route, of(none.Key, nil), "")
	if read := decodeBody[page[any]](t, empty); empty.Code != http.StatusOK || read.Total != 0 || read.Items == nil || len(read.Items) != 0 {
		t.Fatalf("GET /api/v2/issues/%s/step-tasks, an issue with no plan and no run, answered %d %s, want 200 and items []",
			none.Key, empty.Code, empty.Body.String())
	}
}
