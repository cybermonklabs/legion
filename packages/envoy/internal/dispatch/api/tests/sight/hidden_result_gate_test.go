//go:build testhooks

package sight_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	stateRoute     = "PUT /api/v2/results/{id}/state"
	retractRoute   = "POST /api/v1/results/{id}/retract"
	readCheckRoute = "GET /api/v1/_test/read-check/{kind}/{id}"
)

var retraction = map[string]any{"state": "retracted", "reason": "It ran on the wrong host."}

func (results *hiddenResults) carried(t *testing.T, issue, check, run string) string {
	t.Helper()
	id := results.record(t, issue, check, run).ID
	apitest.SeedExec(t, results.Rig.Database, "make "+id+" a carried pass", `update check_results set carried_from = commit_sha where id = $1::uuid`, id)
	return id
}

func (results *hiddenResults) hideAgain(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, results.Rig.Database, "make HIDDEN private again", `update projects set visibility = 'private' where key = $1`, apitest.SightHidden)
}

func (results *hiddenResults) setState(t *testing.T, handler http.Handler, id, reader, key string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/results/"+id+"/state", retraction, reader, key)
}

type resultCaller struct {
	name  string
	actor map[string]any
	asks  func(t *testing.T, method, path string, body any) *http.Request
}

func (caller resultCaller) send(t *testing.T, handler http.Handler, method, path string, body any, key string) *httptest.ResponseRecorder {
	t.Helper()
	if sent, object := body.(map[string]any); object && caller.actor != nil {
		sent = maps.Clone(sent)
		sent["actor"] = caller.actor
		body = sent
	}
	request := caller.asks(t, method, path, body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

func (results *hiddenResults) callersWithoutHidden(t *testing.T, issuer *apitest.ServiceTokenIssuer) []resultCaller {
	t.Helper()
	session := apitest.NamedSession("ses-of-a-result")
	token := func(person string) func(*testing.T, string, string, any) *http.Request {
		name := "a token of " + person + " that names SEEN"
		answer := apitest.LiveNamedToken(results.agent.Jkt)
		answer.Person, answer.Projects = person, []string{apitest.SightSeen}
		results.Rig.Broker.Says(name, answer)
		return testserver.UnreadableStatePresenting(results.agent, name)
	}
	daemon := results.Rig.DaemonOf(t, apitest.SightSeen)
	return []resultCaller{
		{"a person", nil, func(t *testing.T, method, path string, body any) *http.Request {
			return apitest.NewDispatchRequest(t, method, path, body, apitest.SightOutsider)
		}},
		{"a person's token", session, apitest.UnreadableStateBearer(apitest.MintPersonalToken(t, results.Rig.Handler, apitest.SightOutsider, "the outsider's token", nil).Token)},
		{"the shared token", session, apitest.UnreadableStateBearer("agent-token")},
		{"an app", session, apitest.UnreadableStateBearer(issuer.MintMethod(t, apitest.ServiceTokenAudience))},
		{"a session of an outsider", nil, token(apitest.SightOutsider)},
		{"a session of a member of HIDDEN", nil, token(apitest.SightControl)},
		{"the daemon of SEEN", nil, func(_ *testing.T, method, path string, body any) *http.Request { return daemon(method, path, body) }},
	}
}

type resultWrite struct {
	name, method, before, after string
	body                        any
}

func resultWrites(earlier string) []resultWrite {
	return []resultWrite{
		{"a state", http.MethodPut, "/api/v2/results/", "/state", retraction},
		{"a supersession", http.MethodPut, "/api/v2/results/", "/supersession",
			apitest.SupersessionBody(earlier, "The second run repeats the check on a repaired gateway.")},
		{"a retraction", http.MethodPost, "/api/v1/results/", "/retract", map[string]any{"reason": "It ran on the wrong host."}},
	}
}

func TestAWriteToACarriedPassOfAnUnseenPassIsAnsweredAsForAnIDThatNoResultHasAndStoresNothing(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	issuer := apitest.NewServiceTokenIssuer(t)
	options.Oidc = issuer.Verifier(t)
	results := newHiddenResults(t, options)
	github.Carry("main", apitest.FormerA)
	testserver.SetDefaultRepository(t, results.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	database := results.Rig.Database
	earlier := results.record(t, results.parent, "hidden", shownResultRun)
	results.record(t, results.child, "hidden", hiddenResultRun)
	callers := results.callersWithoutHidden(t, issuer)
	stored := func() [3]int64 {
		t.Helper()
		return [3]int64{
			apitest.CountRows(t, database, `select count(*) from check_result_retractions`),
			apitest.CountRows(t, database, `select count(*) from check_result_supersessions`),
			apitest.CountRows(t, database, `select count(*) from events`),
		}
	}
	kept := func(key string) int64 {
		t.Helper()
		return apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and status is not null`, key)
	}
	for _, write := range resultWrites(earlier.ID) {
		for _, caller := range callers {
			t.Run(write.name+" by "+caller.name, func(t *testing.T) {
				carried, nobodys := results.carried(t, results.parent, "hidden", hiddenResultRun), uuid.NewString()
				before, key, nobodysKey := stored(), uuid.NewString(), uuid.NewString()
				got := caller.send(t, results.Rig.Handler, write.method, write.before+carried+write.after, write.body, key)
				if after := stored(); after != before {
					t.Errorf("the write stored retractions, supersessions and events: %v before it, %v after", before, after)
				}
				want := caller.send(t, results.Rig.Handler, write.method, write.before+nobodys+write.after, write.body, nobodysKey)
				if got.Code != want.Code || strings.ReplaceAll(got.Body.String(), carried, nobodys) != want.Body.String() {
					t.Errorf("the write answers %d %s, want the answer to an id that no result has: %d %s", got.Code, got.Body, want.Code, want.Body)
				}
				if of, ofNobodys := kept(key), kept(nobodysKey); of != 0 || ofNobodys != 0 {
					t.Errorf("the write keeps %d answers under its key, and the one to an id that no result has %d; want none", of, ofNobodys)
				}
				results.hides(t, "the answer", got)
			})
		}
	}
	t.Run("a member of HIDDEN", func(t *testing.T) {
		carried, before, key := results.carried(t, results.parent, "hidden", hiddenResultRun), stored(), uuid.NewString()
		apitest.RequireTaken(t, "set the state", results.setState(t, results.Rig.Handler, carried, apitest.SightControl, key), http.StatusOK)
		if after := stored(); after[0] != before[0]+1 || after[2] <= before[2] || kept(key) != 1 {
			t.Errorf("the write stored %v after %v and keeps %d answers, want one retraction more, its event and its answer", after, before, kept(key))
		}
	})
}

func TestACarriedPassOfAnUnseenPassIsAddressedAsAnIDThatNoResultHas(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	results := newHiddenResults(t, testserver.TestServerOptions{Oidc: issuer.Verifier(t)})
	earlier := results.record(t, results.parent, "hidden", shownResultRun)
	results.record(t, results.child, "hidden", hiddenResultRun)
	carried, nobodys := results.carried(t, results.parent, "hidden", hiddenResultRun), uuid.NewString()
	writes := resultWrites(earlier.ID)
	state, supersession, retract := writes[0], writes[1], writes[2]
	questions := []resultWrite{
		{"a state with an unknown query key", state.method, state.before, "/state?bogus=1", state.body},
		{"a state with a blank reason", state.method, state.before, state.after, map[string]any{"state": "retracted", "reason": " "}},
		{"a state that no result has", state.method, state.before, state.after, map[string]any{"state": "open"}},
		{"a state with an unknown member", state.method, state.before, state.after, map[string]any{"state": "retracted", "reason": "Wrong.", "bogus": 1}},
		{"a state that is no object", state.method, state.before, state.after, "retracted"},
		{"a supersession with an unknown query key", supersession.method, supersession.before, "/supersession?bogus=1", supersession.body},
		{"a supersession with a blank reason", supersession.method, supersession.before, supersession.after, apitest.SupersessionBody(earlier.ID, " ")},
		{"a supersession of no result", supersession.method, supersession.before, supersession.after, map[string]any{"supersedes": "first"}},
		{"a supersession that is no object", supersession.method, supersession.before, supersession.after, "first"},
		{"a retraction with an unknown query key", retract.method, retract.before, "/retract?bogus=1", retract.body},
		{"a retraction with a blank reason", retract.method, retract.before, retract.after, map[string]any{"reason": " "}},
		{"a retraction with an unknown member", retract.method, retract.before, retract.after, map[string]any{"reason": "Wrong.", "bogus": 1}},
		{"a retraction that is no object", retract.method, retract.before, retract.after, "wrong"},
	}
	callers := results.callersWithoutHidden(t, issuer)
	for _, pool := range []struct {
		name    string
		handler http.Handler
		asked   []resultWrite
	}{
		{"the system pool", results.Rig.Handler, questions},
		{"a request pool", results.onRequests(t, stateRoute, supersedeRoute, retractRoute), slices.Concat(questions, writes)},
	} {
		for _, asked := range pool.asked {
			for _, caller := range callers {
				name := asked.name + " by " + caller.name + " on " + pool.name
				got := caller.send(t, pool.handler, asked.method, asked.before+carried+asked.after, asked.body, uuid.NewString())
				want := caller.send(t, pool.handler, asked.method, asked.before+nobodys+asked.after, asked.body, uuid.NewString())
				if got.Code != want.Code || strings.ReplaceAll(got.Body.String(), carried, nobodys) != want.Body.String() {
					t.Errorf("%s: %d %s, want the answer to an id that no result has: %d %s", name, got.Code, got.Body, want.Code, want.Body)
				}
				results.hides(t, name, got)
				if want.Code == http.StatusUnauthorized {
					t.Errorf("%s: %s, want the caller admitted", name, want.Body)
				}
			}
		}
	}
	for _, id := range []string{carried, strings.ToUpper(carried)} {
		apitest.RequireRefused(t, results.setState(t, results.Rig.Handler, id, apitest.SightOutsider, uuid.NewString()), http.StatusNotFound, "RESULT_NOT_FOUND")
	}
	apitest.RequireRefused(t, results.asAgent(t, http.MethodPut, "/api/v2/results/"+carried+"/state", retraction, apitest.SightControl, apitest.SightSeen),
		http.StatusForbidden, "PROJECT_SCOPE")
	apitest.RequireRefused(t, apitest.DispatchRequest(t, results.Rig.Handler, http.MethodPut, "/api/v2/results/"+carried+"/state",
		map[string]any{"state": "retracted", "reason": " "}, apitest.SightControl), http.StatusBadRequest, "RETRACTION_INPUT")
	apitest.RequireTaken(t, "a member of HIDDEN sets the state", results.setState(t, results.Rig.Handler, carried, apitest.SightControl, uuid.NewString()), http.StatusOK)
}

func TestACarriedPassOfASeenPassIsAddressedByItsID(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	hidden := results.record(t, results.child, "both", shownResultRun).ID
	shown := results.record(t, results.parent, "both", shownResultRun).ID
	results.record(t, results.child, "hidden", hiddenResultRun)
	carriedBoth, carriedHidden := results.carried(t, results.parent, "both", shownResultRun), results.carried(t, results.parent, "hidden", hiddenResultRun)
	for pool, handler := range map[string]http.Handler{"the system pool": results.Rig.Handler, "a request pool": results.onRequests(t, readCheckRoute)} {
		for _, row := range []struct {
			name, id         string
			member, outsider bool
		}{
			{"a pass of a seen issue", shown, true, true},
			{"a pass of an unseen issue", hidden, true, false},
			{"a carried pass of a seen and an unseen pass", carriedBoth, true, true},
			{"a carried pass of an unseen pass alone", carriedHidden, true, false},
			{"an id that no result has", uuid.NewString(), false, false},
		} {
			for reader, want := range map[string]bool{apitest.SightControl: row.member, apitest.SightOutsider: row.outsider} {
				answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/_test/read-check/result/"+row.id, nil, reader)
				apitest.RequireTaken(t, reader+" asks for "+row.name, answer, http.StatusOK)
				if admitted := apitest.DecodeBody[struct {
					Admitted bool `json:"admitted"`
				}](t, answer).Admitted; admitted != want {
					t.Errorf("%s names %s on %s: admitted %t, want %t", reader, row.name, pool, admitted, want)
				}
			}
		}
	}
	apitest.RequireRefused(t, results.asAgent(t, http.MethodPut, "/api/v2/results/"+carriedBoth+"/state", retraction, apitest.SightOutsider, apitest.SightSeen),
		http.StatusForbidden, "RETRACTION_FORBIDDEN")
	apitest.RequireTaken(t, "an outsider retracts the carried pass whose words they see",
		results.setState(t, results.Rig.Handler, carriedBoth, apitest.SightOutsider, uuid.NewString()), http.StatusOK)
}

func TestTheRepeatOfAWriteToACarriedPassFollowsTheSightOfItsReader(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	results.record(t, results.child, "both", hiddenResultRun)
	carried := results.carried(t, results.parent, "both", hiddenResultRun)
	results.HiddenNoLonger(t)
	key := uuid.NewString()
	apitest.RequireTaken(t, "set the state", results.setState(t, results.Rig.Handler, carried, apitest.SightOutsider, key), http.StatusOK)
	if repeat := results.setState(t, results.Rig.Handler, carried, apitest.SightOutsider, key); repeat.Code != http.StatusOK || !apitest.Replayed(repeat) {
		t.Errorf("the repeat while the earlier pass is seen: %d %s, want the kept answer", repeat.Code, repeat.Body)
	}
	results.hideAgain(t)
	repeat := results.setState(t, results.Rig.Handler, carried, apitest.SightOutsider, key)
	apitest.RequireRefused(t, repeat, http.StatusNotFound, "RESULT_NOT_FOUND")
	results.hides(t, "the repeat", repeat)
}

func TestASupersessionNamesACarriedPassOnlyToItsReaders(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	results := newHiddenResults(t, options)
	github.Carry("main", apitest.FormerA)
	testserver.SetDefaultRepository(t, results.Rig.Handler, apitest.SightSeen, hiddenResultsRepo)
	handler := results.Rig.Handler
	results.record(t, results.child, "both", hiddenResultRun)
	explain := func(later, earlier, key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPut, "/api/v2/results/"+later+"/supersession",
			apitest.SupersessionBody(earlier, "The second run repeats the check on a repaired gateway."), apitest.SightOutsider, key)
	}
	requireAsNobodys := func(what, later string, answer *httptest.ResponseRecorder) {
		t.Helper()
		missing := explain(later, uuid.NewString(), uuid.NewString())
		apitest.RequireRefusal(t, "an explanation that names an id that no result has", missing, "RESULT_SUPERSESSION_INPUT", "")
		if answer.Code != missing.Code || answer.Body.String() != missing.Body.String() {
			t.Errorf("%s: %d %s, want the answer to an id that no result has: %d %s", what, answer.Code, answer.Body, missing.Code, missing.Body)
		}
	}
	pair := func() (earlier, later string) {
		t.Helper()
		return results.carried(t, results.parent, "both", hiddenResultRun), results.record(t, results.parent, "both", shownResultRun).ID
	}
	named := func(what string, answer *httptest.ResponseRecorder) bool {
		t.Helper()
		apitest.RequireTaken(t, what, answer, http.StatusOK)
		return apitest.DecodeBody[displaymodel.CheckResult](t, answer).Supersession != nil
	}

	earlier, later := pair()
	requireAsNobodys("an explanation that names a carried pass of an unseen pass", later, explain(later, earlier, uuid.NewString()))

	for reader, want := range map[string]bool{apitest.SightControl: true, apitest.SightOutsider: false} {
		earlier, later := pair()
		apitest.SeedSupersession(t, results.Rig.Database, later, earlier)
		answer := results.setState(t, handler, later, reader, uuid.NewString())
		if got := named(reader+" sets the state of the later result", answer); got != want {
			t.Errorf("the answer to %s names the supersession: %t, want %t: %s", reader, got, want, answer.Body)
		}
	}

	explained, explaining := pair()
	stateOf, retracted := pair()
	apitest.SeedSupersession(t, results.Rig.Database, retracted, stateOf)
	results.HiddenNoLonger(t)
	explainKey, stateKey := uuid.NewString(), uuid.NewString()
	apitest.RequireTaken(t, "explain the later result", explain(explaining, explained, explainKey), http.StatusOK)
	if first := results.setState(t, handler, retracted, apitest.SightOutsider, stateKey); !named("set the state while the carried pass is seen", first) {
		t.Errorf("the answer names no supersession while its reader sees both results: %s", first.Body)
	}
	results.hideAgain(t)
	requireAsNobodys("the repeat of an explanation", explaining, explain(explaining, explained, explainKey))
	repeat := results.setState(t, handler, retracted, apitest.SightOutsider, stateKey)
	if named("repeat the state", repeat) || !apitest.Replayed(repeat) {
		t.Errorf("the repeat (replayed %t) answers %s, want the kept answer without its supersession", apitest.Replayed(repeat), repeat.Body)
	}
}

func TestTheSightOfAResultReadsTheOtherResultsOfItsCheckForACarriedPassAlone(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	shown := results.record(t, results.parent, "both", shownResultRun).ID
	carried := results.carried(t, results.parent, "both", shownResultRun)
	counter := &apitest.StatementCounter{}
	database := storetest.Reopened(t, results.Rig.Database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = counter })
	limited := model.Viewer{Person: apitest.SightOutsider, Open: true, AnyPrivate: true, Sees: []string{apitest.SightSeen}}
	for _, row := range []struct {
		name, id string
		viewer   model.Viewer
		want     int
	}{
		{"an ordinary result for a limited reader", shown, limited, 1},
		{"a carried pass for a limited reader", carried, limited, 2},
		{"a carried pass for a reader of every row", carried, model.Viewer{Open: true, All: true}, 1},
	} {
		since := counter.Mark()
		found, sees, err := core.ReadSightRowForTest(t.Context(), database.Pool, core.ProjectPathResultForTest, core.StepPathForTest{"id": row.id}, row.viewer)
		if err != nil || !found || !sees {
			t.Errorf("%s: found %t, sees %t, error %v; want it found and seen", row.name, found, sees, err)
		}
		if sent := counter.Mark() - since; sent != row.want {
			t.Errorf("%s: %d statements, want %d", row.name, sent, row.want)
		}
	}
}
