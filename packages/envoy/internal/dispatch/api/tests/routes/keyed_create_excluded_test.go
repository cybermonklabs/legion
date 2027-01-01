//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var createProofUnchanging = map[string]bool{
	"POST /api/v1/artifacts/{id}/restores":             true,
	"POST /api/v2/artifacts/{id}/restores":             true,
	"POST /api/v1/issues/{key}/results/dry-run":        true,
	"POST /api/v2/issues/{key}/results/dry-run":        true,
	"POST /api/v1/issues/{key}/result-carries/dry-run": true,
	"POST /api/v2/issues/{key}/result-carries/dry-run": true,
	"POST /api/v1/markdown/file-round-trip":            true,
	"POST /api/v1/markdown/round-trip":                 true,
	"POST /api/v2/markdown-file-round-trips":           true,
	"POST /api/v2/markdown-round-trips":                true,
	"POST /api/v1/credential-requests/machine-lookup":  true,
	"POST /api/v2/machine-login-lookups":               true,
	"POST /api/v1/projects/{key}/related":              true,
	"POST /api/v2/projects/{key}/related-searches":     true,
}

var createProofIdleSteps = map[string]bool{
	"POST /agents/{session_id}/interrupts":                               true,
	"DELETE /me/github-account":                                          true,
	"PUT /members/{email}":                                               true,
	"PATCH /me/marks: the narrowing read":                                true,
	"PATCH /me/marks: the narrowing dismissed":                           true,
	"PATCH /me/marks: the narrowing put back":                            true,
	"PATCH /me/marks/{kind}/{id}: message":                               true,
	"PATCH /me/marks/{kind}/{id}: message dismissed as the page drew it": true,
	"PATCH /me/marks/{kind}/{id}: thread put back":                       true,
	"PATCH /me/marks/{kind}/{id}: ask un-snoozed":                        true,
	"POST /issues/{key}/role-failures: a failure the issue holds":        true,
}

func createProofArm(t *testing.T, route core.ApiRouteForTest, request testserver.TourRequest) (arm string, union bool) {
	t.Helper()
	switch route.Body.Kind {
	case core.BodyStateUnionForTest:
		arm, _ = createProofObject(t, request.Body)["state"].(string)
		return arm, true
	case core.BodyKindUnionForTest:
		return request.Path["kind"], true
	}
	return "", false
}

func createProofExcludedCalls(routes []core.ApiRouteForTest) []createProofFixture {
	reasons, own := createProofNonCreates(), map[string][]createProofFixture{}
	for _, call := range slices.Concat(createProofUntouredCalls(), brokerExcludedCalls()) {
		own[call.Route] = append(own[call.Route], call)
	}
	var calls []createProofFixture
	for _, route := range routes {
		if !usecases.KeyedMethodForTest(route) {
			continue
		}
		name, toured := route.Method+" "+route.Pattern, createProofTourName(route)
		if !slices.ContainsFunc(own[name], func(call createProofFixture) bool { return call.SetupBroker != nil }) {
			for _, step := range testserver.TourSteps() {
				reason := reasons[name]
				if createProofNonCreatingSteps[toured+": "+step.Name] != "" {
					reason = createProofNonCreatingSteps[toured+": "+step.Name]
				}
				described := strings.TrimSuffix(toured+": "+step.Name, ": ")
				if reason == "" || step.Method+" "+step.Pattern != toured || step.Status < 200 || step.Status >= 300 ||
					createProofIdleSteps[described] || route.Pattern == "/api/v1/me/inbox/dismiss" || route.Pattern == "/api/v1/me/inbox/read" ||
					strings.HasPrefix(route.Pattern, "/api/v1/issues/{key}/nodes/{id}/") {
					continue
				}
				call := createProofFixture{Route: name, Variant: step.Name, Status: step.Status, Setup: step.SetupMethod, Excluded: reason}
				if word, _, _ := strings.Cut(step.Name, " "); route.Body.Arms[word] != nil {
					call.Arm = word
				} else if len(route.Body.Arms) == 1 {
					call.Arm = slices.Collect(maps.Keys(route.Body.Arms))[0]
				}
				calls = append(calls, call)
			}
		}
		for _, call := range own[name] {
			call.Excluded = reasons[name]
			if call.Excluded == "" {
				call.Excluded = createProofNonCreatingArms[name][call.Arm]
			}
			calls = append(calls, call)
		}
	}
	for index := range calls {
		calls[index].Variant = strings.TrimSpace("creates nothing " + calls[index].Variant)
	}
	// Each part of the proof builds this list and takes its share, so the order has to be the same each time.
	slices.SortFunc(calls, func(a, b createProofFixture) int {
		return strings.Compare(a.Route+"/"+a.Variant, b.Route+"/"+b.Variant)
	})
	return calls
}

