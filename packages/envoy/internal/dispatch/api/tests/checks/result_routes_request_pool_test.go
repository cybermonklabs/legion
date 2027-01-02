//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	retractRoute      = "POST /api/v1/results/{id}/retract"
	resultStateRoute  = "PUT /api/v2/results/{id}/state"
	supersessionRoute = "PUT /api/v2/results/{id}/supersession"

	poolOutsider, poolLimited = "erin@example.com", "carol@example.com"
	openRun, privateRun       = "bash open-run.sh", "bash private-run.sh"
)

// resultWorld is an issue of a public project whose checks a child in a private project runs too, on a server with both pools.
type resultWorld struct {
	*testserver.PrivateProjectRig
	roles         atomic.Pointer[storetest.RequestRoles]
	parent, child string
}

func newResultWorld(t *testing.T, tracer pgx.QueryTracer, open func(testing.TB, *store.Store) *store.Store) *resultWorld {
	t.Helper()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	github.Carry("main", apitest.FormerA, apitest.FormerB)
	world := &resultWorld{}
	world.roles.Store(&storetest.RequestRoles{})
	options.Tracer = tracer
	options.Register = testserver.BesideRequests(t, world.roles.Load, open, api.RegisterForTest)
	world.PrivateProjectRig = testserver.NewPrivateProjectRig(t, options)
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		testserver.SetDefaultRepository(t, world.Handler, project, apitest.MarksOwnRepo)
	}
	world.parent = world.Issue(t, apitest.BrokerTestProject, "Holds the checks", nil)
	world.child = world.Issue(t, apitest.PrivateTestProject, "Runs the checks", map[string]any{"parent": world.parent})
	apitest.UploadDocument(t, world.Handler, "/api/v1/issues/"+world.parent, "verification.md",
		apitest.CheckStatesBlock("both", "", "Both issues run this one.")+apitest.CheckStatesBlock("private", "", "The child alone runs this one."))
	apitest.WriteHeadOf(t, world.Database, apitest.MarksOwnRepo, 7, world.parent, apitest.PrEventOf("opened", apitest.FormerA, 0))
	world.record(t, world.parent, "both", openRun)
	world.record(t, world.child, "both", privateRun)
	world.record(t, world.child, "private", privateRun)
	apitest.WriteHeadOf(t, world.Database, apitest.MarksOwnRepo, 7, world.parent, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	for _, person := range []string{poolOutsider, poolLimited} {
		testserver.SeedMember(t, world.Database, world.Deps, person, "full", "")
	}
	return world
}

func (world *resultWorld) record(t *testing.T, issue, check, run string) string {
	t.Helper()
	return world.recordAt(t, apitest.FormerA, apitest.BrokerTestPerson, issue, check, run)
}

func (world *resultWorld) recordAt(t *testing.T, commit, person, issue, check, run string) string {
	t.Helper()
	return apitest.RecordBranchResultAsPerson(t, world.Handler, issue, person, apitest.ResultBody(
		"dispatch://"+world.parent+"/artifact/verification-md#b-"+check, "pass", commit, map[string]any{"run": run, "run_branch": "main", "surface": "cli"})).ID
}

