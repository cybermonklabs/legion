//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	brokerstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	judgeFixtureService     = "dispatch-judge"
	judgeFixtureAccount     = apitest.ServiceTokenSubject
	publisherFixtureService = "legion-full-suite-publisher"
	publisherFixtureAccount = "system:serviceaccount:example:publisher"
	readerFixtureAccount    = "system:serviceaccount:example:reader"
	judgeExchangeAudience   = "example-broker-exchange"
)

type judgeDispatchFixture struct {
	rig          *testserver.PrivateProjectRig
	judge, other *http.Client
	services     map[string]*cipherclient.Client
	dispatch     judge.Dispatch
	issuer       *apitest.ServiceTokenIssuer
}

func newJudgeDispatchFixture(t *testing.T) judgeDispatchFixture {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	issuers := []oidc.NamedIssuer{{URL: issuer.URL()}}
	pods, err := kubernetes.New(kubernetes.Config{
		Issuers: issuers, ExchangeIssuers: issuers, ExchangeAudience: judgeExchangeAudience,
		Reads: []kubernetes.ReadEntry{
			{Account: judgeFixtureAccount, Service: judgeFixtureService, Session: judgeFixtureService},
			{Account: publisherFixtureAccount, Service: publisherFixtureService, Session: publisherFixtureService},
			{Account: readerFixtureAccount, Service: "example-reader", Session: "example-reader"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tokens := oauthstore.New(brokerstoretest.Open(t).Pool)
	_, err = tokens.Secret(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	provider, err := oauth.New(oauth.Config{
		DeviceLifetime: time.Minute, RefreshLifetime: time.Hour, AccessLifetime: time.Minute, ProofSkew: time.Minute,
		Exchange: oauth.ExchangeConfig{Registry: registry},
	}, tokens)
	if err != nil {
		t.Fatal(err)
	}
	brokerMux := http.NewServeMux()
	brokerMux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		provider.Token(w, r, oauth.TokenHooks{})
	})
	brokerMux.HandleFunc("POST "+ciphertoken.IntrospectPath, func(w http.ResponseWriter, r *http.Request) {
		answer, err := provider.IntrospectAs(r.Context(), r.FormValue("token"), identity.Account{Kind: kubernetes.Kind, Address: apitest.ServiceTokenSubject})
		if err != nil {
			http.Error(w, "introspection failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	broker := httptest.NewServer(brokerMux)
	testcleanup.Add(t, broker.Close)

	dispatchServer := httptest.NewUnstartedServer(nil)
	testcleanup.Add(t, dispatchServer.Close)
	origin := "http://" + dispatchServer.Listener.Addr().String()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Oidc: issuer.Verifier(t), AccessAccounts: []core.ServiceSubject{{Subject: apitest.ServiceTokenSubject}},
		BrokerTokens: func(database *store.Store) *ciphertoken.Verifier {
			verifier, err := ciphertoken.New(ciphertoken.Options{
				BrokerURL: broker.URL, Origins: []string{origin},
				Account: ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", apitest.AccountTokenFile(t, "fixture-introspection-caller")),
				Replay:  dpopreplay.NewPatientDPoPProofsForTest(database.Pool), ServesReadOnly: true,
				Address: auth.ForwardedAddress,
			})
			if err != nil {
				t.Fatal(err)
			}
			return verifier
		},
	})
	dispatchServer.Config.Handler = handler
	dispatchServer.Start()
	rig := &testserver.PrivateProjectRig{BrokerTokenRig: &testserver.BrokerTokenRig{Handler: handler, Database: database, Deps: deps, Served: served}}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		apitest.RequireTaken(t, "create project "+project, rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}), http.StatusCreated)
	}
	exchange := func(account string) *cipherclient.Client {
		claims := issuer.Claims(account, judgeExchangeAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "judge-fixture-pod"}}
		projected := apitest.AccountTokenFile(t, issuer.Mint(t, issuer.Signing, claims))
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		trade, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(broker.URL), Key: key, Subject: cipherclient.NewProjectedToken(projected), NoLauncherCredential: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return trade
	}
	client := func(trade *cipherclient.Client) *http.Client {
		return &http.Client{Transport: cipherclient.NewTokenTransport(trade, nil), Timeout: 10 * time.Second}
	}
	judgeTrade := exchange(judgeFixtureAccount)
	judgeHTTP := client(judgeTrade)
	return judgeDispatchFixture{rig: rig, judge: judgeHTTP, other: client(exchange(readerFixtureAccount)), issuer: issuer,
		services: map[string]*cipherclient.Client{judgeFixtureService: judgeTrade, publisherFixtureService: exchange(publisherFixtureAccount)},
		dispatch: judge.Dispatch{BaseURL: dispatchServer.URL, HTTP: judgeHTTP},
	}
}

func (f judgeDispatchFixture) Class(service string) apitest.CredentialClass {
	client := f.services[service]
	return apitest.CredentialClass{Name: service, Session: service, Request: func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		token, err := client.Token(t.Context())
		if err != nil {
			t.Fatalf("trade for the broker's %s token: %v", service, err)
		}
		caller := ciphertokentest.NewCallerWith(t, client.Key())
		signed := caller.Signed(t, method, f.dispatch.BaseURL+path, token.AccessToken)
		return apitest.BrokerRequest(t, method, path, body, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
	}}
}

func (f judgeDispatchFixture) answeredAsk(t *testing.T, issue, question string) string {
	t.Helper()
	ask := apitest.CreateReferenceAPIAsk(t, f.rig.Handler, issue, question)
	apitest.AnswerAskForChange(t, f.rig.Handler, ask.ID, apitest.BrokerTestPerson, "Yes", nil)
	return ask.ID
}

func judgeFixturePaths(issue, ask string) []string {
	base := "/api/v1/issues/" + issue
	return append([]string{base, base + "/artifacts/spec/text", "/api/v1/asks/" + ask}, slices.Collect(maps.Values(judgeV2Reads(issue, ask)))...)
}

func judgeV2Reads(issue, ask string) map[string]string {
	return map[string]string{
		"GET /api/v2/issues/{key}":           "/api/v2/issues/" + issue + "?exclude=artifacts",
		"GET /api/v2/issues/{key}/artifacts": "/api/v2/issues/" + issue + "/artifacts?slug=spec&include=text",
		"GET /api/v2/asks/{id}":              "/api/v2/asks/" + ask,
	}
}

func TestTheJudgeReadsPublicDispatchWithAccessAccountsListed(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	const publicTitle, publicSpec = "Public judge fixture", "# Public fixture\n\nThe model may read this."
	public := f.rig.Issue(t, apitest.BrokerTestProject, publicTitle, map[string]any{"spec": publicSpec, "assignee": apitest.BrokerTestPerson})
	private := f.rig.Issue(t, apitest.PrivateTestProject, "Private judge fixture", map[string]any{"spec": "# Hidden fixture\n\nThe model must never see this.", "assignee": apitest.BrokerTestPerson})
	publicAsk := f.answeredAsk(t, public, "Public question?")
	privateAsk := f.answeredAsk(t, private, "Private question?")
	f.rig.MakePrivate(t)

	for _, path := range judgeFixturePaths(private, privateAsk) {
		apitest.RequireTaken(t, "owner reads "+path, f.rig.AsPerson(t, http.MethodGet, path, nil), http.StatusOK)
	}
	issue, err := f.dispatch.Issue(t.Context(), public)
	if err != nil || issue.Key != public || issue.Title != publicTitle || !issue.HasSpec || strings.TrimSpace(issue.Spec) != publicSpec {
		t.Fatalf("public issue = %+v, %v; want its key, title and spec", issue, err)
	}
	ask, err := f.dispatch.Ask(t.Context(), publicAsk)
	if err != nil || ask.ID != publicAsk || ask.IssueKey != public || ask.State != "answered" || ask.Question != "Public question?" {
		t.Fatalf("public ask = %+v, %v; want the issue's answered question", ask, err)
	}
	if assignee, err := f.dispatch.Assignee(t.Context(), public); assignee != apitest.BrokerTestPerson || err != nil {
		t.Fatalf("public assignee = %q, %v; want %q", assignee, err, apitest.BrokerTestPerson)
	}
	for _, path := range judgeFixturePaths(private, privateAsk) {
		f.expectStatus(t, f.judge, http.MethodGet, path, http.StatusNotFound)
	}
	if assignee, err := f.dispatch.Assignee(t.Context(), private); assignee != "" || !errors.Is(err, judge.ErrNoIssue) {
		t.Fatalf("private assignee = %q, %v; want no issue", assignee, err)
	}
	if ask, err := f.dispatch.Ask(t.Context(), privateAsk); ask.ID != "" || !errors.Is(err, judge.ErrNoAsk) {
		t.Fatalf("private ask = %+v, %v; want no ask", ask, err)
	}
	broker := testserver.NewContractRig(t)
	assertPrivateAssigneeFallsBack(t, broker, &f.dispatch, private)
	assertJudgeUsesPublicContentOnly(t, broker, f, public, private, privateAsk)
}

func assertPrivateAssigneeFallsBack(t *testing.T, broker *apitest.ContractRig, dispatch *judge.Dispatch, issue string) {
	t.Helper()
	broker.RequestMachine.Assignees = dispatch
	log := &storetest.LockedLog{}
	broker.RequestMachine.Log = slog.New(slog.NewTextHandler(log, nil))

	key := apitest.ContractSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	enrollment, credential := uuid.NewString(), uuid.NewString()
	ctx := t.Context()
	if _, err := broker.BrokerStore.Pool.Exec(ctx, `insert into launcher_credentials
		(id, host, key_thumbprint, public_jwk, expires_at) values ($1, 'test-host', $2, '{}', now() + interval '1 hour')`,
		credential, thumbprint); err != nil {
		t.Fatal(err)
	}
	project, _, _ := strings.Cut(issue, "-")
	claim := "legion-" + strings.ToLower(project+"-"+issue) + "-planner"
	if _, err := broker.BrokerStore.Pool.Exec(ctx, `insert into enrollments
		(id, kind, runtime_id, claim, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'test-pod', $2, $3, $4, now() + interval '1 hour')`, enrollment, claim, thumbprint, credential); err != nil {
		t.Fatal(err)
	}
	req := broker.Request(t, apitest.ContractSession{EnrollmentID: enrollment, Key: key}, "Check this shared credential", "SHARED_KEY")
	if req.State != "pending" || req.RecordID == nil {
		t.Fatalf("request state = %q, record = %v; want a pending human decision", req.State, req.RecordID)
	}
	for _, reader := range []string{apitest.ContractApprover, apitest.ContractOther} {
		items := broker.PendingFor(t, reader)
		if len(items) != 1 || items[0].RecordID != *req.RecordID {
			t.Errorf("the shared request is not listed for %s after an unreadable assignee", reader)
		}
	}
	if count := strings.Count(log.String(), requests.AssigneeUnreadMessage); count != 1 || !strings.Contains(log.String(), "issue="+issue) {
		t.Errorf("routing logged %d assignee failures; want one naming the missing issue %s", count, issue)
	}
}

type judgeReadProbe struct {
	http.RoundTripper
	reads chan judgeReadStatus
}

type judgeReadStatus struct {
	path   string
	status int
}

func (p judgeReadProbe) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := p.RoundTripper.RoundTrip(r)
	read := judgeReadStatus{path: r.URL.Path}
	if response != nil {
		read.status = response.StatusCode
	}
	p.reads <- read
	return response, err
}

