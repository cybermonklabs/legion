//go:build testhooks

package workflow_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const reviewedTask = "work"

type attestationRoute struct {
	name, version, reviewer string
	named                   bool
}

var publicationRoutes = []attestationRoute{
	{name: "the v1 positional route", version: "v1", reviewer: "review-v1-positional"},
	{name: "the v2 positional route", version: "v2", reviewer: "review-v2-positional"},
	{name: "the v2 named route", version: "v2", reviewer: "review-v2-named", named: true},
}

type outsideReview struct {
	source           testserver.TaskSettlementFixture
	router           http.Handler
	issueProject     string
	reviewProject    string
	unrelatedProject string
	reviewDaemon     testserver.TourCaller
	unrelatedDaemon  testserver.TourCaller
	producedHead     string
	assignedRepo     string
	assignedPull     int
	producer         string
	teamRun          string
	teamIssue        string
	reviews          []signedReview
}

type signedReview struct {
	route     attestationRoute
	binding   string
	reviewer  string
	workerKey string
	signed    report.Receipt
	attempt   workflowstore.TaskAttempt
}

type refusedTrial struct {
	name   string
	caller testserver.TourCaller
	actor  map[string]any
}

type attestationRows []string

func newOutsideReview(t *testing.T) *outsideReview {
	t.Helper()
	tasks := []map[string]any{{"id": reviewedTask, "role": "implementer", "merges": false}}
	for _, route := range publicationRoutes {
		tasks = append(tasks, map[string]any{"id": route.reviewer, "role": "reviewer", "attests": []string{reviewedTask}})
	}
	source := testserver.NewTaskSettlementFixture(t, tasks...)
	review := &outsideReview{source: source, router: productionRouterOver(t, source.RouteTour),
		producedHead: apitest.TaskWorkflowHead, assignedRepo: apitest.SettlementRepo, assignedPull: apitest.SettlementPull}
	review.issueProject = review.readIssue(t).Project

	review.producer = source.Take(t, reviewedTask, source.Team)
	producer := source.Worker(t, "session-producer")
	source.ReportFor(t, review.producer, source.ConfirmAt(t, review.producer, producer, review.producedHead), producer,
		report.Facts{Summary: "Produced the work under review", Commit: review.producedHead, Body: "{}"})

	taker, team := testserver.ActiveTaskTeam(t, source.RouteTour)
	review.teamRun, review.teamIssue = team, taker.Issue.Key
	review.reviewProject = apitest.ReadIssue(t, review.router, taker.Issue.Key, "alice").Project
	review.reviewDaemon = taker.Daemon
	review.unrelatedProject = source.Project(t)
	review.unrelatedDaemon = testserver.OutageByItsDaemon(t, source.RouteTour, review.unrelatedProject, nil).As
	if review.reviewProject == review.issueProject || review.unrelatedProject == review.issueProject || review.unrelatedProject == review.reviewProject {
		t.Fatalf("the issue's project %s, the reviewing team's project %s and the unrelated project %s must differ",
			review.issueProject, review.reviewProject, review.unrelatedProject)
	}

	for _, route := range publicationRoutes {
		attempt := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "the reviewing project's team takes "+route.reviewer,
			source.Call(t, http.MethodPost, "/tasks/"+route.reviewer+"/take", taker.Daemon,
				apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, route.reviewer), review.assignedRepo, "reviewer")), http.StatusOK)).Attempt
		reviewer := taker.Worker(t, "session-"+route.reviewer)
		binding := uuid.NewString()
		apitest.WantStatus(t, "the reviewing project's daemon binds "+route.reviewer+" to its assigned pull request",
			source.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon, report.Binding{
				TeamRun: team, Session: reviewer.Token, BindingID: binding, AgentKey: reviewer.Token, WorkerKey: &reviewer.Broker.Jkt,
				ReadinessRevision: source.LaunchRevision(t, attempt),
				Repository:        review.assignedRepo, PullRequest: review.assignedPull, Revision: review.producedHead,
			}), http.StatusOK)
		signed := source.ReportFor(t, attempt, binding, reviewer, report.Facts{Summary: "Reviewed the work for " + route.name,
			Verdict: workflowstore.VerdictPass, Commit: review.producedHead, Body: "{}",
			PullRequest: &report.ResultPullRequest{Repository: review.assignedRepo, Number: review.assignedPull}})
		review.reviews = append(review.reviews, signedReview{route: route, binding: binding, reviewer: reviewer.Token,
			workerKey: reviewer.Broker.Jkt, signed: signed, attempt: workflowstore.TaskAttempt{ID: attempt}})
	}
	workflow := source.Workflow(t)
	if !workflow.Open {
		t.Fatalf("the issue's workflow closed before any attestation: %+v", workflow)
	}
	for index := range review.reviews {
		review.reviews[index].attempt = apitest.TaskAttemptIn(t, workflow, review.reviews[index].attempt.ID)
	}
	return review
}

