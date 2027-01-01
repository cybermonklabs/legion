//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func invocationSender(t *testing.T, handler http.Handler, invocation string) func(method, path string, body any, key string) *httptest.ResponseRecorder {
	return func(method, path string, body any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.WithPerson(apitest.BrokerRequest(t, method, "/api/v2"+path, body, "", ""), "alice")
		if method != http.MethodGet {
			request.Header.Set(contracts.DispatchInvocationIDHeader, invocation)
			request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
}

type unansweredStops struct {
	*agentstream.Memory
	err error
}

func (s *unansweredStops) Interrupt(send, reply context.Context, session, turn, writer string) (agentstream.Frame, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.Memory.Interrupt(send, reply, session, turn, writer)
}

func stepsNamed(t *testing.T, response *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	named := map[string]string{}
	body := apitest.DecodeBody[struct {
		Read    []invocations.Step `json:"steps"`
		Refused []invocations.Step `json:"invocation_steps"`
	}](t, response)
	steps := body.Read
	if apirefusal.IsProblem(response.Header()) {
		steps = body.Refused
	}
	for _, step := range steps {
		code := 0
		if step.Status != nil {
			code = *step.Status
		}
		named[step.Key] = fmt.Sprintf("%s %d", step.State, code)
	}
	return named
}

func TestInvocationRefusalNamesStepsThatWroteOutsideTheDatabase(t *testing.T) {
	t.Parallel()
	secrets := apitest.NewTourSecretsBroker(t)
	stream := &unansweredStops{Memory: agentstream.NewMemory()}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: secrets.Server.URL, AgentStream: stream})
	send := invocationSender(t, handler, "outside-effects")
	looksUp := func(id string) {
		secrets.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, map[string]string{
			"record_id": id, "kind": "launcher_credential", "state": "pending", "approver": "alice",
		})
	}
	var taken []string
	for _, step := range []struct {
		name, method, path string
		body               any
		broker             string
	}{
		{"denial", http.MethodPut, "/credential-requests/%s/state", map[string]any{"state": "denied", "code": "ABCD-EFGH"}, "/v1/credential-requests/%s/deny"},
		{"dismissal", http.MethodPut, "/credential-requests/%s/state", map[string]any{"state": "dismissed"}, "/v1/credential-requests/%s/dismiss"},
		{"grant", http.MethodDelete, "/credential-grants/%s", nil, "/v1/grants/%s/revoke-by-approver"},
		{"machine-login", http.MethodDelete, "/machine-logins/%s", nil, "/v1/launcher-credentials/%s/revoke-by-approver"},
		{"sign-in", http.MethodDelete, "/me/signins/%s", nil, "/v1/person-signins/%s/revoke"},
	} {
		id := uuid.NewString()
		looksUp(id)
		if response := send(step.method, fmt.Sprintf(step.path, id), step.body, step.name); response.Code/100 != 2 {
			t.Fatalf("%s: %d %s, want it taken", step.name, response.Code, response.Body)
		}
		taken = append(taken, step.name)
		id = uuid.NewString()
		looksUp(id)
		secrets.Answer(http.MethodPost, fmt.Sprintf(step.broker, id), http.StatusNotFound, map[string]string{"code": apicode.NotFound.Name(), "error": "no such record"})
		if response := send(step.method, fmt.Sprintf(step.path, id), step.body, step.name+"-refused"); response.Code < http.StatusBadRequest {
			t.Fatalf("%s that the broker refuses: %d %s, want a refusal", step.name, response.Code, response.Body)
		}
	}
	codeless := uuid.NewString()
	secrets.Answer(http.MethodPost, "/v1/credential-requests/"+codeless+"/approve", http.StatusBadRequest,
		map[string]string{"code": "CODE_REQUIRED", "error": "code is required to decide a machine login"})
	if response := send(http.MethodPut, "/credential-requests/"+codeless+"/state", map[string]any{"state": "approved"}, "approval-with-no-code"); response.Code != http.StatusBadRequest {
		t.Fatalf("an approval with no code: %d %s, want the broker's 400", response.Code, response.Body)
	}
	for _, stop := range []struct {
		name, frame string
		err         error
		status      int
	}{
		{"stop", `{"v":1,"outcome":"stopped","withdrawn":[]}`, nil, http.StatusOK},
		{"stop-of-nothing", `{"v":1,"outcome":"nothing_to_stop"}`, nil, http.StatusOK},
		{"stop-unanswered", "", agentstream.ErrNoAnswer, http.StatusConflict},
		{"stop-unreadable", `{}`, nil, http.StatusConflict},
		{"stop-nobody-hears", "", agentstream.ErrNoResponder, http.StatusConflict},
	} {
		stream.err = stop.err
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(stop.frame))
		if response := send(http.MethodPost, apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}, stop.name); response.Code != stop.status {
			t.Fatalf("%s: %d %s, want %d", stop.name, response.Code, response.Body, stop.status)
		}
		if !errors.Is(stop.err, agentstream.ErrNoResponder) {
			taken = append(taken, stop.name)
		}
	}

	refused := send(http.MethodDelete, "/comments/"+uuid.NewString(), nil, "refused")
	if refused.Code != http.StatusNotFound {
		t.Fatalf("the refused step: %d %s, want 404", refused.Code, refused.Body)
	}
	var named []string
	for _, step := range apitest.DecodeBody[struct {
		Steps []struct{ Key string } `json:"invocation_steps"`
	}](t, refused).Steps {
		named = append(named, step.Key)
	}
	if !slices.Equal(named, taken) {
		t.Errorf("the refusal names %q, want the steps that landed or may have, %q", named, taken)
	}
}

