package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func agentRequest(t *testing.T, handler http.Handler, method, target string, body any, token string) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode agent request body: %v", err)
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func AwaitArmedAt(t testing.TB, fake *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.Until(t, what+" armed for "+at.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

func awaitArmedCountAt(t testing.TB, fake *clocktest.Fake, what string, at time.Time, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s armed %d times for %s", what, count, at.Format(time.RFC3339Nano)), func() ([]time.Time, bool) {
		armed := fake.ArmedChannelTimers()
		return armed, armedCountAt(armed, at) >= count
	})
}

func armedCountAt(armed []time.Time, at time.Time) int {
	count := 0
	for _, deadline := range armed {
		if deadline.Equal(at) {
			count++
		}
	}
	return count
}

func awaitResponse(t *testing.T, responses <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	return testwait.Receive(t, "the concurrent request's answer", responses)
}

func decodeBody[T any](t testing.TB, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode response body %q: %v", response.Body.String(), err)
	}
	return value
}

func dispatchRequest(t testing.TB, handler http.Handler, method, target string, body any, login string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, newDispatchRequest(t, method, target, body, login))
	return response
}

func newDispatchRequest(t testing.TB, method, target string, body any, login string) *http.Request {
	t.Helper()
	if strings.HasSuffix(target, "/answer") {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode answer request body: %v", err)
		}
		input := map[string]any{}
		if string(data) != "null" {
			if err := json.Unmarshal(data, &input); err != nil {
				t.Fatalf("decode answer request body: %v", err)
			}
		}
		if _, provided := input["expected_edited_at"]; !provided {
			input["expected_edited_at"] = nil
		}
		body = input
	}
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	request := httptest.NewRequest(method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	if login != "" {
		request.Header.Set("X-Dispatch-User", login)
	}
	return request
}

func waitForDatabaseLocks(t *testing.T, holder pgx.Tx, want int) {
	t.Helper()
	storetest.WaitForLockWaiters(t, holder, want)
}

func PersonalTokenOwnedBy(t *testing.T, database *store.Store, owner string, scopes ...string) string {
	t.Helper()
	plaintext, hash := verificationAgentToken()
	if scopes == nil {
		scopes = []string{}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into agent_tokens (owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
	`, owner, "probe", hash[:], plaintext[len("dsp_"):len("dsp_")+verificationAgentTokenPrefixLength], scopes); err != nil {
		t.Fatalf("insert a personal token: %v", err)
	}
	return plaintext
}

func gateRefusalOf(response *httptest.ResponseRecorder) refusalAnswer {
	var refusal refusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal
}

func NewBrokerCaller(t *testing.T) *brokerCaller {
	t.Helper()
	caller := ciphertokentest.NewCaller(t)
	return &brokerCaller{caller: caller, Jkt: caller.JKT()}
}

func (c *brokerCaller) Presenting(t *testing.T, method, path, token string, body any) *http.Request {
	t.Helper()
	signed := c.caller.Signed(t, method, testServerURL+path, token)
	return brokerRequest(t, method, path, body, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"))
}

func brokerRequest(t *testing.T, method, path string, body any, authorization, dpop string) *http.Request {
	t.Helper()
	var reader io.Reader = bytes.NewReader(nil)
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the request body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, path, reader)
	request.RemoteAddr = brokerTestAddress
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if authorization != "" {
		request.Header.Set("Authorization", authorization)
	}
	if dpop != "" {
		request.Header.Set("DPoP", dpop)
	}
	return request
}

func LiveNamedTokenAt(jkt string, now time.Time) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      brokerTestSession,
		Person:       brokerTestPerson,
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{brokerTestProject},
		Scope:        "dispatch.write",
		ExpiresAt:    now.Add(time.Hour).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   jkt,
	}
}

func liveNamedToken(jkt string) ciphertoken.Introspection {
	return LiveNamedTokenAt(jkt, time.Now())
}

func personScopedTokenAnswer(jkt string) ciphertoken.Introspection {
	answer := liveNamedToken(jkt)
	answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopePerson, nil
	return answer
}

func StubBrokerTokens(t *testing.T, broker *ciphertokentest.StubBroker, options ...func(*ciphertoken.Options)) func(*store.Store) *ciphertoken.Verifier {
	return func(database *store.Store) *ciphertoken.Verifier {
		opts := ciphertoken.Options{
			BrokerURL:         broker.Server.URL,
			Account:           ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountTokenFile(t, credentialTestAccountToken)),
			Origins:           []string{testServerURL},
			Replay:            dpopreplay.NewDPoPProofs(database.Pool),
			Address:           auth.ForwardedAddress,
			ServesReadOnly:    true,
			ServesResults:     true,
			ServesApproveOnly: true,
			WaitArm:           testwait.BoundArm(t),
			ServesDeploys:     true,
		}
		for _, option := range options {
			option(&opts)
		}
		verifier, err := ciphertoken.New(opts)
		if err != nil {
			t.Fatalf("build the broker token verifier: %v", err)
		}
		return verifier
	}
}

type brokerCaller struct {
	caller *ciphertokentest.Caller
	Jkt    string `json:"-" dispatch:"private"`
}

type refusalAnswer struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

const (
	brokerTestSession = "ses_b1c2d3e4f5a6"
	brokerTestPerson  = "alice"
	brokerTestProject = "BRK"
	brokerTestAddress = "203.0.113.9:40001"
)

func approveOnlyAnswer(jkt string) ciphertoken.Introspection {
	answer := personScopedTokenAnswer(jkt)
	answer.Scope = ciphertoken.ScopeApprove
	return answer
}

func newFakeBrokerRig(t *testing.T) *fakeBrokerRig {
	t.Helper()
	rig := &fakeBrokerRig{bodyByRoute: map[string]string{}}
	rig.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		key := r.Method + " " + r.URL.Path
		rig.mu.Lock()
		rig.relays = append(rig.relays, credentialRelay{route: key})
		rig.mu.Unlock()
		responseBody, ok := rig.bodyByRoute[key]
		if !ok {
			responseBody = `{"ok":true}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responseBody))
	}))
	testcleanup.Add(t, rig.server.Close)
	return rig
}