func productionRouterOver(t *testing.T, tour *testserver.RouteTour) http.Handler {
	t.Helper()
	deps := *api.ServerDepsForTest(tour.Served)
	served, err := routes.BuildAppContext(routes.AppContextOptions{
		SigningKey: apitest.TestSigningKey,
		People:     peoplestore.NewPgPeopleStore(tour.Database.Pool, apitest.TestSigningKey, nil),
		Identity:   deps.Identity,
		Store:      tour.Database,
		Docs:       deps.Docs,
		ServerURL:  apitest.TestServerURL,
		Lifetime:   t.Context(),
		TestHooks:  deps.TestHooks,
	})
	if err != nil {
		t.Fatalf("build the production router's context: %v", err)
	}
	handler, background := routes.New(served, func(mux api.RouteMux, lifetime context.Context, _ core.Deps) api.Background {
		return app.MountAPI(mux, lifetime, deps)
	}, roles.All)
	testcleanup.Add(t, background.Wait)
	return handler
}

func (review *outsideReview) issueKey() string { return review.source.Issue.Key }

func (review *outsideReview) issueDaemonSession() string {
	return "legion-daemon:" + review.issueProject
}

func (review *outsideReview) issueDaemonActor() map[string]any {
	return map[string]any{"kind": "session", "id": review.issueDaemonSession()}
}

func (review *outsideReview) send(t *testing.T, method, path string, caller testserver.TourCaller, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: method, Pattern: path}})
	response := httptest.NewRecorder()
	review.router.ServeHTTP(response, review.source.Request(t, route, testserver.TourRequest{As: caller, Body: body}, key))
	return response
}

func (review *outsideReview) readIssue(t *testing.T) model.Issue {
	t.Helper()
	return apitest.ReadIssue(t, review.router, review.issueKey(), "alice")
}

func (review *outsideReview) listed(t *testing.T) []model.AttestationRecord {
	t.Helper()
	response := review.send(t, http.MethodGet, "/api/v2/issues/"+review.issueKey()+"/attestations", testserver.TourPerson("alice"), nil, "")
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue's attestations: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[model.IssueAttestations](t, response)
	if read.Issue != review.issueKey() {
		t.Fatalf("the attestation read names issue %s, want %s", read.Issue, review.issueKey())
	}
	return read.Attestations
}

var attestationKinds = []string{workflowstore.KindAttestation, workflowstore.KindPullRequestAttestation, workflowstore.KindAttestationRun}

