//go:build testhooks

package checks_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var resultCarryRoutes = []string{
	"POST /api/v1/issues/{key}/result-carries", "POST /api/v2/issues/{key}/result-carries",
	"POST /api/v1/issues/{key}/result-carries/dry-run", "POST /api/v2/issues/{key}/result-carries/dry-run",
}

var anyUUID = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func (world *resultWorld) writeResult(t *testing.T, handler http.Handler, caller resultCaller, route, issue, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return world.send(t, handler, caller, strings.Replace(route, "{key}", issue, 1), "", key, body)
}

func (world *resultWorld) stored(t *testing.T, answer *httptest.ResponseRecorder) string {
	t.Helper()
	id := apitest.DecodeBody[apitest.RecordedResult](t, answer).Result.ID
	if id == "" {
		return ""
	}
	var row string
	if err := world.Database.Pool.QueryRow(t.Context(), `select (to_jsonb(r) - 'id' - 'event_seq' - 'created_at' - 'recorded_at')::text
		|| ' ' || (select string_agg(e.type || (e.payload - 'result_id')::text || e.actor::text, ' ') from events e where e.payload ->> 'result_id' = r.id::text)
		from check_results r where r.id = $1`, id).Scan(&row); err != nil {
		t.Fatalf("read the stored result %s: %v", id, err)
	}
	return row
}

// TestAResultIsRecordedTheSameOnBothPools records and carries results by each of their routes on the request pool and on the
// server's own, in each state of row security. One issue stands below a child of a private project, and the check belongs to the
// issue above that child. A pass at the commit that a carry names stands beside one that an issue of the private project
// recorded. Whoever sends, the two pools answer and store the same, and nobody outside the private project reads its words.
func TestAResultIsRecordedTheSameOnBothPools(t *testing.T) {
	t.Parallel()
	for name, routes := range map[string][]string{"recorded": resultWriteRoutes, "carried": resultCarryRoutes} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			recordsTheSameOnBothPools(t, routes)
		})
	}
}

