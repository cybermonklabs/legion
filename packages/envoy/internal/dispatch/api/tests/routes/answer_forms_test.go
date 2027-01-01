//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	formsPattern = "/_test/me/made-up-answers"
	formsPath    = "/api/v2" + formsPattern
	laterForm    = "later-form"
	lostAnswer   = `update request_keys set status = null, headers = null, response = null, leased_at = now() - interval '1 hour'`
)

type firstAnswer struct {
	First string `json:"first"`
}

type laterAnswer struct {
	Later string `json:"later"`
}

func answerRow(form string, status int, answer any) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: formsPattern, Versions: core.OnlyV2ForAPI,
		Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Sight: core.SightOwnForAPI, Scope: core.ScopeDeploymentForAPI,
		Description: "Write a made-up answer.",
		Resource:    "made-up-answers", Kind: core.KindCollectionForAPI, NoCommand: "program-only:test",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}},
		Shape: core.RouteShape{Status: status, Response: answer}, RefusalForm: core.RefusalProblem,
		Refusals:   []apicode.Refusal{core.UndeclaredKeyRefusal},
		AnswerForm: form,
		Handler:    func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, status, answer) },
	}
}

type formsServer struct {
	served *api.ServerForTest
	rows   map[string]*formsRow
}

type formsRow struct {
	handler http.HandlerFunc
	ran     int
	claimed string
	judged  int
}

func newFormsServer(t *testing.T, database *store.Store, rows ...core.RouteRow) *formsServer {
	t.Helper()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
	return serveForms(t, served, rows...)
}

func serveForms(t *testing.T, served *api.ServerForTest, rows ...core.RouteRow) *formsServer {
	t.Helper()
	server := &formsServer{served: served, rows: map[string]*formsRow{}}
	var routes []core.ApiRoute
	for _, row := range rows {
		held := &formsRow{}
		server.rows[row.AnswerForm] = held
		route := requestkit.MountRowForTest(row)[0]
		answers := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			held.ran++
			if err := served.Deps.Store.Pool.QueryRow(r.Context(), `select answer_form from request_keys where status is null and path = $1`, formsPath).Scan(&held.claimed); err != nil {
				t.Errorf("read the form of the claimed key: %v", err)
			}
			answers(w, r)
		}
		if route.AuthorizeStoredSuccess == nil {
			route.AuthorizeStoredSuccess = func(_ http.ResponseWriter, _ *http.Request, stored []byte) ([]byte, bool) {
				held.judged++
				return stored, true
			}
		}
		routes = append(routes, route)
		held.handler = api.ServerRouteHandlerForTest(served, route)
	}
	served.AnswerReaders = core.AnswerReadersOf(routes)
	return server
}

func (server *formsServer) send(t *testing.T, form, key string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, formsPath, strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	for index := 0; index < len(headers); index += 2 {
		request.Header.Set(headers[index], headers[index+1])
	}
	answer := httptest.NewRecorder()
	server.rows[form].handler(answer, apitest.WithPerson(request, "alice"))
	return answer
}

func bothForms() []core.RouteRow {
	return []core.RouteRow{
		answerRow("", http.StatusCreated, firstAnswer{First: "as it was"}),
		answerRow(laterForm, http.StatusOK, laterAnswer{Later: "as it is"}),
	}
}

func requireRepeated(t *testing.T, what string, first, repeat *httptest.ResponseRecorder) {
	t.Helper()
	if !isKeptAnswer(repeat, first.Code) || repeat.Body.String() != first.Body.String() {
		t.Errorf("%s: answered %d %s, want the first answer %d %s", what, repeat.Code, repeat.Body.String(), first.Code, first.Body.String())
	}
}

