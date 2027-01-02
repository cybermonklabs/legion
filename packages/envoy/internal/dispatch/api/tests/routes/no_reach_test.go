//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	workflowWaitDeclarationRoute     = "PUT /api/v2/issues/{key}/workflow/waits/{id}"
	workflowWaitAcknowledgementRoute = workflowWaitDeclarationRoute + "/acknowledgement"
	internalWaitDeclarationRoute     = "PUT /api/internal/issues/{key}/waits/{id}"
)

// TestTheStoreAddsNoReachAndNoReadChangesShape is this child's negative control. The node and
// tuple store is a second way to hold what Dispatch already held, so the risk it carries is
// reach: a new read that answers more than the read it stands beside, or an old read that
// quietly answers something else.
func theStoreAddsNoReachAndNoReadChangesShape(t *testing.T, served []core.ApiRouteForTest) {
	t.Run("the person read admits a person and nobody else", personReadReach)
	t.Run("a declared shape is not an authorization", func(t *testing.T) { probeEachRouteAcrossProjects(t, served) })
	t.Run("a build that cannot address the new kinds reads what it read before", olderBuildReadsTheGraph)
}

func personReadReach(t *testing.T) {
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A person's page", "Spec.\n")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "Alice wrote this."}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("seed a comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	personal := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	const page = "/api/v2/nodes?person=alice"

	anonymous := apitest.PersonPageRequest(t, handler, page, "")
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("an anonymous caller: status=%d body=%s, want 401", anonymous.Code, anonymous.Body.String())
	}
	shared := apitest.PersonPageRequest(t, handler, page, "agent-token")
	if shared.Code != http.StatusForbidden {
		t.Fatalf("the shared agent bearer: status=%d body=%s, want 403", shared.Code, shared.Body.String())
	}
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, shared); refusal.Code != apicode.OAuthScopeRequired.Name() {
		t.Fatalf("the shared agent bearer is refused %+v, want %s", refusal, apicode.OAuthScopeRequired.Name())
	}

	answered := apitest.PersonPageRequest(t, handler, page, personal)
	if answered.Code != http.StatusOK {
		t.Fatalf("a person-scoped credential: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	read := apitest.DecodeBody[core.PageForTest[graph.PersonNodeForTest]](t, answered)
	if read.Total != 1 || len(read.Items) != 1 {
		t.Fatalf("the page = %+v, want alice's one authored comment", read)
	}
	row := read.Items[0]
	if row.Kind != "comment" || row.ID != comment.ID {
		t.Fatalf("the row = %+v, want the comment %s", row, comment.ID)
	}
	if !slices.Equal(row.Relations, []string{"authored_by"}) {
		t.Fatalf("the row's relations = %v, want authored_by alone", row.Relations)
	}
	if want := "/issues/" + issue.Key + "/comments/" + comment.ID; row.Href != want {
		t.Fatalf("the row opens at %q, want %q", row.Href, want)
	}
	for _, login := range []string{"alice", "Alice"} {
		own := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person="+login, nil, "alice")
		if read := apitest.DecodeBody[core.PageForTest[graph.PersonNodeForTest]](t, own); own.Code != http.StatusOK || len(read.Items) != 1 || read.Items[0].ID != comment.ID {
			t.Fatalf("alice reading her own page as %s: status=%d body=%s, want 200 and the comment %s", login, own.Code, own.Body.String(), comment.ID)
		}
	}

	unknown := apitest.PersonPageRequest(t, handler, "/api/v2/nodes?person=nobody-at-all", personal)
	carol := testserver.PersonalTokenOwnedBy(t, database, "carol", model.ScopePerson)
	for reader, answer := range map[string]*httptest.ResponseRecorder{
		"alice reading an unknown login":            unknown,
		"alice reading a member with no node":       apitest.PersonPageRequest(t, handler, "/api/v2/nodes?person=bob", personal),
		"alice reading carol's page with no node":   apitest.PersonPageRequest(t, handler, "/api/v2/nodes?person=carol", personal),
		"carol reading her own page by her token":   apitest.PersonPageRequest(t, handler, "/api/v2/nodes?person=carol", carol),
		"carol reading her own page by her browser": apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person=carol", nil, "carol"),
	} {
		if answer.Code != http.StatusOK || answer.Body.String() != unknown.Body.String() {
			t.Fatalf("%s: status=%d body=%s, want 200 and what an unknown login reads: %s", reader, answer.Code, answer.Body.String(), unknown.Body.String())
		}
		if read := apitest.DecodeBody[core.PageForTest[graph.PersonNodeForTest]](t, answer); read.Total != 0 || len(read.Items) != 0 {
			t.Fatalf("%s: the page = %+v, want no node", reader, read)
		}
	}
	if body := unknown.Body.String(); strings.Contains(body, "nobody-at-all") || strings.Contains(body, "person") {
		t.Fatalf("an unknown login's page tells the caller something: %s", body)
	}
}

func probeEachRouteAcrossProjects(t *testing.T, table []core.ApiRouteForTest) {
	broker := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	const sourceRemoval = "/projects/{key}/spec-sources/{owner}/{repo}"
	onlyACase := testserver.OnlyACaseOf(t, broker.Served, http.MethodDelete, sourceRemoval)
	handler := testserver.BesideRows(broker.Served, broker.Handler, onlyACase)
	table = slices.Concat(table, requestkit.MountRowForTest(onlyACase))

	owned := seedTwoProjects(t, broker)
	t.Run("milestones belong to the issue named in the request", func(t *testing.T) {
		probeMilestoneAcrossProjects(t, handler, owned)
	})
	reasoning := reasoningCrossProject(owned)
	waitProbes := map[string]bool{workflowWaitDeclarationRoute: true, workflowWaitAcknowledgementRoute: true, internalWaitDeclarationRoute: true}
	var probed []string
	refusals := map[string]string{}
	for _, route := range core.RoutesAndEntries(table) {
		name := route.Method + " " + route.Pattern
		if request, ours := reasoning[name]; ours {
			delete(reasoning, name)
			probed = append(probed, name)
			probeAcrossProjects(t, handler, table, route, request, owned)
			continue
		}
		waitRoute := waitProbes[name]
		if waitRoute && owned.wait.id == "" {
			owned.wait = seedCrossProjectWait(t, broker, owned)
		}
		target, addressable := crossProjectPath(t, route, owned)
		if !addressable {
			continue
		}
		probed = append(probed, route.Method+" "+target)
		if waitRoute {
			delete(waitProbes, name)
			owned.wait.Probe(t, table, route, target, owned)
			continue
		}
		response := crossProjectRequest(t, handler, table, route, target, owned)
		refusals[name] = fmt.Sprint(response.Code, " ", apitest.RefusalCode(response.Body.Bytes()))
		if strings.Contains(route.Pattern, "/architecture-sources/{owner}/{repo}") {
			if code := apitest.ResponseCode(t, response); response.Code != http.StatusNotFound || code != "SOURCE_NOT_FOUND" {
				t.Errorf("%s answers %d %s for another project's architecture source, want 404 SOURCE_NOT_FOUND: %s",
					route.Method+" "+target, response.Code, code, apitest.FirstLine(response.Body.String()))
			}
			continue
		}
		if strings.Contains(route.Pattern, "/pull-request-attestations/") {
			if response.Code != http.StatusOK {
				t.Errorf("%s answers %d, want 200, an attestation of the issue it names: %s",
					route.Method+" "+target, response.Code, apitest.FirstLine(response.Body.String()))
			}
			if after := apitest.AsJSON(t, apitest.ListedAttestations(t, handler, owned.issue)); after != owned.attestations {
				t.Errorf("%s changed %s's attestations:\nbefore %s\nafter  %s", route.Method+" "+target, owned.issue, owned.attestations, after)
			}
			continue
		}
		if response.Code < 400 {
			t.Errorf("%s answers %d for an identifier of another project: %s",
				route.Method+" "+target, response.Code, apitest.FirstLine(response.Body.String()))
			continue
		}
		if response.Code >= 500 {
			t.Errorf("%s fails %d for an identifier of another project rather than refusing it: %s",
				route.Method+" "+target, response.Code, apitest.FirstLine(response.Body.String()))
			continue
		}
		if code := apitest.ResponseCode(t, response); code == contracts.StepWriterCode {
			t.Errorf("%s refuses the probe's caller %d %s before it reads the identifier, so the probe proves nothing about it",
				route.Method+" "+target, response.Code, code)
		} else if code == contracts.StepInputCode {
			t.Errorf("%s refuses the probe's body %d %s rather than the identifier's project, so the probe proves nothing about it: %s",
				route.Method+" "+target, response.Code, code, apitest.FirstLine(response.Body.String()))
		} else if refused, why := testserver.AuthRefusal(response, route.Caller); refused {
			t.Errorf("%s refuses the probe's caller %s before it reads the identifier, so the probe proves nothing about it",
				route.Method+" "+target, why)
		}
	}
	if got, want := refusals["DELETE /api/v2/_test"+sourceRemoval], refusals["DELETE /api/v2"+sourceRemoval]; got == "" || got != want {
		t.Errorf("the removal of another project's source that only a case serves is answered %q, want what it is at an address of its own: %q", got, want)
	}
	if len(waitProbes) != 0 {
		t.Errorf("the route table did not send the cross-project wait probes for %v", slices.Sorted(maps.Keys(waitProbes)))
	}
	if owned.wait.id != "" {
		owned.wait.acknowledgeOriginal(t, owned)
	}
	if sources := apitest.ListSources(t, handler, "TEST"); !slices.ContainsFunc(sources, func(source apitest.ArchitectureSourceResponse) bool {
		return source.Repo == owned.architectureSource
	}) {
		t.Errorf("GET /api/v1/projects/TEST/architecture-sources lists %q after the probe, without the source %s it sent under OTH",
			apitest.SourceStrings(sources), owned.architectureSource)
	}
	if len(reasoning) > 0 {
		t.Fatalf("the table holds no row of %v, so the request about another project each was written for went to no route",
			slices.Sorted(maps.Keys(reasoning)))
	}
	if sources := apitest.ListSpecSources(t, handler, "TEST"); !slices.ContainsFunc(sources, func(source apitest.SpecSourceRead) bool {
		return source.Repo == owned.specSource
	}) {
		t.Errorf("GET /api/v1/projects/TEST/spec-sources lists %v after the probe, without the source %s it sent under OTH", apitest.SpecSourceStrings(sources), owned.specSource)
	}
	if len(probed) < 5 {
		t.Fatalf("only %d route(s) were probed with another project's identifier, which is too few to prove anything", len(probed))
	}
	t.Logf("%d routes were probed with another project's identifier: %s", len(probed), strings.Join(probed, ", "))

	reportIssue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "A report of this project", "force": true}, "alice"))
	const reportBodyText = "A worker's report of this project"
	reportRead := testserver.SeedStepReportRead(t, broker, reportIssue.Key, "alice", `{"summary":"`+reportBodyText+`"}`)
	otherWorker := testserver.NewReportReadWorker(t, broker, "TEST", "alice")
	for name, target := range reportRead.Paths() {
		send := func(caller testserver.TourCaller, path string) *httptest.ResponseRecorder {
			return broker.Serve(caller.Broker.Presenting(t, http.MethodGet, path, caller.Token, nil))
		}
		reportRead.RequireReceipt(t, target, send(reportRead.Worker, target))
		refused := send(otherWorker, target)
		apitest.RequireRefused(t, refused, http.StatusForbidden, apicode.RunReportForbidden.Name())
		if body := refused.Body.String(); strings.Contains(body, reportRead.ID) || strings.Contains(body, reportBodyText) {
			t.Errorf("%s discloses the receipt to another worker in its project: %s", name, body)
		}
		otherIssue := strings.Replace(target, reportRead.Issue, owned.issue, 1)
		apitest.RequireRefused(t, send(reportRead.Worker, otherIssue), http.StatusNotFound, apicode.RunReportMissing.Name())
	}
}