func createProofExcludedCall(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest, call createProofFixture, request testserver.TourRequest, broker *pgxpool.Pool) {
	t.Helper()
	createProofQuiet(t, tour)
	if createProofUnchanging[call.Route] {
		// The search index takes up waiting texts at any time, and that would count as a change by the call.
		apitest.DrainSearchItems(t, t.Context(), tour.Database)
	}
	sources := createProofSources(t, tour, broker, call.Stores)
	before, digests := createProofRows(t, sources), apitest.DatabaseFingerprint(t, tour.Database)
	answer := tour.Send(t, route, request, uuid.NewString())
	succeeded := answer.Code >= 200 && answer.Code < 300
	if answer.Code != call.Status && (route.Version != core.ApiV1ForTest || !succeeded || call.Status >= 300) {
		t.Fatalf("the excluded route answered %d %s, want %d", answer.Code, answer.Body.String(), call.Status)
	}
	createProofQuiet(t, tour)
	after := createProofRows(t, sources)
	_, problems, _, _ := createProofStored(call.Stores, before, after)
	tuples := map[string]int{}
	named := strings.FieldsFunc(call.Excluded, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) })
	for _, row := range createProofNewRows(before, after) {
		if row.counted() == row.Table || row.Body["asserted"] == false {
			continue
		}
		tuples[row.counted()]++
		if kind := createProofText(row.Body["kind"]); !slices.Contains(named, kind) {
			problems = append(problems, fmt.Sprintf("the excluded route stored %v of the kind %s, which its reason does not name", row, kind))
		}
	}
	changed := createProofChangedTables(digests, apitest.DatabaseFingerprint(t, tour.Database))
	if !reflect.DeepEqual(before, after) && len(changed) == 0 {
		changed = []string{"broker"}
	}
	if (len(changed) == 0) != createProofUnchanging[call.Route] {
		problems = append(problems, fmt.Sprintf("the call changed the tables %v; a call that has nothing to do proves nothing about the route", changed))
	}
	for _, problem := range problems {
		t.Error(problem)
	}
	evidence, err := json.Marshal(map[string]any{"scenario": call.Route + "/" + call.Variant, "status": answer.Code, "reason": call.Excluded, "changed": changed, "tuples": tuples})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("keyed-create-excluded %s", evidence)
}

func createProofChangedTables(before, after map[string]string) []string {
	var changed []string
	for _, table := range slices.Sorted(maps.Keys(after)) {
		if before[table] != after[table] && table != "request_keys" && table != "request_key_steps" && table != "dpop_proofs" {
			changed = append(changed, table)
		}
	}
	return changed
}

// createProofReply leaves bob's reply to alice in her inbox.
func createProofReply(t *testing.T, tour *testserver.RouteTour) apitest.TourIssue {
	t.Helper()
	issue := tour.Issue(t)
	root := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{"body": "Ready to merge?"}, "alice")
	apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{"body": "The checks passed.", "reply_to": root.ID}, "bob")
	return issue
}

