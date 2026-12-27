package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type invocationReadForTest struct {
	ID     string  `json:"id"`
	Digest *string `json:"digest"`
	Steps  []struct {
		Key    string `json:"key"`
		State  string `json:"state"`
		Status *int   `json:"status"`
	} `json:"steps"`
}

func invocationRequest(t *testing.T, handler http.Handler, method, target string, body any, login, id, digest, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := jsonRequest(t, method, target, body, nil)
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	if id != "" {
		request.Header.Set("Dispatch-Invocation-Id", id)
	}
	if digest != "" {
		request.Header.Set("Dispatch-Invocation-Digest", digest)
	}
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requireInvocationRead(t *testing.T, response *httptest.ResponseRecorder, id string, digest *string, keys, states []string, statuses []*int) invocationReadForTest {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("invocation read: %d %s, want 200", response.Code, response.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw invocation: %v", err)
	}
	for name := range raw {
		if name != "id" && name != "digest" && name != "steps" {
			t.Errorf("invocation exposes unexpected member %q: %s", name, response.Body)
		}
	}
	if len(raw) != 3 {
		t.Errorf("invocation has %d members, want exactly id, digest and steps: %s", len(raw), response.Body)
	}
	var steps []map[string]json.RawMessage
	if err := json.Unmarshal(raw["steps"], &steps); err != nil || steps == nil {
		t.Fatalf("steps is not an array: %s (%v)", raw["steps"], err)
	}
	for _, step := range steps {
		for name := range step {
			if name != "key" && name != "state" && name != "status" {
				t.Errorf("step exposes unexpected member %q: %s", name, response.Body)
			}
		}
		if len(step) != 3 {
			t.Errorf("step has %d members, want exactly key, state and status", len(step))
		}
	}
	got := decodeBody[invocationReadForTest](t, response)
	if got.ID != id || !stringPointersEqual(got.Digest, digest) || len(got.Steps) != len(keys) {
		t.Fatalf("invocation = %s, want id=%q digest=%v keys=%v", response.Body, id, digest, keys)
	}
	for i, step := range got.Steps {
		if step.Key != keys[i] || step.State != states[i] || (step.Status == nil) != (statuses[i] == nil) ||
			(step.Status != nil && *step.Status != *statuses[i]) {
			t.Errorf("step %d = %+v, want key=%q state=%q status=%v", i, step, keys[i], states[i], statuses[i])
		}
	}
	return got
}

func TestAnInvocationBindsItsFirstDigestAtomically(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "INVOKE", "Atomic invocation binding")
	target := "/api/v2/issues/" + issue + "/comments"
	body := map[string]any{"body": "The first invocation write."}
	start := make(chan struct{})
	answers := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			answers <- invocationRequest(t, handler, http.MethodPost, target, body, "alice", "first-race", strings.Repeat("a", 64), "note")
		}()
	}
	close(start)
	fresh := 0
	for range 2 {
		response := awaitResponse(t, answers)
		switch {
		case response.Code == http.StatusCreated:
			if !replayed(response) {
				fresh++
			}
		case response.Code == http.StatusConflict:
			if code, _ := refusalOf(t, response); code != "KEY_IN_FLIGHT" {
				t.Fatalf("racing first step: %d %s", response.Code, response.Body)
			}
		default:
			t.Fatalf("racing first step: %d %s", response.Code, response.Body)
		}
	}
	if fresh != 1 || countRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatalf("first step had %d fresh answers; want one write", fresh)
	}
	other := invocationRequest(t, handler, http.MethodPost, target, map[string]any{"body": "Must not be posted."}, "alice", "first-race", strings.Repeat("b", 64), "another-step")
	if code, _ := refusalOf(t, other); other.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Fatalf("another invocation digest: %d %s, want 422 KEY_REUSED", other.Code, other.Body)
	}
	if countRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatal("a conflicting invocation digest posted a second comment")
	}

	conflicting := make(chan *httptest.ResponseRecorder, 2)
	gate := make(chan struct{})
	for _, digest := range []string{strings.Repeat("c", 64), strings.Repeat("d", 64)} {
		go func() {
			<-gate
			conflicting <- invocationRequest(t, handler, http.MethodPost, target, body, "alice", "digest-race", digest, digest[:1])
		}()
	}
	close(gate)
	var codes []int
	for range 2 {
		response := awaitResponse(t, conflicting)
		codes = append(codes, response.Code)
		if response.Code == http.StatusUnprocessableEntity {
			if code, _ := refusalOf(t, response); code != "KEY_REUSED" {
				t.Fatalf("conflicting first digest: %s", response.Body)
			}
		}
	}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusCreated, http.StatusUnprocessableEntity}) {
		t.Fatalf("conflicting first digests answered %v, want [201 422]", codes)
	}
	title := invocationRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"title": "The bound title"}, "alice", "title-then-note", strings.Repeat("e", 64), "title")
	if title.Code != http.StatusOK {
		t.Fatalf("first title step: %d %s", title.Code, title.Body)
	}
	note := invocationRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages", map[string]any{"body": "A mismatched invocation must post no note."}, "alice", "title-then-note", strings.Repeat("f", 64), "note")
	if code, _ := refusalOf(t, note); note.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
		t.Fatalf("mismatched invocation after title: %d %s, want 422 KEY_REUSED", note.Code, note.Body)
	}
	if countRows(t, database, `select count(*) from messages where issue_key = $1`, issue) != 0 {
		t.Fatal("a changed invocation posted a note before its digest refusal")
	}
}