func probeMilestoneAcrossProjects(t *testing.T, handler http.Handler, owned crossProject) {
	t.Helper()
	home, other := "/api/v2/issues/"+owned.issue, "/api/v2/issues/"+owned.otherIssue
	const milestone = testserver.DriveMilestoneID
	patch := func(path string, change any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPatch, path, map[string]any{
			"milestones": map[string]any{milestone: change},
		}, "alice")
	}
	read := func(path string) []json.RawMessage {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?include=milestones", nil, "alice")
		return apitest.DecodeBody[struct {
			Milestones []json.RawMessage `json:"milestones"`
		}](t, apitest.WantStatus(t, "read the issue's milestones", response, http.StatusOK)).Milestones
	}
	apitest.RequireTaken(t, "seed a milestone of this project", patch(home, map[string]any{"name": "A milestone of this project"}), http.StatusOK)
	before := read(home)
	if len(before) != 1 {
		t.Fatalf("the original issue has %d milestones, want one", len(before))
	}
	apitest.WantAccess(t, "complete the milestone under the other project's issue",
		patch(other, map[string]any{"done": true}), http.StatusNotFound, apicode.MilestoneNotFound)
	apitest.WantAccess(t, "remove the milestone under the other project's issue",
		patch(other, nil), http.StatusNotFound, apicode.MilestoneNotFound)
	if got := read(other); got == nil || len(got) != 0 {
		t.Errorf("the other project lists %s, want an empty milestone list", got)
	}
	if after := read(home); len(after) != 1 || string(after[0]) != string(before[0]) {
		t.Errorf("the cross-project writes changed the original milestone from %s to %s", before, after)
	}
}