func personCarry(check string) map[string]any {
	return map[string]any{"check": check, "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "The push changes a comment alone."}
}

func (world *resultWorld) carry(t *testing.T, check, person, run string) string {
	t.Helper()
	answer := apitest.DispatchRequest(t, world.Handler, http.MethodPost, "/api/v1/issues/"+world.parent+"/result-carries", personCarry(check), person)
	apitest.RequireTaken(t, person+" carries "+check, answer, http.StatusCreated)
	result := apitest.DecodeBody[apitest.RecordedResult](t, answer).Result
	if result.Run != run {
		t.Fatalf("%s carried the run %q of %s, want %q", person, result.Run, check, run)
	}
	return result.ID
}

// resultCaller is somebody who asks for a result. sees says whether they see the private project.
type resultCaller struct {
	name, person, token string
	sees                bool
}

func (world *resultWorld) send(t *testing.T, handler http.Handler, caller resultCaller, route, id, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	method, pattern, _ := strings.Cut(route, " ")
	path := strings.Replace(pattern, "{id}", id, 1)
	request := apitest.NewDispatchRequest(t, method, path, body, caller.person)
	if caller.token != "" {
		request = world.Caller.Presenting(t, method, path, caller.token, body)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

func resultBodies(reason string) map[string]any {
	return map[string]any{retractRoute: map[string]any{"reason": reason}, resultStateRoute: map[string]any{"state": "retracted", "reason": reason}}
}

var ofOneResult = regexp.MustCompile(`"(created_at|recorded_at|event_seq|event_ids)":("[^"]*"|\d+|\[[\d,]*\])`)

func answerOf(answer *httptest.ResponseRecorder, id string) string {
	return http.StatusText(answer.Code) + " " + ofOneResult.ReplaceAllString(strings.ReplaceAll(answer.Body.String(), id, "THE-ID"), `"$1":0`)
}

// TestTheRoutesOfOneResultAnswerTheSameOnBothPools takes a result back by each route on the request pool and, for another result
// of the same kind, on the server's own. It does so in each state of row security, for a member of the private project, somebody
// outside it, a limited member, an agent that holds the claim of the issue, and an agent that holds none. The answers are the
// same, and a result that the caller does not see answers as an id that no result has, also to a request that the route refuses
// for its reason. On the server's own pool the handlers only ask whether the caller sees the result. At the end the issue is
// hidden from the role of requests, and the holder of its claim is no longer known as one.
func TestTheRoutesOfOneResultAnswerTheSameOnBothPools(t *testing.T) {
	t.Parallel()
	const claimant, another = "an agent with the claim", "an agent without a claim"
	var tracer testserver.PoolTracer
	world := newResultWorld(t, &tracer, storetest.RequestAsReleased)
	world.MakePrivate(t)
	for token, session := range map[string]string{claimant: apitest.BrokerTestSession, another: "ses_0a1b2c3d4e5f"} {
		answer := apitest.LiveNamedToken(world.Caller.Jkt)
		answer.Session = session
		world.Broker.Says(token, answer)
	}
	apitest.SeedExec(t, world.Database, "give the agent the claim", `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`,
		world.parent, apitest.BrokerTestSession)
	callers := []resultCaller{
		{name: "a member of the private project", person: apitest.BrokerTestPerson, sees: true},
		{name: "a full member outside it", person: poolOutsider},
		{name: "another member outside it", person: poolLimited},
		{name: claimant, token: claimant},
		{name: another, token: another},
	}
	kinds := []struct {
		name string
		open bool
		of   func() string
	}{
		{"recorded in the open", true, func() string { return world.record(t, world.parent, "both", openRun) }},
		{"carried from the open", true, func() string { return world.carry(t, "both", poolOutsider, openRun) }},
		{"recorded in private", false, func() string { return world.record(t, world.child, "both", privateRun) }},
		{"carried from private", false, func() string { return world.carry(t, "private", apitest.BrokerTestPerson, privateRun) }},
	}
	bodies, blank := resultBodies("It ran on the wrong host."), resultBodies(" ")
	onTheServers := testserver.OnTheServersPool(t, world.Served, retractRoute, resultStateRoute)
	onRequests := tracer.HandlersOf(t, world.Served, world.roles.Load, retractRoute, resultStateRoute)
	limit := func() {
		testserver.SeedMember(t, world.Database, world.Deps, poolLimited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, world.Database, &world.roles, limit, func(state testserver.RowSecurityState) {
		for route, body := range bodies {
			state.RequireRole(t, route, func() {
				for _, caller := range callers {
					nobodys := uuid.NewString()
					missing := answerOf(world.send(t, onRequests, caller, route, nobodys, "", body), nobodys)
					for _, kind := range kinds {
						what := route + " of a result " + kind.name + " by " + caller.name + ", while " + state.Name
						asked, beside := kind.of(), kind.of()
						for _, time := range []string{"", ", again"} {
							got := answerOf(world.send(t, onRequests, caller, route, asked, "", body), asked)
							want := answerOf(world.send(t, onTheServers, caller, route, beside, "", body), beside)
							if got != want {
								t.Errorf("%s%s: %s, want what the server's own pool answers: %s", what, time, got, want)
							}
							if !caller.sees && !kind.open && got != missing {
								t.Errorf("%s%s: %s, want what an id that no result has answers: %s", what, time, got, missing)
							}
						}
						refused := answerOf(world.send(t, onRequests, caller, route, asked, "", blank[route]), asked)
						if seen := caller.sees || kind.open; (refused == missing) == seen {
							t.Errorf("%s without a reason: %s, want the answer of an id that no result has only where the caller doesn't see it: %s", what, refused, missing)
						}
						stored := int64(0)
						if (caller.sees || kind.open) && caller.token != another {
							stored = 1
						}
						if rows := apitest.CountRows(t, world.Database, `select count(*) from check_result_retractions where result_id = $1`, asked); rows != stored {
							t.Errorf("%s stored %d retractions, want %d", what, rows, stored)
						}
						if events := apitest.CountRows(t, world.Database, `select count(*) from events where type = 'result.retracted' and payload ->> 'result_id' = $1`, asked); events != stored {
							t.Errorf("%s stored %d events, want %d", what, events, stored)
						}
					}
				}
			})
			for _, statement := range tracer.Take() {
				if statement.InHandler && !statement.OnRequests && !strings.Contains(statement.SQL, "from check_results c where c.id = $1") && !strings.Contains(statement.SQL, "from check_results named") {
					t.Errorf("%s while %s, its handler sent this on the server's own pool: %.200s", route, state.Name, statement.SQL)
				}
			}
		}
		for _, caller := range callers {
			nobodys, unseen := uuid.NewString(), kinds[3].of()
			body := apitest.SupersessionBody(uuid.NewString(), "The second run repeats the check on a repaired gateway.")
			missing := answerOf(world.send(t, world.Handler, caller, supersessionRoute, nobodys, "", body), nobodys)
			if got := answerOf(world.send(t, world.Handler, caller, supersessionRoute, unseen, "", body), unseen); (got == missing) == caller.sees {
				t.Errorf("%s of a result carried from private by %s, while %s: %s, and of an id that no result has: %s", supersessionRoute, caller.name, state.Name, got, missing)
			}
			reviewed := poolOutsider
			if caller.person == poolOutsider {
				reviewed = apitest.BrokerTestPerson
			}
			later := world.recordAt(t, apitest.FormerB, reviewed, world.parent, "private", openRun)
			explain := func(earlier string) string {
				return answerOf(world.send(t, world.Handler, caller, supersessionRoute, later, "", apitest.SupersessionBody(earlier, "The second run repeats the check on a repaired gateway.")), later)
			}
			if named, missing := explain(unseen), explain(uuid.NewString()); (named == missing) == caller.sees {
				t.Errorf("%s names a result carried from private in an explanation, while %s: %s, and an id that no result has: %s", caller.name, state.Name, named, missing)
			}
		}
	})

	storetest.HideFromRequests(t, world.Database, "issues", `key = '`+world.parent+`'`)
	for route, body := range bodies {
		if answer := world.send(t, onRequests, callers[3], route, kinds[0].of(), "", body); answer.Code < http.StatusBadRequest {
			t.Errorf("%s by %s, with the issue hidden from the role of requests: %d %s, want it not taken", route, claimant, answer.Code, answer.Body)
		}
	}
}

// TestARepeatAtAResultFollowsWhatItsCallerSeesNow takes results back while every project is public, each under a key, and then
// makes one project private. The repeat by a member of that project gets the kept answer. To somebody outside it, a result of it
// answers as an id that no result has, and the answer about a result that they still see leaves out the other.
func TestARepeatAtAResultFollowsWhatItsCallerSeesNow(t *testing.T) {
	t.Parallel()
	world := newResultWorld(t, nil, storetest.Request)
	member := resultCaller{name: "a member of the project", person: apitest.BrokerTestPerson, sees: true}
	outsider := resultCaller{name: "somebody outside it", person: poolOutsider}
	bodies := resultBodies("It ran on the wrong host.")
	type kept struct {
		by                 resultCaller
		route, id, earlier string
		first              *httptest.ResponseRecorder
	}
	send := func(write *kept) *httptest.ResponseRecorder {
		return world.send(t, world.Handler, write.by, write.route, write.id, "key-"+write.id, bodies[write.route])
	}
	var writes []*kept
	for _, caller := range []resultCaller{member, outsider} {
		carried := func() string { return world.carry(t, "private", apitest.BrokerTestPerson, privateRun) }
		replaced, seen := carried(), world.record(t, world.parent, "both", openRun)
		apitest.SeedSupersession(t, world.Database, seen, replaced)
		writes = append(writes, &kept{by: caller, route: retractRoute, id: carried()}, &kept{by: caller, route: resultStateRoute, id: carried()},
			&kept{by: caller, route: resultStateRoute, id: seen, earlier: replaced})
	}
	for _, write := range writes {
		write.first = send(write)
		if write.first.Code != http.StatusOK && write.first.Code != http.StatusCreated {
			t.Fatalf("%s by %s while every project is public: %d %s", write.route, write.by.name, write.first.Code, write.first.Body)
		}
	}
	world.MakePrivate(t)
	for _, write := range writes {
		again, what := send(write), write.route+" repeated by "+write.by.name
		switch {
		case write.by.sees:
			apitest.RequireAnswerAgain(t, what, write.first, again)
		case write.earlier != "":
			if again.Code != http.StatusOK || !strings.Contains(write.first.Body.String(), write.earlier) || strings.Contains(again.Body.String(), `"supersession"`) {
				t.Errorf("%s: %d %s, want the kept answer without its supersession", what, again.Code, again.Body)
			}
		default:
			nobodys := uuid.NewString()
			missing := world.send(t, world.Handler, write.by, write.route, nobodys, uuid.NewString(), bodies[write.route])
			if got, want := answerOf(again, write.id), answerOf(missing, nobodys); got != want {
				t.Errorf("%s: %s, want what an id that no result has answers: %s", what, got, want)
			}
		}
	}
}