func (rig *fakeBrokerRig) relaysSince(before int) []credentialRelay {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return append([]credentialRelay(nil), rig.relays[before:]...)
}

func accountTokenFile(t testing.TB, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

type fakeBrokerRig struct {
	server      *httptest.Server
	bodyByRoute map[string]string
	mu          sync.Mutex
	relays      []credentialRelay
}

type credentialRelay struct {
	route string
}

const credentialTestAccountToken = "dispatch-account-token"

func DriveHeartbeats(t testing.TB, served *server, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		checkHeartbeatsAt(t, served, fake, at, at.Add(every), sockets)
		at = at.Add(every)
	}
	awaitArmedCountAt(t, fake, "the sockets' next check", at, sockets)
	return at
}

func PresentedHeaders(presented *http.Request) http.Header {
	headers := http.Header{}
	headers.Set("Authorization", presented.Header.Get("Authorization"))
	headers.Set("DPoP", presented.Header.Get("DPoP"))
	return headers
}

func mintAgentToken(t *testing.T, handler http.Handler) access.CreateAgentTokenResponse {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "delivery-probe"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("mint an agent token: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[access.CreateAgentTokenResponse](t, response)
}

func (c *SocketClient) CloseCode(t *testing.T) (code, messages int) {
	t.Helper()
	messages = c.awaitEnd(t)
	var closed *gws.CloseError
	if errors.As(c.err, &closed) {
		return closed.Code, messages
	}
	t.Logf("the socket ended with an error that carries no close code: %v", c.err)
	return 0, messages
}

func (c *SocketClient) awaitEnd(t *testing.T) int {
	t.Helper()
	messages := 0
	return testwait.Until(t, "the socket's end (messages taken so far)", func() (int, bool) {
		for {
			select {
			case <-c.frames:
				messages++
			case <-c.Ended:
				return messages + len(c.frames), true
			default:
				return messages, false
			}
		}
	})
}

func newSocketClient(conn *gws.Conn) *SocketClient {
	return &SocketClient{conn: conn, frames: make(chan []byte, 4096), Ended: make(chan struct{})}
}

func (c *SocketClient) read() *SocketClient {
	go func() {
		defer close(c.Ended)
		for {
			kind, data, err := c.conn.ReadMessage()
			if err != nil {
				c.err = err
				return
			}
			if kind != gws.TextMessage {
				c.err = fmt.Errorf("a message of kind %d", kind)
				return
			}
			c.frames <- data
		}
	}()
	return c
}

func WithBearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

type liveSocketRig struct {
	Database *store.Store `json:"-" dispatch:"private"`
	Served   *server      `json:"-" dispatch:"private"`
	url      string
}

type SocketClient struct {
	conn   *gws.Conn
	frames chan []byte
	Ended  chan struct{} `json:"-" dispatch:"private"`
	err    error
}

func (c *SocketClient) Open() bool {
	select {
	case <-c.Ended:
		return false
	default:
		return true
	}
}

type TestServerOptions struct {
	Store               *store.Store            `json:"-" dispatch:"private"`
	Standing            identity.StandingReader `json:"-" dispatch:"private"`
	IdentityCache       *identity.Cache         `json:"-" dispatch:"private"`
	oidc                core.ServiceTokenVerifier
	accessAccounts      []core.ServiceSubject
	BrokerTokens        func(*store.Store) *ciphertoken.Verifier `json:"-" dispatch:"private"`
	agentSecretsURL     string
	Clock               clock.Clock   `json:"-" dispatch:"private"`
	LiveSocketClock     clock.Clock   `json:"-" dispatch:"private"`
	LiveSocketPingClock clock.Clock   `json:"-" dispatch:"private"`
	CredentialCheck     time.Duration `json:"-" dispatch:"private"`
}

func newTestServer(t testing.TB, options TestServerOptions) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	handler, database, deps, _ := newRegisteredTestServer(t, options)
	return handler, database, deps
}