type crossProject struct {
	otherKey, otherIssue            string
	issue, slug, message            string
	documentSlug                    string
	step, retro, plan               string
	architectureSource              string
	specSource                      string
	attestationKey, attestations    string
	wait                            crossProjectWait
	tradeoff, premortem, constraint lensOrConstraint
}

type crossProjectWait struct {
	tour            *testserver.RouteTour
	architect       testserver.TourCaller
	otherArchitect  testserver.TourCaller
	id              string
	declaration     workflowstore.WorkflowWaitDeclaration
	acknowledgement legion.WorkflowWaitAcknowledgementForTest
}

func seedCrossProjectWait(t *testing.T, broker *testserver.BrokerTokenRig, owned crossProject) crossProjectWait {
	t.Helper()
	tour := &testserver.RouteTour{Handler: broker.Handler, Database: broker.Database, BrokerTokens: broker.Broker}
	architectOf := func(issue apitest.TourIssue, session string) testserver.TourCaller {
		t.Helper()
		architect := testserver.PeopleSession(t, tour, issue, session)
		project := core.LegionProjectOfForTest(issue.Key)
		credential := testserver.NewBrokerCaller(t)
		token := "no-reach-wait-daemon-" + project
		tour.BrokerSays(token, testserver.LiveDaemonTokenOf(credential.Jkt, project))
		daemon := testserver.TourCaller{Token: token, Broker: credential}
		apitest.WantStatus(t, "publish architect of "+issue.Key, testserver.PeopleRequest(t, tour, http.MethodPut,
			"/api/v2/issues/"+issue.Key+"/role-holder-session-set", daemon, map[string]any{
				"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: session}},
				"actor":   map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)},
			}), http.StatusOK)
		return architect
	}
	issue := apitest.TourIssue{Key: owned.issue}
	architect := architectOf(issue, "session-no-reach-wait-architect")
	otherArchitect := architectOf(apitest.TourIssue{Key: owned.otherIssue}, "session-no-reach-other-architect")
	f := testserver.PeopleReviewFixture{
		Tour: tour, Issue: issue, Architect: architect, Person: testserver.TourPerson("alice"), Path: "/api/v2/issues/" + issue.Key,
	}
	ask := f.Open(t)
	f.Answer(t, ask, f.Person, "Use the original project's release branch.", nil)
	revision := testserver.PeopleAskEvent(t, tour, issue.Key, ask.ID, "ask.opened").Seq
	answer := testserver.PeopleAskEvent(t, tour, issue.Key, ask.ID, "ask.answered")
	wait := crossProjectWait{
		tour:            tour,
		architect:       architect,
		otherArchitect:  otherArchitect,
		id:              uuid.NewString(),
		declaration:     workflowstore.WorkflowWaitDeclaration{AskID: ask.ID, AskRevision: revision},
		acknowledgement: legion.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"},
	}
	before := wait.State(t, owned)
	path := f.Path + "/workflow/waits/" + wait.id
	receipt := apitest.DecodeBody[apitest.PeopleTestWait](t, apitest.WantStatus(t, "declare the original wait", testserver.PeopleRequest(t, tour, http.MethodPut,
		path, architect, wait.declaration), http.StatusOK))
	if receipt.ID != wait.id || receipt.AskID != ask.ID || receipt.AskRevision != revision ||
		receipt.Answer == nil || receipt.Answer.ID != answer.ID || receipt.Acknowledged != nil {
		t.Fatalf("original wait declaration = %+v, want wait %s for ask %s at revision %d owing answer %d",
			receipt, wait.id, ask.ID, revision, answer.ID)
	}
	if after := wait.State(t, owned); after[0] == before[0] || after[1] == before[1] {
		t.Fatalf("the original declaration did not change both the stored waits and their events: before %v, after %v", before, after)
	}
	return wait
}