type judgeHandoffProbe struct {
	*requests.Machine
	set      *policy.Set
	handoffs chan map[string]any
}

func (p judgeHandoffProbe) JudgeRequestState(context.Context, string) (string, error) {
	return "pending", nil
}

func (p judgeHandoffProbe) RecordScope(context.Context, string) (*policy.Set, string, error) {
	return p.set, "fixture-scope", nil
}

func (p judgeHandoffProbe) LogJudged(_ context.Context, _, _ string, row map[string]any) (requests.JudgedLog, error) {
	p.handoffs <- row
	return requests.JudgedLog{Write: requests.JudgedWritten}, nil
}

func assertJudgeUsesPublicContentOnly(t *testing.T, broker *apitest.ContractRig, f judgeDispatchFixture, public, private, privateAsk string) {
	t.Helper()
	account := ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE",
		apitest.AccountTokenFile(t, f.issuer.MintMethod(t, apitest.ServiceTokenAudience)))
	broker.RequestMachine.Projects = projectaccess.New(f.dispatch.BaseURL, account, nil)
	enrollment := broker.NewSession(t, apitest.BrokerTestPerson)
	const key = "SHARED_KEY"
	current := policytest.Current(t, memory.New(policytest.Judged(
		policytest.Secret(key, policy.OwnerShared, policy.TierHuman, "fixture-value"), 900, "Read the cited decision.")))
	probe := judgeHandoffProbe{Machine: broker.RequestMachine, set: current.Get(), handoffs: make(chan map[string]any, 1)}
	read := f.dispatch
	client := *read.HTTP
	reads := make(chan judgeReadStatus, 8)
	client.Transport = judgeReadProbe{RoundTripper: client.Transport, reads: reads}
	read.HTTP = &client
	modelCalls := make(chan []byte, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		modelCalls <- body
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer model.Close()
	runner := judge.New(t.Context(), judge.Options{
		Policy: current, Dispatch: read, Requests: probe,
		Model: judge.Model{ID: "test-model", Endpoint: agentloop.Endpoint{
			Kind: agentloop.OpenAIChat, BaseURL: model.URL,
			Token: func(context.Context) (string, error) { return "fixture-model-token", nil },
		}},
	})
	pending := requests.PendingRequest{RecordID: "fixture-request", EnrollmentID: enrollment.EnrollmentID,
		Secrets: []string{key}, Decided: []string{key}, LifetimeSeconds: new(600), Approver: apitest.ContractApprover}
	pending.Reason = "Read the decision on " + private
	runner.Consider(pending)
	row := testwait.Receive(t, "private request handed to a person", probe.handoffs)
	if row["asked"] != false || !strings.Contains(apitest.AsJSON(t, row), "belongs to a private project") || len(reads) != 0 || len(modelCalls) != 0 {
		t.Fatalf("private request: row=%v, content reads=%d, model calls=%d; want project handoff before any content read", row, len(reads), len(modelCalls))
	}

	pending.Reason = "Read dispatch://" + public + "/ask/" + privateAsk
	runner.Consider(pending)
	row = testwait.Receive(t, "public request completed after the model call", probe.handoffs)
	if row["asked"] != true || len(reads) != 3 || len(modelCalls) == 0 {
		t.Fatalf("public reason: row=%v, content reads=%d, model calls=%d; want model input after exactly three content reads", row, len(reads), len(modelCalls))
	}
	body := <-modelCalls
	var last judgeReadStatus
	for range 3 {
		last = <-reads
	}
	if last.path != "/api/v1/asks/"+privateAsk || last.status != http.StatusNotFound {
		t.Fatalf("cited private ask read = %+v; want the actual private UUID and 404", last)
	}
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &call); err != nil {
		t.Fatal(err)
	}
	for _, message := range call.Messages {
		if message.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(message.Content, &text) != nil {
			var parts []struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(message.Content, &parts); err != nil || len(parts) != 1 {
				t.Fatalf("cannot read the model's user message: %v", err)
			}
			text = parts[0].Text
		}
		var data judge.Data
		if err := json.Unmarshal([]byte(text), &data); err != nil {
			t.Fatal(err)
		}
		if data.Issue == nil || data.Issue.Key != public || !data.Issue.Found ||
			data.Ask == nil || data.Ask.ID != privateAsk || data.Ask.State != "not found" ||
			data.Ask.Question != "" || data.Ask.Text != "" || data.Ask.AnsweredBy != "" ||
			data.Ask.IssueKey != "" || len(data.Ask.Options) != 0 || len(data.Ask.Selected) != 0 {
			t.Fatalf("the model did not receive the public issue and only the private ask's ID and missing state: %s", text)
		}
		return
	}
	t.Fatal("the model received no user message")
}

