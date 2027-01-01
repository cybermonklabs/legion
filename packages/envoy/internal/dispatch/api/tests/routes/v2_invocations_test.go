//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnInvocationBindsItsFirstDigestAtomically(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "INVOKE", "Atomic invocation binding")
	target := "/api/v2/issues/" + issue + "/comments"
	body := map[string]any{"body": "The first invocation write."}
	start := make(chan struct{})
	answers := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			answers <- apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "first-race", strings.Repeat("a", 64), "note")
		}()
	}
	close(start)
	fresh := 0
	for range 2 {
		response := apitest.AwaitResponse(t, answers)
		switch {
		case response.Code == http.StatusCreated:
			if !apitest.Replayed(response) {
				fresh++
			}
		case response.Code == http.StatusConflict:
			if code, _ := testserver.RefusalOf(t, response); code != "KEY_IN_FLIGHT" {
				t.Fatalf("racing first step: %d %s", response.Code, response.Body)
			}
		default:
			t.Fatalf("racing first step: %d %s", response.Code, response.Body)
		}
	}
	if fresh != 1 || apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatalf("first step had %d fresh answers; want one write", fresh)
	}
	other := apitest.InvocationRequest(t, handler, http.MethodPost, target, map[string]any{"body": "Must not be posted."}, "alice", "first-race", strings.Repeat("b", 64), "another-step")
	if code, _ := testserver.RefusalOf(t, other); other.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Fatalf("another invocation digest: %d %s, want 422 KEY_REUSED", other.Code, other.Body)
	}
	if apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatal("a conflicting invocation digest posted a second comment")
	}

	conflicting := make(chan *httptest.ResponseRecorder, 2)
	gate := make(chan struct{})
	for _, digest := range []string{strings.Repeat("c", 64), strings.Repeat("d", 64)} {
		go func() {
			<-gate
			conflicting <- apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "digest-race", digest, digest[:1])
		}()
	}
	close(gate)
	var codes []int
	for range 2 {
		response := apitest.AwaitResponse(t, conflicting)
		codes = append(codes, response.Code)
		if response.Code == http.StatusUnprocessableEntity {
			if code, _ := testserver.RefusalOf(t, response); code != "KEY_REUSED" {
				t.Fatalf("conflicting first digest: %s", response.Body)
			}
		}
	}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusCreated, http.StatusUnprocessableEntity}) {
		t.Fatalf("conflicting first digests answered %v, want [201 422]", codes)
	}
	title := apitest.InvocationRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"title": "The bound title"}, "alice", "title-then-note", strings.Repeat("e", 64), "title")
	if title.Code != http.StatusOK {
		t.Fatalf("first title step: %d %s", title.Code, title.Body)
	}
	note := apitest.InvocationRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages", map[string]any{"body": "A mismatched invocation must post no note."}, "alice", "title-then-note", strings.Repeat("f", 64), "note")
	if code, _ := testserver.RefusalOf(t, note); note.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Fatalf("mismatched invocation after title: %d %s, want 422 KEY_REUSED", note.Code, note.Body)
	}
	if apitest.CountRows(t, database, `select count(*) from messages where issue_key = $1`, issue) != 0 {
		t.Fatal("a changed invocation posted a note before its digest refusal")
	}
}

func TestInvocationKeysAreSeparateAndExpireTogether(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "INVEXP", "Invocation generations")
	target := "/api/v2/issues/" + issue + "/comments"
	digest := strings.Repeat("a", 64)
	body := map[string]any{"body": "A separate request."}
	plain := apitest.KeyedRequest(t, handler, http.MethodPost, target, body, "alice", "note")
	step := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", digest, "note")
	prefixed := apitest.KeyedRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1:note")
	for name, response := range map[string]*httptest.ResponseRecorder{"plain": plain, "step": step, "colon plain": prefixed} {
		if response.Code != http.StatusCreated || apitest.Replayed(response) {
			t.Fatalf("%s: %d replay=%t %s, want a separate fresh write", name, response.Code, apitest.Replayed(response), response.Body)
		}
	}
	if apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 3 {
		t.Fatal("equal plain and invocation step keys did not write three separate comments")
	}
	var oldGeneration string
	if err := database.Pool.QueryRow(t.Context(), `update request_invocations set created_at = now() - interval '25 hours' where login = 'alice' and invocation_id = 'roll-1' returning generation::text`).Scan(&oldGeneration); err != nil {
		t.Fatal(err)
	}
	testserver.RequireInvocationRead(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/roll-1?step_key=note", nil, "alice"), "roll-1", nil, []string{"note"}, []string{"none"}, []*int{nil})
	newFirst := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", strings.Repeat("b", 64), "new-first")
	newNote := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", strings.Repeat("b", 64), "note")
	for _, response := range []*httptest.ResponseRecorder{newFirst, newNote} {
		if response.Code != http.StatusCreated || apitest.Replayed(response) {
			t.Fatalf("new generation replayed an old step: %d %s", response.Code, response.Body)
		}
	}
	if apitest.CountRows(t, database, `select count(*) from request_keys where login = 'alice' and idempotency_key = $1`, "/"+oldGeneration+"/note") != 1 {
		t.Fatal("logical expiry removed an old physical row before ordinary retention")
	}
}