func (wait crossProjectWait) Probe(t *testing.T, table []core.ApiRouteForTest, route core.ApiRouteForTest, target string, owned crossProject) {
	t.Helper()
	name := route.Method + " " + route.Pattern
	put := func(target string, body any) *httptest.ResponseRecorder {
		asked := testserver.AtPublicAddress(t, table, route, target, body)
		return testserver.PeopleRequest(t, wait.tour, asked.Method, asked.Target, wait.otherArchitect, asked.Body)
	}
	acknowledging := name == workflowWaitAcknowledgementRoute
	absentAsk := wait.declaration
	absentAsk.AskID = uuid.NewString()
	var body, absentBody any = wait.declaration, absentAsk
	code := "ASK_NOT_FOUND"
	if acknowledging {
		body, absentBody, code = wait.acknowledgement, wait.acknowledgement, "WORKFLOW_WAIT_NOT_FOUND"
	}
	before := wait.State(t, owned)
	absentTarget := strings.Replace(target, wait.id, uuid.NewString(), 1)
	absent, response := put(absentTarget, absentBody), put(target, body)
	baseline := absent.Body.String()
	if !acknowledging {
		baseline = strings.ReplaceAll(baseline, absentAsk.AskID, wait.declaration.AskID)
	}
	if absent.Code != http.StatusNotFound || response.Code != http.StatusNotFound ||
		apitest.ResponseCode(t, response) != code || response.Body.String() != baseline {
		t.Errorf("%s at %s returned %d %s, want 404 %s with the same refusal as a missing object (%d %s)",
			name, target, response.Code, apitest.FirstLine(response.Body.String()), code, absent.Code, apitest.FirstLine(absent.Body.String()))
	}
	if after := wait.State(t, owned); after != before {
		t.Errorf("%s at %s changed stored waits or wait events: before %v, after %v", name, target, before, after)
	}
}