func TestTheJudgeCredentialServesOnlyJudgeReads(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	started := time.Now()
	if err := api.ServerBackgroundForTest(f.rig.Served).PrepareOpenAPI(); err != nil {
		t.Fatalf("render the /api/v2 OpenAPI document before serving, as the dispatch command does: %v", err)
	}
	t.Logf("the server rendered its /api/v2 OpenAPI document in %s, before the first request for it", time.Since(started))
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge route scope", map[string]any{"spec": "# Scope"})
	ask := f.answeredAsk(t, issue, "Does this route require a separate credential?")
	account := f.issuer.MintMethod(t, apitest.ServiceTokenAudience)
	membership := "/api/v1/projects/" + apitest.BrokerTestProject + "/membership"
	apitest.RequireTaken(t, "the access credential works on membership", apitest.AgentRequest(t, f.rig.Handler, http.MethodGet, membership, nil, account), http.StatusOK)
	for _, path := range judgeFixturePaths(issue, ask) {
		response := apitest.AgentRequest(t, f.rig.Handler, http.MethodGet, path, nil, account)
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusUnauthorized || code != "UNAUTHORIZED" {
			t.Errorf("access credential on %s answered %d %s; want 401 UNAUTHORIZED", path, response.Code, code)
		}
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v2/me"},
		{http.MethodGet, "/api/v1/issues"},
		{http.MethodGet, "/api/v1/issues/" + issue + "/artifacts/other/text"},
		{http.MethodPatch, "/api/v1/issues/" + issue},
		{http.MethodHead, "/api/v1/issues/" + issue},
		{http.MethodGet, "/ws/live"},
	} {
		f.expectStatus(t, f.judge, tc.method, tc.path, http.StatusUnauthorized)
	}
	f.expectStatus(t, f.judge, http.MethodGet, requestkit.OpenAPIV2Path, http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, "/api/v2/me", http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, requestkit.OpenAPIV2Path, http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, "/api/v1/issues/"+issue, http.StatusOK)
}

// GET /asks/{id}/rewrite reads as GET /asks/{id} reads, in JSON and as a stream, save for the judge:
// its credential reads the ask, and the rewrite as the ask carries it, and is answered 401 at the
// rewrite's own address in both forms, as at the stream that address replaces.
func TestARewriteReadsAsItsAskReadsSaveToTheJudge(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	ask := "/api/v2/asks/" + f.answeredAsk(t, f.rig.Issue(t, apitest.BrokerTestProject, "A rewrite's readers", nil), "Who reads the rewrite?")
	asPerson := func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		return apitest.NewDispatchRequest(t, method, path, body, apitest.BrokerTestPerson)
	}
	for _, row := range []struct {
		name    string
		request func(t *testing.T, method, path string, body any) *http.Request
		rewrite int
	}{
		{"a person", asPerson, http.StatusOK},
		{"the judge", f.Class(judgeFixtureService).Request, http.StatusUnauthorized},
	} {
		for _, read := range []struct {
			path, accept string
			want         int
		}{
			{ask, "", http.StatusOK},
			{ask + "/rewrite", "", row.rewrite},
			{ask + "/rewrite", apitest.EventStream, row.rewrite},
			{ask + "/rewrites/stream", apitest.EventStream, row.rewrite},
		} {
			response := f.rig.Serve(apitest.Accepting(read.accept, row.request(t, http.MethodGet, read.path, nil)))
			if response.Code != read.want {
				t.Errorf("%s's GET %s accepting %q: %d %s, want %d", row.name, read.path, read.accept, response.Code, response.Body, read.want)
			}
		}
	}
}