func TestInvocationKeysAreSeparateAndExpireTogether(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "INVEXP", "Invocation generations")
	target := "/api/v2/issues/" + issue + "/comments"
	digest := strings.Repeat("a", 64)
	body := map[string]any{"body": "A separate request."}
	plain := keyedRequest(t, handler, http.MethodPost, target, body, "alice", "note")
	step := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", digest, "note")
	prefixed := keyedRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1:note")
	for name, response := range map[string]*httptest.ResponseRecorder{"plain": plain, "step": step, "colon plain": prefixed} {
		if response.Code != http.StatusCreated || replayed(response) {
			t.Fatalf("%s: %d replay=%t %s, want a separate fresh write", name, response.Code, replayed(response), response.Body)
		}
	}
	if countRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 3 {
		t.Fatal("equal plain and invocation step keys did not write three separate comments")
	}
	var oldGeneration string
	if err := database.Pool.QueryRow(t.Context(), `update request_invocations set created_at = now() - interval '25 hours' where login = 'alice' and invocation_id = 'roll-1' returning generation::text`).Scan(&oldGeneration); err != nil {
		t.Fatal(err)
	}
	requireInvocationRead(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/roll-1?step_key=note", nil, "alice"), "roll-1", nil, []string{"note"}, []string{"none"}, []*int{nil})
	newFirst := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", strings.Repeat("b", 64), "new-first")
	newNote := invocationRequest(t, handler, http.MethodPost, target, body, "alice", "roll-1", strings.Repeat("b", 64), "note")
	for _, response := range []*httptest.ResponseRecorder{newFirst, newNote} {
		if response.Code != http.StatusCreated || replayed(response) {
			t.Fatalf("new generation replayed an old step: %d %s", response.Code, response.Body)
		}
	}
	if countRows(t, database, `select count(*) from request_keys where login = 'alice' and idempotency_key = $1`, "/"+oldGeneration+"/note") != 1 {
		t.Fatal("logical expiry removed an old physical row before ordinary retention")
	}
}

