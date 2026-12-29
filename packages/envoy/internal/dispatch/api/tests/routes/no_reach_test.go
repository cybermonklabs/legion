//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const personNodesRoute = "GET /api/v1/people/{login}/nodes"

const (
	workflowWaitDeclarationRoute     = "PUT /api/v2/issues/{key}/workflow/waits/{id}"
	workflowWaitAcknowledgementRoute = workflowWaitDeclarationRoute + "/acknowledgement"
)

var traversalWords = []string{
	"depth", "direction", "edge", "edges", "filter", "kind", "kinds",
	"node", "nodes", "relation", "relations", "traverse", "via",
}

// TestTheStoreAddsNoReachAndNoReadChangesShape is this child's negative control. The node and
// tuple store is a second way to hold what Dispatch already held, so the risk it carries is
// reach: a new read that answers more than the read it stands beside, or an old read that
// quietly answers something else. Each sub-test holds one half of that.
func theStoreAddsNoReachAndNoReadChangesShape(t *testing.T, inventory routeInventory) {
	t.Run("the person read admits a person and nobody else", personReadReach)
	t.Run("a declared shape is not an authorization", func(t *testing.T) { threeBadRequests(t, inventory) })
	t.Run("a build that cannot address the new kinds reads what it read before", olderBuildReadsTheGraph)
	t.Run("an ask's followers who never commented read the same before and after the backfill", followersAcrossTheBackfill)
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
	const page = "/api/v1/people/alice/nodes"

	anonymous := apitest.PersonPageRequest(t, handler, page, "")
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("an anonymous caller: status=%d body=%s, want 401", anonymous.Code, anonymous.Body.String())
	}
	shared := apitest.PersonPageRequest(t, handler, page, "agent-token")
	if shared.Code != http.StatusForbidden {
		t.Fatalf("the shared agent bearer: status=%d body=%s, want 403", shared.Code, shared.Body.String())
	}
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, shared); refusal.Code != apicode.OAuthScopeRequired.V1Name() {
		t.Fatalf("the shared agent bearer is refused %+v, want %s", refusal, apicode.OAuthScopeRequired.V1Name())
	}

	answered := apitest.PersonPageRequest(t, handler, page, personal)
	if answered.Code != http.StatusOK {
		t.Fatalf("a person-scoped credential: status=%d body=%s, want 200", answered.Code, answered.Body.String())
	}
	read := apitest.DecodeBody[core.PersonNodesForTest](t, answered)
	if read.Person != "alice" || read.Total != 1 || len(read.Rows) != 1 {
		t.Fatalf("the page = %+v, want alice's one authored comment", read)
	}
	row := read.Rows[0]
	if row.Kind != "comment" || row.ID != comment.ID {
		t.Fatalf("the row = %+v, want the comment %s", row, comment.ID)
	}
	if !slices.Equal(row.Relations, []string{"authored_by"}) {
		t.Fatalf("the row's relations = %v, want authored_by alone", row.Relations)
	}
	if want := "/issues/" + issue.Key + "/comments/" + comment.ID; row.Href != want {
		t.Fatalf("the row opens at %q, want %q", row.Href, want)
	}
	if cookie := apitest.DispatchRequest(t, handler, http.MethodGet, page, nil, "alice"); cookie.Code != http.StatusOK {
		t.Fatalf("alice reading her own page: status=%d body=%s, want 200", cookie.Code, cookie.Body.String())
	}

	unknown := apitest.PersonPageRequest(t, handler, "/api/v1/people/nobody-at-all/nodes", personal)
	signedIn := apitest.PersonPageRequest(t, handler, "/api/v1/people/bob/nodes", personal)
	for _, answer := range []*httptest.ResponseRecorder{unknown, signedIn} {
		if answer.Code != http.StatusNotFound {
			t.Fatalf("an unknown login: status=%d body=%s, want 404", answer.Code, answer.Body.String())
		}
	}
	if unknown.Body.String() != signedIn.Body.String() {
		t.Fatalf("the two 404s differ:\n %s\n %s", unknown.Body.String(), signedIn.Body.String())
	}
	if body := unknown.Body.String(); strings.Contains(body, "nobody-at-all") || strings.Contains(body, "person") {
		t.Fatalf("the 404 tells the caller something: %s", body)
	}

	carol := testserver.PersonalTokenOwnedBy(t, database, "carol", model.ScopePerson)
	for _, own := range []*httptest.ResponseRecorder{
		apitest.PersonPageRequest(t, handler, "/api/v1/people/carol/nodes", carol),
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/people/Carol/nodes", nil, "carol"),
	} {
		if own.Code != http.StatusOK {
			t.Fatalf("carol reading her own page with no node: status=%d body=%s, want 200", own.Code, own.Body.String())
		}
		if read := apitest.DecodeBody[core.PersonNodesForTest](t, own); read.Person != "carol" || read.Total != 0 || len(read.Rows) != 0 {
			t.Fatalf("carol's own page with no node = %+v, want carol's page with no rows", read)
		}
	}
	if other := apitest.PersonPageRequest(t, handler, "/api/v1/people/carol/nodes", personal); other.Code != http.StatusNotFound ||
		other.Body.String() != unknown.Body.String() {
		t.Fatalf("alice reading carol's page with no node: status=%d body=%s, want the same 404 an unknown login reads",
			other.Code, other.Body.String())
	}
}