func (review *outsideReview) rows(t *testing.T) attestationRows {
	t.Helper()
	query, err := review.source.Database.Pool.Query(t.Context(), `
		select 'node ' || n.kind || ' ' || n.id || ' ' || n.attributes::text || ' ' || n.made_by::text || ' ' || n.made_at::text
		from workflow_nodes n where n.kind = any($1)
		union all
		select 'tuple ' || t.seq || ' ' || t.from_kind || ' ' || t.from_id || ' ' || t.kind || ' ' || t.to_kind || ' ' || t.to_id || ' ' || t.who::text
		from workflow_tuples t where t.from_kind = any($1) or t.to_kind = any($1)
		order by 1`, attestationKinds)
	if err != nil {
		t.Fatalf("read the database's attestation rows: %v", err)
	}
	defer query.Close()
	var rows attestationRows
	for query.Next() {
		var row string
		if err := query.Scan(&row); err != nil {
			t.Fatalf("read the database's attestation rows: %v", err)
		}
		rows = append(rows, row)
	}
	if err := query.Err(); err != nil {
		t.Fatalf("read the database's attestation rows: %v", err)
	}
	return rows
}

type storedScope struct {
	kind  string
	issue string
	repo  *string
	pull  *int64
}

func (review *outsideReview) storedAt(t *testing.T, signed signedReview, attempt int64) []storedScope {
	t.Helper()
	query, err := review.source.Database.Pool.Query(t.Context(), `
		select n.kind, coalesce(n.attributes->>$4, ''), n.attributes->>$5, (n.attributes->>$6)::bigint
		from workflow_nodes n
		where n.kind = any($1) and n.attributes->>$2 = $3 and (n.attributes->>$7)::bigint = $8
		order by n.kind, n.id`,
		attestationKinds, workflowstore.AttributeAttester, signed.route.reviewer, workflowstore.AttributeIssue,
		workflowstore.AttributeRepo, workflowstore.AttributePullRequest, workflowstore.AttributeAttempt, attempt)
	if err != nil {
		t.Fatalf("read the stored attestations by %s at attempt %d: %v", signed.route.reviewer, attempt, err)
	}
	defer query.Close()
	var stored []storedScope
	for query.Next() {
		var scope storedScope
		if err := query.Scan(&scope.kind, &scope.issue, &scope.repo, &scope.pull); err != nil {
			t.Fatalf("read the stored attestations by %s at attempt %d: %v", signed.route.reviewer, attempt, err)
		}
		stored = append(stored, scope)
	}
	if err := query.Err(); err != nil {
		t.Fatalf("read the stored attestations by %s at attempt %d: %v", signed.route.reviewer, attempt, err)
	}
	return stored
}

func (review *outsideReview) runsOf(t *testing.T, signed signedReview, attempt int64) int {
	t.Helper()
	runs := 0
	for _, scope := range review.storedAt(t, signed, attempt) {
		if scope.kind == workflowstore.KindAttestationRun {
			runs++
		}
	}
	return runs
}

func (review *outsideReview) requireStoredScope(t *testing.T, what string, signed signedReview, attempt int64) {
	t.Helper()
	fact := workflowstore.KindAttestation
	if signed.route.named {
		fact = workflowstore.KindPullRequestAttestation
	}
	stored := review.storedAt(t, signed, attempt)
	kinds := make([]string, len(stored))
	for index, scope := range stored {
		kinds[index] = scope.kind
	}
	if want := []string{workflowstore.KindAttestationRun, fact}; !sameKinds(kinds, want) {
		t.Errorf("%s: the database holds %v by %s at attempt %d, want one %s and one %s", what, kinds, signed.route.reviewer, attempt, fact, workflowstore.KindAttestationRun)
	}
	for _, scope := range stored {
		if scope.issue != review.issueKey() {
			t.Errorf("%s: the stored %s by %s names issue %q, want %s", what, scope.kind, signed.route.reviewer, scope.issue, review.issueKey())
		}
		switch {
		case !signed.route.named && (scope.repo != nil || scope.pull != nil):
			t.Errorf("%s: the stored positional %s holds repository %s and pull request %s, want neither", what, scope.kind, describe(scope.repo), describe(scope.pull))
		case signed.route.named && (scope.repo == nil || *scope.repo != review.assignedRepo || scope.pull == nil || *scope.pull != int64(review.assignedPull)):
			t.Errorf("%s: the stored named %s holds repository %s and pull request %s, want %s and %d", what, scope.kind, describe(scope.repo), describe(scope.pull), review.assignedRepo, review.assignedPull)
		}
	}
}