func createProofUntouredCalls() []createProofFixture {
	calls := []createProofFixture{
		{
			Route: "POST /api/v1/issues/{key}/nodes/{id}/settle", Variant: "proposed-lens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue, lens := createProofLens(t, tour)
				apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+apitest.NodePath(lens, "state"),
					map[string]any{"state": graphstore.StateProposed}, http.StatusOK)
				return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key, "id": lens}, As: testserver.TourPerson("alice")}
			},
		},
		{
			Route: "POST /api/v1/issues/{key}/nodes/{id}/state", Variant: "overtaken-lens", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue, lens := createProofLens(t, tour)
				return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key, "id": lens},
					Body: map[string]any{"state": graphstore.StateOvertaken}, As: testserver.TourPerson("alice")}
			},
		},
		{
			Route: "PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement", Variant: "answered-wait", Status: http.StatusOK,
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				f := createProofPeople(t)
				ask, wait := f.Wait(t)
				f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
				answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
				return f.Tour, testserver.TourRequest{Path: map[string]string{"key": f.Issue.Key, "id": wait}, As: f.Architect,
					Body: apilegion.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"}}
			},
		},
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		calls = append(calls, createProofFixture{
			Route: "POST " + version + "/artifacts/{id}/restores", Variant: "refused", Status: http.StatusConflict,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				return tour, testserver.TourRequest{Path: map[string]string{"id": tour.Issue(t).Document}, As: testserver.TourPerson("alice")}
			},
		})
	}
	for path, through := range map[string]string{
		"dismiss": "dismiss_through", "dismiss-by-type": "dismiss_through", "read": "read_through", "read-by-type": "read_through",
	} {
		calls = append(calls, createProofFixture{
			Route: "POST /api/v1/me/inbox/" + path, Variant: "a-reply", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue := createProofReply(t, tour)
				body := map[string]any{"project": []string{tour.ProjectOf(t, issue)}, through: time.Now().UTC().Format(time.RFC3339Nano)}
				if strings.HasSuffix(path, "-by-type") {
					body["type"] = []string{"comment"}
				}
				return tour, testserver.TourRequest{Body: body, As: testserver.TourPerson("alice")}
			},
		})
	}
	for variant, set := range map[string]string{"a-reply-read": "read_through", "a-reply-dismissed": "dismissed_through"} {
		calls = append(calls, createProofFixture{
			Route: "PATCH /api/v2/me/marks", Variant: variant, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				createProofReply(t, tour)
				return tour, testserver.TourRequest{As: testserver.TourPerson("alice"), Body: map[string]any{
					"filter": map[string]any{"kind": []string{"reply"}}, "set": map[string]any{set: time.Now().UTC().Format(time.RFC3339Nano)},
				}}
			},
		})
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		calls = append(calls, createProofFixture{
			Route: "POST " + version + "/agents/{session_id}/interrupts", Variant: "withdraws-a-message", Status: http.StatusOK,
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				stream := agentstream.NewMemory()
				listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{apitest.InterruptTestSession: {Title: "stop target", Capabilities: []string{"steer"}}})
				handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: listener.Url})
				message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
				apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID)
				return &testserver.RouteTour{Handler: handler, Database: database, Served: served}, testserver.TourRequest{
					Path: map[string]string{"session_id": apitest.InterruptTestSession}, Body: map[string]any{"turn_id": "turn"}, As: testserver.TourPerson("alice"),
				}
			},
		})
	}
	return append(calls,
		createProofFixture{
			Route: "DELETE /api/v2/me/github-account", Variant: "linked-account", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				apitest.OutsidePerson(apitest.TourPrincipalLogin).Must(t, tour.Handler, http.MethodGet, "/api/v2/me", nil, http.StatusOK)
				apitest.SeedExec(t, tour.Database, "a linked GitHub account", `insert into github_connections
					(issuer, subject, state, github_user_id, github_login, access_token) values ($1, $2, 'connected', 10, 'alice-gh', 'gh1:never-opened')`,
					apitest.TourPrincipal.Issuer, apitest.TourPrincipal.Subject)
				return tour, testserver.TourRequest{As: testserver.TourVerifiedPerson()}
			},
		},
		createProofFixture{
			Route: "PUT /api/v2/members/{email}", Variant: "restricted-made-full", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				testserver.SeedMember(t, tour.Database, (*api.ServerDepsForTest(tour.Served)), "keyed-member@example.com", "restricted", "")
				return tour, testserver.TourRequest{Path: map[string]string{"email": "keyed-member@example.com"}, Body: map[string]any{"member_kind": "full"}, As: testserver.TourPerson("alice")}
			},
		},
		createProofFixture{
			Route: "PATCH /api/v2/me/marks/{kind}/{id}", Variant: "answered-message", Arm: "message", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				id := tour.DirectMessage(t)
				reply := apitest.DecodeBody[model.Message](t, apitest.SessionRequest(t, tour.Handler, http.MethodPost, "/api/v1/messages/"+id+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}, "attempt": 1, "body": "The tour goes north.",
				})).ID
				return tour, testserver.TourRequest{Path: map[string]string{"kind": "message", "id": id}, As: testserver.TourPerson("alice"),
					Body: map[string]any{"dismissed": true, "newest_reply": reply, "unread_replies": []string{reply}}}
			},
		},
	)
}

func createProofLens(t *testing.T, tour *testserver.RouteTour) (issue apitest.TourIssue, address string) {
	t.Helper()
	issue = tour.Issue(t)
	created := apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses",
		map[string]any{"on": "dispatch://" + issue.Key + "/spec", "kind": "botec"}, http.StatusCreated)
	return issue, "lens/" + apitest.DecodeBody[apiissues.LensInvokedForTest](t, created).ID
}