func followersAcrossTheBackfill(t *testing.T) {
	ctx := context.Background()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Followers", "Spec.\n")
	asker := map[string]any{"kind": "session", "id": "019a1c0c-1111-7000-8000-000000000001"}
	follower := "019a1c0c-1111-7000-8000-000000000002"
	opened := apitest.DecodeBody[model.Ask](t, apitest.Created(t, "a session's ask", apitest.SessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Who follows?", "actor": asker})))
	if followed := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v1/asks/"+opened.ID+"/followers/"+follower,
		map[string]any{"actor": map[string]any{"kind": "session", "id": follower}}); followed.Code != http.StatusNoContent {
		t.Fatalf("follow the ask as %s: status=%d body=%s", follower, followed.Code, followed.Body.String())
	}

	previousAsker, previousFollower := "019a1c0c-2222-7000-8000-000000000001", "019a1c0c-2222-7000-8000-000000000002"
	var previous string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question) values ($1, $2, 'Who followed before?') returning id::text
	`, issue.Key, `{"kind":"session","id":"`+previousAsker+`"}`).Scan(&previous); err != nil {
		t.Fatalf("write the previous release's ask: %v", err)
	}
	for _, session := range []string{previousAsker, previousFollower} {
		if _, err := database.Pool.Exec(ctx,
			`insert into ask_followers (ask_id, session_id) values ($1, $2)`, previous, session); err != nil {
			t.Fatalf("write the previous release's follower %s: %v", session, err)
		}
	}

	type answer struct{ edges, followers string }
	read := func(ask string) answer {
		t.Helper()
		edges := apitest.ReadGraph(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/ask/" + ask}, "kind": {"followed_by"}}).Edges
		encodedEdges, err := json.Marshal(edges)
		if err != nil {
			t.Fatalf("encode the followed_by edges of %s: %v", ask, err)
		}
		listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask+"/followers", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list the followers of %s: status=%d body=%s", ask, listed.Code, listed.Body.String())
		}
		return answer{edges: string(encodedEdges), followers: listed.Body.String()}
	}
	followedBy := func(ask string) []string {
		t.Helper()
		var sessions []string
		for _, edge := range apitest.ReadGraph(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/ask/" + ask}, "kind": {"followed_by"}}).Edges {
			sessions = append(sessions, edge.Node.Kind+":"+edge.Node.ID)
		}
		sort.Strings(sessions)
		return sessions
	}
	followerRows := func(ask string) []string {
		t.Helper()
		var sessions []string
		for _, row := range apitest.DecodeBody[api.AskFollowersReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask+"/followers", nil, "alice")).Followers {
			sessions = append(sessions, "session:"+row.SessionID)
		}
		sort.Strings(sessions)
		return sessions
	}

	apiBefore, previousBefore := read(opened.ID), read(previous)
	if got, want := followedBy(opened.ID), []string{"session:" + asker["id"].(string), "session:" + follower}; !slices.Equal(got, want) {
		t.Fatalf("the ask opened and followed through the API answers followed_by %v before the backfill, want %v", got, want)
	}
	if _, err := graphcensus.Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	apiAfter, previousAfter := read(opened.ID), read(previous)
	if apiAfter != apiBefore {
		t.Fatalf("the ask opened through the API reads differently after the backfill:\nbefore %+v\nafter  %+v", apiBefore, apiAfter)
	}
	if previousAfter.followers != previousBefore.followers {
		t.Fatalf("the previous release's ask lists other Follower rows after the backfill:\nbefore %s\nafter  %s",
			previousBefore.followers, previousAfter.followers)
	}
	if got, want := followedBy(previous), followerRows(previous); len(want) != 2 || !slices.Equal(got, want) {
		t.Fatalf("the previous release's ask answers followed_by %v after the backfill, want one edge per Follower row %v, as the previous release answered them",
			got, want)
	}
}

func routesBeforeThisChild(t *testing.T, table []core.ApiRouteForTest) []core.ApiRouteForTest {
	t.Helper()
	var rows []core.ApiRouteForTest
	for _, route := range table {
		if route.Method+" "+route.Pattern == personNodesRoute {
			continue
		}
		rows = append(rows, route)
	}
	if len(rows) < 100 {
		t.Fatalf("the table holds %d rows before this child, which is too few to be the table", len(rows))
	}
	return rows
}

func threeBadRequests(t *testing.T, inventory routeInventory) {
	issuer := apitest.NewServiceTokenIssuer(t)
	broker := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DashboardAssets:          testserver.HoldingSourceMap(apitest.StoredSourceMapName),
		CiStamps:                 testserver.StampedCIStamps{},
		Oidc:                     issuer.Verifier(t),
		ProjectRepositoryReaders: []core.ServiceSubject{{Subject: apitest.ProjectRepositoryReader}},
		Register:                 inventory.register,
	})
	reader := issuer.MintAs(t, apitest.ProjectRepositoryReader)
	handler, served := broker.Handler, broker.Served
	rows := routesBeforeThisChild(t, inventory.routes)

	for _, route := range rows {
		if route.Caller.Kind == routing.CallerNone {
			continue
		}
		response := apitest.PersonPageRequest(t, handler, apitest.RouteProbePath(route.Pattern), "")
		if route.Method != http.MethodGet {
			response = probeWithoutCredential(t, handler, route)
		}
		if refused, _ := testserver.AuthRefusal(response, route.Caller); !refused {
			t.Errorf("%s %s answers an anonymous caller %d %s, want a refusal",
				route.Method, route.Pattern, response.Code, apitest.FirstLine(response.Body.String()))
		}
	}

	owned := seedTwoProjects(t, broker)
	testserver.SetDefaultRepository(t, handler, "TEST", "acme/widgets")
	reasoning := reasoningCrossProject(owned)
	waitProbes := map[string]bool{workflowWaitDeclarationRoute: true, workflowWaitAcknowledgementRoute: true}
	var probed []string
	for _, route := range rows {
		name := route.Method + " " + route.Pattern
		if request, ours := reasoning[name]; ours {
			delete(reasoning, name)
			probed = append(probed, name)
			probeAcrossProjects(t, handler, name, request, owned)
			continue
		}
		waitRoute := name == workflowWaitDeclarationRoute || name == workflowWaitAcknowledgementRoute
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
			owned.wait.Probe(t, name, target, owned)
			continue
		}
		response := crossProjectRequest(t, handler, route, target, owned)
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
			if after := apitest.AsJSON(t, apitest.ListedAttestations(t, handler, "/api/v1", owned.issue)); after != owned.attestations {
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

	taskIssue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "An accepted task report for the traversal probe", "force": true}, "alice"))
	taskRig := testserver.TaskReportReadRig(t, broker, taskIssue.Key)
	worker := taskRig.Worker(t, "session-no-reach-worker")
	receipt := testserver.SeedTaskReportRead(t, taskRig, worker)
	run := "/api/v2/issues/" + taskIssue.Key + "/runs/" + receipt.Run
	liveIssue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "An eligible task launch for the traversal probe", "force": true}, "alice"))
	liveRig := testserver.TaskWorkflowRig{RouteTour: taskRig.RouteTour, Issue: apitest.TourIssue{Key: liveIssue.Key}, Daemon: taskRig.Daemon}
	liveRun, _ := testserver.SeedTaskLaunchRead(t, liveRig, worker)
	grant, executor := testserver.SeedOutsideTaskGrantRead(t, broker)
	signedReads := map[string]struct {
		target string
		caller testserver.TourCaller
	}{
		apitest.TaskLaunchReadRow:        {"/api/v2/issues/" + liveIssue.Key + "/runs/" + liveRun + "/launches/1", worker},
		apitest.RunReportReadRow:         {run + "/report", worker},
		apitest.ReceiptReadRow:           {run + "/reports/" + receipt.ID, worker},
		apitest.OutsideTaskGrantsReadRow: {"/api/v2/projects/" + core.LegionProjectOfForTest(grant.TeamIssue) + "/outside-task-grants", executor},
	}

	reportIssue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "A report for the traversal probe", "force": true}, "alice"))
	const reportBodyText = "A worker's report for the traversal probe"
	reportRead := testserver.SeedStepReportRead(t, broker, reportIssue.Key, "alice", `{"summary":"`+reportBodyText+`"}`)
	reportPaths := reportRead.Paths()
	otherWorker := testserver.NewReportReadWorker(t, broker, "TEST", "alice")

	if _, err := api.ServerHorizonForTest(served).Await(t.Context()); err != nil {
		t.Fatalf("await an event horizon above the seeded events: %v", err)
	}
	queries := routeProbeQueries(owned)
	queries[apitest.TaskLaunchReadRow] = url.Values{"task": {apitest.ReadProbeTask}}.Encode()
	read := func(route core.ApiRouteForTest, target string) *httptest.ResponseRecorder {
		switch route.Caller.Kind {
		case routing.CallerProjectRepositoryReader:
			return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, reader)
		case routing.CallerServiceAlone:
			request := apitest.NewDispatchRequest(t, route.Method, target, nil, "")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, testserver.CoveredRepositoriesReader)))
			return response
		}
		return apitest.DispatchRequest(t, handler, route.Method, target, nil, "alice")
	}
	answered := 0
	for _, route := range rows {
		if route.Method != http.MethodGet {
			continue
		}
		name := route.Method + " " + route.Pattern
		if reportTarget, found := reportPaths[name]; found {
			delete(reportPaths, name)
			sendReport := func(caller testserver.TourCaller, path string) *httptest.ResponseRecorder {
				return broker.Serve(caller.Broker.Presenting(t, route.Method, path, caller.Token, nil))
			}
			reportRead.RequireReceipt(t, reportTarget, sendReport(reportRead.Worker, reportTarget))
			refused := sendReport(otherWorker, reportTarget)
			apitest.RequireRefused(t, refused, http.StatusForbidden, apicode.RunReportForbidden.Name())
			if body := refused.Body.String(); strings.Contains(body, reportRead.ID) || strings.Contains(body, reportBodyText) {
				t.Errorf("%s discloses the receipt to another worker in its project: %s", name, body)
			}
			otherIssue := strings.Replace(reportTarget, reportRead.Issue, owned.issue, 1)
			apitest.RequireRefused(t, sendReport(reportRead.Worker, otherIssue), http.StatusNotFound, apicode.RunReportMissing.Name())
			apitest.RequireRefused(t, sendReport(reportRead.Worker, reportTarget+"?"+undeclaredTraversal(route)),
				http.StatusBadRequest, apicode.QueryKeyUnknown.Name())
		}
		probe, signed := signedReads[name]
		target := probe.target
		if signed {
			delete(signedReads, name)
		} else {
			target = seededProbePath(route.Pattern, owned)
		}
		if query, held := queries[name]; held {
			target += "?" + query
		}
		send := func(path string) *httptest.ResponseRecorder {
			if signed {
				return broker.Serve(probe.caller.Broker.Presenting(t, route.Method, path, probe.caller.Token, nil))
			}
			return read(route, path)
		}
		plain := send(target)
		walk := undeclaredTraversal(route)
		if bound, grows := growingReads[name]; grows && plain.Code < 400 {
			held, readRows := bound(plain.Body.Bytes())
			if !readRows {
				t.Errorf("%s answers %s at %s on its own, so no bound holds its traversal probe to the rows it read",
					name, answerShape(plain.Body.Bytes()), target)
				continue
			}
			walk = held + "&" + walk
		}
		walkedTarget := target + "?" + walk
		if _, held := queries[name]; held {
			walkedTarget = target + "&" + walk
		}
		walked := send(walkedTarget)
		if reason, exempt := routesNoSeedAnswers[name]; exempt {
			if plain.Code < 400 {
				t.Errorf("%s answers %d at %s, and routesNoSeedAnswers holds it as a route no seed answers (%s): take it off that list",
					name, plain.Code, target, reason)
			}
		} else if plain.Code >= 400 || signed && plain.Code != http.StatusOK {
			t.Errorf("%s answers %d at %s on its own, so its traversal probe reads no row: %s",
				name, plain.Code, target, apitest.FirstLine(plain.Body.String()))
		} else {
			answered++
			switch {
			case name == apitest.OutsideTaskGrantsReadRow:
				apitest.RequireOutsideRosterGrant(t, plain, grant)
			case signed:
				apitest.CheckSignedTaskRead(t, name, plain, receipt)
			}
		}
		if core.ApiRouteDecodedForTest(route) || name == apitest.OutsideTaskGrantsReadRow {
			code, _, _ := core.CodePairForTest(route.Version, apicode.QueryKeyUnknown)
			sent, _ := url.ParseQuery(walk)
			var refusal routing.QueryKeyUnknownBody
			_ = json.Unmarshal(walked.Body.Bytes(), &refusal)
			if declared := testserver.DeclaredQueryOf(route); walked.Code != http.StatusBadRequest || refusal.Code != code ||
				!sent.Has(refusal.Key) || !slices.Equal(refusal.Declared, declared) {
				t.Errorf("%s answers %d at %s with a traversal parameter, want 400 %s naming one of the words it was sent and %v: %s",
					name, walked.Code, target, code, declared, apitest.FirstLine(walked.Body.String()))
			}
			continue
		}
		if plain.Code != walked.Code {
			t.Errorf("%s answers %d at %s on its own and %d with a traversal parameter: %s",
				name, plain.Code, target, walked.Code, apitest.FirstLine(walked.Body.String()))
			continue
		}
		if before, after := answerShape(plain.Body.Bytes()), answerShape(walked.Body.Bytes()); before != after {
			t.Errorf("%s answers %s at %s on its own and %s with a traversal parameter",
				name, before, target, after)
		}
	}
	if len(signedReads) != 0 {
		t.Errorf("the route table did not send the seeded traversal probes for %v", slices.Sorted(maps.Keys(signedReads)))
	}
	if len(reportPaths) != 0 {
		t.Errorf("the traversal walk missed step report routes %v", slices.Sorted(maps.Keys(reportPaths)))
	}
	if answered < 60 {
		t.Fatalf("only %d read answered a row for the traversal probe, which is too few to prove anything", answered)
	}
	t.Logf("%d reads answered a row for the traversal probe", answered)
}

var routesNoSeedAnswers = map[string]string{
	"GET /api/v1/github/app-installation/{owner}/{repo}":                 "a GitHub App private key",
	"GET /api/v1/issues/{key}/subscribers":                               "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/artifacts/{id}/subscribers":                             "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/agents":                                                 "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/agents/states":                                          "an Envoy listener (ENVOY_URL)",
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest":                   "a handoff",
	"GET /api/v1/handoffs/{id}":                                          "a handoff",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}":                   "a session's own document",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": "a session's own document",
	"GET /api/v1/agents/{session_id}/stream/history":                     "a live session that answers its cursor through the agent stream relay (NATS)",
	"GET /api/v1/broadcasts/{id}":                                        "a broadcast",
	"GET /api/v1/credential-grants":                                      "the agent-secrets broker",
	"GET /api/v1/machine-logins":                                         "the agent-secrets broker",
	"GET /api/v1/signins":                                                "the agent-secrets broker",
	"GET /api/v1/projects/{key}/results":                                 "a stored result of a spec check, which a CI run's results token or Dispatch's read of a CI-results run writes, and the commit it is read by (?commit=)",
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail":                 "a repository the merge window serves (DISPATCH_MERGE_WINDOW_REPOS)",

	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "a GitHub App private key",
	"GET /api/v2/issues/{key}/subscribers":                     "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/artifacts/{id}/subscribers":                   "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents":                                       "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents/states":                                "an Envoy listener (ENVOY_URL)",
	"GET /api/v2/agents/{session_id}/stream/history":           "a live session that answers its cursor through the agent stream relay (NATS)",
	"GET /api/v2/agents/{session_id}/unsubscribe-requests":     "a session's bearer credential, which the probe's person is not",
	"GET /api/v2/handoffs/{id}":                                "a handoff",
	"GET /api/v2/going-requests/{id}/stream":                   "a going request's answer run",
	"GET /api/v2/broadcasts/{id}":                              "a broadcast",
	"GET /api/v2/credential-grants":                            "the agent-secrets broker",
	"GET /api/v2/merge-bot/groups":                             "the required repo/day query, which routeProbeQueries omits, so this probe never reaches the recorded-group read",
	"GET /api/v2/merge-bot/shadow":                             "the required repo/day query, which routeProbeQueries omits, so this probe never reaches the records or GitHub reads",
	"GET /api/v2/credential-requests":                          "the agent-secrets broker",
	"GET /api/v2/machine-logins":                               "the agent-secrets broker",
	"GET /api/v2/me/signins":                                   "the agent-secrets broker",
	"GET /api/v2/artifacts/{id}/changes":                       "two stored versions of one document",
	"GET /api/v2/projects/{key}/exclusion-roster":              "a configured read-only broker service, which the probe's person is not",

	"GET /api/v1/definitions/{id}":        "a definition of alice's, which only a Define on a model group writes",
	"GET /api/v2/definitions/{id}":        "a definition of alice's, which only a Define on a model group writes",
	"GET /api/v1/definitions/{id}/stream": "a definition of alice's, which only a Define on a model group writes",
	"GET /api/v2/definitions/{id}/stream": "a definition of alice's, which only a Define on a model group writes",

	"GET /api/v1/me/github-account": "a verified browser principal, which a header identity never names",
	"GET /api/v2/me/github-account": "a verified browser principal, which a header identity never names",

	"GET /api/v1/members":                      "an administrator (DISPATCH_ADMINS), which the probe's person is not",
	"GET /api/v2/members":                      "an administrator (DISPATCH_ADMINS), which the probe's person is not",
	"GET /api/v1/access/person":                "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/access/person":                "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v1/projects/{key}/membership":    "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v2/projects/{key}/membership":    "a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names, which the probe's person is not",
	"GET /api/v1/projects/{key}/privacy-state": "a listed privacy store, which the probe's person is not",
	"GET /api/v2/projects/{key}/privacy-state": "a listed privacy store, which the probe's person is not",

	"GET /api/v1/request-keys/{key}/received": "a keyed request whose body this process is still reading",
	"GET /api/v2/request-keys/{key}/received": "a keyed request whose body this process is still reading",
}

func routeProbeQueries(owned crossProject) map[string]string {
	spec := "dispatch://" + owned.issue + "/spec"
	referenceReads := url.Values{"read": {
		"/api/v1/issues/" + owned.issue + "/summary",
		"/api/v1/asks/" + owned.ask,
		"/api/v1/comments/" + owned.comment,
		"/api/v1/references/questions?" + url.Values{"kind": {"comment"}, "id": {owned.comment}}.Encode(),
	}}.Encode()
	now := time.Now().UTC()
	searchedWindow := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	stampQuery := url.Values{
		"issue": {owned.issue}, "owner": {"acme"}, "repo": {"widgets"},
		"number": {"17"}, "sha": {strings.Repeat("a", 40)},
	}.Encode()
	return map[string]string{
		"GET /api/v1/search-records":               searchedWindow,
		"GET /api/v1/search":                       url.Values{"q": {"project"}}.Encode(),
		"GET /api/v1/search/results":               url.Values{"q": {"project"}}.Encode(),
		"GET /api/v1/references":                   url.Values{"to": {"dispatch://" + owned.issue}}.Encode(),
		"GET /api/v1/references/questions":         url.Values{"kind": {"comment"}, "id": {owned.comment}}.Encode(),
		"GET /api/v1/reference-reads":              referenceReads,
		"GET /api/v1/reference-targets":            url.Values{"ref": {"dispatch://" + owned.issue, spec}}.Encode(),
		"GET /api/v1/block-links":                  url.Values{"from": {spec}, "to": {spec}}.Encode(),
		"GET /api/v1/lenses":                       url.Values{"on": {spec}}.Encode(),
		"GET /api/v1/issues/resolve":               url.Values{"ref": {owned.issue}}.Encode(),
		"GET /api/v1/asks/open":                    url.Values{"project": {"TEST"}}.Encode(),
		"GET /api/v1/credential-requests":          url.Values{"approver": {"me"}}.Encode(),
		"GET /api/v1/near-copy-checks":             url.Values{"project": {"TEST"}}.Encode(),
		"GET /api/v1/deploys":                      url.Values{"repo": {owned.deployRepo}}.Encode(),
		"GET /api/v1/ci-verification":              stampQuery,
		"GET /api/v1/artifacts/{id}/changes":       url.Values{"from": {"1"}, "to": {"2"}}.Encode(),
		"GET /api/v1/agents/known":                 url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
		"GET /api/v1/agents/states":                url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
		"GET /api/v1/agents/pods":                  url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
		"GET /api/v1/issues/{key}/handoffs/bodies": url.Values{"ids": {"00000000-0000-0000-0000-000000000001"}}.Encode(),

		"GET /api/v2/search-results":        url.Values{"q": {"project"}}.Encode(),
		"GET /api/v2/references":            url.Values{"to": {"dispatch://" + owned.issue}}.Encode(),
		"GET /api/v2/reference-reads":       referenceReads,
		"GET /api/v2/reference-targets":     url.Values{"ref": {"dispatch://" + owned.issue}}.Encode(),
		"GET /api/v2/block-links":           url.Values{"from": {spec}, "to": {spec}}.Encode(),
		"GET /api/v2/lenses":                url.Values{"on": {spec}}.Encode(),
		"GET /api/v2/nodes":                 url.Values{"person": {"alice"}}.Encode(),
		"GET /api/v2/known-sessions":        url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
		"GET /api/v2/agents/states":         url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
		"GET /api/v2/agents/pods":           url.Values{"id": {apitest.SessionActor()["id"].(string)}}.Encode(),
		"GET /api/v2/deploys":               url.Values{"repo": {owned.deployRepo}}.Encode(),
		"GET /api/v2/ci-verification":       stampQuery,
		"GET /api/v2/search-records":        searchedWindow,
		"GET /api/v2/events/pages":          url.Values{"issue": {owned.issue}}.Encode(),
		"GET /api/v2/merge-bot/staging":     url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/merge-bot/tree-checks": url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/merge-bot/journal":     url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/workflow-changes":      url.Values{"day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/repositories/{owner}/{repo}/forward-merge": url.Values{
			"base": {"main"},
			"from": {"1111111111111111111111111111111111111111"},
			"to":   {"2222222222222222222222222222222222222222"},
		}.Encode(),
		"GET /api/v2/merge-window/decisions": url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/merge-window/labels":    url.Values{"repo": {"acme/widgets"}, "day": {"2026-12-07"}}.Encode(),
		"GET /api/v2/design-gate-changes":    url.Values{"day": {"2026-12-07"}}.Encode(),

		"GET /api/v1/agents/{session_id}/stream/history": url.Values{"before": {"probe"}}.Encode(),
		"GET /api/v2/agents/{session_id}/stream/history": url.Values{"before": {"probe"}}.Encode(),
		"GET /api/v1/words": url.Values{"reader": {"alice"}}.Encode(),
		"GET /api/v2/words": url.Values{"reader": {"alice"}}.Encode(),
		"GET /api/v1/projects/{key}/legion/observations": searchedWindow,
		"GET /api/v2/projects/{key}/legion/observations": searchedWindow,

		"GET /api/v1/repositories/{owner}/{repo}/snippet": url.Values{"blob": {"main/main.go"}, "from": {"1"}}.Encode(),
		"GET /api/v2/repositories/{owner}/{repo}/snippet": url.Values{"blob": {"main/main.go"}, "from": {"1"}}.Encode(),
	}
}

var growingReads = map[string]func(answered []byte) (string, bool){
	"GET /api/v1/events/log":            eventLogBound,
	"GET /api/v1/issues/{key}/events":   eventFeedBound,
	"GET /api/v1/artifacts/{id}/events": eventFeedBound,
}

func eventFeedBound(answered []byte) (string, bool) {
	var events []struct {
		Seq int `json:"seq"`
	}
	if err := json.Unmarshal(answered, &events); err != nil || len(events) == 0 {
		return "", false
	}
	newest := 0
	for _, event := range events {
		newest = max(newest, event.Seq)
	}
	return url.Values{"before": {strconv.Itoa(newest + 1)}}.Encode(), true
}

func eventLogBound(answered []byte) (string, bool) {
	var events []json.RawMessage
	if err := json.Unmarshal(answered, &events); err != nil || len(events) == 0 {
		return "", false
	}
	return url.Values{"limit": {strconv.Itoa(len(events))}}.Encode(), true
}

func seededProbePath(pattern string, owned crossProject) string {
	path := pattern
	for _, replacement := range []struct{ from, to string }{
		{"/issues/{key}/artifacts/{slug}", "/issues/" + owned.issue + "/artifacts/" + owned.slug},
		{"/projects/{key}/artifacts/{slug}", "/projects/TEST/artifacts/" + owned.documentSlug},
		{"/projects/{key}", "/projects/TEST"},
		{"/issues/{key}", "/issues/" + owned.issue},
		{"/comments/{id}", "/comments/" + owned.comment},
		{"/asks/{id}", "/asks/" + owned.ask},
		{"/messages/{id}", "/messages/" + owned.message},
		{"/artifacts/{id}", "/artifacts/" + owned.document},
		{"/documents/{id}", "/documents/" + owned.document},
		{"/priorities/{id}", "/priorities/" + owned.priority},
		{"/near-copy-checks/{id}", "/near-copy-checks/" + owned.nearCopyCheck},
		{"{block_id}", owned.documentBlock},
		{"/me/marks/{kind}/{id}", "/me/marks/issue/" + owned.issue},
		{"/source-maps/{file}", "/source-maps/" + apitest.StoredSourceMapName},
		{"/going-runs/{id}", "/going-runs/" + owned.goingRun},
		{"/agents/{session_id}/stream/history", "/agents/" + apitest.PlannerSessionID + "/stream/history"},
	} {
		path = strings.ReplaceAll(path, replacement.from, replacement.to)
	}
	return apitest.RouteProbePath(path)
}

func undeclaredTraversal(route core.ApiRouteForTest) string {
	declared := testserver.DeclaredQueryOf(route)
	query := url.Values{}
	for _, word := range traversalWords {
		if !slices.Contains(declared, word) {
			query.Set(word, "comment")
		}
	}
	return query.Encode()
}

func probeWithoutCredential(t *testing.T, handler http.Handler, route core.ApiRouteForTest) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), route.Method,
		apitest.RouteProbePath(route.Pattern), strings.NewReader(testserver.RouteProbeBody(route)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func routeProbeBodyValue(route core.ApiRouteForTest) any {
	if route.Method == http.MethodGet {
		return nil
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(testserver.RouteProbeBody(route)), &body); err != nil {
		return nil
	}
	return body
}

type crossProject struct {
	otherKey, otherIssue                           string
	issue, comment, ask                            string
	artifact, slug, block                          string
	message, document, documentSlug, documentBlock string
	step, retro, plan                              string
	priority                                       string
	architectureSource                             string
	specSource                                     string
	nearCopyCheck                                  string
	deployRepo                                     string
	attestationKey, attestations                   string
	goingRun                                       string
	wait                                           crossProjectWait
	tradeoff, premortem, constraint                lensOrConstraint
}

type crossProjectWait struct {
	tour            *testserver.RouteTour
	architect       testserver.TourCaller
	otherArchitect  testserver.TourCaller
	id              string
	declaration     workflowstore.WorkflowWaitDeclaration
	acknowledgement api.WorkflowWaitAcknowledgementForTest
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
				"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: session}},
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
		acknowledgement: api.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"},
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

func (wait crossProjectWait) Probe(t *testing.T, name, target string, owned crossProject) {
	t.Helper()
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
	absent := testserver.PeopleRequest(t, wait.tour, http.MethodPut, absentTarget, wait.otherArchitect, absentBody)
	response := testserver.PeopleRequest(t, wait.tour, http.MethodPut, target, wait.otherArchitect, body)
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
		issue: issue.Key, artifact: issue.PrimaryArtifactID, slug: design.Slug,
	}
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "A comment of this project."}, "alice"))
	owned.comment = comment.ID
	owned.ask = apitest.CreateIssueAsk(t, handler, issue.Key, "A question of this project?")
	owned.block = testserver.FirstBlockOf(t, handler, issue.PrimaryArtifactID)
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
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Notes", "# Notes\n\nA passage of the project's own document.\n")
	owned.document, owned.documentSlug = document.ID, document.Slug
	if revised := apitest.UploadDocument(t, handler, "/api/v1/projects/TEST", "Notes",
		"# Notes\n\nA passage of the project's own document, revised.\n"); revised.Version.Number != 2 {
		t.Fatalf("the project document's second upload = version %d, want 2", revised.Version.Number)
	}
	owned.documentBlock = testserver.FirstBlockOf(t, handler, document.ID)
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
	owned.priority = apitest.CreateTestPriority(t, handler, map[string]any{"title": "A priority of the deployment"}, "alice").ID
	owned.deployRepo = "acme/widgets"
	apitest.PostDeploy(t, handler, map[string]any{"repo": owned.deployRepo, "program": "worker", "commit": apitest.HeadCommit}, http.StatusCreated)
	attested := apitest.NamedAttestationPath("/api/v1", issue.Key, owned.deployRepo+"/7")
	apitest.RequireAttestationResponse(t, apitest.SessionRequest(t, handler, http.MethodPut, attested, apitest.AttestationBody(apitest.DaemonSessionOf("TEST"), owned.step, "pass")))
	owned.attestationKey = strings.TrimPrefix(attested, "/api/v1/issues/"+issue.Key+"/pull-request-attestations/")
	owned.attestations = apitest.AsJSON(t, apitest.ListedAttestations(t, handler, "/api/v1", issue.Key))
	owned.goingRun = apitest.StartCommandBarRun(t, handler, "alice")
	if stopped := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.CommandBarRuns+"/"+owned.goingRun+"/state",
		map[string]string{"state": "stopped"}, "alice"); stopped.Code != http.StatusOK {
		t.Fatalf("stop the seeded command-bar run: status=%d body=%s", stopped.Code, stopped.Body.String())
	}
	seedGoingPlan(t, database, owned.goingRun, owned.issue)
	checks := apitest.DecodeBody[model.NearCopyChecksPage](t, apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/near-copy-checks?project=TEST", nil, "alice"))
	if len(checks.Checks) == 0 {
		t.Fatalf("the project's creates left no near-copy check record, so its read by id has no row to answer")
	}
	owned.nearCopyCheck = checks.Checks[0].ID
	reasoned := func(path string, body map[string]any) lensOrConstraint {
		t.Helper()
		written := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+path, body, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("seed %s: status=%d body=%s", path, written.Code, written.Body.String())
		}
		node := apitest.DecodeBody[struct {
			Address string `json:"address"`
			ID      string `json:"id"`
		}](t, written)
		return lensOrConstraint{address: node.Address, id: node.ID}
	}
	spec := "dispatch://" + issue.Key + "/spec"
	owned.tradeoff = reasoned("/lenses", map[string]any{"on": spec, "kind": "trade-off"})
	owned.premortem = reasoned("/lenses", map[string]any{"on": spec, "kind": graphstore.LensKindPreMortem})
	owned.constraint = reasoned("/constraints", map[string]any{"standard": "A standard of this project", "reference": "Its own notes"})
	if proposed := apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+apitest.NodePath(owned.tradeoff.storeAddress(), "state"),
		map[string]any{"state": graphstore.StateProposed}, "alice"); proposed.Code != http.StatusOK {
		t.Fatalf("seed the proposed trade-off analysis: status=%d body=%s", proposed.Code, proposed.Body.String())
	}
	apitest.NameLegionDaemon(t, handler, "TEST", "http://legion.invalid:13370")
	sampled := time.Now().UTC()
	apitest.SeedLegionObservation(t, database, "TEST", issue.Key, legion.FieldPhase, `"implementing"`, sampled)
	apitest.SeedLegionRead(t, database, "TEST", sampled, "")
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
	under := "/api/v1/issues/" + owned.otherIssue
	node := func(of lensOrConstraint, route string) string {
		return under + apitest.NodePath(of.storeAddress(), route)
	}
	return map[string]reasoningProbe{
		"POST /api/v1/issues/{key}/lenses": {target: under + "/lenses", refused: "NOT_FOUND",
			body: map[string]any{"on": "dispatch://" + owned.issue + "/spec", "kind": "trade-off"}},
		"POST /api/v1/issues/{key}/risks": {target: under + "/risks", refused: "NOT_FOUND", body: map[string]any{
			"lens": owned.premortem.address, "heading": "A failure.", "early_warning": "A sign.", "prevention": "A guard.",
		}},
		"POST /api/v1/issues/{key}/nodes/{id}/findings": {target: node(owned.tradeoff, "findings"), refused: "NOT_FOUND",
			body: map[string]any{"text": "A finding written under another project's issue."}},
		"POST /api/v1/issues/{key}/nodes/{id}/pointers": {target: node(owned.tradeoff, "pointers"), refused: "NOT_FOUND",
			body: map[string]any{"kind": graphstore.TupleHasKind, "action": "retarget", "from": "trade-off", "to": "botec"}},
		"POST /api/v1/issues/{key}/nodes/{id}/state": {target: node(owned.premortem, "state"), refused: "NOT_FOUND",
			body: map[string]any{"state": graphstore.StateOvertaken}},
		"POST /api/v1/issues/{key}/nodes/{id}/settle": {target: node(owned.tradeoff, "settle"), refused: "NOT_FOUND",
			body: map[string]any{}},
		"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": {
			target: under + "/artifacts/" + owned.slug + "/premortem-convert", refused: "ARTIFACT_NOT_FOUND",
			body: map[string]any{"prevented_by": []any{}, "dry_run": true},
		},
		"POST /api/v1/issues/{key}/constraints": {target: under + "/constraints",
			body: map[string]any{"standard": "A standard of the other project", "reference": "Its notes"}},
		"GET /api/v1/issues/{key}/constraints": {target: under + "/constraints"},
		"GET /api/v1/issues/{key}/proposed":    {target: under + "/proposed"},
	}
}

func probeAcrossProjects(t *testing.T, handler http.Handler, route string, request reasoningProbe, owned crossProject) {
	t.Helper()
	method, _, _ := strings.Cut(route, " ")
	var body any
	if request.body != nil {
		body = request.body
	}
	response := apitest.DispatchRequest(t, handler, method, request.target, body, "alice")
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

func crossProjectRequest(t *testing.T, handler http.Handler, route core.ApiRouteForTest, target string, owned crossProject) *httptest.ResponseRecorder {
	t.Helper()
	switch unversionedRoute(route) {
	case "PUT /issues/{key}/steps/{id}", "PUT /issues/{key}/steps/{id}/commit-set":
		return apitest.SessionRequest(t, handler, route.Method, target, map[string]any{"actor": apitest.DaemonSessionOf(owned.otherKey)})
	case "PUT /issues/{key}/steps/{id}/rating":
		return apitest.SessionRequest(t, handler, route.Method, target, map[string]any{
			"actor": apitest.DaemonSessionOf(owned.otherKey), "rating": 3, "rating_reason": "A rating under another project's key.",
		})
	case "PUT /issues/{key}/steps/{id}/experiment":
		return apitest.SessionRequest(t, handler, route.Method, target, map[string]any{
			"actor": apitest.DaemonSessionOf(owned.otherKey), "experiment": "planning", "variant": "b",
		})
	case "PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}":
		return apitest.SessionRequest(t, handler, route.Method, target, apitest.AttestationBody(apitest.DaemonSessionOf(owned.otherKey), uuid.NewString(), "fail"))
	case "PUT /issues/{key}/plans/{id}":
		return apitest.SessionRequest(t, handler, route.Method, target, apitest.DefaultPlanBody(apitest.DaemonSessionOf(owned.otherKey), 1))
	case "POST /issues/{key}/artifacts/{slug}/versions", "POST /projects/{key}/artifacts/{slug}/versions":
		return apitest.DispatchRequest(t, handler, route.Method, target, map[string]any{"summary": "A version under another project's key."}, "alice")
	}
	return apitest.DispatchRequest(t, handler, route.Method, target, routeProbeBodyValue(route), "alice")
}

func unversionedRoute(route core.ApiRouteForTest) string {
	return route.Method + " " + strings.TrimPrefix(route.Pattern, core.VersionPrefixForTest(route.Version))
}

func answerShape(body []byte) string {
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		return "not JSON"
	}
	switch value := answer.(type) {
	case map[string]any:
		return "{" + strings.Join(slices.Sorted(maps.Keys(value)), ",") + "}"
	case []any:
		return fmt.Sprintf("[%d rows]", len(value))
	default:
		return fmt.Sprintf("%T", answer)
	}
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
		values ('telepathy', 'a-kind-no-build-knows', 'telepathy', 'project', 'live', now(), '{}'::jsonb, 0)`); err != nil {
		t.Fatalf("write a node of an unknown kind: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values
			('telepathy', 'a-kind-no-build-knows', 'mentions', 'issue', $1),
			('issue', $1, 'mentions', 'telepathy', 'a-kind-no-build-knows')`, issue.Key); err != nil {
		t.Fatalf("write the edges of an unknown kind: %v", err)
	}
	var listed int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_edges
		where (from_kind = 'telepathy' and to_kind = 'issue' and to_id = $1)
		   or (from_kind = 'issue' and from_id = $1 and to_kind = 'telepathy')`, issue.Key).Scan(&listed); err != nil {
		t.Fatalf("read the unknown kind's edges out of graph_edges: %v", err)
	}
	if listed != 2 {
		t.Fatalf("graph_edges holds %d of the two edges of the unknown kind, so the read below never meets them", listed)
	}
	if after := read("beside an unknown kind"); after != now {
		t.Fatalf("the unknown kind changed the read:\n before %v\n after  %v", now, after)
	}

	other := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "TEST", "title": "An issue this build addresses", "spec": "Other.\n"}, "alice"))
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('issue', $1, 'mentions', 'issue', $2)`,
		other.Key, issue.Key); err != nil {
		t.Fatalf("write an edge of a known kind: %v", err)
	}
	if known := read("beside a known kind"); known[0] == now[0] {
		t.Fatalf("an edge from an issue this build addresses left the read unchanged, so the comparison above read nothing the refs table holds:\n %s", known[0])
	}
}