func TestTheJudgeReadsAnIssueItsSpecAndAnAskOnV2(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	const title, spec, question = "Judge v2 reads", "# Judge v2\n\nThe model may read this.", "May the judge read this on v2?"
	issue := f.rig.Issue(t, apitest.BrokerTestProject, title, map[string]any{"spec": spec, "assignee": apitest.BrokerTestPerson})
	ask := f.answeredAsk(t, issue, question)
	read := func(t *testing.T, path string) *httptest.ResponseRecorder {
		t.Helper()
		response := f.rig.Serve(f.Class(judgeFixtureService).Request(t, http.MethodGet, path, nil))
		apitest.RequireTaken(t, "the judge reads "+path, response, http.StatusOK)
		return response
	}

	for _, query := range []string{"", "?exclude=artifacts", "?%65xclude=artifact%73"} {
		row := apitest.DecodeBody[struct{ Key, Title, Status, Assignee string }](t, read(t, "/api/v2/issues/"+issue+query))
		if row.Key != issue || row.Title != title || row.Status == "" || row.Assignee != apitest.BrokerTestPerson {
			t.Errorf("the issue read with %q answered %+v, want its key, title, status and assignee", query, row)
		}
	}
	for _, query := range []string{"?slug=spec&include=text", "?include=text&slug=spec", "?%73lug=sp%65c&include=te%78t"} {
		page := apitest.DecodeBody[struct {
			Items []struct{ Slug, Markdown string }
			Total int
		}](t, read(t, "/api/v2/issues/"+issue+"/artifacts"+query))
		if len(page.Items) != 1 || page.Total != 1 || page.Items[0].Slug != "spec" || strings.TrimSpace(page.Items[0].Markdown) != spec {
			t.Errorf("the spec read with %q answered %+v, want the one document spec with its text", query, page)
		}
	}
	answered := apitest.DecodeBody[struct {
		ID       string
		IssueKey string `json:"issue_key"`
		State    string
		Question string
		Options  []struct{ Label string }
		Answer   struct {
			User     string
			Selected []string
		}
	}](t, read(t, "/api/v2/asks/"+ask))
	if answered.ID != ask || answered.IssueKey != issue || answered.State != "answered" || answered.Question != question ||
		len(answered.Options) == 0 || answered.Answer.User != apitest.BrokerTestPerson || !slices.Equal(answered.Answer.Selected, []string{"Yes"}) {
		t.Errorf("the ask read answered %+v, want the issue's question with its options and its answer", answered)
	}
}

func TestTheJudgeReadsNoOtherDocumentNamedSpecOnV2(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge v2 names", map[string]any{"spec": "# Spec"})
	uploaded := f.rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts", map[string]string{"name": "notes.md", "content": "# Notes"})
	apitest.RequireTaken(t, "a second document", uploaded, http.StatusCreated)
	notes := apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID
	apitest.SeedExec(t, f.rig.Database, "name the second document spec", `update artifacts set name = 'spec' where id = $1`, notes)
	for _, reader := range []struct {
		name   string
		client *http.Client
		slugs  []string
	}{{"another reader", f.other, []string{"spec", "notes-md"}}, {"the judge", f.judge, []string{"spec"}}} {
		page := judgeFixtureRead[struct {
			Items []struct{ Slug string }
			Total int
		}](t, f, reader.client, "/api/v2/issues/"+issue+"/artifacts?slug=spec&include=text")
		var slugs []string
		for _, item := range page.Items {
			slugs = append(slugs, item.Slug)
		}
		if !slices.Equal(slugs, reader.slugs) || page.Total != len(reader.slugs) {
			t.Errorf("slug=spec answered %s the documents %q and total %d, want the documents %q", reader.name, slugs, page.Total, reader.slugs)
		}
	}
}

func TestTheJudgeReadsNoMemberOfAnIssueOnV2ThatV1LeavesOut(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge v2 members", map[string]any{"spec": "# Spec"})
	onV1 := judgeFixtureRead[map[string]json.RawMessage](t, f, f.judge, "/api/v1/issues/"+issue)
	addedFor := func(client *http.Client) []string {
		var added []string
		for member := range judgeFixtureRead[map[string]json.RawMessage](t, f, client, "/api/v2/issues/"+issue) {
			if _, answered := onV1[member]; !answered {
				added = append(added, member)
			}
		}
		slices.Sort(added)
		return added
	}
	if added := addedFor(f.other); !slices.Contains(added, "unmet_blockers") || !slices.Contains(added, "eligible") {
		t.Errorf("/api/v2 adds %q to another reader's issue, want eligible and unmet_blockers among them", added)
	}
	if added := addedFor(f.judge); len(added) != 0 {
		t.Errorf("/api/v2 adds %q to the judge's issue, want nothing that /api/v1 leaves out", added)
	}
}

