//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const outsideSession = "ses_outside_agent"

type brokerExchange struct {
	asked  cipherwire.SessionTokenRequest
	answer []byte
}

// envoyTokenRig is Dispatch in front of the secrets broker's fake, and what the two said to each other about Envoy tokens.
// carol and frank are invited (limited) members, dave and erin are full ones, and all four see SEEN and OTHER.
type envoyTokenRig struct {
	*testserver.BrokerTokenRig
	fake      *cipherfake.Broker
	issue     string
	mu        sync.Mutex
	exchanges []brokerExchange
}

func newEnvoyTokenRig(t *testing.T) *envoyTokenRig {
	t.Helper()
	rig := &envoyTokenRig{fake: cipherfake.New()}
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/session-tokens" {
			rig.fake.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		var said brokerExchange
		if err := json.Unmarshal(body, &said.asked); err != nil {
			t.Errorf("read what Dispatch asked the broker %s: %v", body, err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		answer := httptest.NewRecorder()
		rig.fake.ServeHTTP(answer, r)
		said.answer = answer.Body.Bytes()
		rig.mu.Lock()
		rig.exchanges = append(rig.exchanges, said)
		rig.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.Code)
		_, _ = w.Write(said.answer)
	}))
	testcleanup.Add(t, broker.Close)
	rig.BrokerTokenRig = testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{AgentSecretsURL: broker.URL})
	testserver.SeedSessionProjects(t, rig.Database, "SEEN", "OTHER")
	for person, kind := range map[string]string{"carol@example.com": "restricted", "frank@example.com": "restricted", "dave@example.com": "full", "erin@example.com": "full"} {
		for _, project := range []string{"SEEN", "OTHER"} {
			testserver.SeedMember(t, rig.Database, rig.Deps, person, kind, project)
		}
	}
	rig.issue = testserver.CreateProjectIssue(t, rig.Handler, "SEEN", "An issue that agents comment on", "")
	return rig
}

func (rig *envoyTokenRig) said() []brokerExchange {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.exchanges)
}

func (rig *envoyTokenRig) mint(t *testing.T, person string, projects ...string) apitest.AgentTokenResponse {
	t.Helper()
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "outside agent", "projects": projects}, person)
	apitest.RequireTaken(t, "mint "+person+"'s token", minted, http.StatusCreated)
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
}

func envoyTokensOf(session string) string { return "/api/v2/agents/" + session + "/envoy-tokens" }

func envoyTokenRequest(t *testing.T, caller *testserver.BrokerCaller, token, session string) *http.Request {
	t.Helper()
	proof := caller.Caller.Signed(t, http.MethodPost, apitest.TestServerURL+envoyTokensOf(session), token).Header.Get("DPoP")
	return apitest.BrokerRequest(t, http.MethodPost, envoyTokensOf(session), nil, "Bearer "+token, proof)
}

func (rig *envoyTokenRig) asks(t *testing.T, token, session string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(envoyTokenRequest(t, testserver.NewBrokerCaller(t), token, session))
}