func TestAStepThatMayHaveWrittenOutsideTheDatabaseReadsAsRecovered(t *testing.T) {
	t.Parallel()
	const dropped, held = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	const refused = "33333333-3333-4333-8333-333333333333"
	var asked sync.Map
	taken, release := make(chan struct{}), make(chan struct{})
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, again := asked.LoadOrStore(r.URL.Path, true); !again {
			switch {
			case strings.Contains(r.URL.Path, dropped), strings.Contains(r.URL.Path, refused):
				panic(http.ErrAbortHandler)
			case strings.Contains(r.URL.Path, held):
				close(taken)
				<-release
			}
		} else if strings.Contains(r.URL.Path, refused) {
			core.WriteJSON(w, http.StatusNotFound, map[string]string{"code": apicode.NotFound.Name(), "error": "no such record"})
			return
		}
		core.WriteJSON(w, http.StatusOK, map[string]string{"state": "revoked"})
	}))
	testcleanup.Add(t, broker.Close)
	free := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, free)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: broker.URL})
	send := invocationSender(t, handler, "may-have-landed")
	revoke := func(id, key string) *httptest.ResponseRecorder {
		return send(http.MethodDelete, "/credential-grants/"+id, nil, key)
	}
	refusals := 0
	requireStep := func(when, key, state string, status int) {
		t.Helper()
		refusals++
		later := send(http.MethodDelete, "/comments/"+uuid.NewString(), nil, fmt.Sprintf("later-%d", refusals))
		for where, response := range map[string]*httptest.ResponseRecorder{
			"a later refusal": later, "the invocation's read": send(http.MethodGet, "/me/invocations/may-have-landed", nil, ""),
		} {
			if found, want := stepsNamed(t, response)[key], fmt.Sprintf("%s %d", state, status); found != want {
				t.Errorf("%s: %s shows %s as %q, want %q: %s", when, where, key, found, want, response.Body)
			}
		}
	}

	if response := revoke(dropped, "dropped"); response.Code < http.StatusInternalServerError {
		t.Fatalf("a revoke whose answer was lost: %d %s, want a 5xx", response.Code, response.Body)
	}
	requireStep("the broker's answer was lost", "dropped", requestkit.InvocationStateRecoveredForTest, 0)
	if response := revoke(dropped, "dropped"); response.Code != http.StatusNoContent {
		t.Fatalf("the repeat of the lost revoke: %d %s, want 204", response.Code, response.Body)
	}
	requireStep("the lost revoke was repeated", "dropped", requestkit.InvocationStateAnsweredForTest, http.StatusNoContent)

	if response := revoke(refused, "refused"); response.Code < http.StatusInternalServerError {
		t.Fatalf("a second revoke whose answer was lost: %d %s, want a 5xx", response.Code, response.Body)
	}
	if response := revoke(refused, "refused"); response.Code != http.StatusNotFound {
		t.Fatalf("the repeat that the broker refuses: %d %s, want 404", response.Code, response.Body)
	}
	requireStep("the repeat of a lost revoke was refused", "refused", requestkit.InvocationStateAnsweredForTest, http.StatusNotFound)

	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- revoke(held, "held") }()
	testwait.Receive(t, "the broker's receipt of the held revoke", taken)
	requireStep("the broker holds the answer", "held", requestkit.InvocationStateInFlightForTest, 0)
	if _, err := database.Pool.Exec(t.Context(), `update request_keys k set leased_at = now() - interval '1 hour'
		from request_invocation_steps s
		where s.login = k.login and s.physical_key = k.idempotency_key and s.step_key = 'held'`); err != nil {
		t.Fatalf("lapse the lease of the held revoke: %v", err)
	}
	requireStep("the lease of the held revoke lapsed", "held", requestkit.InvocationStateRecoveredForTest, 0)
	if response := revoke(held, "held"); response.Code != http.StatusNoContent {
		t.Fatalf("the repeat of the held revoke: %d %s, want 204", response.Code, response.Body)
	}
	free()
	apitest.AwaitResponse(t, first)
	requireStep("the held revoke was repeated", "held", requestkit.InvocationStateAnsweredForTest, http.StatusNoContent)
}