func sameKinds(held, want []string) bool {
	held, want = slices.Clone(held), slices.Clone(want)
	slices.Sort(held)
	slices.Sort(want)
	return slices.Equal(held, want)
}

func (signed signedReview) step(t *testing.T) report.StepRecord {
	t.Helper()
	step := signed.attempt.Step
	if step == nil {
		t.Fatalf("the review's attempt %s has no recorded step: %+v", signed.attempt.ID, signed.attempt)
	}
	return *step
}

func (signed signedReview) attestationAttempt(t *testing.T) int64 {
	t.Helper()
	return int64(signed.step(t).Attempt)
}

func (review *outsideReview) path(t *testing.T, signed signedReview, version string, named bool) string {
	t.Helper()
	step := signed.step(t)
	target := fmt.Sprintf("/attestations/%d/%s/%s/%d", step.Generation, reviewedTask, signed.route.reviewer, step.Step)
	if named {
		owner, repo, _ := strings.Cut(review.assignedRepo, "/")
		target = fmt.Sprintf("/pull-request-attestations/%d/%s/%s/%d/%s/%s/%d", step.Generation, reviewedTask, signed.route.reviewer, step.Step,
			owner, repo, review.assignedPull)
	}
	return "/api/" + version + "/issues/" + review.issueKey() + target
}

func (review *outsideReview) body(t *testing.T, signed signedReview, actor map[string]any) map[string]any {
	t.Helper()
	return map[string]any{
		"actor": actor, "step": signed.step(t).ID, "entry": signed.attempt.CheckSerial, "attempt": signed.attestationAttempt(t),
		"source_head": review.producedHead, "read_head": signed.signed.Commit, "verdict": signed.signed.Verdict,
		"report": signed.signed.HandoffID,
	}
}