func (wait crossProjectWait) acknowledgeOriginal(t *testing.T, owned crossProject) {
	t.Helper()
	before := wait.State(t, owned)
	path := "/api/v2/issues/" + owned.issue + "/workflow/waits/" + wait.id + "/acknowledgement"
	receipt := apitest.DecodeBody[apitest.PeopleTestWait](t, apitest.WantStatus(t, "acknowledge the original wait", testserver.PeopleRequest(t, wait.tour,
		http.MethodPut, path, wait.architect, wait.acknowledgement), http.StatusOK))
	if receipt.ID != wait.id || receipt.Answer == nil || receipt.Answer.ID != wait.acknowledgement.AnswerEvent ||
		receipt.Acknowledged == nil || receipt.Acknowledged.ID <= 0 || receipt.Disposition != "received" {
		t.Fatalf("original wait acknowledgement = %+v, want a receipt for answer %d of wait %s",
			receipt, wait.acknowledgement.AnswerEvent, wait.id)
	}
	if after := wait.State(t, owned); after[0] == before[0] || after[1] == before[1] {
		t.Fatalf("the original acknowledgement did not change both the stored waits and their events: before %v, after %v", before, after)
	}
}

func (wait crossProjectWait) State(t *testing.T, owned crossProject) [2]string {
	t.Helper()
	var state [2]string
	if err := wait.tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce((select jsonb_agg(w order by w.issue_key, w.id)::text
			from workflow_people_waits w where w.issue_key in ($1, $2)), '[]'),
		       coalesce((select jsonb_agg(e order by e.id)::text from events e
			where e.issue_key in ($1, $2) and e.type in ('workflow.wait.declared', 'workflow.wait.acknowledged')), '[]')
	`, owned.issue, owned.otherIssue).Scan(&state[0], &state[1]); err != nil {
		t.Fatalf("read the stored waits and wait events of %s and %s: %v", owned.issue, owned.otherIssue, err)
	}
	return state
}

type lensOrConstraint struct{ address, id string }

func (node lensOrConstraint) storeAddress() string {
	return strings.TrimPrefix(node.address, "dispatch://")
}

func seedTwoProjects(t *testing.T, broker *testserver.BrokerTokenRig) crossProject {
	t.Helper()
	handler, database := broker.Handler, broker.Database
	apitest.CreateDuplicateTestProject(t, handler, "OTH")
	other := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "OTH", "title": "Another project's issue", "spec": "Other.\n"}, "alice"))
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A project's own issue", "Introduction.\n\nTarget passage.\n")
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]any{"name": "design.md", "content": "A design of this project.\n"}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("seed a document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	design := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	owned := crossProject{
		otherKey: "OTH", otherIssue: other.Key,
		issue: issue.Key, slug: design.Slug,
	}
	message := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": "A message of this project."}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("seed a message: status=%d body=%s", message.Code, message.Body.String())
	}
	owned.message = apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, message).ID
	owned.step = uuid.NewString()
	apitest.PutStepOK(t, handler, issue.Key, owned.step, apitest.ImplementerStart(apitest.DaemonSessionOf("TEST")))
	owned.retro = uuid.NewString()
	apitest.PutStepOK(t, handler, issue.Key, owned.retro, apitest.WithFields(apitest.RetroIdentity(apitest.DaemonSessionOf("TEST"), 1), map[string]any{"started_at": apitest.StepStart}))
	owned.plan = uuid.NewString()
	apitest.PutPlanRecordOK(t, handler, issue.Key, owned.plan, apitest.DefaultPlanBody(apitest.DaemonSessionOf("TEST"), 1))
	owned.documentSlug = testserver.CreateProjectDocument(t, handler, "TEST", "Notes", "# Notes\n\nA passage of the project's own document.\n").Slug
	owned.architectureSource = "acme/arch"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('TEST', $1, 'main', 1, '{"kind":"system","id":"test"}')`, owned.architectureSource); err != nil {
		t.Fatalf("seed an architecture source: %v", err)
	}
	owned.specSource = "acme/spec"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into spec_sources (project_key, repo, branch, created_by)
		values ('TEST', $1, 'main', '{"kind":"system","id":"test"}')`, owned.specSource); err != nil {
		t.Fatalf("seed a spec source: %v", err)
	}
	attested := apitest.NamedAttestationPath("/api/v2", issue.Key, "acme/widgets/7")
	apitest.RequireAttestationResponse(t, apitest.SessionRequest(t, handler, http.MethodPut, attested, apitest.AttestationBody(apitest.DaemonSessionOf("TEST"), owned.step, "pass")))
	owned.attestationKey = strings.TrimPrefix(attested, "/api/v2/issues/"+issue.Key+"/pull-request-attestations/")
	owned.attestations = apitest.AsJSON(t, apitest.ListedAttestations(t, handler, issue.Key))
	reasoned := func(target string, body map[string]any) lensOrConstraint {
		t.Helper()
		written := apitest.DispatchRequest(t, handler, http.MethodPost, target, body, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("seed %s: status=%d body=%s", target, written.Code, written.Body.String())
		}
		node := apitest.DecodeBody[struct {
			Address string `json:"address"`
			ID      string `json:"id"`
		}](t, written)
		return lensOrConstraint{address: node.Address, id: node.ID}
	}
	spec := "dispatch://" + issue.Key + "/spec"
	owned.tradeoff = reasoned(apitest.NodeRoutes{}.Lenses(issue.Key), map[string]any{"on": spec, "kind": "trade-off"})
	owned.premortem = reasoned(apitest.NodeRoutes{}.Lenses(issue.Key), map[string]any{"on": spec, "kind": graphstore.LensKindPreMortem})
	owned.constraint = reasoned("/api/v1/issues/"+issue.Key+"/constraints", map[string]any{"standard": "A standard of this project", "reference": "Its own notes"})
	if proposed := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+apitest.NodePath(owned.tradeoff.storeAddress(), "state"),
		map[string]any{"state": graphstore.StateProposed}, "alice"); proposed.Code != http.StatusOK {
		t.Fatalf("seed the proposed trade-off analysis: status=%d body=%s", proposed.Code, proposed.Body.String())
	}
	return owned
}

func crossProjectPath(t *testing.T, route core.ApiRouteForTest, owned crossProject) (string, bool) {
	t.Helper()
	pattern := route.Pattern
	addressesObject := func(path string) bool {
		return slices.ContainsFunc([]string{"{slug}", "{id}", "{owner}/{repo}"}, func(place string) bool {
			return strings.Contains(path, place)
		})
	}
	if !strings.Contains(pattern, "{key}") || !addressesObject(pattern) {
		return "", false
	}
	switch unversionedRoute(route) {
	case "PUT /projects/{key}/architecture-sources/{owner}/{repo}", "PUT /projects/{key}/spec-sources/{owner}/{repo}":
		return "", false
	}
	for _, place := range []struct{ named, wildcard, object string }{
		{"/issues/{key}/artifacts/{slug}", "{slug}", owned.slug},
		{"/projects/{key}/artifacts/{slug}", "{slug}", owned.documentSlug},
		{"/artifacts/{slug}/versions/{number}", "{number}", "1"},
		{"/issues/{key}/messages/{id}", "{id}", owned.message},
		{"/issues/{key}/steps/{id}/rating", "{id}", owned.retro},
		{"/issues/{key}/steps/{id}", "{id}", owned.step},
		{"/issues/{key}/plans/{id}", "{id}", owned.plan},
		{"/issues/{key}/workflow/waits/{id}", "{id}", owned.wait.id},
		{"/issues/{key}/waits/{id}", "{id}", owned.wait.id},
		{"/projects/{key}/architecture-sources/{owner}/{repo}", "{owner}/{repo}", owned.architectureSource},
		{"/projects/{key}/spec-sources/{owner}/{repo}", "{owner}/{repo}", owned.specSource},
		{"/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
			"{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}", owned.attestationKey},
	} {
		if strings.Contains(route.Pattern, place.named) {
			pattern = strings.ReplaceAll(pattern, place.wildcard, place.object)
		}
	}
	if addressesObject(pattern) {
		t.Errorf("%s %s addresses an object under a key of a kind crossProjectPath sends none of: seed one (seedTwoProjects) and name its place there",
			route.Method, route.Pattern)
		return "", false
	}
	switch {
	case strings.Contains(pattern, "/issues/{key}"), strings.Contains(pattern, "/me/issues/{key}"):
		pattern = strings.ReplaceAll(pattern, "{key}", owned.otherIssue)
	default:
		pattern = strings.ReplaceAll(pattern, "{key}", owned.otherKey)
	}
	if strings.Contains(pattern, "{") {
		return "", false
	}
	return pattern, true
}

type reasoningProbe struct {
	target  string
	body    map[string]any
	refused string
}

func reasoningCrossProject(owned crossProject) map[string]reasoningProbe {
	under, underV2 := "/api/v1/issues/"+owned.otherIssue, "/api/v2/issues/"+owned.otherIssue
	node := func(of lensOrConstraint, route string) string {
		return under + apitest.NodePath(of.storeAddress(), route)
	}
	nodeV2 := func(of lensOrConstraint, route string) string {
		return underV2 + apitest.NodePath(of.storeAddress(), route)
	}
	risk := map[string]any{"lens": owned.premortem.address, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard."}
	finding := map[string]any{"text": "A finding written under another project's issue."}
	pointer := map[string]any{"kind": graphstore.TupleHasKind, "action": "retarget", "from": "trade-off", "to": "botec"}
	constraint := map[string]any{"standard": "A standard of the other project", "reference": "Its notes"}
	return map[string]reasoningProbe{
		"POST /api/v2/issues/{key}/lenses": {target: underV2 + "/lenses", refused: "NOT_FOUND",
			body: map[string]any{"on": "dispatch://" + owned.issue + "/spec", "kind": "trade-off"}},
		"POST /api/v1/issues/{key}/risks":               {target: under + "/risks", refused: "NOT_FOUND", body: risk},
		"POST /api/v2/issues/{key}/risks":               {target: underV2 + "/risks", refused: "NOT_FOUND", body: risk},
		"POST /api/v1/issues/{key}/nodes/{id}/findings": {target: node(owned.tradeoff, "findings"), refused: "NOT_FOUND", body: finding},
		"POST /api/v2/issues/{key}/nodes/{id}/findings": {target: nodeV2(owned.tradeoff, "findings"), refused: "NOT_FOUND", body: finding},
		"POST /api/v1/issues/{key}/nodes/{id}/pointers": {target: node(owned.tradeoff, "pointers"), refused: "NOT_FOUND", body: pointer},
		"POST /api/v2/issues/{key}/nodes/{id}/pointers": {target: nodeV2(owned.tradeoff, "pointers"), refused: "NOT_FOUND", body: pointer},
		"POST /api/v1/issues/{key}/nodes/{id}/state": {target: node(owned.premortem, "state"), refused: "NOT_FOUND",
			body: map[string]any{"state": graphstore.StateOvertaken}},
		"POST /api/v1/issues/{key}/nodes/{id}/settle": {target: node(owned.tradeoff, "settle"), refused: "NOT_FOUND",
			body: map[string]any{}},
		"PUT /api/v2/issues/{key}/nodes/{id}/state": {target: nodeV2(owned.tradeoff, "state"), refused: "NOT_FOUND",
			body: map[string]any{"state": graphstore.StateSettled}},
		"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": {
			target: under + "/artifacts/" + owned.slug + "/premortem-convert", refused: "ARTIFACT_NOT_FOUND",
			body: map[string]any{"prevented_by": []any{}, "dry_run": true},
		},
		"POST /api/v1/issues/{key}/constraints": {target: under + "/constraints", body: constraint},
		"POST /api/v2/issues/{key}/constraints": {target: underV2 + "/constraints", body: constraint},
		"GET /api/v1/issues/{key}/constraints":  {target: under + "/constraints"},
		"GET /api/v2/issues/{key}/constraints":  {target: underV2 + "/constraints"},
		"GET /api/v1/issues/{key}/proposed":     {target: under + "/proposed"},
		"GET /api/v2/issues/{key}/nodes":        {target: underV2 + "/nodes?state=proposed"},
	}
}

func probeAcrossProjects(t *testing.T, handler http.Handler, table []core.ApiRouteForTest, served core.ApiRouteForTest, request reasoningProbe, owned crossProject) {
	t.Helper()
	route := served.Method + " " + served.Pattern
	var body any
	if request.body != nil {
		body = request.body
	}
	asked := testserver.AtPublicAddress(t, table, served, request.target, body)
	response := apitest.DispatchRequest(t, handler, asked.Method, asked.Target, asked.Body, "alice")
	t.Logf("%s at %s: status=%d body=%s", route, request.target, response.Code, apitest.FirstLine(response.Body.String()))
	if request.refused == "" {
		if response.Code >= 400 {
			t.Errorf("%s answers %d at %s, under another project's issue: %s; want what it answers under its own",
				route, response.Code, request.target, apitest.FirstLine(response.Body.String()))
		} else if named := ownedNamed(response.Body.String(), owned); named != "" {
			t.Errorf("%s answers %s under another project's issue, naming %s of this project", route, apitest.FirstLine(response.Body.String()), named)
		}
		return
	}
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if response.Code != http.StatusNotFound || refusal.Code != request.refused {
		t.Errorf("%s answers %d %s at %s, for an object of another project, want 404 %s",
			route, response.Code, apitest.FirstLine(response.Body.String()), request.target, request.refused)
	}
}

func ownedNamed(answer string, owned crossProject) string {
	for _, named := range []string{owned.issue, owned.tradeoff.id, owned.premortem.id, owned.constraint.id} {
		if strings.Contains(answer, named) {
			return named
		}
	}
	return ""
}

func crossProjectRequest(t *testing.T, handler http.Handler, table []core.ApiRouteForTest, route core.ApiRouteForTest, target string, owned crossProject) *httptest.ResponseRecorder {
	t.Helper()
	type request func(t testing.TB, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder
	send := func(as request, body any) *httptest.ResponseRecorder {
		asked := testserver.AtPublicAddress(t, table, route, target, body)
		return as(t, handler, asked.Method, asked.Target, asked.Body)
	}
	asAlice := func(t testing.TB, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, method, target, body, "alice")
	}
	switch unversionedRoute(route) {
	case "PUT /issues/{key}/steps/{id}", "PUT /issues/{key}/steps/{id}/commit-set":
		return send(apitest.SessionRequest, map[string]any{"actor": apitest.DaemonSessionOf(owned.otherKey)})
	case "PUT /issues/{key}/steps/{id}/rating":
		return send(apitest.SessionRequest, map[string]any{
			"actor": apitest.DaemonSessionOf(owned.otherKey), "rating": 3, "rating_reason": "A rating under another project's key.",
		})
	case "PUT /issues/{key}/steps/{id}/experiment":
		return send(apitest.SessionRequest, map[string]any{
			"actor": apitest.DaemonSessionOf(owned.otherKey), "experiment": "planning", "variant": "b",
		})
	case "PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}":
		return send(apitest.SessionRequest, apitest.AttestationBody(apitest.DaemonSessionOf(owned.otherKey), uuid.NewString(), "fail"))
	case "PUT /issues/{key}/plans/{id}":
		return send(apitest.SessionRequest, apitest.DefaultPlanBody(apitest.DaemonSessionOf(owned.otherKey), 1))
	case "POST /issues/{key}/artifacts/{slug}/versions", "POST /projects/{key}/artifacts/{slug}/versions":
		return send(asAlice, map[string]any{"summary": "A version under another project's key."})
	}
	return send(asAlice, testserver.RouteProbeBodyValue(route))
}

func unversionedRoute(route core.ApiRouteForTest) string {
	return route.RowAddress().Method + " " + route.RowAddress().Pattern
}

func olderBuildReadsTheGraph(t *testing.T) {
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A graph read", "Introduction.\n\nTarget passage.\n")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "Target passage"},
		"body":   "Please clarify this.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("seed a comment: status=%d body=%s", created.Code, created.Body.String())
	}
	address := "dispatch://" + issue.Key
	read := func(when string) [2]string {
		t.Helper()
		var answers [2]string
		for index, direction := range []string{"to", "from"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet,
				"/api/v1/references?"+url.Values{direction: {address}}.Encode(), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read the issue's edges (%s) %s: status=%d body=%s", direction, when, response.Code, response.Body.String())
			}
			answers[index] = response.Body.String()
		}
		return answers
	}
	now := read("before any unknown kind")

	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
		values ('invented_telepathy', 'a-kind-no-build-knows', 'invented_telepathy', 'project', 'live', now(), '{}'::jsonb, 0)`); err != nil {
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
		values ('telepathy', 'a-kind-no-build-knows', 'telepathy', 'project', 'live', now(), '{}'::jsonb, 0)`); err != nil {
=======
		values ('telepathy', 'a-kind-no-build-knows', 'telepathy', 'project', 'live', now(), '{}'::jsonb, 0),
			('issue', $1, 'issue', 'project', 'live', now(), '{}'::jsonb, 0)
		on conflict do nothing`, issue.Key); err != nil {
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
		t.Fatalf("write a node of an unknown kind: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values
			('invented_telepathy', 'a-kind-no-build-knows', 'mentions', 'issue', $1),
			('issue', $1, 'mentions', 'invented_telepathy', 'a-kind-no-build-knows')`, issue.Key); err != nil {
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values
			('telepathy', 'a-kind-no-build-knows', 'mentions', 'issue', $1),
			('issue', $1, 'mentions', 'telepathy', 'a-kind-no-build-knows')`, issue.Key); err != nil {
=======
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('telepathy', 'a-kind-no-build-knows', 'changed_by_run', 'issue', $1, now(), '{}'::jsonb, 0, true),
			('issue', $1, 'changed_by_run', 'telepathy', 'a-kind-no-build-knows', now(), '{}'::jsonb, 0, true)`, issue.Key); err != nil {
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
		t.Fatalf("write the edges of an unknown kind: %v", err)
	}
	var listed int
	if err := database.Pool.QueryRow(ctx, `
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
		select count(*) from graph_edges
		where (from_kind = 'invented_telepathy' and to_kind = 'issue' and to_id = $1)
		   or (from_kind = 'issue' and from_id = $1 and to_kind = 'invented_telepathy')`, issue.Key).Scan(&listed); err != nil {
		t.Fatalf("read the unknown kind's edges out of graph_edges: %v", err)
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
		select count(*) from graph_edges
		where (from_kind = 'telepathy' and to_kind = 'issue' and to_id = $1)
		   or (from_kind = 'issue' and from_id = $1 and to_kind = 'telepathy')`, issue.Key).Scan(&listed); err != nil {
		t.Fatalf("read the unknown kind's edges out of graph_edges: %v", err)
=======
		select count(*) from graph_ties
		where (from_kind = 'telepathy' and to_kind = 'issue' and to_id = $1)
		   or (from_kind = 'issue' and from_id = $1 and to_kind = 'telepathy')`, issue.Key).Scan(&listed); err != nil {
		t.Fatalf("read the unknown kind's edges out of graph_ties: %v", err)
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
	}
	if listed != 2 {
		t.Fatalf("graph_ties holds %d of the two edges of the unknown kind, so the read below never meets them", listed)
	}
	if after := read("beside an unknown kind"); after != now {
		t.Fatalf("the unknown kind changed the read:\n before %v\n after  %v", now, after)
	}

	apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "An issue this build addresses", "spec": "See " + address + ".\n"}, "alice"))
	if known := read("beside a known kind"); known[0] == now[0] {
		t.Fatalf("the spec of an issue this build addresses cites the issue and left the read unchanged, so the comparison above proves nothing:\n %s", known[0])
	}
}