func TestTheJudgeReadsNoNameOfAProjectDocumentInItsAskOnV2(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	uploaded := f.rig.AsPerson(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/artifacts", map[string]string{"name": "handbook.md", "content": "# Contents"})
	apitest.RequireTaken(t, "a project document", uploaded, http.StatusCreated)
	document := apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, uploaded).Artifact.ID
	asked := f.rig.AsPerson(t, http.MethodPost, "/api/v2/artifacts/"+document+"/asks", map[string]any{
		"question": "May this go out?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})
	apitest.RequireTaken(t, "an ask on the project document", asked, http.StatusCreated)
	ask := apitest.DecodeBody[struct{ ID string }](t, asked).ID
	for _, read := range []struct {
		name, path string
		client     *http.Client
		names      bool
	}{
		{"the judge on /api/v1", "/api/v1/asks/" + ask, f.judge, false},
		{"another reader on /api/v2", "/api/v2/asks/" + ask, f.other, true},
		{"the judge on /api/v2", "/api/v2/asks/" + ask, f.judge, false},
	} {
		body := string(judgeFixtureRead[json.RawMessage](t, f, read.client, read.path))
		if !strings.Contains(body, "May this go out?") || strings.Contains(body, "handbook") != read.names {
			t.Errorf("%s reads %s, want the question and names the document %t", read.name, body, read.names)
		}
	}
}

func judgeFixtureRead[T any](t *testing.T, f judgeDispatchFixture, client *http.Client, path string) T {
	t.Helper()
	response, err := client.Get(f.dispatch.BaseURL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var body T
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: got %d (%v), want %d and a JSON body", path, response.StatusCode, err, http.StatusOK)
	}
	return body
}

func TestTheJudgeIsRefusedEveryOtherQueryOfItsV2Reads(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge v2 queries", map[string]any{"spec": "# Spec"})
	apitest.RequireTaken(t, "a second document", f.rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes"}), http.StatusCreated)
	ask := f.answeredAsk(t, issue, "Which queries answer this token?")
	issuePath, artifactsPath, askPath := "/api/v2/issues/"+issue, "/api/v2/issues/"+issue+"/artifacts", "/api/v2/asks/"+ask
	want := serviceTokenRefusal(t, f.rig.Served, judgeFixtureService)
	const served, malformed = http.StatusOK, http.StatusBadRequest
	for _, row := range []struct {
		path, query string
		reader      int
	}{
		{artifactsPath, "", served},
		{artifactsPath, "?include=text", served},
		{artifactsPath, "?slug=spec", served},
		{artifactsPath, "?slug=&include=text", served},
		{artifactsPath, "?slug=notes-md&include=text", served},
		{artifactsPath, "?slug=notes.md&include=text", served},
		{artifactsPath, "?slug=spec.md&include=text", served},
		{artifactsPath, "?slug=spec%20&include=text", served},
		{artifactsPath, "?slug=spec,notes-md&include=text", served},
		{artifactsPath, "?slug=SPEC&include=text", served},
		{artifactsPath, "?slug=spec&slug=notes-md&include=text", malformed},
		{artifactsPath, "?slug=notes-md&slug=spec&include=text", malformed},
		{artifactsPath, "?slug=spec&slug=spec&include=text", malformed},
		{artifactsPath, "?slug=spec&%73lug=notes-md&include=text", malformed},
		{artifactsPath, "?Slug=spec&include=text", malformed},
		{artifactsPath, "?slug=spec&Slug=notes-md&include=text", malformed},
		{artifactsPath, "?slug%20=spec&include=text", malformed},
		{artifactsPath, "?slug[]=spec&include=text", malformed},
		{artifactsPath, "?slug=spec;slug=notes-md&include=text", malformed},
		{artifactsPath, "?slug=spec&include=text&x=%zz", malformed},
		{artifactsPath, "?slug=spec&include=blocks", served},
		{artifactsPath, "?slug=spec&include=text,blocks", served},
		{artifactsPath, "?slug=spec&include=text&include=blocks", served},
		{artifactsPath, "?slug=spec&include=text&include_deleted=true", served},
		{artifactsPath, "?slug=spec&include=text&limit=1", served},
		{artifactsPath, "?slug=spec&include=text&offset=1", served},
		{artifactsPath, "?slug=spec&include=text&as_of=2026-01-01T00:00:00Z", malformed},
		{artifactsPath, "?slug=spec&include=text&session=example-reader", served},
		{issuePath, "?slug=spec&include=text", malformed},
		{issuePath, "?session=example-reader", served},
		{issuePath, "?include=blocks", served},
		{issuePath, "?include=comment_count", served},
		{issuePath, "?include=open_asks", served},
		{issuePath, "?include=children", served},
		{issuePath, "?include=progress", served},
		{issuePath, "?include=design_gates", served},
		{issuePath, "?include=reach", served},
		{issuePath, "?include=referenced_by_count", served},
		{issuePath, "?include=legion", served},
		{issuePath, "?include=blocker_evidence", served},
		{issuePath, "?include=plan_needs", served},
		{issuePath, "?exclude=artifacts&include=legion", served},
		{issuePath, "?exclude=artifacts&%69nclude=legion", served},
		{issuePath, "?include=", malformed},
		{issuePath, "?as_of=2026-01-01T00:00:00Z", malformed},
		{askPath, "?session=example-reader", served},
		{askPath, "?include=thread", served},
		{askPath, "?include=mark", http.StatusForbidden},
		{askPath, "?include=thread,mark", http.StatusForbidden},
		{askPath, "?as_of=2026-01-01T00:00:00Z", malformed},
		{askPath, "?as_of=no-time", malformed},
	} {
		target := row.path + row.query
		f.expectStatus(t, f.other, http.MethodGet, target, row.reader)
		response := f.rig.Serve(f.Class(judgeFixtureService).Request(t, http.MethodGet, target, nil))
		refusal := apitest.GateRefusalOf(response)
		if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: refusal.Code, Message: refusal.Error})); got != want {
			t.Errorf("GET %s answered the judge %+v, want %+v", target, got, want)
		}
	}
	for _, path := range judgeV2Reads(issue, ask) {
		f.expectStatus(t, f.other, http.MethodHead, path, http.StatusOK)
		f.expectStatus(t, f.judge, http.MethodHead, path, http.StatusUnauthorized)
		f.expectStatus(t, f.judge, http.MethodGet, path, http.StatusOK)
	}
}

func serviceTokenRefusal(t *testing.T, served *api.ServerForTest, service string) requestkit.HandlerRefusalForTest {
	t.Helper()
	switch service {
	case judgeFixtureService:
		return *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: http.StatusUnauthorized, Code: "UNAUTHORIZED", Message: "invalid bearer token"})
	case publisherFixtureService:
		if (*api.ServerPublisherRefusalForTest(served)) == "" {
			t.Fatal("the registered server has no publisher refusal")
		}
		return *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: http.StatusForbidden, Code: "READ_ONLY_TOKEN", Message: (*api.ServerPublisherRefusalForTest(served))})
	}
	t.Fatalf("no refusal is declared for the service %q", service)
	return requestkit.HandlerRefusalForTest{}
}