func recordsTheSameOnBothPools(t *testing.T, routes []string) {
	const agent = "an agent"
	world := newResultWorld(t, nil, storetest.RequestAsReleased)
	below := world.Issue(t, apitest.BrokerTestProject, "Stands below the child", map[string]any{"parent": world.child})
	world.MakePrivate(t)
	answer := apitest.LiveNamedToken(world.Caller.Jkt)
	answer.Session = apitest.BrokerTestSession
	world.Broker.Says(agent, answer)
	callers := []resultCaller{
		{name: "a member of the private project", person: apitest.BrokerTestPerson, sees: true},
		{name: "a full member outside it", person: poolOutsider},
		{name: "another member outside it", person: poolLimited},
		{name: agent, token: agent},
	}
	type named struct{ issue, check string }
	onTheServers := testserver.OnTheServersPool(t, world.Served, routes...)
	limit := func() {
		testserver.SeedMember(t, world.Database, world.Deps, poolLimited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, world.Database, &world.roles, limit, func(state testserver.RowSecurityState) {
		for _, route := range routes {
			state.RequireRole(t, route, func() {
				for _, caller := range callers {
					for _, at := range []named{{world.parent, "both"}, {world.parent, "private"}, {below, "both"}, {below, "nobodys"}} {
						issue, check := at.issue, at.check
						body := apitest.ResultBody(check, "pass", apitest.FormerB, map[string]any{"run": openRun, "run_branch": "main", "surface": "cli"})
						if strings.Contains(route, "result-carries") {
							body = personCarry(check)
						}
						what := route + " of " + check + " on " + issue + " by " + caller.name + ", while " + state.Name
						got := world.writeResult(t, world.Handler, caller, route, issue, "", body)
						want := world.writeResult(t, onTheServers, caller, route, issue, "", body)
						of := func(answer *httptest.ResponseRecorder) string {
							return anyUUID.ReplaceAllString(answerOf(answer, "no id"), "ID")
						}
						if of(got) != of(want) {
							t.Errorf("%s: %s, want what the server's own pool answers: %s", what, of(got), of(want))
							continue
						}
						if got.Code == http.StatusCreated {
							if stored, beside := world.stored(t, got), world.stored(t, want); stored != beside {
								t.Errorf("%s stored %s, want what the server's own pool stores: %s", what, stored, beside)
							}
						}
						if !caller.sees && strings.Contains(got.Body.String(), privateRun) {
							t.Errorf("%s names a run of the private project: %s", what, got.Body)
						}
					}
				}
			})
		}
	})
}

// TestARepeatedCarryFollowsWhatItsCallerSeesNow carries a pass while every project is public, under a key, and then makes one
// project private. The repeat by a member of that project gets the kept answer, and somebody outside it gets a refusal.
func TestARepeatedCarryFollowsWhatItsCallerSeesNow(t *testing.T) {
	t.Parallel()
	world := newResultWorld(t, nil, storetest.Request)
	body := personCarry("private")
	member, outsider := resultCaller{person: apitest.BrokerTestPerson, sees: true}, resultCaller{person: poolOutsider}
	first := map[string]*httptest.ResponseRecorder{}
	carry := func(caller resultCaller, route string) *httptest.ResponseRecorder {
		return world.writeResult(t, world.Handler, caller, route, world.parent, "carry-"+caller.person+strings.Split(route, "/")[2], body)
	}
	for _, route := range resultCarryRoutes[:2] {
		for _, caller := range []resultCaller{member, outsider} {
			answer := carry(caller, route)
			apitest.RequireTaken(t, caller.person+" carries while every project is public", answer, http.StatusCreated)
			first[route+caller.person] = answer
		}
	}
	world.MakePrivate(t)
	for _, route := range resultCarryRoutes[:2] {
		apitest.RequireAnswerAgain(t, route+" repeated by a member", first[route+member.person], carry(member, route))
		if again := carry(outsider, route); again.Code < http.StatusBadRequest || strings.Contains(again.Body.String(), privateRun) {
			t.Errorf("%s repeated by somebody outside the project: %d %s, want a refusal without the run", route, again.Code, again.Body)
		}
	}
}

// TestAResultIsRefusedToWhoLosesItsCheckWhileTheyWait makes the project of a check private while a write about it waits for the lock
// of its issue. The row policies judge the write by what its caller saw when its transaction began. So the refusal comes from the
// server, which reads once more behind the lock what the caller sees.
func TestAResultIsRefusedToWhoLosesItsCheckWhileTheyWait(t *testing.T) {
	t.Parallel()
	for route, refusal := range map[string]string{resultWriteRoutes[3]: "UNKNOWN_CHECK", resultCarryRoutes[1]: "UNKNOWN_CHECK", supersessionRoute: "RESULT_SUPERSESSION_INPUT"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			world := newResultWorld(t, apitest.RequestTracer{}, storetest.Request)
			path := strings.NewReplacer("POST ", "", "PUT ", "", "{key}", world.parent)
			method, body := http.MethodPost, apitest.ResultBody("both", "pass", apitest.FormerB, map[string]any{"run": openRun, "run_branch": "main", "surface": "cli"})
			switch route {
			case resultCarryRoutes[1]:
				body = personCarry("both")
			case supersessionRoute:
				earlier, later := world.record(t, world.parent, "both", openRun), world.record(t, world.parent, "both", openRun)
				path = strings.NewReplacer("PUT ", "", "{id}", later)
				method, body = http.MethodPut, apitest.SupersessionBody(earlier, "The second run repeats the check on a repaired gateway.")
			}
			hold := apitest.HoldIssueElsewhere(t, world.Database, world.parent)
			answered := apitest.StartBehind(t, world.Handler, apitest.NewDispatchRequest(t, method, path.Replace(route), body, poolOutsider), hold)
			world.MakeProjectPrivate(t, apitest.BrokerTestProject)
			hold.Release()
			apitest.RequireRefusal(t, "a write by who lost its check", testwait.Receive(t, "the write's answer", answered), refusal, "")
		})
	}
}
