//go:build testhooks

package app_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func scratchRows(serve func(...apptest.Option) http.Handler) http.Handler {
	var background api.Background
	module := scratchModule()
	build := module.Build
	module.Build = func(deps core.Deps) app.Built {
		built := build(deps)
		built.Background = func(composed *api.Background) { background = *composed }
		return built
	}
	serve(apptest.WithModule(module))
	server, rows := &api.ServerForTest{Server: background.Server}, http.NewServeMux()
	routes := api.ServerRoutesForTest(server)
	for _, form := range scratchhandlers.Forms(scratchHooks) {
		if form.Row == nil {
			continue
		}
		for _, route := range routes {
			if route.Ref != core.OperationRouteRef(form.Binding.Facts()) {
				continue
			}
			route.HumaReads, route.PassedOver = false, nil
			route.Handler = func(w http.ResponseWriter, r *http.Request) {
				form.Row(background.Server, w, r.WithContext(routing.WithRequest(r.Context(), background.Request(r))))
			}
			rows.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(server, route))
		}
	}
	return rows
}

const (
	scratchOrigin = "https://dispatch.test"
	ofACME        = "a-session-of-acme"
	readOnly      = "a-reader"
)

type scratchForms struct {
	operations, rows http.Handler
	caller           *ciphertokentest.Caller
}

func newScratchForms(t *testing.T) scratchForms {
	t.Helper()
	broker, caller := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	live := ciphertoken.Introspection{
		Active: true, Session: "a-session", ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)),
		ClientID: cipheroauth.ExchangeClientID, Thumbprint: caller.JKT(),
	}
	writer, reader := live, live
	writer.Person, writer.ProjectScope, writer.Projects, writer.Scope = "alice@example.com", cipheroauth.ProjectScopeNamed, []string{"ACME"}, "dispatch.write"
	reader.Service, reader.ProjectScope, reader.Scope = "system:serviceaccount:example:reader", cipheroauth.ProjectScopeNone, cipheroauth.ScopeRead
	broker.Says(ofACME, writer)
	broker.Says(readOnly, reader)
	serve := func(options ...apptest.Option) http.Handler {
		database := storetest.Open(t)
		if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility, owner) values
			('ACME', 'Acme', 'bob', 'public', null), ('BRONZE', 'Bronze', 'bob', 'public', null), ('HIDDEN', 'Hidden', 'bob', 'private', 'bob')`); err != nil {
			t.Fatal(err)
		}
		return apptest.New(t, append(options, apptest.WithDatabase(database), apptest.WithBrokerTokens(brokerTokens(t, broker, database)))...).Mux
	}
	return scratchForms{
		operations: serve(apptest.WithModule(scratchModule()), apptest.WithSet(scratchops.Operations)),
		rows:       scratchRows(serve),
		caller:     caller,
	}
}

func brokerTokens(t *testing.T, broker *ciphertokentest.StubBroker, database *store.Store) *ciphertoken.Verifier {
	t.Helper()
	account := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(account, []byte("dispatch-account-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL, Account: ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", account),
		Origins: []string{scratchOrigin}, Replay: dpopreplay.NewDPoPProofs(database.Pool), Address: auth.ForwardedAddress,
		WaitArm: testwait.BoundArm(t), ServesReadOnly: true, ServesDelegation: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

type scratchRequest struct {
	method, path  string
	person, token string
	body          string
	headers       []string
}

func (forms scratchForms) build(t *testing.T, sent scratchRequest) *http.Request {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), sent.method, sent.path, strings.NewReader(sent.body))
	if sent.body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if sent.person != "" {
		request.Header.Set(identity.UserHeader, sent.person)
	}
	if sent.token != "" {
		signed := forms.caller.Signed(t, sent.method, scratchOrigin+sent.path, sent.token)
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
	for index := 0; index < len(sent.headers); index += 2 {
		request.Header.Set(sent.headers[index], sent.headers[index+1])
	}
	return request
}

type recordedAnswer struct {
	*httptest.ResponseRecorder
	flushes []int
}

func (answer *recordedAnswer) Flush() {
	answer.ResponseRecorder.Flush()
	answer.flushes = append(answer.flushes, answer.Body.Len())
}

func (forms scratchForms) same(t *testing.T, why string, sent scratchRequest) *recordedAnswer {
	t.Helper()
	operation, row := &recordedAnswer{ResponseRecorder: httptest.NewRecorder()}, &recordedAnswer{ResponseRecorder: httptest.NewRecorder()}
	forms.operations.ServeHTTP(operation, forms.build(t, sent))
	forms.rows.ServeHTTP(row, forms.build(t, sent))
	if operation.Code != row.Code || operation.Body.String() != row.Body.String() || !reflect.DeepEqual(operation.Header(), row.Header()) {
		t.Errorf("%s: the operation answered %d %v %q, and its row %d %v %q", why,
			operation.Code, operation.Header(), operation.Body, row.Code, row.Header(), row.Body)
	}
	if !slices.Equal(operation.flushes, row.flushes) {
		t.Errorf("%s: the operation flushed at the bytes %v, and its row at %v", why, operation.flushes, row.flushes)
	}
	return row
}

// startsAs says that body starts as want states it. A refusal of /api/v2 or /api/internal holds the
// members of want behind the ones that a problem adds.
func startsAs(path string, status int, body, want string) bool {
	if status < http.StatusBadRequest || !routing.UnderV2(path) {
		return strings.HasPrefix(body, want)
	}
	problem, refusal, held := strings.Cut(body, `,"code":`)
	return held && strings.HasPrefix(problem, `{"type":"`) && strings.HasPrefix(`{"code":`+refusal, want)
}