// Two rows have one address and two forms. A repeat at either gets the first answer in its first form and status, and
// the row that wrote the answer judges it.
func TestARepeatReadsAKeptAnswerAsTheRowThatWroteIt(t *testing.T) {
	t.Parallel()
	server := newFormsServer(t, nil, bothForms()...)
	for wrote, reached := range map[string]string{"": laterForm, laterForm: ""} {
		what, key := fmt.Sprintf("wrote as %q, repeated at %q", wrote, reached), uuid.NewString()
		first := server.send(t, wrote, key)
		requireWritten(t, what, first, server.statusOf(wrote))
		before := *server.rows[reached]
		writer := server.rows[wrote].judged
		requireRepeated(t, what, first, server.send(t, reached, key))
		if after := *server.rows[reached]; after.ran != before.ran || after.judged != before.judged || server.rows[wrote].judged != writer+1 {
			t.Errorf("%s: the row that was reached ran %d times and judged %d, and the writing row judged %d: want 0, 0 and 1",
				what, after.ran-before.ran, after.judged-before.judged, server.rows[wrote].judged-writer)
		}
		requireRepeated(t, what+", and at the writing row again", first, server.send(t, wrote, key))
	}
}

func (*formsServer) statusOf(form string) int {
	if form == "" {
		return http.StatusCreated
	}
	return http.StatusOK
}

// The claim of a key states the form before the write has an answer, with and without an invocation, and where a request
// takes over a key whose run ended without an answer.
func TestTheClaimOfAKeyStatesTheFormOfItsRow(t *testing.T) {
	t.Parallel()
	server := newFormsServer(t, nil, bothForms()...)
	for _, form := range []string{"", laterForm} {
		for what, headers := range map[string][]string{
			"a plain claim": nil,
			"a step of an invocation": {contracts.DispatchInvocationIDHeader, uuid.NewString(),
				contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64)},
		} {
			row := server.rows[form]
			row.claimed = "none"
			requireWritten(t, what, server.send(t, form, uuid.NewString(), headers...), server.statusOf(form))
			if row.claimed != form {
				t.Errorf("%s of a row with the form %q holds %q while the write runs", what, form, row.claimed)
			}
		}
	}
	for left, taking := range map[string]string{"": laterForm, laterForm: ""} {
		what, key := fmt.Sprintf("%q takes over from %q", taking, left), uuid.NewString()
		requireWritten(t, what, server.send(t, left, key), server.statusOf(left))
		apitest.SeedExec(t, server.served.Deps.Store, "the run ends without an answer", lostAnswer+`, committed_at = null where idempotency_key = $1`, key)
		server.rows[taking].claimed = "none"
		taken := server.send(t, taking, key)
		requireWritten(t, what, taken, server.statusOf(taking))
		if claimed := server.rows[taking].claimed; claimed != taking {
			t.Errorf("%s: the key holds the form %q while the write runs", what, claimed)
		}
		requireRepeated(t, what, taken, server.send(t, left, key))
	}
}

func rebuilding(s *core.Server, row core.RouteRow, rebuilt any) core.RouteRow {
	status := row.Shape.Status
	row.Recovery = core.RecoverableWrite[core.InterruptRecovery]{
		Replay: func(w http.ResponseWriter, _ *http.Request, _ core.InterruptRecovery, _ []byte) {
			core.WriteJSON(w, status, rebuilt)
		},
	}.On(s)
	return row
}