func (review *outsideReview) requireTheSignedReviewsStand(t *testing.T) {
	t.Helper()
	seen := map[string]string{}
	for _, signed := range review.reviews {
		attempt := signed.attempt
		if signed.signed.Issue != review.issueKey() || signed.signed.Run != attempt.ID || signed.signed.Launch != 1 || signed.signed.Session != signed.reviewer ||
			signed.signed.Verdict != workflowstore.VerdictPass || signed.signed.Commit != review.producedHead {
			t.Fatalf("the signed report %+v of %s is not a pass on %s by session %s for attempt %s of issue %s",
				signed.signed, signed.route.reviewer, review.producedHead, signed.reviewer, attempt.ID, review.issueKey())
		}
		if signed.signed.HandoffID == "" {
			t.Fatalf("the signed report %s of %s names no handoff, want the handoff an attestation references", signed.signed.ID, signed.route.reviewer)
		}
		for _, id := range []string{signed.signed.ID, signed.signed.HandoffID} {
			if other, taken := seen[id]; taken {
				t.Fatalf("the reviews %s and %s share the report or handoff %s, want distinct ones for each", other, signed.route.reviewer, id)
			}
			seen[id] = signed.route.reviewer
		}
		if pull := signed.signed.PullRequest; pull == nil || pull.Repository != review.assignedRepo || pull.Number != review.assignedPull {
			t.Fatalf("the signed report %s of %s names pull request %+v, want the assigned %s#%d", signed.signed.ID, signed.route.reviewer, pull, review.assignedRepo, review.assignedPull)
		}
		stored := attempt.Report
		if attempt.Task != signed.route.reviewer || stored == nil || stored.ID != signed.signed.ID || stored.HandoffID != signed.signed.HandoffID ||
			!attempt.Current || attempt.Decision != report.TaskPass {
			t.Fatalf("the authoritative attempt of %s does not hold its signed report %s with handoff %s as its current pass: %+v",
				signed.route.reviewer, signed.signed.ID, signed.signed.HandoffID, attempt)
		}
		if attempt.TeamProject != review.reviewProject || attempt.TeamRun != review.teamRun || attempt.TeamIssue != review.teamIssue {
			t.Fatalf("%s is held by project %q, team run %q and team issue %q, want the taking team's %s, %s and %s",
				signed.route.reviewer, attempt.TeamProject, attempt.TeamRun, attempt.TeamIssue, review.reviewProject, review.teamRun, review.teamIssue)
		}
		if !slices.Contains(attempt.Inputs, report.AttemptInput{Attempt: review.producer, Attests: true}) {
			t.Fatalf("%s does not attest the producer's attempt %s: inputs %+v", signed.route.reviewer, review.producer, attempt.Inputs)
		}
		if len(attempt.Launches) != 1 || attempt.Launches[0].Number != 1 || attempt.Launches[0].Session != signed.reviewer {
			t.Fatalf("the authoritative attempt of %s does not hold the one launch bound for session %s: %+v",
				signed.route.reviewer, signed.reviewer, attempt.Launches)
		}
		launch, err := workflowstore.ReadRunLaunch(t.Context(), review.source.Database.Pool, review.issueKey(), attempt.ID, 1)
		if err != nil {
			t.Fatalf("read the stored launch of %s: %v", signed.route.reviewer, err)
		}
		if launch.BindingID != signed.binding || launch.Session != signed.reviewer || launch.WorkerKey == nil || *launch.WorkerKey != signed.workerKey {
			t.Fatalf("the stored launch of %s holds binding %s, session %s and worker key %s, want %s, %s and the reporting worker's key %s",
				signed.route.reviewer, launch.BindingID, launch.Session, describe(launch.WorkerKey), signed.binding, signed.reviewer, signed.workerKey)
		}
		step := signed.step(t)
		if step.ID != attempt.ID || step.Issue != review.issueKey() || step.Task != signed.route.reviewer || step.Generation < 1 || step.Step < 1 ||
			step.Report == nil || *step.Report != signed.signed.HandoffID {
			t.Fatalf("the recorded step %+v of %s does not name attempt %s of issue %s at a generation and place with the handoff %s",
				step, signed.route.reviewer, attempt.ID, review.issueKey(), signed.signed.HandoffID)
		}
	}
}

func (review *outsideReview) requireTheIssueStaysInItsProject(t *testing.T, when string) {
	t.Helper()
	if project := review.readIssue(t).Project; project != review.issueProject {
		t.Fatalf("%s: the issue is in project %s, want its original project %s", when, project, review.issueProject)
	}
}

func (review *outsideReview) referencedReport(t *testing.T, what, reference string) report.TaskAttempt {
	t.Helper()
	var held []report.TaskAttempt
	for _, attempt := range review.source.Workflow(t).Attempts {
		if attempt.Report != nil && attempt.Report.HandoffID == reference {
			held = append(held, attempt)
		}
	}
	if len(held) != 1 {
		t.Fatalf("%s: %d stored reports of the issue have the saved handoff reference %s, want exactly one", what, len(held), reference)
	}
	if step := held[0].Step; step == nil || step.Report == nil || *step.Report != reference {
		t.Fatalf("%s: the recorded step of attempt %s does not name the saved handoff reference %s: %+v", what, held[0].ID, reference, step)
	}
	return held[0]
}