func mountedIntrospectionRoutes(t *testing.T, served *api.ServerForTest) []core.ApiRouteForTest {
	t.Helper()
	var marked []core.ApiRouteForTest
	for _, route := range api.ServerRoutesForTest(served) {
		if route.CallerIntrospection {
			marked = append(marked, route)
		}
	}
	if len(marked) == 0 {
		t.Fatal("the server mounts no caller-introspection route")
	}
	return marked
}

func TestAMalformedServiceTokenIsRefusedOnItsReadsAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	targets, policy := titleUpdate(apitest.BrokerTestProject+"-1", "A malformed service token must not write")
	body := apitest.CapabilityRequest(apitest.CredentialClass{}, "dispatch_issue_update", targets, policy)
	type routeProbe struct {
		name, path string
		body       any
	}
	for _, row := range []struct {
		name, service, scope, projectScope string
		projects                           []string
		readOnly                           bool
	}{
		{name: "judge-not-read-only", service: judgeFixtureService, projectScope: ciphertoken.ProjectScopePublic},
		{name: "judge-project-scoped", service: judgeFixtureService, scope: ciphertoken.ScopeRead,
			projectScope: oauthwire.ProjectScopeReadPerson, readOnly: true},
		{name: "judge-named-project", service: judgeFixtureService,
			projectScope: ciphertoken.ProjectScopeNamed, projects: []string{apitest.BrokerTestProject}},
		{name: "publisher-not-read-only", service: publisherFixtureService, projectScope: ciphertoken.ProjectScopePublic},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := apitest.ReadOnlyToken(caller.Jkt)
			answer.Session, answer.Service, answer.Scope = row.name, row.service, row.scope
			answer.ProjectScope, answer.Person, answer.Projects = row.projectScope, "", row.projects
			rig.Broker.Says(row.name, answer)
			actor, _, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v2/me", row.name, nil))
			if err != nil || actor.Service == nil || *actor.Service != row.service || actor.Credential == nil {
				t.Fatalf("the verifier resolved %+v (%v), want the %s service before its shape gate", actor, err, row.service)
			}
			if credential := actor.Credential; credential.ReadOnly != row.readOnly ||
				credential.ProjectScope != oauthwire.BaseProjectScope(row.projectScope) || !slices.Equal(credential.Projects, row.projects) {
				t.Fatalf("the verifier resolved credential %+v, not the malformed shape under test", credential)
			}
			var routes []routeProbe
			for _, route := range mountedIntrospectionRoutes(t, rig.Served) {
				probe := routeProbe{name: route.Method + " " + route.Pattern, path: testserver.ReadOnlyProbePath(route.Pattern)}
				if probe.name == apitest.IntrospectionCheck {
					probe.body = body
				}
				routes = append(routes, probe)
			}
			if row.service == judgeFixtureService {
				routes = append(routes,
					routeProbe{"GET /api/v1/issues/{key}", "/api/v1/issues/" + apitest.BrokerTestProject + "-1", nil},
					routeProbe{"GET /api/v1/issues/{key}/artifacts/{slug}/text", "/api/v1/issues/" + apitest.BrokerTestProject + "-1/artifacts/spec/text", nil},
					routeProbe{"GET /api/v1/asks/{id}", "/api/v1/asks/00000000-0000-0000-0000-000000000001", nil})
				for name, path := range judgeV2Reads(apitest.BrokerTestProject+"-1", "00000000-0000-0000-0000-000000000001") {
					routes = append(routes, routeProbe{name, path, nil})
				}
			} else {
				routes = append(routes, routeProbe{"GET /api/v2/merge-bot/staging", "/api/v2/merge-bot/staging?day=2026-12-07&repo=cybermonklabs%2Flegion", nil})
			}
			want := serviceTokenRefusal(t, rig.Served, row.service)
			judgedCaller := *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: actor, Credential: actor.Credential, Broker: true})
			for _, probe := range routes {
				t.Run(probe.name, func(t *testing.T) {
					route := testserver.TableRoute(t, probe.name)
					request := caller.Presenting(t, route.Method, probe.path, row.name, probe.body)
					response := rig.Serve(request)
					refusal := apitest.GateRefusalOf(response)
					if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: refusal.Code, Message: refusal.Error})); got != want {
						t.Errorf("the mounted route answered %+v, want %+v", got, want)
					}
					judged, err := api.ServerJudgeLimitedTokenForTest(rig.Served, t.Context(), nil, judgedCaller,
						core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{"slug": "spec"}}), nil)
					if got := testserver.JudgeVerdict(t, rig.Served, testserver.VersionedRequest(route, request), judged, err); got != (testserver.LayerVerdict{Refusal: want}) {
						t.Errorf("the step judge answered %+v, want %+v", got, want)
					}
				})
			}
		})
	}
}

func TestCallerIntrospectionKeepsEachServiceShapeCondition(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	for _, row := range []struct {
		name, service string
		change        func(*model.Credential)
	}{
		{"judge-not-read-only", judgeFixtureService, func(credential *model.Credential) { credential.ReadOnly = false }},
		{"judge-project-scoped", judgeFixtureService, func(credential *model.Credential) { credential.ProjectScope = ciphertoken.ProjectScopePerson }},
		{"judge-named-project", judgeFixtureService, func(credential *model.Credential) { credential.Projects = []string{apitest.BrokerTestProject} }},
		{"publisher-not-read-only", publisherFixtureService, func(credential *model.Credential) { credential.ReadOnly = false }},
	} {
		t.Run(row.name, func(t *testing.T) {
			actor, _, err := api.ServerBrokerTokenActorForTest(f.rig.Served, f.Class(row.service).Request(t, http.MethodGet, "/api/v2/me", nil))
			if err != nil || actor.Service == nil || *actor.Service != row.service || actor.Credential == nil ||
				!actor.Credential.ReadOnly || actor.Credential.ProjectScope != ciphertoken.ProjectScopeNone || len(actor.Credential.Projects) != 0 {
				t.Fatalf("the real broker's %s token resolved to %+v (%v), want its valid read-only shape", row.service, actor, err)
			}
			credential := *actor.Credential
			row.change(&credential)
			actor.Credential = &credential
			want := serviceTokenRefusal(t, f.rig.Served, row.service)
			for _, route := range mountedIntrospectionRoutes(t, f.rig.Served) {
				name := route.Method + " " + route.Pattern
				t.Run(name, func(t *testing.T) {
					request := httptest.NewRequest(route.Method, testserver.ReadOnlyProbePath(route.Pattern), nil)
					request = request.WithContext(context.WithValue(request.Context(), core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor})))
					ran := 0
					gate := api.ServerRefuseLimitedTokenForTest(f.rig.Served, route, func(http.ResponseWriter, *http.Request) { ran++ })
					response := httptest.NewRecorder()
					api.WithAPIVersionForTest(route.Version, gate).ServeHTTP(response, request)
					refusal := apitest.GateRefusalOf(response)
					if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: refusal.Code, Message: refusal.Error})); got != want || ran != 0 {
						t.Errorf("the shape gate answered %+v and ran its handler %d times, want %+v and no handler run", got, ran, want)
					}
				})
			}
		})
	}
}