func TestAStopThatCommittedAndLostItsAnswerReadsAsCommitted(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
		apitest.InterruptTestSession: {Title: "stop target", Capabilities: []string{"steer"}},
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: listener.Url})
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession).ID)
	send := invocationSender(t, handler, "committed-stop")
	stop := func() *httptest.ResponseRecorder {
		return send(http.MethodPost, apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}, "stop")
	}
	apitest.SeedExec(t, database, "lose the stop's answer", `
		create function lose_answer() returns trigger language plpgsql as 'begin return null; end';
		create trigger lose_answers before update on request_keys for each row
			when (new.status is not null) execute function lose_answer()`)
	if response := stop(); response.Code != http.StatusOK {
		t.Fatalf("the stop: %d %s, want 200", response.Code, response.Body)
	}
	apitest.SeedExec(t, database, "keep answers again and lapse the stop's lease", `
		drop trigger lose_answers on request_keys;
		update request_keys set leased_at = now() - interval '1 hour' where status is null`)

	later := send(http.MethodDelete, "/comments/"+uuid.NewString(), nil, "later")
	read := send(http.MethodGet, "/me/invocations/committed-stop", nil, "")
	for where, response := range map[string]*httptest.ResponseRecorder{"a later refusal": later, "the invocation's read": read} {
		if found, want := stepsNamed(t, response)["stop"], requestkit.InvocationStateCommittedForTest+" 0"; found != want {
			t.Errorf("%s shows the stop as %q, want %q: %s", where, found, want, response.Body)
		}
	}
	if again := stop(); again.Code != http.StatusConflict || apitest.RefusalCode(again.Body.Bytes()) != apicode.KeyCommitted.Name() {
		t.Errorf("the stop sent again: %d %s, want 409 %s", again.Code, again.Body, apicode.KeyCommitted.Name())
	}
	if asked := stream.Interrupts(apitest.InterruptTestSession); len(asked) != 1 {
		t.Errorf("the session was asked to stop %q, want one request", asked)
	}
}