func (rig *envoyTokenRig) comments(t *testing.T, token, session string) {
	t.Helper()
	apitest.RequireTaken(t, "comment as "+session, apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": "A note.", "actor": model.Actor{Kind: "session", ID: session}}, token), http.StatusCreated)
}

func (rig *envoyTokenRig) wantMarked(t *testing.T, what, token string, want bool) {
	t.Helper()
	if marked := apitest.CountRows(t, rig.Database, `select count(*) from agent_tokens where id = $1 and envoy_token_asked_at is not null`, token) == 1; marked != want {
		t.Errorf("%s: the agent token is marked as one that asked for an Envoy token: %t, want %t", what, marked, want)
	}
}

func TestAnAgentTokenGivesItsSessionAnEnvoyToken(t *testing.T) {
	t.Parallel()
	rig := newEnvoyTokenRig(t)
	carol, caller := rig.mint(t, "carol@example.com", "SEEN", "OTHER"), testserver.NewBrokerCaller(t)
	response := rig.Serve(envoyTokenRequest(t, caller, carol.Token, outsideSession))
	apitest.RequireTaken(t, "ask for an Envoy token", response, http.StatusCreated)
	if kept := response.Header().Get("Cache-Control"); kept != "no-store" {
		t.Errorf("the answer that holds the token says Cache-Control %q, want no-store", kept)
	}
	said := rig.said()
	if len(said) != 1 {
		t.Fatalf("Dispatch asked the broker %d times, want once", len(said))
	}
	asked := said[0].asked
	if asked.Session != outsideSession || asked.Person != "carol@example.com" || asked.AgentToken != carol.ID || !slices.Equal(slices.Sorted(slices.Values(asked.Projects)), []string{"OTHER", "SEEN"}) ||
		asked.AgentTokenExpiresAt == nil || asked.ProofURL != apitest.TestServerURL+envoyTokensOf(outsideSession) {
		t.Errorf("Dispatch asked the broker %+v, want the token %s of carol for %s with both projects and the token's end", asked, carol.ID, outsideSession)
	}
	issued, given := apitest.DecodeBody[cipherwire.SessionToken](t, response), apitest.DecodeAnswer[cipherwire.SessionToken](t, said[0].answer)
	if issued.AccessToken == "" || issued.AccessToken != given.AccessToken || issued.TokenType != "DPoP" || issued.Path != "native" ||
		issued.ExpiresIn <= 0 || issued.ExpiresIn > 3600 || len(issued.Authority) == 0 || !bytes.Equal(issued.Authority, given.Authority) {
		t.Errorf("the session was answered %s, want the broker's %s with the rights in the same bytes", response.Body.String(), said[0].answer)
	}
	testserver.WantSessionUse(t, rig.Database, outsideSession, "", "", "carol@example.com", "OTHER", "SEEN")
	rig.wantMarked(t, "after the answer", carol.ID, true)

	apitest.RequireTaken(t, "ask again with a new proof", rig.Serve(envoyTokenRequest(t, caller, carol.Token, outsideSession)), http.StatusCreated)
	again := envoyTokenRequest(t, caller, carol.Token, outsideSession)
	apitest.RequireTaken(t, "ask with a proof", rig.Serve(again.Clone(t.Context())), http.StatusCreated)
	apitest.WantAccess(t, "ask with the same proof", rig.Serve(again.Clone(t.Context())), http.StatusBadRequest, apicode.SessionProofInvalid)
}

func TestASessionThatSomebodyElseUsedGetsNoEnvoyToken(t *testing.T) {
	t.Parallel()
	rig := newEnvoyTokenRig(t)
	tokens := map[string]apitest.AgentTokenResponse{}
	for _, person := range []string{"carol@example.com", "frank@example.com", "dave@example.com", "erin@example.com"} {
		tokens[person] = rig.mint(t, person, "SEEN")
	}
	for index, row := range []struct {
		name, asks string
		used       []string
		signedIn   string
		want       int
	}{
		{name: "a colleague's session, asked for by an invited member", used: []string{"dave@example.com"}, asks: "carol@example.com", want: http.StatusForbidden},
		{name: "an invited member's session, asked for by another", used: []string{"frank@example.com"}, asks: "carol@example.com", want: http.StatusForbidden},
		{name: "a colleague's session between two full members", used: []string{"dave@example.com"}, asks: "erin@example.com", want: http.StatusForbidden},
		{name: "a session that a colleague used beside its person", used: []string{"erin@example.com", "dave@example.com"}, asks: "erin@example.com", want: http.StatusForbidden},
		{name: "a session that somebody else signed in to", signedIn: "dave@example.com", asks: "erin@example.com", want: http.StatusForbidden},
		{name: "an invited member's own session", used: []string{"carol@example.com"}, asks: "carol@example.com", want: http.StatusCreated},
		{name: "a full member's own session", used: []string{"erin@example.com"}, asks: "erin@example.com", want: http.StatusCreated},
		{name: "a session that its person signed in to", used: []string{"dave@example.com"}, signedIn: "erin@example.com", asks: "erin@example.com", want: http.StatusCreated},
	} {
		session := fmt.Sprintf("ses_asked_%d", index)
		for _, person := range row.used {
			rig.comments(t, tokens[person].Token, session)
		}
		if row.signedIn != "" {
			apitest.SeedExec(t, rig.Database, "sign "+row.signedIn+" in to "+session, `insert into session_owners (session_id, login) values ($1, $2)`, session, row.signedIn)
		}
		read := func() string {
			var use string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce((select to_jsonb(used)::text from agent_sessions used where id = $1), 'none')`, session).Scan(&use); err != nil {
				t.Fatal(err)
			}
			return use
		}
		apitest.SeedExec(t, rig.Database, "take the marks off", `update agent_tokens set envoy_token_asked_at = null`)
		before, asked := read(), len(rig.said())
		response := rig.asks(t, tokens[row.asks].Token, session)
		if row.want == http.StatusCreated {
			apitest.RequireTaken(t, row.name, response, http.StatusCreated)
			continue
		}
		apitest.WantAccess(t, row.name, response, http.StatusForbidden, apicode.ActorSessionMismatch)
		if got := len(rig.said()) - asked; got != 0 {
			t.Errorf("%s: Dispatch asked the broker %d times, want never", row.name, got)
		}
		if after := read(); after != before {
			t.Errorf("%s: the refused request left the use %s, want %s", row.name, after, before)
		}
		rig.wantMarked(t, row.name, tokens[row.asks].ID, false)
	}
}

func TestOfTwoFirstAsksForOneSessionOnlyOneGetsAnEnvoyToken(t *testing.T) {
	t.Parallel()
	rig := newEnvoyTokenRig(t)
	hold, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
	if _, err := store.RecordSessionUse(t.Context(), hold, store.SessionUse{Session: outsideSession}); err != nil {
		t.Fatalf("hold the first use of %s: %v", outsideSession, err)
	}
	if _, err := hold.Exec(t.Context(), `set local transaction_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *httptest.ResponseRecorder, 2)
	for _, person := range []string{"dave@example.com", "erin@example.com"} {
		request := envoyTokenRequest(t, testserver.NewBrokerCaller(t), rig.mint(t, person, "SEEN").Token, outsideSession)
		go func() { answers <- rig.Serve(request) }()
	}
	storetest.WaitForLockWaiters(t, hold, 2)
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	var statuses []int
	for range 2 {
		answer := testwait.Receive(t, "the answer to an ask", answers)
		if statuses = append(statuses, answer.Code); answer.Code != http.StatusCreated {
			apitest.WantAccess(t, "the later ask", answer, http.StatusForbidden, apicode.ActorSessionMismatch)
		}
	}
	slices.Sort(statuses)
	if asked := len(rig.said()); !slices.Equal(statuses, []int{http.StatusCreated, http.StatusForbidden}) || asked != 1 {
		t.Errorf("two first asks were answered %v, with the broker asked %d times; want one token and one refusal before the broker", statuses, asked)
	}
}

func TestAnEnvoyTokenCarriesTheProjectsThatThePersonStillSees(t *testing.T) {
	t.Parallel()
	rig := newEnvoyTokenRig(t)
	both, unlisted := rig.mint(t, "carol@example.com", "SEEN", "OTHER"), rig.mint(t, "dave@example.com")
	leave := func(person string, projects ...string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "take projects from "+person, `delete from project_access where principal = $1 and project_key = any($2)`, person, projects)
	}
	leave("carol@example.com", "OTHER")
	apitest.RequireTaken(t, "ask with one project left", rig.asks(t, both.Token, "ses_one_left"), http.StatusCreated)
	apitest.RequireTaken(t, "ask as a full member with no list", rig.asks(t, unlisted.Token, "ses_no_list"), http.StatusCreated)
	said := rig.said()
	if len(said) != 2 || !slices.Equal(said[0].asked.Projects, []string{"SEEN"}) || said[1].asked.Projects == nil || len(said[1].asked.Projects) != 0 {
		t.Fatalf("Dispatch asked the broker %+v, want SEEN alone and then an empty list", said)
	}

	leave("carol@example.com", "SEEN")
	apitest.WantAccess(t, "ask with no project left", rig.asks(t, both.Token, "ses_none_left"), http.StatusBadRequest, apicode.ProjectsRequired)
	apitest.SeedExec(t, rig.Database, "make dave a limited member", `update people set member_kind = 'restricted' where email = 'dave@example.com'`)
	apitest.WantAccess(t, "ask as a limited member with no list", rig.asks(t, unlisted.Token, "ses_no_list"), http.StatusBadRequest, apicode.ProjectsRequired)
	if asked := len(rig.said()); asked != 2 {
		t.Errorf("Dispatch asked the broker %d times, want the two asks that had a project alone", asked)
	}
	if used := apitest.CountRows(t, rig.Database, `select count(*) from agent_sessions where id = 'ses_none_left'`); used != 0 {
		t.Error("a refused ask left a use of its session")
	}
}

func TestAnEnvoyTokenNeedsAnAgentTokenAndOneProof(t *testing.T) {
	t.Parallel()
	rig := newEnvoyTokenRig(t)
	carol, caller := rig.mint(t, "carol@example.com", "SEEN"), testserver.NewBrokerCaller(t)
	change := func(change func(http.Header)) *http.Request {
		request := envoyTokenRequest(t, caller, carol.Token, outsideSession)
		change(request.Header)
		return request
	}
	const provenSession = "ses_proven_by_the_broker"
	proven := apitest.LiveNamedToken(caller.Jkt)
	proven.Session = provenSession
	rig.Broker.Says("token-of-the-session", proven)
	for _, row := range []struct {
		name    string
		request *http.Request
		status  int
		code    apicode.Code
	}{
		{"no proof", change(func(h http.Header) { h.Del("DPoP") }), http.StatusBadRequest, apicode.SessionProofInvalid},
		{"two proofs", change(func(h http.Header) { h.Add("DPoP", h.Get("DPoP")) }), http.StatusBadRequest, apicode.SessionProofInvalid},
		{"a token of the secrets broker", caller.Presenting(t, http.MethodPost, envoyTokensOf(provenSession), "token-of-the-session", nil), http.StatusForbidden, apicode.AgentTokenRequired},
		{"a person's cookie", apitest.NewDispatchRequest(t, http.MethodPost, envoyTokensOf(outsideSession), nil, "carol@example.com"), http.StatusForbidden, apicode.ActorSessionMismatch},
		{"a path that names no session", envoyTokenRequest(t, caller, carol.Token, "group:agents"), http.StatusBadRequest, apicode.InvalidInput},
	} {
		apitest.WantAccess(t, row.name, rig.Serve(row.request), row.status, row.code)
	}
	rig.wantMarked(t, "after the refusals", carol.ID, false)
	if asked := len(rig.said()); asked != 0 {
		t.Errorf("Dispatch asked the broker %d times for requests that it refuses itself", asked)
	}
	elsewhere := change(func(h http.Header) {
		h.Set("DPoP", envoyTokenRequest(t, caller, carol.Token, "ses_another").Header.Get("DPoP"))
	})
	apitest.WantAccess(t, "a proof for another session", rig.Serve(elsewhere), http.StatusBadRequest, apicode.SessionProofInvalid)
}

func TestARevokeTellsTheBrokerOfAnAgentTokenThatGotAnEnvoyToken(t *testing.T) {
	t.Parallel()
	rig := newEnvoyTokenRig(t)
	noted := func(token string) int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from access_losses where agent_token = $1 and person = '' and project = '' and not limited`, token)
	}
	revoke := func(login, path string) {
		t.Helper()
		apitest.RequireTaken(t, "revoke "+path, apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, path, nil, login), http.StatusNoContent)
	}
	asked, never := rig.mint(t, "carol@example.com", "SEEN"), rig.mint(t, "carol@example.com", "SEEN")
	apitest.RequireTaken(t, "ask for an Envoy token", rig.asks(t, asked.Token, outsideSession), http.StatusCreated)
	for range 2 {
		revoke("carol@example.com", "/api/v2/me/agent-tokens/"+asked.ID)
		if got := noted(asked.ID); got != 1 {
			t.Errorf("after a revoke of the token that got an Envoy token there are %d notes of it, want one", got)
		}
	}
	revoke("carol@example.com", "/api/v2/me/agent-tokens/"+never.ID)
	if got := noted(never.ID); got != 0 {
		t.Errorf("the revoke of a token that got no Envoy token left %d notes", got)
	}
	apitest.WantAccess(t, "ask with the revoked token", rig.asks(t, asked.Token, outsideSession), http.StatusUnauthorized, apicode.TokenRevoked)

	late := rig.mint(t, "carol@example.com", "SEEN")
	rig.comments(t, late.Token, outsideSession)
	apitest.SeedExec(t, rig.Database, "revoke a token that this process still holds as live", `update agent_tokens set revoked_at = now(), revoked_by = owner where id = $1`, late.ID)
	apitest.WantAccess(t, "ask with a token that ended a moment ago", rig.asks(t, late.Token, outsideSession), http.StatusUnauthorized, apicode.TokenRevoked)
	if got := len(rig.said()); got != 1 {
		t.Errorf("Dispatch asked the broker %d times, want the one ask before the revokes", got)
	}
}

func TestEachOfTheBrokersRefusalsOfAnEnvoyTokenKeepsItsCode(t *testing.T) {
	t.Parallel()
	broker := apitest.NewRefusingBroker(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{AgentSecretsURL: broker.Server.URL})
	testserver.SeedSessionProjects(t, rig.Database, "SEEN")
	token := apitest.MintPersonalToken(t, rig.Handler, "alice", "outside agent", nil).Token
	for _, refusal := range access.BrokerEnvoyTokenCallForTest.Refusals {
		code := refusal.Code
		broker.Refuse(code.Status(), fmt.Sprintf(`{"code":%q,"error":"in the broker's words"}`, code.Name()), "")
		response := rig.Serve(envoyTokenRequest(t, testserver.NewBrokerCaller(t), token, outsideSession))
		apitest.WantAccess(t, "the broker's "+code.Name(), response, code.Status(), code)
		if message := apitest.GateRefusalOf(response).Error; message == "" || message != access.BrokerFixedMessagesForTest[code] {
			t.Errorf("the broker's %s is answered %q, want Dispatch's own text for it", code.Name(), message)
		}
		if calls := broker.Calls(); !slices.Equal(calls, []string{"POST /v1/session-tokens"}) {
			t.Errorf("the broker's %s: Dispatch called %v", code.Name(), calls)
		}
	}
}
