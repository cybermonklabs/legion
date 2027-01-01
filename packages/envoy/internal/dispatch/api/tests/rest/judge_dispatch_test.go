//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/judge"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	brokerstoretest "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/dpopreplay"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	ended        *atomic.Bool
	broker       string
	projected    string
}

func endsOldBrokerRoutes(served http.Handler, ended *atomic.Bool) http.Handler {
	old := http.NewServeMux()
	for _, route := range []string{"/issues/{key}", "/issues/{key}/artifacts/{slug}/text", "/asks/{id}", "/projects/{key}/membership", "/access/person"} {
		old.HandleFunc("GET /api/v1"+route, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusGone)
			_, _ = io.WriteString(w, `{"code":"API_V1_ENDED","error":"/api/v1 ended"}`)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, route := old.Handler(r); ended.Load() && route != "" {
			old.ServeHTTP(w, r)
			return
		}
		served.ServeHTTP(w, r)
	})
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
	ended := &atomic.Bool{}
	dispatchServer.Config.Handler = endsOldBrokerRoutes(handler, ended)
	dispatchServer.Start()
	rig := &testserver.PrivateProjectRig{BrokerTokenRig: &testserver.BrokerTokenRig{Handler: handler, Database: database, Deps: deps, Served: served}}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		apitest.RequireTaken(t, "create project "+project, rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}), http.StatusCreated)
	}
	projected := func(account string) string {
		claims := issuer.Claims(account, judgeExchangeAudience)
		claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": "judge-fixture-pod"}}
		return apitest.AccountTokenFile(t, issuer.Mint(t, issuer.Signing, claims))
	}
	exchange := func(account string) *cipherclient.Client {
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal(err)
		}
		trade, err := cipherclient.New(cipherclient.Config{
			BrokerURL: cipheraddr.New(broker.URL), Key: key, Subject: cipherclient.NewProjectedToken(projected(account)), NoLauncherCredential: true,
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
		dispatch: judge.Dispatch{BaseURL: dispatchServer.URL, HTTP: judgeHTTP}, ended: ended,
		broker: broker.URL, projected: projected(judgeFixtureAccount),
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

func judgeReads(issue, ask string) map[string]string {
	return map[string]string{
		"GET /api/v1/issues/{key}":                       "/api/v1/issues/" + issue,
		"GET /api/v1/issues/{key}/artifacts/{slug}/text": "/api/v1/issues/" + issue + "/artifacts/spec/text",
		"GET /api/v1/asks/{id}":                          "/api/v1/asks/" + ask,
		"GET /api/v2/issues/{key}":                       "/api/v2/issues/" + issue + "?exclude=artifacts",
		"GET /api/v2/issues/{key}/artifacts":             "/api/v2/issues/" + issue + "/artifacts?slug=spec&include=text",
		"GET /api/v2/asks/{id}":                          "/api/v2/asks/" + ask,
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

	for _, path := range judgeReads(private, privateAsk) {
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
	for _, path := range judgeReads(private, privateAsk) {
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
	if last.path != judge.AskPath(privateAsk) || last.status != http.StatusNotFound {
		t.Fatalf("cited private ask read = %+v; want the actual private UUID and 404", last)
	}
	data := judgedData(t, body)
	if data.Issue == nil || data.Issue.Key != public || !data.Issue.Found ||
		data.Ask == nil || data.Ask.ID != privateAsk || data.Ask.State != "not found" ||
		data.Ask.Question != "" || data.Ask.Text != "" || data.Ask.AnsweredBy != "" ||
		data.Ask.IssueKey != "" || len(data.Ask.Options) != 0 || len(data.Ask.Selected) != 0 {
		t.Fatalf("the model did not receive the public issue and only the private ask's ID and missing state: %s", apitest.AsJSON(t, data))
	}
}

func judgedData(t *testing.T, body []byte) judge.Data {
	t.Helper()
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	var data judge.Data
	if err := json.Unmarshal(body, &call); err != nil {
		t.Errorf("read the model's call: %v", err)
		return data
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
				t.Errorf("cannot read the model's user message: %v", err)
				return data
			}
			text = parts[0].Text
		}
		if err := json.Unmarshal([]byte(text), &data); err != nil {
			t.Errorf("read the data of the model's user message: %v", err)
		}
		return data
	}
	t.Error("the model received no user message")
	return data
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
	for _, path := range judgeReads(issue, ask) {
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
				for name, path := range judgeReads(apitest.BrokerTestProject+"-1", "00000000-0000-0000-0000-000000000001") {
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
	requireServiceTokenHeldToItsRoutes(t, f, judgeFixtureService, judgeReads(issue, ask))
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