func TestInvocationStepsKeepEveryKeyOutcome(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	if _, err := rig.Database.Pool.Exec(t.Context(), `create table invocation_outcome_writes (run integer not null)`); err != nil {
		t.Fatal(err)
	}
	release, releaseOnce := apitest.HeldUntilReleased(t)
	running := make(chan struct{}, 1)
	mux := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		run := rig.Runs.Add(1)
		if r.PathValue("thing") == "held" {
			running <- struct{}{}
			<-release
		}
		if r.PathValue("thing") == "refused" {
			core.WriteErrorForTest(w, r, platform.RequestKeyMalformedRefusalForTest.Code, "a stored refusal")
			return
		}
		if r.PathValue("thing") == "committed" {
			tx, err := rig.Database.Pool.Begin(r.Context())
			if err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			defer tx.Rollback(r.Context())
			if _, err := tx.Exec(r.Context(), `insert into invocation_outcome_writes values ($1)`, run); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if err := tx.Commit(r.Context()); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		testserver.AnswerRun(run, w, r)
	})
	rig.Handler = mux
	send := func(thing, step string, body any) *httptest.ResponseRecorder {
		return apitest.InvocationRequest(t, rig.Handler, http.MethodPost, "/api/v2/test/"+thing+"/writes", body, "alice", "outcomes", strings.Repeat("a", 64), step)
	}
	first := send("answer", "answer", map[string]int{"n": 1})
	if first.Code != http.StatusCreated {
		t.Fatalf("first answer: %d %s", first.Code, first.Body)
	}
	if again := send("answer", "answer", map[string]int{"n": 1}); !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("stored answer: %d %s", again.Code, again.Body)
	}
	if changed := send("answer", "answer", map[string]int{"n": 2}); changed.Code != http.StatusUnprocessableEntity {
		t.Fatalf("changed step body: %d %s, want 422", changed.Code, changed.Body)
	}
	refused := send("refused", "refused", nil)
	if again := send("refused", "refused", nil); refused.Code != http.StatusBadRequest || again.Code != refused.Code || !apitest.Replayed(again) || again.Body.String() != refused.Body.String() {
		t.Fatalf("stored refusal: first=%d %s repeat=%d %s", refused.Code, refused.Body, again.Code, again.Body)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- send("held", "held", nil) }()
	testwait.Receive(t, "the invocation step's holder", running)
	if again := send("held", "held", nil); again.Code != http.StatusConflict || again.Header().Get("Retry-After") != "1" {
		t.Fatalf("held step: %d %s, want KEY_IN_FLIGHT", again.Code, again.Body)
	}
	releaseOnce()
	if response := apitest.AwaitResponse(t, answers); response.Code != http.StatusCreated {
		t.Fatalf("held step's answer: %d %s", response.Code, response.Body)
	}
	if committed := send("committed", "committed", nil); committed.Code != http.StatusCreated {
		t.Fatalf("committed step: %d %s", committed.Code, committed.Body)
	}
	var physical string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select physical_key from request_invocation_steps where login = 'alice' and step_key = 'committed'`).Scan(&physical); err != nil {
		t.Fatal(err)
	}
	apitest.LoseAnswer(t, rig.Database, physical)
	if again := send("committed", "committed", nil); again.Code != http.StatusConflict {
		t.Fatalf("committed step with lost answer: %d %s, want 409", again.Code, again.Body)
	} else if code, _ := testserver.RefusalOf(t, again); code != "KEY_COMMITTED" {
		t.Fatalf("committed step: %s, want KEY_COMMITTED", again.Body)
	}
	if apitest.CountRows(t, rig.Database, `select count(*) from invocation_outcome_writes`) != 1 {
		t.Fatal("a committed step ran twice after its answer was lost")
	}
}

func TestInvocationReadIsOwnerPrivateAndHasNoBodies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database, Oidc: issuer.Verifier(t), Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions}}, apitest.ServeDelegationForTest)
	const id = "ABCDEFAB-1234-4ABC-8ABC-ABCDEFABCDEF"
	unknown := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/me/invocations/unknown", nil, "Bearer agent-token", ""))
	testserver.RequireInvocationRead(t, unknown, "unknown", nil, []string{}, []string{}, []*int{})
	generation, err := sessions.EnsureSession(t.Context(), apitest.BrokerTestPerson)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(apitest.BrokerTestPerson, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	browser := func(path string) *http.Request {
		request := apitest.BrokerRequest(t, http.MethodGet, path, nil, "", "")
		request.AddCookie(cookie)
		return request
	}
	projectRequest := apitest.BrokerRequest(t, http.MethodPost, "/api/v2/projects", map[string]any{"key": "INVR", "name": "Invocation read controls"}, "", "")
	projectRequest.AddCookie(cookie)
	if response := rig.Serve(projectRequest); response.Code != http.StatusCreated {
		t.Fatalf("create invocation control project: %d %s", response.Code, response.Body)
	}
	issueRequest := apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "INVR", "title": "Invocation read must not grant issue access", "spec": "# Invocation read controls\n",
	}, "", "")
	issueRequest.AddCookie(cookie)
	issueResponse := rig.Serve(issueRequest)
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create invocation control issue: %d %s", issueResponse.Code, issueResponse.Body)
	}
	issue := apitest.DecodeBody[struct{ Key string }](t, issueResponse)
	if response := rig.Serve(browser("/api/v2/issues/" + issue.Key)); response.Code != http.StatusOK {
		t.Fatalf("browser control issue read: %d %s, want 200", response.Code, response.Body)
	}
	testserver.SettlePendingDocuments(t, database, rig.Served)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	bearer := func(token string) func(string) *http.Request {
		return func(path string) *http.Request {
			return apitest.BrokerRequest(t, http.MethodGet, path, nil, "Bearer "+token, "")
		}
	}
	readTokenRequest := apitest.BrokerRequest(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "invocation-reader", "scopes": []string{model.ScopeRead}}, "", "")
	readTokenRequest.AddCookie(cookie)
	mintedReadToken := rig.Serve(readTokenRequest)
	if mintedReadToken.Code != http.StatusCreated {
		t.Fatalf("mint a read-only personal token: %d %s", mintedReadToken.Code, mintedReadToken.Body)
	}
	readToken := apitest.DecodeBody[apitest.AgentTokenResponse](t, mintedReadToken).Token
	caller := testserver.NewBrokerCaller(t)
	broker := func(name string, answer ciphertoken.Introspection) func(string) *http.Request {
		rig.Broker.Says(name, answer)
		return func(path string) *http.Request { return caller.Presenting(t, http.MethodGet, path, name, nil) }
	}
	reader := func(service string) ciphertoken.Introspection {
		answer := apitest.ReadOnlyToken(caller.Jkt)
		answer.Service = service
		return answer
	}
	cut := asof.CutAt(apitest.DatabaseClock(t, database).Add(-time.Hour))
	rig.Broker.SaysRaw("inv-delegated", apitest.DelegationWireAnswer(t, caller.Jkt, "s1"))
	for _, owner := range []struct{ login, digit string }{
		{"alice", "a"},
		{"ci-run:example-org/example-repo#97", "b"},
		{"service:" + apitest.BrokerTestService, "c"},
		{"service:" + apitest.BrokerTestReader, "d"},
		{"service:" + apitest.ServiceTokenSubject, "e"},
		{"agent-token", "f"},
		{`delegation:"s1":"legion-daemon:ACME"`, "A"},
		{"service:" + apitest.DeploysTokenService, "B"},
		{apitest.DeploysTokenSession, "C"},
		{"service:dispatch-judge", "1"},
		{"service:legion-full-suite-publisher", "2"},
	} {
		apitest.SeedInvocationReadOwner(t, database, owner.login, id, strings.Repeat(owner.digit, 64))
	}
	apitest.SeedInvocationReadOwner(t, database, "another-owner", "private-to-another-owner", strings.Repeat("b", 64))
	private := map[string]string{
		"dispatch-judge": "private-to-the-judge", "legion-full-suite-publisher": "private-to-the-publisher",
	}
	for service, invocation := range private {
		apitest.SeedInvocationReadOwner(t, database, "service:"+service, invocation, strings.Repeat("b", 64))
	}
	t.Run("service token", func(t *testing.T) {
		token := issuer.MintMethod(t, apitest.ServiceTokenAudience)
		before := invocationStorageSnapshot(t, database)
		response := rig.Serve(bearer(token)("/api/v2/me/invocations/" + id))
		refusal := apitest.GateRefusalOf(response)
		if response.Code != http.StatusUnauthorized || refusal.Code != "UNAUTHORIZED" || refusal.Error != "invalid bearer token" {
			t.Fatalf("service token off its route: %d %s, want 401 UNAUTHORIZED (invalid bearer token)", response.Code, response.Body)
		}
		if after := invocationStorageSnapshot(t, database); after != before {
			t.Fatalf("refused invocation GET changed its stored metadata or steps:\nbefore %s\nafter %s", before, after)
		}
	})
	limits := map[string]struct {
		token, code string
		status      int
	}{
		"deploys-only":                {"inv-deploy", "DEPLOYS_ONLY_TOKEN", http.StatusForbidden},
		"dispatch-judge":              {"inv-judge", "UNAUTHORIZED", http.StatusUnauthorized},
		"legion-full-suite-publisher": {"inv-publisher", "READ_ONLY_TOKEN", http.StatusForbidden},
	}
	for _, credential := range []struct {
		name, digit string
		request     func(string) *http.Request
	}{
		{"browser", "a", browser},
		{"person broker", "a", broker("inv-person", apitest.PersonScopedTokenAnswer(caller.Jkt))},
		{"results CI run", "b", broker("inv-results", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject))},
		{"approve only", "a", broker("inv-approve", apitest.ApproveOnlyAnswer(caller.Jkt))},
		{"read only broker", "d", broker("inv-read", apitest.ReadOnlyToken(caller.Jkt))},
		{"read only cut", "a", broker("inv-cut", apitest.CutTokenAnswer(t, caller.Jkt, cut))},
		{"personal", "a", bearer(testserver.PersonalTokenHolding(t, database, model.ScopePerson))},
		{"read only personal", "a", bearer(readToken)},
		{"shared", "f", bearer("agent-token")},
		{"service broker", "c", broker("inv-service", apitest.ServiceOnlyToken(caller.Jkt))},
		{"delegated", "A", func(path string) *http.Request {
			return caller.Presenting(t, http.MethodGet, path, "inv-delegated", nil)
		}},
		{"deploys-only", "B", broker("inv-deploy", apitest.DeploysOnlyToken(caller.Jkt))},
		{"dispatch-judge", "1", broker("inv-judge", reader("dispatch-judge"))},
		{"legion-full-suite-publisher", "2", broker("inv-publisher", reader("legion-full-suite-publisher"))},
	} {
		before := invocationStorageSnapshot(t, database)
		var domainBefore map[string]string
		limit, limited := limits[credential.name]
		if limited {
			testserver.AwaitBackgroundWrites(t, rig.Served)
			domainBefore = apitest.DatabaseFingerprint(t, database)
		}
		t.Run(credential.name, func(t *testing.T) {
			response := rig.Serve(credential.request("/api/v2/me/invocations/" + id + "?step_key=unsent&step_key=answered&step_key=unsent"))
			testserver.RequireInvocationRead(t, response, id, new(strings.Repeat(credential.digit, 64)),
				[]string{"answered", "committed", "in-flight", "lapsed", "recovered", "refused", "resumable", "unsent"},
				[]string{"answered", "committed", "in_flight", "none", "recovered", "answered", "recovered", "none"},
				[]*int{new(201), nil, nil, nil, nil, new(403), nil, nil})
			if response.Header().Get(contracts.DispatchAsOfHeader) != "" {
				t.Errorf("caller introspection unexpectedly applied a historical cut: %v", response.Header())
			}
			if strings.Contains(response.Body.String(), "private-response") || strings.Contains(response.Body.String(), "private-header") {
				t.Fatalf("invocation read released a stored answer: %s", response.Body)
			}
			unheld := []string{strings.ToLower(id), "unknown", "private-to-another-owner"}
			for service, invocation := range private {
				if service != credential.name {
					unheld = append(unheld, invocation)
				}
			}
			for _, absent := range unheld {
				testserver.RequireInvocationRead(t, rig.Serve(credential.request("/api/v2/me/invocations/"+absent+"?step_key=unsent")), absent, nil, []string{"unsent"}, []string{"none"}, []*int{nil})
			}
			if limited {
				for _, target := range []struct {
					method, path string
					body         any
				}{
					{http.MethodGet, "/api/v2/issues/" + issue.Key + "/comments", nil},
					{http.MethodPost, "/api/v2/issues/" + issue.Key + "/comments", map[string]any{"body": "an invocation read grants no comment write"}},
				} {
					refused := rig.Serve(caller.Presenting(t, target.method, target.path, limit.token, target.body))
					if refused.Code != limit.status || apitest.GateRefusalOf(refused).Code != limit.code || refused.Header().Get("WWW-Authenticate") != "" {
						t.Errorf("%s %s = %d %s %v, want %d %s with no challenge", target.method, target.path, refused.Code, refused.Body, refused.Header(), limit.status, limit.code)
					}
				}
			}
			if after := invocationStorageSnapshot(t, database); after != before {
				t.Fatalf("invocation GET changed its stored metadata or steps:\nbefore %s\nafter %s", before, after)
			}
			if domainBefore != nil {
				testserver.AwaitBackgroundWrites(t, rig.Served)
				domainAfter := apitest.DatabaseFingerprint(t, database)
				for _, table := range []string{"agent_sessions", "dpop_proofs", "session_owners"} {
					delete(domainBefore, table)
					delete(domainAfter, table)
				}
				apitest.AssertUnchanged(t, credential.name+" invocation reads and refused domain requests", domainBefore, domainAfter)
			}
		})
	}
}

func TestInvocationHeadersMustBeCompleteAndValid(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := testserver.CreateTestIssue(t, handler, "INVHDR", "Invalid invocation headers")
	target := "/api/v2/issues/" + issue + "/comments"
	testserver.AwaitBackgroundWrites(t, served)
	before := apitest.DatabaseFingerprint(t, database)
	for _, row := range []struct {
		name            string
		id, digest, key []string
	}{
		{"only id", []string{"call"}, nil, []string{"note"}},
		{"only digest", nil, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"without key", []string{"call"}, []string{strings.Repeat("a", 64)}, nil},
		{"duplicate id", []string{"call", "call"}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"duplicate digest", []string{"call"}, []string{strings.Repeat("a", 64), strings.Repeat("a", 64)}, []string{"note"}},
		{"empty id", []string{""}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"empty digest", []string{"call"}, []string{""}, []string{"note"}},
		{"id contains slash", []string{"call/other"}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"id contains space", []string{"call other"}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"id over length", []string{strings.Repeat("a", 129)}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"quoted id", []string{`"call"`}, []string{strings.Repeat("a", 64)}, []string{"note"}},
		{"digest prefix", []string{"call"}, []string{"sha256:" + strings.Repeat("a", 64)}, []string{"note"}},
		{"long digest", []string{"call"}, []string{strings.Repeat("a", 65)}, []string{"note"}},
		{"digest list", []string{"call"}, []string{strings.Repeat("a", 64) + "," + strings.Repeat("a", 64)}, []string{"note"}},
		{"duplicate key", []string{"call"}, []string{strings.Repeat("a", 64)}, []string{"note", "note"}},
		{"short digest", []string{"call"}, []string{strings.Repeat("a", 63)}, []string{"note"}},
		{"nonhex digest", []string{"call"}, []string{strings.Repeat("g", 64)}, []string{"note"}},
		{"malformed key", []string{"call"}, []string{strings.Repeat("a", 64)}, []string{"note/other"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := apitest.JsonRequest(t, http.MethodPost, target, map[string]any{"body": "Must not be posted."}, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			for name, values := range map[string][]string{"Dispatch-Invocation-Id": row.id, "Dispatch-Invocation-Digest": row.digest, contracts.IdempotencyKeyHeader: row.key} {
				for _, value := range values {
					request.Header.Add(name, value)
				}
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "KEY_INVALID" {
				t.Errorf("invalid headers: %d %s, want 400 KEY_INVALID", response.Code, response.Body)
			}
		})
	}
	apitest.AssertUnchanged(t, "invalid invocation headers", before, apitest.DatabaseFingerprint(t, database))
	query := url.Values{}
	for range 201 {
		query.Add("step_key", "note")
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/call?"+query.Encode(), nil, "alice"); response.Code != http.StatusBadRequest {
		t.Fatalf("unbounded step query: %d %s, want 400", response.Code, response.Body)
	}
}
