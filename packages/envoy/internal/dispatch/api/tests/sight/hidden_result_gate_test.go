//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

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

func TestACarriedPassOfAnUnseenPassIsAddressedAsAnIDThatNoResultHas(t *testing.T) {
	t.Parallel()
	results := newHiddenResults(t, testserver.TestServerOptions{})
	earlier := results.record(t, results.parent, "hidden", shownResultRun)
	results.record(t, results.child, "hidden", hiddenResultRun)
	carried, nobodys := results.carried(t, results.parent, "hidden", hiddenResultRun), uuid.NewString()
	onRequests := results.onRequests(t, stateRoute, supersedeRoute, retractRoute)
	type ask func(method, path string, body any) *httptest.ResponseRecorder
	by := func(handler http.Handler, reader string) ask {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, method, path, body, reader)
		}
	}
	callers := map[string]ask{
		"an outsider": by(results.Rig.Handler, apitest.SightOutsider), "an outsider on a request pool": by(onRequests, apitest.SightOutsider),
		agentNamingSeen: func(method, path string, body any) *httptest.ResponseRecorder {
			return results.asAgent(t, method, path, body, apitest.SightControl, apitest.SightSeen)
		},
	}
	supersession := apitest.SupersessionBody(earlier.ID, "The second run repeats the check on a repaired gateway.")
	blank := apitest.SupersessionBody(earlier.ID, " ")
	for _, question := range []struct {
		name, method, before, after string
		body                        any
	}{
		{"a state", http.MethodPut, "/api/v2/results/", "/state", retraction},
		{"a state with an unknown query key", http.MethodPut, "/api/v2/results/", "/state?bogus=1", retraction},
		{"a state with a blank reason", http.MethodPut, "/api/v2/results/", "/state", map[string]any{"state": "retracted", "reason": " "}},
		{"a state that no result has", http.MethodPut, "/api/v2/results/", "/state", map[string]any{"state": "open"}},
		{"a state with an unknown member", http.MethodPut, "/api/v2/results/", "/state", map[string]any{"state": "retracted", "reason": "Wrong.", "bogus": 1}},
		{"a state that is no object", http.MethodPut, "/api/v2/results/", "/state", "retracted"},
		{"a supersession", http.MethodPut, "/api/v2/results/", "/supersession", supersession},
		{"a supersession with an unknown query key", http.MethodPut, "/api/v2/results/", "/supersession?bogus=1", supersession},
		{"a supersession with a blank reason", http.MethodPut, "/api/v2/results/", "/supersession", blank},
		{"a supersession of no result", http.MethodPut, "/api/v2/results/", "/supersession", map[string]any{"supersedes": "first"}},
		{"a supersession that is no object", http.MethodPut, "/api/v2/results/", "/supersession", "first"},
		{"a retraction", http.MethodPost, "/api/v1/results/", "/retract", map[string]any{"reason": "It ran on the wrong host."}},
		{"a retraction with a blank reason", http.MethodPost, "/api/v1/results/", "/retract", map[string]any{"reason": " "}},
		{"a retraction with an unknown member", http.MethodPost, "/api/v1/results/", "/retract", map[string]any{"reason": "Wrong.", "bogus": 1}},
		{"a retraction that is no object", http.MethodPost, "/api/v1/results/", "/retract", "wrong"},
	} {
		for caller, asks := range callers {
			got := asks(question.method, question.before+carried+question.after, question.body)
			want := asks(question.method, question.before+nobodys+question.after, question.body)
			if got.Code != want.Code || strings.ReplaceAll(got.Body.String(), carried, nobodys) != want.Body.String() {
				t.Errorf("%s by %s: %d %s, want the answer to an id that no result has: %d %s", question.name, caller, got.Code, got.Body, want.Code, want.Body)
			}
			results.hides(t, question.name+" by "+caller, got)
		}
	}
	for caller, asks := range callers {
		answer := asks(http.MethodPut, "/api/v2/results/"+carried+"/state", retraction)
		if code := apitest.ResponseCode(t, answer); answer.Code != http.StatusNotFound || code != "RESULT_NOT_FOUND" {
			t.Errorf("%s sets the state: %d %s, want 404 RESULT_NOT_FOUND", caller, answer.Code, answer.Body)
		}
	}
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