func TestInvocationStepsKeepEveryKeyOutcome(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	if _, err := rig.database.Pool.Exec(t.Context(), `create table invocation_outcome_writes (run integer not null)`); err != nil {
		t.Fatal(err)
	}
	mounted := mountRow(routeRow{Method: http.MethodPost, Pattern: "/test/{thing}/writes", Versions: onlyV2})[0]
	release, releaseOnce := heldUntilReleased(t)
	running := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2/test/{thing}/writes", routeContext(withAPIVersion(apiV2, rig.server.keyedWrites(mounted, func(w http.ResponseWriter, r *http.Request) {
		run := rig.runs.Add(1)
		if r.PathValue("thing") == "held" {
			running <- struct{}{}
			<-release
		}
		if r.PathValue("thing") == "refused" {
			writeError(w, r, requestKeyMalformedRefusal.Code, "a stored refusal")
			return
		}
		if r.PathValue("thing") == "committed" {
			tx, err := rig.database.Pool.Begin(r.Context())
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
		answerRun(run, w, r)
	}))))
	rig.handler = mux
	send := func(thing, step string, body any) *httptest.ResponseRecorder {
		return invocationRequest(t, rig.handler, http.MethodPost, "/api/v2/test/"+thing+"/writes", body, "alice", "outcomes", strings.Repeat("a", 64), step)
	}
	first := send("answer", "answer", map[string]int{"n": 1})
	if first.Code != http.StatusCreated {
		t.Fatalf("first answer: %d %s", first.Code, first.Body)
	}
	if again := send("answer", "answer", map[string]int{"n": 1}); !replayed(again) || again.Body.String() != first.Body.String() {
		t.Fatalf("stored answer: %d %s", again.Code, again.Body)
	}
	if changed := send("answer", "answer", map[string]int{"n": 2}); changed.Code != http.StatusUnprocessableEntity {
		t.Fatalf("changed step body: %d %s, want 422", changed.Code, changed.Body)
	}
	refused := send("refused", "refused", nil)
	if again := send("refused", "refused", nil); refused.Code != http.StatusBadRequest || again.Code != refused.Code || !replayed(again) || again.Body.String() != refused.Body.String() {
		t.Fatalf("stored refusal: first=%d %s repeat=%d %s", refused.Code, refused.Body, again.Code, again.Body)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() { answers <- send("held", "held", nil) }()
	testwait.Receive(t, "the invocation step's holder", running)
	if again := send("held", "held", nil); again.Code != http.StatusConflict || again.Header().Get("Retry-After") != "1" {
		t.Fatalf("held step: %d %s, want KEY_IN_FLIGHT", again.Code, again.Body)
	}
	releaseOnce()
	if response := awaitResponse(t, answers); response.Code != http.StatusCreated {
		t.Fatalf("held step's answer: %d %s", response.Code, response.Body)
	}
	if committed := send("committed", "committed", nil); committed.Code != http.StatusCreated {
		t.Fatalf("committed step: %d %s", committed.Code, committed.Body)
	}
	var physical string
	if err := rig.database.Pool.QueryRow(t.Context(), `select physical_key from request_invocation_steps where login = 'alice' and step_key = 'committed'`).Scan(&physical); err != nil {
		t.Fatal(err)
	}
	loseAnswer(t, rig.database, physical)
	if again := send("committed", "committed", nil); again.Code != http.StatusConflict {
		t.Fatalf("committed step with lost answer: %d %s, want 409", again.Code, again.Body)
	} else if code, _ := refusalOf(t, again); code != "KEY_COMMITTED" {
		t.Fatalf("committed step: %s, want KEY_COMMITTED", again.Body)
	}
	if countRows(t, rig.database, `select count(*) from invocation_outcome_writes`) != 1 {
		t.Fatal("a committed step ran twice after its answer was lost")
	}
}

