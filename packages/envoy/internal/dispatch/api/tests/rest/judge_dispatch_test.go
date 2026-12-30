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
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	brokerstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	judgeFixtureService   = "dispatch-judge"
	judgeFixtureAccount   = apitest.ServiceTokenSubject
	readerFixtureAccount  = "system:serviceaccount:example:reader"
	judgeExchangeAudience = "example-broker-exchange"
)

type judgeDispatchFixture struct {
	rig          *testserver.PrivateProjectRig
	judge, other *http.Client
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
				Replay:  dpopreplay.NewDPoPProofs(database.Pool), ServesReadOnly: true,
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
	client := func(account string) *http.Client {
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
		return &http.Client{Transport: cipherclient.NewTokenTransport(trade, nil), Timeout: 10 * time.Second}
	}
	judgeHTTP := client(judgeFixtureAccount)
	return judgeDispatchFixture{rig: rig, judge: judgeHTTP, other: client(readerFixtureAccount), issuer: issuer,
		dispatch: judge.Dispatch{BaseURL: dispatchServer.URL, HTTP: judgeHTTP},
	}
}

func (f judgeDispatchFixture) answeredAsk(t *testing.T, issue, question string) string {
	t.Helper()
	ask := apitest.CreateReferenceAPIAsk(t, f.rig.Handler, issue, question)
	apitest.AnswerAskForChange(t, f.rig.Handler, ask.ID, apitest.BrokerTestPerson, "Yes", nil)
	return ask.ID
}

func judgeFixturePaths(issue, ask string) []string {
	base := "/api/v1/issues/" + issue
	return []string{base, base + "/artifacts/spec/text", "/api/v1/asks/" + ask}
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
		{http.MethodGet, api.OpenAPIV2Path},
		{http.MethodGet, "/api/v1/issues"},
		{http.MethodGet, "/api/v1/issues/" + issue + "/artifacts/other/text"},
		{http.MethodPatch, "/api/v1/issues/" + issue},
		{http.MethodHead, "/api/v1/issues/" + issue},
		{http.MethodGet, "/ws/live"},
	} {
		f.expectStatus(t, f.judge, tc.method, tc.path, http.StatusUnauthorized)
	}
	f.expectStatus(t, f.other, http.MethodGet, "/api/v2/me", http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, api.OpenAPIV2Path, http.StatusOK)
	f.expectStatus(t, f.other, http.MethodGet, "/api/v1/issues/"+issue, http.StatusOK)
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