func (review *outsideReview) requireRecord(t *testing.T, what string, record model.AttestationRecord, signed signedReview) {
	t.Helper()
	step := signed.step(t)
	if record.Issue != review.issueKey() {
		t.Errorf("%s: the saved record names issue %s, want %s", what, record.Issue, review.issueKey())
	}
	if record.Writer.Kind != "session" || record.Writer.ID != review.issueDaemonSession() {
		t.Errorf("%s: the saved writer is %s %s, want the issue daemon %s", what, record.Writer.Kind, record.Writer.ID, review.issueDaemonSession())
	}
	if record.Generation != step.Generation || record.Task != reviewedTask || record.Attester != signed.route.reviewer {
		t.Errorf("%s: the saved record attests task %s by %s in generation %d, want %s by %s in generation %d",
			what, record.Task, record.Attester, record.Generation, reviewedTask, signed.route.reviewer, step.Generation)
	}
	if record.Place != step.Step || record.Step != step.ID || record.Entry != signed.attempt.CheckSerial {
		t.Errorf("%s: the saved record is step %s at place %d, entry %d, want the review's recorded step %s at place %d, entry %d",
			what, record.Step, record.Place, record.Entry, step.ID, step.Step, signed.attempt.CheckSerial)
	}
	if record.Attempt != signed.attestationAttempt(t) {
		t.Errorf("%s: the saved attempt is %d, want the review's attempt %d", what, record.Attempt, signed.attestationAttempt(t))
	}
	if record.SourceHead != review.producedHead {
		t.Errorf("%s: the saved source head is %s, want the produced head %s", what, record.SourceHead, review.producedHead)
	}
	switch {
	case record.Report == nil:
		t.Errorf("%s: the saved record has no report reference, want the signed review report's handoff %s", what, signed.signed.HandoffID)
		return
	case *record.Report != signed.signed.HandoffID:
		t.Errorf("%s: the saved record names report %s, not the signed review report's handoff %s", what, *record.Report, signed.signed.HandoffID)
		return
	}
	referenced := review.referencedReport(t, what, *record.Report)
	if referenced.ID != signed.attempt.ID || referenced.Report.ID != signed.signed.ID || referenced.Step.ID != record.Step {
		t.Errorf("%s: the referenced report %s belongs to attempt %s, want the signed report %s of the attempt %s of the saved step %s",
			what, referenced.Report.ID, referenced.ID, signed.signed.ID, signed.attempt.ID, record.Step)
	}
	if record.Verdict != referenced.Report.Verdict || record.ReadHead != referenced.Report.Commit {
		t.Errorf("%s: the saved record gives %q on %s, want the referenced report's %q on %s",
			what, record.Verdict, record.ReadHead, referenced.Report.Verdict, referenced.Report.Commit)
	}
	repo, pull := review.assignmentOf(t, what, referenced)
	if !signed.route.named {
		if record.Repo != nil || record.PullRequest != nil {
			t.Errorf("%s: the positional record names repository %s and pull request %s, want both null", what, describe(record.Repo), describe(record.PullRequest))
		}
		return
	}
	if record.Repo == nil || *record.Repo != repo {
		t.Errorf("%s: the named record names repository %s, want the assigned repository %s of the referenced report", what, describe(record.Repo), repo)
	}
	if record.PullRequest == nil || *record.PullRequest != pull {
		t.Errorf("%s: the named record names pull request %s, want the assigned pull request %d of the referenced report", what, describe(record.PullRequest), pull)
	}
}

func (review *outsideReview) assignmentOf(t *testing.T, what string, referenced report.TaskAttempt) (string, int) {
	t.Helper()
	pull := referenced.Report.PullRequest
	if pull == nil || pull.Repository == "" || pull.Number < 1 {
		t.Fatalf("%s: the referenced stored report %s names no pull request: %+v", what, referenced.Report.ID, pull)
	}
	if pull.Repository != review.assignedRepo || pull.Number != review.assignedPull {
		t.Fatalf("%s: the referenced stored report %s names %s#%d, want the review's assignment %s#%d",
			what, referenced.Report.ID, pull.Repository, pull.Number, review.assignedRepo, review.assignedPull)
	}
	return pull.Repository, pull.Number
}

func describe[T any](value *T) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprint(*value)
}

func (review *outsideReview) recordsOf(records []model.AttestationRecord, signed signedReview) []model.AttestationRecord {
	var held []model.AttestationRecord
	for _, record := range records {
		if record.Attester == signed.route.reviewer {
			held = append(held, record)
		}
	}
	return held
}