func newRegisteredTestServer(t testing.TB, options TestServerOptions) (http.Handler, *store.Store, core.Deps, *server) {
	t.Helper()
	database := options.Store
	if database == nil {
		database = storetest.Open(t)
	}
	identityInput := apiaccess.IdentityDepsInput{
		OIDC: options.oidc, Standing: options.Standing, AgentSecretsURL: options.agentSecretsURL,
	}
	if options.BrokerTokens != nil {
		identityInput.BrokerTokens = options.BrokerTokens(database)
	}
	if options.agentSecretsURL != "" {
		identityInput.AgentSecretsTokenFile = accountTokenFile(t, credentialTestAccountToken)
	}
	handler, _, served := newS1TestServerWithDeps(t, DepsInput{
		Store: database, IdentityCache: options.IdentityCache, Clock: options.Clock,
		IdentityDepsInput: identityInput, CredentialCheck: options.CredentialCheck,
		ProjectsDepsInput: apiaccess.ProjectsDepsInput{AccessAccounts: options.accessAccounts},
	}, func(deps *core.Deps) {
		deps.LiveSocketClock = options.LiveSocketClock
		deps.LiveSocketPingClock = options.LiveSocketPingClock
	})
	return handler, database, served.Deps, served
}

func NewLiveSocketRig(t *testing.T, options TestServerOptions) *liveSocketRig {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, options)
	httpServer := httptest.NewServer(handler)
	t.Cleanup(httpServer.Close)
	return &liveSocketRig{Database: database, Served: served, url: "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/live"}
}

func (rig *liveSocketRig) Dial(t *testing.T, header http.Header) *SocketClient {
	t.Helper()
	conn, response, err := gws.DefaultDialer.DialContext(testwait.Context(t), rig.url, header)
	if err != nil {
		t.Fatalf("open %s: %v (response %v)", rig.url, err, response)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return newSocketClient(conn).read()
}

func (c *SocketClient) SentNothingUnread(t *testing.T, what string) {
	t.Helper()
	for {
		select {
		case data := <-c.frames:
			var frame struct{ Type string }
			if err := json.Unmarshal(data, &frame); err != nil || frame.Type != "heartbeat" {
				t.Fatalf("%s: the socket sent %.200s", what, data)
			}
		default:
			if !c.Open() {
				t.Fatalf("%s: the socket ended (%v)", what, c.err)
			}
			return
		}
	}
}

type approveOnlyRig struct {
	database *store.Store
	served   *server
	caller   *brokerCaller
	person   string
}

func newApproveOnlyRig(t *testing.T, options TestServerOptions) *approveOnlyRig {
	t.Helper()
	stub := ciphertokentest.NewStubBroker(t)
	caller := NewBrokerCaller(t)
	const token = "the-boxs-person-scoped-token"
	stub.Says(token, personScopedTokenAnswer(caller.Jkt))
	options.BrokerTokens = StubBrokerTokens(t, stub)
	_, database, _, served := newRegisteredTestServer(t, options)
	return &approveOnlyRig{database: database, served: served, caller: caller, person: token}
}

func withAdmittedCaller(t testing.TB, served *server, request *http.Request) *http.Request {
	t.Helper()
	actor, human, err := served.OptionalActor(request)
	if err != nil {
		t.Fatalf("resolve %s %s before the caller gate: %v", request.Method, request.URL.Path, err)
	}
	return core.AdmitCaller(request, core.ResolvedCaller{Actor: actor, Human: human})
}

func seedS1Member(t testing.TB, database *store.Store, email, kind string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, $2)
		on conflict (email) do update set member_kind = excluded.member_kind`, email, kind); err != nil {
		t.Fatalf("seed member %s: %v", email, err)
	}
}