// A lost answer is built again by the row that claimed the key. Where the server serves no row of its form, the repeat
// is told that the write landed.
func TestALostAnswerIsBuiltAgainInTheFormOfItsClaim(t *testing.T) {
	t.Parallel()
	rows := func(served *api.ServerForTest) []core.RouteRow {
		rows := bothForms()
		return []core.RouteRow{
			rebuilding(served.Server, rows[0], firstAnswer{First: "built again"}),
			rebuilding(served.Server, rows[1], laterAnswer{Later: "built again"}),
		}
	}
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	server := serveForms(t, served, rows(served)...)
	key := uuid.NewString()
	requireWritten(t, "the write", server.send(t, "", key), http.StatusCreated)
	apitest.SeedExec(t, database, "its answer is lost", lostAnswer+`, recovery = '{}', committed_at = now() where idempotency_key = $1`, key)
	for _, reached := range []string{laterForm, ""} {
		if repeat := server.send(t, reached, key); !isKeptAnswer(repeat, http.StatusCreated) || apitest.DecodeBody[firstAnswer](t, repeat).First != "built again" {
			t.Errorf("the repeat at %q: %d %s, want 201 and the answer that the first row builds", reached, repeat.Code, repeat.Body.String())
		}
	}
	_, _, _, next := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
	alone := serveForms(t, next, rows(next)[1])
	requireRefused(t, "no row of the form is served", alone.send(t, laterForm, key), http.StatusConflict, contracts.IdempotencyKeyCommitted)
}

// One address changes the form of its answer from one server to the next. The next server gives an answer of the form
// before only where it serves a row of that form, and its new row neither judges nor answers it.
func TestAKeptAnswerOfAFormThatNoRowHasIsNotRepeated(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	before := serveForms(t, served, bothForms()[0])
	key := uuid.NewString()
	first := before.send(t, "", key)
	requireWritten(t, "the server before", first, http.StatusCreated)

	after := newFormsServer(t, database, bothForms()[1])
	repeat := after.send(t, laterForm, key)
	requireRefused(t, "the address has another form", repeat, http.StatusCreated, contracts.IdempotencyAnswerNotKept, "no longer answers in the form")
	if row := after.rows[laterForm]; !apitest.Replayed(repeat) || strings.Contains(repeat.Body.String(), "as it was") || row.judged != 0 || row.ran != 0 {
		t.Errorf("the repeat: %s, judged %d times by the new row, which ran %d times", repeat.Body.String(), row.judged, row.ran)
	}

	both := newFormsServer(t, database, bothForms()...)
	requireRepeated(t, "a row of the form before is served", first, both.send(t, laterForm, key))
	if judged := both.rows[laterForm].judged; judged != 0 {
		t.Errorf("the new row judged the answer of the form before %d times", judged)
	}
}

// The release before names no form when it claims a key, so the key holds the empty one.
func TestAKeyOfTheReleaseBeforeHoldsTheEmptyForm(t *testing.T) {
	t.Parallel()
	server := newFormsServer(t, nil, bothForms()...)
	for _, form := range []string{"", laterForm} {
		written, key := uuid.NewString(), uuid.NewString()
		first := server.send(t, form, written)
		requireWritten(t, form, first, server.statusOf(form))
		apitest.SeedExec(t, server.served.Deps.Store, "the release before keeps the answer", `
			insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers, response, committed_at)
			select login, $2, request_digest, method, path, null, status, headers, response, committed_at from request_keys where idempotency_key = $1`, written, key)
		for _, reached := range []string{"", laterForm} {
			judged := server.rows[""].judged
			requireRepeated(t, fmt.Sprintf("repeated at %q", reached), first, server.send(t, reached, key))
			if server.rows[""].judged != judged+1 {
				t.Errorf("repeated at %q: the row of the empty form judged the answer %d times, want once", reached, server.rows[""].judged-judged)
			}
		}
	}
}

type deliveredAnswer struct {
	Deliveries []model.CommentDelivery `json:"deliveries"`
}