func (review *outsideReview) refuse(t *testing.T, signed signedReview, trial refusedTrial) {
	t.Helper()
	route := signed.route
	listed, rows := review.listed(t), review.rows(t)
	response := review.send(t, http.MethodPut, review.path(t, signed, route.version, route.named), trial.caller, review.body(t, signed, trial.actor), uuid.NewString())
	denied := true
	if response.Code != http.StatusForbidden {
		denied = false
		t.Errorf("%s: %s was answered %d %s, want a refusal (403)", route.name, trial.name, response.Code, apitest.FirstLine(response.Body.String()))
	}
	if after := review.rows(t); !slices.Equal(after, rows) {
		denied = false
		t.Errorf("%s: %s changed the database's attestation rows:\nbefore %q\nafter  %q", route.name, trial.name, rows, after)
	}
	if runs := review.runsOf(t, signed, signed.attestationAttempt(t)); runs != 0 {
		denied = false
		t.Errorf("%s: after %s the database holds %d attestations by %s at attempt %d, want none", route.name, trial.name, runs, route.reviewer, signed.attestationAttempt(t))
	}
	if after := review.listed(t); !reflect.DeepEqual(after, listed) {
		denied = false
		t.Errorf("%s: %s changed the issue's attestations: before %+v, after %+v", route.name, trial.name, listed, after)
	}
	if !denied {
		t.FailNow()
	}
}

func (review *outsideReview) publish(t *testing.T, signed signedReview) model.AttestationRecord {
	t.Helper()
	route, key := signed.route, uuid.NewString()
	path, body := review.path(t, signed, route.version, route.named), review.body(t, signed, review.issueDaemonActor())
	first := review.send(t, http.MethodPut, path, review.source.Daemon, body, key)
	if first.Code != http.StatusOK {
		t.Fatalf("%s: the issue daemon's publication was answered %d %s, want 200", route.name, first.Code, apitest.FirstLine(first.Body.String()))
	}
	written := apitest.DecodeBody[model.AttestationRecord](t, first)
	review.requireRecord(t, route.name+", as written", written, signed)
	review.requireStoredScope(t, route.name+", as stored", signed, signed.attestationAttempt(t))
	if listed := review.recordsOf(review.listed(t), signed); len(listed) != 1 || !reflect.DeepEqual(listed[0], written) {
		t.Errorf("%s: the issue lists %+v by %s, want the one written record %+v", route.name, listed, route.reviewer, written)
	}
	rows := review.rows(t)

	retry := review.send(t, http.MethodPut, path, review.source.Daemon, body, key)
	if retry.Code != http.StatusOK {
		t.Fatalf("%s: the retry with the original key was answered %d %s, want 200", route.name, retry.Code, apitest.FirstLine(retry.Body.String()))
	}
	again := apitest.DecodeBody[model.AttestationRecord](t, retry)
	review.requireRecord(t, route.name+", as retried", again, signed)
	if !reflect.DeepEqual(again, written) {
		t.Errorf("%s: the retry answered %+v, want the original record %+v", route.name, again, written)
	}
	if runs := review.runsOf(t, signed, written.Attempt); runs != 1 {
		t.Errorf("%s: the retry left %d attestations of the issue by %s at attempt %d, want exactly one", route.name, runs, route.reviewer, written.Attempt)
	}
	review.requireStoredScope(t, route.name+", as stored after the retry", signed, signed.attestationAttempt(t))
	if after := review.rows(t); !slices.Equal(after, rows) {
		t.Errorf("%s: the retry changed the database's attestation rows:\nbefore %q\nafter  %q", route.name, rows, after)
	}
	relisted := review.recordsOf(review.listed(t), signed)
	if len(relisted) != 1 || !reflect.DeepEqual(relisted[0], written) {
		t.Errorf("%s: after the retry the issue lists %+v by %s, want the one original record %+v", route.name, relisted, route.reviewer, written)
	}
	for _, record := range relisted {
		review.requireRecord(t, route.name+", as listed after the retry", record, signed)
	}
	return written
}