func TestAServiceTokenGetsAdviceButStillCannotWrite(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	public := f.rig.Issue(t, apitest.BrokerTestProject, "Public service-token fixture", nil)
	private := f.rig.Issue(t, apitest.PrivateTestProject, "Private service-token fixture", nil)
	privateComment := apitest.CreateThreadComment(t, f.rig.Handler, private,
		map[string]any{"body": "Private service-token comment."}, apitest.BrokerTestPerson)
	f.rig.MakePrivate(t)
	apitest.RequireTaken(t, "the owner reads the private issue", f.rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+private, nil), http.StatusOK)
	rig := testserver.CapabilityRig{Check: f.rig.BrokerTokenRig, Call: f.rig.BrokerTokenRig}
	const renamed = "Renamed by a service token"
	for _, service := range []string{judgeFixtureService, publisherFixtureService} {
		class, refusal := f.Class(service), serviceTokenRefusal(t, f.rig.Served, service)
		advice := func(t *testing.T, issue string) string {
			t.Helper()
			targets, policy := titleUpdate(issue, renamed)
			answered := rig.Ask(t, class, "dispatch_issue_update", targets, policy)
			want := apitest.CapabilityStepForTest{
				Method: http.MethodPatch, Route: "/api/v2/issues/{key}", Path: "/api/v2/issues/" + issue,
				Verdict: "denied", Code: requestkit.HandlerRefusalCodeForTest(&refusal), Message: requestkit.HandlerRefusalMessageForTest(&refusal),
			}
			if step := apitest.OneStep(t, issue, answered.Answer); step != want || answered.Answer.Decision != "denied" || len(answered.Answer.Gaps) != 0 {
				t.Errorf("%s's advice on %s is %+v, want the one step %+v and no gap", service, issue, answered.Answer, want)
			}
			call := rig.MakeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
			var refused apitest.RefusalAnswer
			if err := json.Unmarshal([]byte(call.Body), &refused); err != nil {
				t.Fatalf("%s's PATCH of %s answered %d %s, which is no refusal: %v", service, issue, call.Status, call.Body, err)
			}
			if got := (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: call.Status, Code: refused.Code, Message: refused.Error})); got != refusal ||
				call.Method != want.Method || call.Path != want.Path {
				t.Errorf("%s's %s %s answered %+v, want PATCH %s refused %+v", service, call.Method, call.Path, got, want.Path, refusal)
			}
			return strings.ReplaceAll(answered.Response.Body.String(), issue, "<supplied-issue>")
		}
		t.Run(service, func(t *testing.T) {
			t.Run("openapi", func(t *testing.T) {
				apitest.RequireTaken(t, service+" reads the API document", f.rig.Serve(class.Request(t, http.MethodGet, requestkit.OpenAPIV2Path, nil)), http.StatusOK)
			})
			t.Run("title-update", func(t *testing.T) {
				advice(t, public)
			})
			t.Run("hidden-and-missing-issue", func(t *testing.T) {
				if hidden, missing := advice(t, private), advice(t, apitest.MissingIssue); hidden != missing {
					t.Errorf("the advice differs beyond the supplied key:\nhidden  %s\nmissing %s", hidden, missing)
				}
			})
			t.Run("hidden-and-missing-reply-to-only", func(t *testing.T) {
				var answers [2]string
				for i, replyTo := range []string{privateComment.ID, capabilityMissingID} {
					answered := rig.Ask(t, class, "dispatch_comment", nil,
						map[string]any{"reply_to": replyTo})
					requireReplyOnEachRoute(t, "reply_to-only advice", answered.Answer,
						apitest.CapabilityStepForTest{Verdict: "denied", Code: requestkit.HandlerRefusalCodeForTest(&refusal), Message: requestkit.HandlerRefusalMessageForTest(&refusal)})
					answers[i] = strings.ReplaceAll(answered.Response.Body.String(), replyTo, "<supplied-comment>")
				}
				if answers[0] != answers[1] {
					t.Errorf("hidden and missing reply_to-only advice differs beyond the supplied identifier:\n%s\n%s", answers[0], answers[1])
				}
				for _, hidden := range []string{private, apitest.PrivateTestProject, "Private service-token fixture", privateComment.Body, apitest.BrokerTestPerson} {
					if strings.Contains(answers[0], hidden) {
						t.Errorf("reply_to-only advice disclosed %q: %s", hidden, answers[0])
					}
				}
			})
		})
	}
	if written := apitest.CountRows(t, f.rig.Database, `select count(*) from issues where title = $1`, renamed); written != 0 {
		t.Errorf("the refused title updates renamed %d issues, want none", written)
	}
}

func TestTheJudgeTokenIsRefusedOnEveryRouteButItsReadsAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	f := newJudgeDispatchFixture(t)
	issue := f.rig.Issue(t, apitest.BrokerTestProject, "Judge route walk", map[string]any{"spec": "# Walk"})
	ask := f.answeredAsk(t, issue, "Which routes answer this token?")
	own := judgeV2Reads(issue, ask)
	maps.Copy(own, map[string]string{
		"GET /api/v1/issues/{key}":                       "/api/v1/issues/" + issue,
		"GET /api/v1/issues/{key}/artifacts/{slug}/text": "/api/v1/issues/" + issue + "/artifacts/spec/text",
		"GET /api/v1/asks/{id}":                          "/api/v1/asks/" + ask,
	})
	requireServiceTokenHeldToItsRoutes(t, f, judgeFixtureService, own)
	text := testserver.IntrospectionRoute(t, apptest.ReadOnlyTable(), "GET /api/v1/issues/{key}/artifacts/{slug}/text")
	mux := http.NewServeMux()
	mux.Handle(text.Method+" "+text.Pattern, api.ServerRouteHandlerForTest(f.rig.Served, text))
	request := f.Class(judgeFixtureService).Request(t, http.MethodGet, "/api/v1/issues/"+issue+"/artifacts/other/text", nil)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	got := apitest.GateRefusalOf(response)
	if want := serviceTokenRefusal(t, f.rig.Served, judgeFixtureService); (*requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: got.Code, Message: got.Error})) != want {
		t.Errorf("another artifact's text answered the judge's token %d %s, want %+v", response.Code, response.Body.String(), want)
	}
}