func seedInvocationReadOwner(t *testing.T, database *store.Store, owner, id, digest string) {
	t.Helper()
	var generation string
	if err := database.Pool.QueryRow(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest) values ($1, $2, gen_random_uuid(), $3) returning generation::text`, owner, id, digest).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		key, lease, status, recovery, committed string
	}{
		{"answered", "null", "201", `'{"message_id":"10000000-0000-4000-8000-000000000001"}'::jsonb`, "now()"},
		{"committed", "null", "null", "null", "now()"},
		{"in-flight", "now() + interval '1 hour'", "null", "null", "now()"},
		{"lapsed", "now() - interval '2 minutes'", "null", "null", "null"},
		{"recovered", "null", "null", `'{"message_id":"10000000-0000-4000-8000-000000000002"}'::jsonb`, "now()"},
		{"refused", "null", "403", "null", "null"},
		{"resumable", "null", "null", `'{"finished":false}'::jsonb`, "now()"},
	} {
		physical := "/" + generation + "/" + row.key
		_, err := database.Pool.Exec(t.Context(), `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, recovery, committed_at, headers, response)
			values ($1, $2, 'step-digest', 'POST', '/api/v1/agents/s1/messages', `+row.lease+`, `+row.status+`, `+row.recovery+`, `+row.committed+`,
			case when `+row.status+` is null then null else '{"X-Private-Answer":["private-header"]}'::jsonb end,
			case when `+row.status+` is null then null else convert_to('{"body":"private-response"}', 'UTF8') end)`, owner, physical)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `insert into request_invocation_steps (login, generation, step_key, physical_key) values ($1, $2::uuid, $3, $4)`, owner, generation, row.key, physical); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInvocationReadIsOwnerPrivateAndHasNoBodies(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	issuer := newServiceTokenIssuer(t)
	rig := newBrokerTokenRigOn(t, testServerOptions{store: database, oidc: issuer.verifier(t), identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}}, serveDelegationForTest)
	const id = "ABCDEFAB-1234-4ABC-8ABC-ABCDEFABCDEF"
	unknown := rig.serve(brokerRequest(t, http.MethodGet, "/api/v2/me/invocations/unknown", nil, "Bearer agent-token", ""))
	requireInvocationRead(t, unknown, "unknown", nil, []string{}, []string{}, []*int{})
	generation, err := sessions.EnsureSession(t.Context(), brokerTestPerson)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(brokerTestPerson, generation, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	browser := func(path string) *http.Request {
		request := brokerRequest(t, http.MethodGet, path, nil, "", "")
		request.AddCookie(cookie)
		return request
	}
	projectRequest := brokerRequest(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "INVR", "name": "Invocation read controls"}, "", "")
	projectRequest.AddCookie(cookie)
	if response := rig.serve(projectRequest); response.Code != http.StatusCreated {
		t.Fatalf("create invocation control project: %d %s", response.Code, response.Body)
	}
	issueRequest := brokerRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "INVR", "title": "Invocation read must not grant issue access", "spec": "# Invocation read controls\n",
	}, "", "")
	issueRequest.AddCookie(cookie)
	issueResponse := rig.serve(issueRequest)
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create invocation control issue: %d %s", issueResponse.Code, issueResponse.Body)
	}
	issue := decodeBody[struct{ Key string }](t, issueResponse)
	if response := rig.serve(browser("/api/v2/issues/" + issue.Key)); response.Code != http.StatusOK {
		t.Fatalf("browser control issue read: %d %s, want 200", response.Code, response.Body)
	}
	settlePendingDocuments(t, database, rig.served)
	awaitBackgroundWrites(t, rig.served)
	bearer := func(token string) func(string) *http.Request {
		return func(path string) *http.Request {
			return brokerRequest(t, http.MethodGet, path, nil, "Bearer "+token, "")
		}
	}
	readTokenRequest := brokerRequest(t, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "invocation-reader", "scopes": []string{model.ScopeRead}}, "", "")
	readTokenRequest.AddCookie(cookie)
	mintedReadToken := rig.serve(readTokenRequest)
	if mintedReadToken.Code != http.StatusCreated {
		t.Fatalf("mint a read-only personal token: %d %s", mintedReadToken.Code, mintedReadToken.Body)
	}
	readToken := decodeBody[agentTokenResponse](t, mintedReadToken).Token
	caller := newBrokerCaller(t)
	broker := func(name string, answer ciphertoken.Introspection) func(string) *http.Request {
		rig.broker.Says(name, answer)
		return func(path string) *http.Request { return caller.presenting(t, http.MethodGet, path, name, nil) }
	}
	reader := func(service string) ciphertoken.Introspection {
		answer := readOnlyToken(caller.jkt)
		answer.Service = service
		return answer
	}
	cut := asof.CutAt(databaseClock(t, database).Add(-time.Hour))
	rig.broker.SaysRaw("inv-delegated", delegationWireAnswer(t, caller.jkt, "s1"))
	for _, owner := range []struct{ login, digit string }{
		{"alice", "a"},
		{"ci-run:example-org/example-repo#97", "b"},
		{"service:" + brokerTestService, "c"},
		{"service:" + brokerTestReader, "d"},
		{"service:" + serviceTokenSubject, "e"},
		{"agent-token", "f"},
		{`delegation:"s1":"legion-daemon:ACME"`, "A"},
		{"service:" + deploysTokenService, "B"},
		{deploysTokenSession, "C"},
		{"service:dispatch-judge", "1"},
		{"service:legion-full-suite-publisher", "2"},
	} {
		seedInvocationReadOwner(t, database, owner.login, id, strings.Repeat(owner.digit, 64))
	}
	seedInvocationReadOwner(t, database, "another-owner", "private-to-another-owner", strings.Repeat("b", 64))
	private := map[string]string{
		"dispatch-judge": "private-to-the-judge", "legion-full-suite-publisher": "private-to-the-publisher",
	}
	for service, invocation := range private {
		seedInvocationReadOwner(t, database, "service:"+service, invocation, strings.Repeat("b", 64))
	}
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
		{"person broker", "a", broker("inv-person", personScopedTokenAnswer(caller.jkt))},
		{"results CI run", "b", broker("inv-results", resultsOnlyToken(caller.jkt, resultsTokenProject))},
		{"approve only", "a", broker("inv-approve", approveOnlyAnswer(caller.jkt))},
		{"read only broker", "d", broker("inv-read", readOnlyToken(caller.jkt))},
		{"read only cut", "a", broker("inv-cut", cutTokenAnswer(t, caller.jkt, cut))},
		{"personal", "a", bearer(personalTokenHolding(t, database, model.ScopePerson))},
		{"read only personal", "a", bearer(readToken)},
		{"shared", "f", bearer("agent-token")},
		{"service broker", "c", broker("inv-service", serviceOnlyToken(caller.jkt))},
		{"delegated", "A", func(path string) *http.Request {
			return caller.presenting(t, http.MethodGet, path, "inv-delegated", nil)
		}},
		{"service token", "e", bearer(issuer.mint(t, serviceTokenAudience))},
		{"deploys-only", "B", broker("inv-deploy", deploysOnlyToken(caller.jkt))},
		{"dispatch-judge", "1", broker("inv-judge", reader("dispatch-judge"))},
		{"legion-full-suite-publisher", "2", broker("inv-publisher", reader("legion-full-suite-publisher"))},
	} {
		before := invocationStorageSnapshot(t, database)
		var domainBefore map[string]string
		limit, limited := limits[credential.name]
		if limited {
			awaitBackgroundWrites(t, rig.served)
			domainBefore = databaseFingerprint(t, database)
		}
		t.Run(credential.name, func(t *testing.T) {
			response := rig.serve(credential.request("/api/v2/me/invocations/" + id + "?step_key=unsent&step_key=answered&step_key=unsent"))
			requireInvocationRead(t, response, id, new(strings.Repeat(credential.digit, 64)),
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
				requireInvocationRead(t, rig.serve(credential.request("/api/v2/me/invocations/"+absent+"?step_key=unsent")), absent, nil, []string{"unsent"}, []string{"none"}, []*int{nil})
			}
			if limited {
				for _, target := range []struct {
					method, path string
					body         any
				}{
					{http.MethodGet, "/api/v2/issues/" + issue.Key, nil},
					{http.MethodPost, "/api/v2/issues/" + issue.Key + "/comments", map[string]any{"body": "an invocation read grants no comment write"}},
				} {
					refused := rig.serve(caller.presenting(t, target.method, target.path, limit.token, target.body))
					if refused.Code != limit.status || gateRefusalOf(refused).Code != limit.code || refused.Header().Get("WWW-Authenticate") != "" {
						t.Errorf("%s %s = %d %s %v, want %d %s with no challenge", target.method, target.path, refused.Code, refused.Body, refused.Header(), limit.status, limit.code)
					}
				}
			}
			if after := invocationStorageSnapshot(t, database); after != before {
				t.Fatalf("invocation GET changed its stored metadata or steps:\nbefore %s\nafter %s", before, after)
			}
			if domainBefore != nil {
				awaitBackgroundWrites(t, rig.served)
				domainAfter := databaseFingerprint(t, database)
				for _, table := range []string{"dpop_proofs", "session_owners"} {
					delete(domainBefore, table)
					delete(domainAfter, table)
				}
				assertUnchanged(t, credential.name+" invocation reads and refused domain requests", domainBefore, domainAfter)
			}
		})
	}
}

func TestInvocationHeadersMustBeCompleteAndValid(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "INVHDR", "Invalid invocation headers")
	target := "/api/v2/issues/" + issue + "/comments"
	before := databaseFingerprint(t, database)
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
			request := jsonRequest(t, http.MethodPost, target, map[string]any{"body": "Must not be posted."}, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			for name, values := range map[string][]string{"Dispatch-Invocation-Id": row.id, "Dispatch-Invocation-Digest": row.digest, contracts.IdempotencyKeyHeader: row.key} {
				for _, value := range values {
					request.Header.Add(name, value)
				}
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "KEY_INVALID" {
				t.Errorf("invalid headers: %d %s, want 400 KEY_INVALID", response.Code, response.Body)
			}
		})
	}
	assertUnchanged(t, "invalid invocation headers", before, databaseFingerprint(t, database))
	query := url.Values{}
	for range 201 {
		query.Add("step_key", "note")
	}
	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/call?"+query.Encode(), nil, "alice"); response.Code != http.StatusBadRequest {
		t.Fatalf("unbounded step query: %d %s, want 400", response.Code, response.Body)
	}
}