func (review *outsideReview) requireTheRetiredNamedRouteEnded(t *testing.T, named signedReview) {
	t.Helper()
	listed, rows := review.listed(t), review.rows(t)
	response := review.send(t, http.MethodPut, review.path(t, named, "v1", true), review.source.Daemon,
		review.body(t, named, review.issueDaemonActor()), uuid.NewString())
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	ended := true
	if response.Code != http.StatusGone || refusal.Code != "API_V1_ENDED" {
		ended = false
		t.Errorf("the retired v1 named route was answered %d %s on the production router, want 410 API_V1_ENDED", response.Code, apitest.FirstLine(response.Body.String()))
	}
	if after := review.rows(t); !slices.Equal(after, rows) {
		ended = false
		t.Errorf("the retired v1 named route changed the database's attestation rows:\nbefore %q\nafter  %q", rows, after)
	}
	if runs := review.runsOf(t, named, named.attestationAttempt(t)); runs != 0 {
		ended = false
		t.Errorf("after the retired v1 named route the database holds %d attestations by %s at attempt %d, want none", runs, named.route.reviewer, named.attestationAttempt(t))
	}
	if after := review.listed(t); !reflect.DeepEqual(after, listed) {
		ended = false
		t.Errorf("the retired v1 named route changed the issue's attestations: before %+v, after %+v", listed, after)
	}
	if !ended {
		t.FailNow()
	}
}

func (review *outsideReview) walk(t *testing.T) {
	t.Helper()
	review.requireTheSignedReviewsStand(t)
	review.requireTheIssueStaysInItsProject(t, "after the reviewing project's team took the reviews")
	if listed := review.listed(t); len(listed) != 0 {
		t.Fatalf("the signed review reports alone made attestations %+v, want none before a daemon writes", listed)
	}
	if rows := review.rows(t); len(rows) != 0 {
		t.Fatalf("the signed review reports alone made attestation rows %q, want none before a daemon writes", rows)
	}
	var published []model.AttestationRecord
	for _, signed := range review.reviews {
		for _, trial := range review.trials() {
			review.refuse(t, signed, trial)
		}
		published = append(published, review.publish(t, signed))
		if signed.route.version == "v1" {
			review.requireTheRetiredNamedRouteEnded(t, review.reviews[len(review.reviews)-1])
		}
	}
	if listed := review.listed(t); !sameRecords(listed, published) {
		t.Errorf("the issue lists %+v, want exactly the three published records %+v", listed, published)
	}
	review.requireTheIssueStaysInItsProject(t, "after the issue daemon published the reviews")
}

func sameRecords(listed, published []model.AttestationRecord) bool {
	if len(listed) != len(published) {
		return false
	}
	for _, record := range published {
		if !slices.ContainsFunc(listed, func(held model.AttestationRecord) bool { return reflect.DeepEqual(held, record) }) {
			return false
		}
	}
	return true
}

func (review *outsideReview) trials() []refusedTrial {
	return []refusedTrial{
		{name: "the reviewing project's daemon, as itself", caller: review.reviewDaemon,
			actor: map[string]any{"kind": "session", "id": "legion-daemon:" + review.reviewProject}},
		{name: "the reviewing project's daemon, naming the issue daemon", caller: review.reviewDaemon, actor: review.issueDaemonActor()},
		{name: "a person naming the issue daemon", caller: testserver.TourPerson("alice"), actor: review.issueDaemonActor()},
		{name: "the unrelated project's daemon, as itself", caller: review.unrelatedDaemon,
			actor: map[string]any{"kind": "session", "id": "legion-daemon:" + review.unrelatedProject}},
		{name: "the unrelated project's daemon, naming the issue daemon", caller: review.unrelatedDaemon, actor: review.issueDaemonActor()},
	}
}
