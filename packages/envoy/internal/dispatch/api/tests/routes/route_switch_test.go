//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	v2routes "github.com/sjawhar/envoy/internal/dispatch/routes/v2"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type switchRig struct {
	*testserver.BrokerTokenRig
	issue, other string
}

func newSwitchRig(t *testing.T) *switchRig {
	t.Helper()
	rig := newSwitchRigOn(t, apptest.RegisterModules)
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, switchedResultsRow(t, rig.Served))
	return rig
}

func newSwitchRigOn(t *testing.T, register testserver.RegisterServer) *switchRig {
	t.Helper()
	return newSwitchRigServing(t, testserver.TestServerOptions{Register: register})
}

func registering(registries core.RouteRegistriesForTest) testserver.RegisterServer {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		return api.RegisterWithForTest(mux, lifetime, deps, registries)
	}
}

func newSwitchRigServing(t *testing.T, serving testserver.TestServerOptions, options ...func(*ciphertoken.Options)) *switchRig {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, serving, options...)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	switched := &switchRig{BrokerTokenRig: rig}
	for project, issue := range map[string]*string{repeatsOpen: &switched.issue, repeatsHidden: &switched.other} {
		*issue = testserver.SeedProject(t, rig, project, project).Issue
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+*issue, "verification.md", apitest.TwoChecks)
	}
	return switched
}

func (rig *switchRig) post(t *testing.T, target, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.Serve(apitest.WithPerson(request, apitest.BrokerTestPerson))
}