func (forms scratchForms) answers(t *testing.T, why string, sent scratchRequest, status int, starting string) *recordedAnswer {
	t.Helper()
	row := forms.same(t, why, sent)
	if row.Code != status || !startsAs(sent.path, status, row.Body.String(), starting) {
		t.Errorf("%s: the row answered %d %q, want %d and a body that starts with %q", why, row.Code, row.Body, status, starting)
	}
	return row
}

type refusal struct {
	status   int
	starting string
}

// refuses sends a request whose input is refused. At /api/v1 the decoder reads it for the operation and for
// its row, which answer alike. At /api/v2 Huma reads it for the operation, behind every layer and with codes
// of its own, and its row is no measure for it.
func (forms scratchForms) refuses(t *testing.T, why string, sent scratchRequest, decoder, huma refusal) {
	t.Helper()
	if !routing.UnderV2(sent.path) {
		forms.answers(t, why, sent, decoder.status, decoder.starting)
		return
	}
	operation := httptest.NewRecorder()
	forms.operations.ServeHTTP(operation, forms.build(t, sent))
	if operation.Code != huma.status || !startsAs(sent.path, huma.status, operation.Body.String(), huma.starting) {
		t.Errorf("%s: the operation answered %d %s, want %d and a body that starts with %q", why, operation.Code, operation.Body, huma.status, huma.starting)
	}
}

// invalidInput is Huma's refusal of an input that is not of its type.
var invalidInput = refusal{http.StatusBadRequest, `{"code":"INVALID_INPUT",`}

type signedIn struct{ person string }

func (transport signedIn) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set(identity.UserHeader, transport.person)
	return http.DefaultTransport.RoundTrip(request)
}

func (forms scratchForms) called(t *testing.T) (*http.Client, string) {
	t.Helper()
	return calledAs(t, "alice", forms.operations)
}

func calledAs(t *testing.T, person string, served http.Handler) (*http.Client, string) {
	t.Helper()
	server := httptest.NewServer(served)
	testcleanup.Add(t, server.Close)
	return &http.Client{Transport: signedIn{person}}, server.URL
}