// What a caller reads of a delivery in a kept answer goes by the row that wrote it: a repeat at a row whose own answer
// holds no delivery gets what the first request got.
func TestTheDeliveriesOfAKeptAnswerAreReadAsTheRowThatWroteIt(t *testing.T) {
	t.Parallel()
	const holder = "session-of-the-role-0001"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	testserver.SeedProject(t, rig, repeatsHidden, "Hidden")
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	delivered := answerRow("", http.StatusCreated, deliveredAnswer{Deliveries: []model.CommentDelivery{{
		CommentID: uuid.NewString(), Target: "role:legion-hidden-tester", Attempt: 1, Delivery: "btw", State: "sent",
		SessionID: new(holder), EnvelopeID: new("envelope-1"), CreatedAt: time.Now().UTC(),
	}}})
	server := serveForms(t, rig.Served, delivered, bothForms()[1])
	agent, key := agentOfThePerson(t, rig, "an agent with a token for one project", repeatsOpen), uuid.NewString()
	sendAt := func(form string) *httptest.ResponseRecorder {
		rig.Handler = server.rows[form].handler
		return agent.send(t, formsPath, map[string]any{}, key)
	}
	first := sendAt("")
	requireWritten(t, "the write", first, http.StatusCreated)
	var kept string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select convert_from(response, 'utf8') from request_keys where idempotency_key = $1`, key).Scan(&kept); err != nil {
		t.Fatalf("read the kept answer: %v", err)
	}
	if !strings.Contains(kept, holder) || strings.Contains(first.Body.String(), holder) {
		t.Fatalf("the key holds %s and the first request got %s: want the session in the first alone", kept, first.Body.String())
	}
	requireRepeated(t, "at the row without deliveries", first, sendAt(laterForm))
}

func TestEachRowReadsTheKeptAnswersOfItsAddress(t *testing.T) {
	t.Parallel()
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{AgentTokens: apitest.SharedAgentTokens(t, "agent-token")})
	walked := 0
	for route := range core.AnsweringRoutes(api.ServerRoutesForTest(served)) {
		walked++
		method, pattern := route.KeyedAddress()
		reader, found := served.AnswerReaders.Of(*route, route.AnswerForm)
		if !found {
			t.Errorf("no row reads the kept answers of %s %s", route.Method, route.Pattern)
			continue
		}
		if ofMethod, ofPattern := reader.KeyedAddress(); ofMethod != method || ofPattern != pattern || reader.AnswerForm != route.AnswerForm {
			t.Errorf("%s %s with the form %q reads the kept answers of %s %s with the form %q", ofMethod, ofPattern, reader.AnswerForm, method, pattern, route.AnswerForm)
		}
		if _, found := served.AnswerReaders.Of(*route, "a-form-of-no-row"); found {
			t.Errorf("a row of %s %s reads a form that it does not state", method, pattern)
		}
	}
	if walked == 0 {
		t.Fatal("the server serves no row")
	}
}

func TestTheStartRefusesAnAnswerFormThatCannotStand(t *testing.T) {
	t.Parallel()
	const refused = "a route whose AnswerForm cannot stand: POST " + formsPath
	starts := func(row core.RouteRow) string {
		return testserver.RegisterRefusalOf(t, testserver.RegistriesWithRows(func(*core.Server) core.RouteRow { return row }))
	}
	for form, stands := range map[string]bool{"": true, "answer": true, "answer-row-2": true, "Answer": false, "answer row": false, "answer_row": false, "réponse": false} {
		if refusal := starts(answerRow(form, http.StatusOK, laterAnswer{})); stands != (refusal == "") || !stands && !strings.Contains(refusal, refused) {
			t.Errorf("the start with the form %q: %q, want it to stand: %t", form, refusal, stands)
		}
	}
	fromARecord := answerRow(laterForm, http.StatusOK, laterAnswer{})
	fromARecord.Recovery.Keyed.ReplayBeforeClaim = func(http.ResponseWriter, *http.Request, string, string, string) bool { return false }
	if refusal := starts(fromARecord); !strings.Contains(refusal, refused) || !strings.Contains(refusal, "a record of its own") {
		t.Errorf("the start with a row that answers a repeat from its own record: %q", refusal)
	}
	fromARecord.AnswerForm = ""
	if refusal := starts(fromARecord); refusal != "" {
		t.Errorf("the start with a row that states no form and answers a repeat from its own record: %q", refusal)
	}
}