func (rig *switchRig) written(t *testing.T) string {
	t.Helper()
	var results, events int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select (select count(*) from check_results), (select count(*) from events where type = 'result.recorded')`).Scan(&results, &events); err != nil {
		t.Fatalf("count the results and their events: %v", err)
	}
	return fmt.Sprintf("%d results, %d events", results, events)
}

const switchedRest = `"check":"k1","verdict":"pass","commit":"` + apitest.HeadCommit + `","negative_control":"Broke it and the run failed."`

func (rig *switchRig) check(members string) string {
	return `{"kind":"check","issue":"` + rig.issue + `",` + switchedRest + members + `}`
}

func requireRefused(t *testing.T, what string, answer *httptest.ResponseRecorder, status int, code string, words ...string) {
	t.Helper()
	if answer.Code != status || apitest.RefusalCode(answer.Body.Bytes()) != code {
		t.Errorf("%s: answered %d %s, want %d %s", what, answer.Code, answer.Body.String(), status, code)
		return
	}
	for _, word := range words {
		if !strings.Contains(answer.Body.String(), word) {
			t.Errorf("%s: the refusal does not hold %q: %s", what, word, answer.Body.String())
		}
	}
}

// atAFinalAddress is the name under which a route in its final form answers code, which a layer that
// every route shares answers at an old one.
func atAFinalAddress(code string) string {
	for _, old := range v2routes.SharedLayerRefusals {
		if old.Code.Name() == code {
			return apicode.SharedLayerCode(old.Code).Name()
		}
	}
	return code
}

func TestASwitchRefusesARequestWhoseCaseOrTargetIsInDoubt(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	issue := `"issue":"` + rig.issue + `",`
	const kinds = "carry, check, spec_check"
	for _, doubt := range []struct {
		name, target, body, code string
		words                    []string
	}{
		{"no kind", "", `{` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"a null kind", "", `{"kind":null,` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"an empty kind", "", `{"kind":"",` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"a number as kind", "", `{"kind":7,` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"a list as kind", "", `{"kind":["check"],` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"an object as kind", "", `{"kind":{"is":"check"},` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"a kind of no case", "", `{"kind":"vote",` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"a kind with a capital", "", `{"kind":"Check",` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"a kind with a space", "", `{"kind":"check ",` + issue + switchedRest + `}`, "INVALID_KIND", []string{kinds}},
		{"two kinds", "", `{"kind":"check","kind":"carry",` + issue + switchedRest + `}`, "INVALID_BODY", []string{"kind twice"}},
		{"two kinds, the other way round", "", `{"kind":"carry","kind":"check",` + issue + switchedRest + `}`, "INVALID_BODY", []string{"kind twice"}},
		{"a kind in two spellings", "", `{"kind":"check","Kind":"carry",` + issue + switchedRest + `}`, "INVALID_BODY", []string{"Kind"}},
		{"a kind in the query too", "?kind=carry", rig.check(""), "QUERY_KEY_UNKNOWN", []string{"kind"}},
		{"no issue", "", `{"kind":"check",` + switchedRest + `}`, "INVALID_BODY", []string{"issue is required for kind check"}},
		{"a null issue", "", `{"kind":"check","issue":null,` + switchedRest + `}`, "INVALID_BODY", []string{"issue is required"}},
		{"an empty issue", "", `{"kind":"check","issue":"",` + switchedRest + `}`, "INVALID_BODY", []string{"issue is required"}},
		{"a number as issue", "", `{"kind":"check","issue":7,` + switchedRest + `}`, "INVALID_BODY", []string{"issue must be a string"}},
		{"a list as issue", "", `{"kind":"check","issue":["` + rig.issue + `"],` + switchedRest + `}`, "INVALID_BODY", []string{"issue must be a string"}},
		{"two issues", "", `{"kind":"check","issue":"` + rig.other + `",` + issue + switchedRest + `}`, "INVALID_BODY", []string{"issue twice"}},
		{"an issue in two spellings", "", `{"kind":"check","ISSUE":"` + rig.other + `",` + issue + switchedRest + `}`, "INVALID_BODY", []string{"ISSUE"}},
		{"the target of another kind too", "", rig.check(`,"project":"` + repeatsHidden + `"`), "INVALID_BODY", []string{"project", "spec_check"}},
		{"a member of another kind", "", rig.check(`,"carried_from":"` + apitest.FormerA + `"`), "INVALID_BODY", []string{"carried_from", "kind carry"}},
		{"a dry run that is neither true nor false", "?dry_run=1", rig.check(""), "INVALID_QUERY", []string{"dry_run"}},
		{"a dry run twice", "?dry_run=true&dry_run=false", rig.check(""), "INVALID_QUERY", []string{"dry_run"}},
		{"a dry run of a kind that has none", "?dry_run=true", `{"kind":"spec_check","project":"` + repeatsOpen + `","commit":"` + apitest.HeadCommit + `","check":"k1","verdict":"pass"}`,
			"INVALID_QUERY", []string{"dry_run", "spec_check"}},
		{"a body that is no object", "", `["check"]`, "INVALID_JSON", nil},
	} {
		requireRefused(t, doubt.name, rig.post(t, "/api/v2/results"+doubt.target, doubt.body, ""), http.StatusBadRequest, atAFinalAddress(doubt.code), doubt.words...)
	}
	both := faultList()
	both.By, both.Cases = core.CaseChoice{Sent: []string{"issue", "agent"}}, core.Cases{"issue": both.Cases["issue"], "agent": both.Cases["all"]}
	changeCase(&both, "issue", func(stated *core.Case) { stated.Takes = []string{"agent"} })
	handler := testserver.BesideRows(rig.Served, rig.Handler, both)
	list := func(target string) *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, apitest.WithPerson(httptest.NewRequest(http.MethodGet, "/api/v2/made-up-things?"+target, nil), apitest.BrokerTestPerson))
		return answer
	}
	for _, target := range []string{"issue=" + rig.issue, "agent=ses-1"} {
		if answer := list(target); answer.Code != http.StatusOK {
			t.Errorf("?%s: answered %d %s, want 200", target, answer.Code, answer.Body.String())
		}
	}
	for _, target := range []string{"issue=" + rig.issue + "&agent=ses-1", "agent=ses-1&issue=" + rig.issue} {
		requireRefused(t, "?"+target, list(target), http.StatusBadRequest, "INVALID_QUERY", "names one of issue, agent", "issue and agent")
	}
	if written := rig.written(t); written != "0 results, 0 events" {
		t.Errorf("after the refusals the store holds %s", written)
	}
	for _, taken := range []struct{ name, body string }{
		{"a kind whose name is escaped", strings.Replace(rig.check(""), `"kind"`, `"\u006bind"`, 1)},
		{"a null member of another kind", rig.check(`,"carried_from":null`)},
		{"a member that no kind declares", rig.check(`,"colour":"red"`)},
	} {
		if answer := rig.post(t, "/api/v2/results", taken.body, ""); answer.Code != http.StatusCreated {
			t.Errorf("%s: answered %d %s, want 201", taken.name, answer.Code, answer.Body.String())
		}
	}
	requireRefused(t, "a member that no kind declares, to a case that refuses one", rig.post(t, "/api/v2/results",
		`{"kind":"carry",`+issue+`"check":"k1","commit":"`+apitest.FormerB+`","carried_from":"`+apitest.FormerA+`","reason":"Nothing it reads changed.","colour":"red"}`, ""),
		http.StatusBadRequest, "RESULT_INPUT", "colour")
	if written := rig.written(t); written != "3 results, 3 events" {
		t.Errorf("after the three results the store holds %s", written)
	}
}

// A name that would end or widen the address of the entry, were it pasted there, is a name of
// nothing. And what the caller may not see is answered as what is not there, byte for byte.
func TestASwitchAnswersAHiddenOrMisnamedTargetAsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	at := func(issue string) string {
		encoded, err := json.Marshal(issue)
		if err != nil {
			t.Fatal(err)
		}
		return `{"kind":"check","issue":` + string(encoded) + `,` + switchedRest + `}`
	}
	absent := rig.post(t, "/api/v2/results", at("OPEN-99999"), "")
	requireRefused(t, "an issue that is not there", absent, http.StatusNotFound, "ISSUE_NOT_FOUND")
	for _, name := range []string{rig.issue + "/results", rig.issue + "/../" + rig.other, "..", "%2F", rig.issue + "?dry_run=true", rig.issue + "#k1", "{key}", "{slug}", rig.issue + "\x00"} {
		answer := rig.post(t, "/api/v2/results", at(name), "")
		if answer.Code != absent.Code && answer.Code != http.StatusBadRequest || answer.Code == http.StatusNotFound && apitest.RefusalCode(answer.Body.Bytes()) != "ISSUE_NOT_FOUND" {
			t.Errorf("the issue %q: answered %d %s, want the refusal of an issue that is not there", name, answer.Code, answer.Body.String())
		}
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	outsider := agentHolding(t, rig.BrokerTokenRig, "an agent of another person", func(says *ciphertoken.Introspection) {
		says.Person, says.Projects = "stranger@example.com", []string{repeatsOpen}
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, "stranger@example.com", "full", "")
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"kind": "check", "issue": rig.other})
	hidden := outsider.send(t, "/api/v2/results", body, uuid.NewString())
	body["issue"] = "HIDDEN-99999"
	missing := outsider.send(t, "/api/v2/results", body, uuid.NewString())
	requireRefused(t, "an issue of a hidden project", hidden, http.StatusNotFound, "ISSUE_NOT_FOUND")
	same := strings.ReplaceAll(missing.Body.String(), "HIDDEN-99999", rig.other)
	if hidden.Body.String() != same || fmt.Sprint(withoutRequestID(hidden.Header())) != fmt.Sprint(withoutRequestID(missing.Header())) {
		t.Errorf("a hidden issue: %v %s\nan absent one: %v %s", hidden.Header(), hidden.Body.String(), missing.Header(), same)
	}
	if written := rig.written(t); written != "0 results, 0 events" {
		t.Errorf("after the refusals the store holds %s", written)
	}
}

func withoutRequestID(header http.Header) http.Header {
	kept := header.Clone()
	for _, name := range []string{"X-Request-Id", contracts.IdempotencyKeyHeader, "Date", "Content-Length"} {
		kept.Del(name)
	}
	return kept
}

// A token for one project gets the refusal of today where the body names an issue of another one,
// since the entry reads the issue as its own address does.
func TestATokenForOneProjectWritesNoResultInAnotherThroughASwitch(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	agent := agentHolding(t, rig.BrokerTokenRig, "an agent limited to one project", func(says *ciphertoken.Introspection) {
		says.ProjectScope, says.Projects = ciphertoken.ProjectScopeNamed, []string{repeatsOpen}
	})
	rest := func(of map[string]any) map[string]any {
		return apitest.ResultBody("k1", "pass", apitest.HeadCommit, of)
	}
	old := agent.send(t, "/api/v2/issues/"+rig.other+"/results", rest(nil), uuid.NewString())
	requireRefused(t, "the route of the case", old, http.StatusForbidden, "PROJECT_SCOPE")
	switched := agent.send(t, "/api/v2/results", rest(map[string]any{"kind": "check", "issue": rig.other}), uuid.NewString())
	if switched.Code != old.Code || switched.Body.String() != old.Body.String() {
		t.Errorf("the switch: %d %s\nthe route of the case: %d %s", switched.Code, switched.Body.String(), old.Code, old.Body.String())
	}
	if answer := agent.send(t, "/api/v2/results", rest(map[string]any{"kind": "check", "issue": rig.issue}), uuid.NewString()); answer.Code != http.StatusCreated {
		t.Errorf("the token's own project: answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	if written := rig.written(t); written != "1 results, 1 events" {
		t.Errorf("the store holds %s, want the one of the token's own project", written)
	}
}

func TestASwitchKeepsOneWriteUnderOneKey(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	const address = "/api/v2/results"
	old := "/api/v2/issues/" + rig.issue + "/results"
	carry := `{"kind":"carry","issue":"` + rig.issue + `","check":"k1","commit":"` + apitest.FormerB + `","carried_from":"` + apitest.FormerA + `","reason":"Nothing it reads changed."}`
	elsewhere := strings.Replace(rig.check(""), rig.issue, rig.other, 1)
	for _, again := range []struct {
		name, first, body, then, repeat string
		kept                            bool
	}{
		{"the same request", address, rig.check(""), address, rig.check(""), true},
		{"the route of the case, then the switch", old, `{` + switchedRest + `}`, address, rig.check(""), true},
		{"the switch, then the route of the case", address, rig.check(""), old, `{` + switchedRest + `}`, true},
		{"the other kind", address, rig.check(""), address, carry, false},
		{"the other issue", address, rig.check(""), address, elsewhere, false},
		{"one member more that no kind declares", address, rig.check(""), address, rig.check(`,"colour":"red"`), false},
		{"the members in another order", old, `{` + switchedRest + `}`, address, `{"kind":"check","verdict":"pass","issue":"` + rig.issue + `","check":"k1","commit":"` + apitest.HeadCommit + `","negative_control":"Broke it and the run failed."}`, false},
		{"the real write, then a dry run", address, rig.check(""), address + "?dry_run=true", rig.check(""), false},
		{"a dry run, then the real write", address + "?dry_run=true", rig.check(""), address, rig.check(""), false},
		{"a dry run twice", address + "?dry_run=true", rig.check(""), address + "?dry_run=true", rig.check(""), true},
	} {
		key := uuid.NewString()
		first := rig.post(t, again.first, again.body, key)
		if first.Code/100 != 2 {
			t.Errorf("%s: the first answer is %d %s", again.name, first.Code, first.Body.String())
			continue
		}
		before := rig.written(t)
		repeat := rig.post(t, again.then, again.repeat, key)
		if !again.kept {
			requireRefused(t, again.name, repeat, http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused)
		} else if !isKeptAnswer(repeat, first.Code) || repeat.Body.String() != first.Body.String() {
			t.Errorf("%s: answered %d %s, want the kept answer %d %s", again.name, repeat.Code, repeat.Body.String(), first.Code, first.Body.String())
		}
		if after := rig.written(t); after != before {
			t.Errorf("%s: the repeat wrote: %s before, %s after", again.name, before, after)
		}
	}

	before := rig.written(t)
	key, answers := uuid.NewString(), make([]*httptest.ResponseRecorder, 2)
	var sent sync.WaitGroup
	for at := range answers {
		sent.Go(func() { answers[at] = rig.post(t, address, rig.check(""), key) })
	}
	sent.Wait()
	created := 0
	for _, answer := range answers {
		if answer.Code == http.StatusCreated {
			created++
		} else {
			requireRefused(t, "one of two requests at a time", answer, http.StatusConflict, contracts.IdempotencyKeyInFlight)
		}
	}
	if created == 0 || oneMore(before) != rig.written(t) {
		t.Errorf("two requests at a time under one key: %d were answered 201, and the store went from %s to %s", created, before, rig.written(t))
	}
}

func oneMore(written string) string {
	var results, events int
	_, _ = fmt.Sscanf(written, "%d results, %d events", &results, &events)
	return fmt.Sprintf("%d results, %d events", results+1, events+1)
}

func TestASwitchGivesAKeptAnswerToNoOtherCaller(t *testing.T) {
	t.Parallel()
	rig := newSwitchRig(t)
	body, key := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"kind": "check", "issue": rig.issue}), uuid.NewString()
	agent := agentOfThePerson(t, rig.BrokerTokenRig, "an agent of the person", repeatsOpen)
	first := agent.send(t, "/api/v2/results", body, key)
	requireWritten(t, "the first write", first, http.StatusCreated)
	readOnly := agentHolding(t, rig.BrokerTokenRig, "the same person's agent with a read-only token", readsAlone)
	requireRefused(t, readOnly.name, readOnly.send(t, "/api/v2/results", body, key), http.StatusForbidden, "READ_ONLY_TOKEN")
	testserver.SeedMember(t, rig.Database, rig.Deps, "stranger@example.com", "full", "")
	stranger := agentHolding(t, rig.BrokerTokenRig, "an agent of another person", func(says *ciphertoken.Introspection) {
		says.Person, says.Projects = "stranger@example.com", []string{repeatsOpen}
	})
	if answer := stranger.send(t, "/api/v2/results", body, key); answer.Body.String() == first.Body.String() || isKeptAnswer(answer, http.StatusCreated) {
		t.Errorf("%s got the kept answer of the first caller: %d %s", stranger.name, answer.Code, answer.Body.String())
	}
}

// A credential that no case admits is refused before a byte of the body is asked for or read.
func TestASwitchRefusesACredentialBeforeItReadsTheBody(t *testing.T) {
	t.Parallel()
	rig := newSwitchRigServing(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, BodyDrainClock: clocktest.New(time.Now().Add(-time.Hour)),
	})
	server := httptest.NewServer(testserver.BesideRows(rig.Served, rig.Handler, switchedResultsRow(t, rig.Served)))
	testcleanup.Add(t, server.Close)
	for _, waits := range []bool{false, true} {
		header := http.Header{}
		header.Set("Content-Type", "application/json")
		header.Set("Authorization", "Bearer no-token-of-anyone")
		if waits {
			header.Set("Expect", "100-continue")
		}
		response, answer := apitest.SendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, "/api/v2/results", header, 512<<10, nil).Answer()
		if response.StatusCode != http.StatusUnauthorized {
			t.Errorf("a body that never comes (Expect %v): answered %d %s, want 401", waits, response.StatusCode, answer)
		}
	}
}

// A server whose own table holds a route with cases starts, answers a write and a try there, and
// describes the cases in its document.
func TestAServerServesARouteWithCasesFromItsTable(t *testing.T) {
	t.Parallel()
	registries := testserver.RegistriesWithRows(func(s *core.Server) core.RouteRow {
		return resultsRowOf(func(pattern string) core.RouteRowForTest {
			return testserver.RegisteredRow(s, http.MethodPost, pattern)
		})
	})
	rig := newSwitchRigOn(t, registering(registries))
	before := rig.written(t)
	if tried := rig.post(t, "/api/v2/results?dry_run=true", rig.check(""), ""); tried.Code != http.StatusOK || rig.written(t) != before {
		t.Errorf("a try: answered %d %s, and the store went from %s to %s", tried.Code, tried.Body.String(), before, rig.written(t))
	}
	if first := rig.post(t, "/api/v2/results", rig.check(""), uuid.NewString()); first.Code != http.StatusCreated || rig.written(t) != oneMore(before) {
		t.Errorf("a write: answered %d %s, and the store went from %s to %s", first.Code, first.Body.String(), before, rig.written(t))
	}
	document := rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, "/api/v2/openapi", nil), apitest.BrokerTestPerson))
	var served struct {
		Paths map[string]map[string]struct {
			Cases    map[string]any `json:"x-cases"`
			Refusals map[string]any `json:"x-refusal-codes"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(document.Body.Bytes(), &served); err != nil {
		t.Fatalf("read the document of the API: %v", err)
	}
	if names := slices.Sorted(maps.Keys(served.Paths["/api/v2/results"]["post"].Cases)); !slices.Equal(names, []string{"carry", "check", "spec_check"}) {
		t.Errorf("the document of the API names the cases %q", names)
	}
	refusals := served.Paths["/api/v2/results"]["post"].Refusals
	for _, result := range switchedResults {
		for code := range served.Paths["/api/v2"+result.entry]["post"].Refusals {
			if _, named := refusals[atAFinalAddress(code)]; !named {
				t.Errorf("the document of the API names %s at %s, and not at the address with that case", code, result.entry)
			}
		}
	}
}