func TestTheLegionPublisherTokenIsRefusedOnEveryRouteButItsStagingAndCallerIntrospection(t *testing.T) {
	t.Parallel()
	admitted, refusal := requireServiceTokenHeldToItsRoutes(t, newJudgeDispatchFixture(t), publisherFixtureService, map[string]string{
		"GET /api/v2/merge-bot/staging": "/api/v2/merge-bot/staging?day=2026-12-07&repo=cybermonklabs%2Flegion",
	})
	routeNames := regexp.MustCompile(`(?:GET|POST|PUT|PATCH|DELETE) /[^ ,;)]+`)
	gotRoutes := routeNames.FindAllString(requestkit.HandlerRefusalMessageForTest(&refusal), -1)
	slices.Sort(gotRoutes)
	slices.Sort(admitted)
	if !slices.Equal(gotRoutes, admitted) {
		t.Errorf("publisher refusal %q names %v, want the admitted routes %v", requestkit.HandlerRefusalMessageForTest(&refusal), gotRoutes, admitted)
	}
}

func requireServiceTokenHeldToItsRoutes(t *testing.T, f judgeDispatchFixture, service string, own map[string]string) ([]string, requestkit.HandlerRefusalForTest) {
	t.Helper()
	served, class := f.rig.Served, f.Class(service)
	expectedRefusal := serviceTokenRefusal(t, served, service)
	admitted, refused := testserver.LayerVerdict{Passed: true}, testserver.LayerVerdict{Refusal: expectedRefusal}
	actor, _, err := api.ServerBrokerTokenActorForTest(served, class.Request(t, http.MethodGet, "/api/v2/me", nil))
	if err != nil || actor.Service == nil || *actor.Service != service {
		t.Fatalf("the broker's %s token resolved to %+v (%v), want that service", service, actor, err)
	}
	caller := *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: actor, Credential: actor.Credential, Broker: true})

	ran := 0
	standIn := func(w http.ResponseWriter, _ *http.Request) {
		ran++
		w.WriteHeader(http.StatusNoContent)
	}
	answer := func(handler http.Handler, request *http.Request) testserver.LayerVerdict {
		ran = 0
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if ran == 1 && response.Code == http.StatusNoContent {
			return admitted
		}
		refusal := apitest.GateRefusalOf(response)
		return testserver.LayerVerdict{Passed: ran != 0, Refusal: *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: refusal.Code, Message: refusal.Error})}
	}

	table := apptest.ReadOnlyTable()
	if mounted := len(api.ServerRouteIndexForTest(served)) + len(api.ServerRouteIndexV2ForTest(served)); mounted == 0 || len(table) < mounted {
		t.Fatalf("the walk holds %d rows, want every one of the %d the server mounts", len(table), mounted)
	}
	reads := 0
	var admittedRoutes, introspection []string
	for _, route := range table {
		name := route.Method + " " + route.Pattern
		want, path := refused, testserver.ReadOnlyProbePath(route.Pattern)
		if target, reader := own[name]; reader {
			want, path = admitted, target
			admittedRoutes = append(admittedRoutes, name)
			reads++
		} else if route.CallerIntrospection {
			want = admitted
			admittedRoutes = append(admittedRoutes, name)
			introspection = append(introspection, name)
		}
		route.Handler = standIn
		mux := http.NewServeMux()
		mux.Handle(name, api.ServerRouteHandlerForTest(served, route))
		request := class.Request(t, route.Method, path, testserver.RouteProbeBodyValue(route))
		if got := answer(mux, request); got != want {
			t.Errorf("%s answered the %s token %+v, want %+v", name, service, got, want)
		}
		judged, err := api.ServerJudgeLimitedTokenForTest(served, t.Context(), nil, caller, core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route, Path: core.StepPathForTest{"slug": "spec"}}), nil)
		if got := testserver.JudgeVerdict(t, served, testserver.VersionedRequest(route, request), judged, err); got != want {
			t.Errorf("the step judge of %s answered the %s token %+v, want %+v", name, service, got, want)
		}
	}
	if reads != len(own) {
		t.Errorf("the walk met %d of the %s token's own reads, want %d", reads, service, len(own))
	}
	for _, name := range []string{apitest.IntrospectionDocument, apitest.IntrospectionCheck, apitest.IntrospectionInvocation} {
		if !slices.Contains(introspection, name) {
			t.Errorf("the walk met no caller-introspection route %s, only %v", name, introspection)
		}
	}

	sockets := http.NewServeMux()
	api.LiveSocketPathForTest.Handle(sockets, api.ServerLiveSocketHandlerForTest(served, standIn))
	api.DocumentSocketPathForTest.Handle(sockets, api.ServerDocumentSocketHandlerForTest(served, apitest.SocketStandIn(standIn)))
	for _, path := range []string{core.LiveSocketPatternForTest, "/ws/doc/00000000-0000-0000-0000-000000000001"} {
		for _, chain := range []struct {
			name    string
			handler http.Handler
		}{{"its chain around a stand-in", sockets}, {"the mounted server", f.rig.Handler}} {
			if got := answer(chain.handler, class.Request(t, http.MethodGet, path, nil)); got != refused {
				t.Errorf("GET %s on %s answered the %s token %+v, want %+v", path, chain.name, service, got, refused)
			}
		}
	}
	t.Logf("%s: walked %d rows and both sockets: %d own reads, %d for caller introspection, %d rows refused",
		service, len(table), reads, len(introspection), len(table)-reads-len(introspection))
	return admittedRoutes, expectedRefusal
}

func (f judgeDispatchFixture) expectStatus(t *testing.T, client *http.Client, method, path string, want int) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, f.dispatch.BaseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != want {
		t.Errorf("%s %s: got %d, want %d", method, path, response.StatusCode, want)
	}
}