func TestAStepRefusedAfterItWroteOutsideTheDatabaseIsNamed(t *testing.T) {
	t.Parallel()
	record := uuid.NewString()
	var lookups atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/v1/machine-logins/lookup":
			core.WriteJSON(w, http.StatusOK, map[string]string{"state": "denied"})
		case lookups.Add(1) == 1:
			core.WriteJSON(w, http.StatusOK, map[string]string{"record_id": record, "kind": "launcher_credential", "state": "pending", "approver": "alice"})
		default:
			core.WriteJSON(w, http.StatusForbidden, map[string]string{"code": apicode.BrowserSignInRequired.Name(), "error": "a browser sign-in is required"})
		}
	}))
	testcleanup.Add(t, broker.Close)
	stream := agentstream.NewMemory()
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
		apitest.InterruptTestSession: {Title: "stop target", Capabilities: []string{"steer"}},
	})
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: broker.URL, AgentStream: stream, EnvoyURL: listener.Url})
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession).ID)
	apitest.SeedExec(t, database, "lose the events of withdrawals", `
		create function lose_event() returns trigger language plpgsql as 'begin return null; end';
		create trigger lose_withdrawals before insert on events for each row
			when (new.type = 'message.withdrawn') execute function lose_event()`)
	send := invocationSender(t, handler, "refused-after-it-wrote")

	for _, step := range []struct {
		name, method, path string
		body               any
		status             int
	}{
		{"denial", http.MethodPut, "/credential-requests/" + record + "/state", map[string]any{"state": "denied", "code": "ABCD-EFGH"}, http.StatusForbidden},
		{"stop", http.MethodPost, apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}, http.StatusNotFound},
	} {
		if response := send(step.method, step.path, step.body, step.name); response.Code != step.status {
			t.Fatalf("%s: %d %s, want %d", step.name, response.Code, response.Body, step.status)
		}
		refused := send(http.MethodDelete, "/comments/"+uuid.NewString(), nil, "after-"+step.name)
		if found, want := stepsNamed(t, refused)[step.name], fmt.Sprintf("%s %d", requestkit.InvocationStateAnsweredForTest, step.status); found != want {
			t.Errorf("a later refusal shows %s as %q, want %q: %s", step.name, found, want, refused.Body)
		}
	}
	const stop = "POST /api/v2/agents/{session_id}/interrupts"
	if undeclared := apitest.TakeRoutePolicyViolations(stop); len(undeclared) != 1 || undeclared[0].Code != apicode.NotFound || undeclared[0].Scope != apirefusal.ScopeHandler {
		t.Errorf("%s recorded %d refusals its row does not declare, want one: the handler's NOT_FOUND of the event the trigger loses, which no program loses: %s",
			stop, len(undeclared), apitest.FormatRoutePolicyViolations(undeclared))
	}
}

type takenBack struct {
	*agentstream.Memory
	then   func()
	answer error
}

func (s takenBack) TakeBack(context.Context, string, string, int64, string) ([]string, error) {
	s.then()
	return nil, s.answer
}

func TestATakeBackWhoseCallerLostTheAgentMeanwhileIsNamed(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{
		"taken back":                 nil,
		"refused after a turn's end": &agentstream.Refused{Reason: "A background job of the agent still runs."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			takeBackLosingTheAgent(t, answer)
		})
	}
}

func takeBackLosingTheAgent(t *testing.T, answer error) {
	t.Helper()
	var loses func()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: takenBack{agentstream.NewMemory(), func() { loses() }, answer}})
	apitest.CreateArtifactIssue(t, handler)
	testserver.MakeProjectPrivate(t, database, deps, "TEST")
	apitest.SeedExec(t, database, "give the project to a stranger", `update projects set owner = 'stranger@example.com' where key = 'TEST'`)
	apitest.SeedExec(t, database, "an open project", `insert into projects (key, name, default_assignee) values ('OPEN', 'Open', 'alice')`)
	apitest.SeedSession(t, database, apitest.InterruptTestSession, "OPEN")
	loses = func() { apitest.SeedSession(t, database, apitest.InterruptTestSession, "TEST") }
	send := invocationSender(t, handler, "lost-the-agent")
	back := send(http.MethodPatch, "/agents/"+apitest.InterruptTestSession, map[string]any{"take_back_turn": map[string]any{"cursor": "before:1", "seq": 1}}, "back")
	if back.Code != http.StatusConflict || !strings.Contains(back.Body.String(), "no session is listening") {
		t.Fatalf("the take back whose caller lost the agent: %d %s, want 409 as for an unknown agent", back.Code, back.Body)
	}
	later := send(http.MethodDelete, "/comments/"+uuid.NewString(), nil, "later")
	if found, want := stepsNamed(t, later)["back"], fmt.Sprintf("%s %d", requestkit.InvocationStateAnsweredForTest, http.StatusConflict); found != want {
		t.Errorf("a later refusal shows the take back as %q, want %q: %s", found, want, later.Body)
	}
}

func TestARepeatedRefusalNamesTheEarlierStepsOnEachReplay(t *testing.T) {
	t.Parallel()
	secrets := apitest.NewTourSecretsBroker(t)
	grant, record := uuid.NewString(), uuid.NewString()
	const lookup = "/v1/machine-logins/lookup"
	denial := "/v1/credential-requests/" + record + "/deny"
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == denial {
			secrets.Answer(http.MethodPost, lookup, http.StatusForbidden,
				map[string]string{"code": apicode.BrowserSignInRequired.Name(), "error": "a browser sign-in is required"})
		}
		secrets.Server.Config.Handler.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, broker.Close)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: broker.URL})
	issue := apitest.CreateArtifactIssue(t, handler)
	secrets.Answer(http.MethodPost, "/v1/grants/"+grant+"/revoke-by-approver", http.StatusNotFound,
		map[string]string{"code": apicode.NotFound.Name(), "error": "no such record"})
	secrets.Answer(http.MethodPost, denial, http.StatusOK, map[string]string{"state": "denied"})
	secrets.Answer(http.MethodPost, lookup, http.StatusOK,
		map[string]string{"record_id": record, "kind": "launcher_credential", "state": "pending", "approver": "alice"})
	for index, step := range []struct {
		name, method, path string
		body               any
		status             int
		outside            bool
	}{
		{"a broker's refusal", http.MethodDelete, "/credential-grants/" + grant, nil, http.StatusNotFound, false},
		{"a refusal after a write outside the database", http.MethodPut, "/credential-requests/" + record + "/state",
			map[string]any{"state": "denied", "code": "ABCD-EFGH"}, http.StatusForbidden, true},
		{"a refusal of a write that keeps a recovery point", http.MethodPost, "/issues/" + issue.Key + "/comments",
			map[string]any{"body": ""}, http.StatusBadRequest, false},
	} {
		t.Run(step.name, func(t *testing.T) {
			invocation := fmt.Sprintf("repeated-refusal-%d", index)
			send := invocationSender(t, handler, invocation)
			if noted := send(http.MethodPost, "/issues/"+issue.Key+"/comments", map[string]any{"body": "An earlier step."}, "note"); noted.Code != http.StatusCreated {
				t.Fatalf("the earlier step: %d %s", noted.Code, noted.Body)
			}
			first := send(step.method, step.path, step.body, "refused")
			if first.Code != step.status {
				t.Fatalf("the first answer: %d %s, want %d", first.Code, first.Body, step.status)
			}
			const stored = ` from request_invocation_steps s join request_invocations i using (login, generation)
				where s.login = k.login and s.physical_key = k.idempotency_key and s.step_key = 'refused' and i.invocation_id = $1`
			if kept := apitest.CountRows(t, database, `select count(*) from request_keys k where recovery ? 'outside' and exists (select 1`+stored+`)`, invocation) == 1; kept != step.outside {
				t.Fatalf("the key keeps its point outside the database: %t, want %t", kept, step.outside)
			}
			apitest.SeedExec(t, database, "take the steps out of the kept refusal", `
				update request_keys k set response = convert_to((convert_from(k.response, 'UTF8')::jsonb - 'invocation_steps')::text, 'UTF8')`+stored, invocation)
			repeat := send(step.method, step.path, step.body, "refused")
			if repeat.Code != first.Code || !apitest.Replayed(repeat) || repeat.Header().Get("Content-Type") != apirefusal.ProblemContentType {
				t.Fatalf("the repeat: %d %s %s, replayed %t, want the kept %d problem",
					repeat.Code, repeat.Header().Get("Content-Type"), repeat.Body, apitest.Replayed(repeat), first.Code)
			}
			got, want := stepsNamed(t, repeat), map[string]string{"note": fmt.Sprintf("%s %d", requestkit.InvocationStateAnsweredForTest, http.StatusCreated)}
			if !maps.Equal(got, want) || !maps.Equal(stepsNamed(t, first), want) {
				t.Errorf("the repeat names the steps %v and the first answer %v, want %v: %s", got, stepsNamed(t, first), want, repeat.Body)
			}
		})
	}
}
